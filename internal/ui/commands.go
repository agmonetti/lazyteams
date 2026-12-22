package ui

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/agmonetti/lazyteams/internal/auth"
	"github.com/agmonetti/lazyteams/internal/graph"
	"github.com/agmonetti/lazyteams/internal/helpers"
	"github.com/agmonetti/lazyteams/internal/version"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const pollInterval = 3
const presenceInterval = 60

// presencePropagationWindow is how long the UI keeps the optimistic presence
// value before letting a Graph refresh overwrite it. Graph can take a few
// minutes to propagate a preferred-presence change.
const presencePropagationWindow = 3 * time.Minute
const unreadSweepInterval = 30
const unreadSweepBatchSize = 8
const unreadSweepDelay = 500 * time.Millisecond
const filesRefreshInterval = 30
const tokenRenewalSpinnerInterval = 80 * time.Millisecond

// Self-healing retries. The poll tick re-issues selfID and teams loads that
// failed silently at startup (transient network error, race with token
// renewal) until they converge. Each attempt is rate-limited and bounded.
const selfRetryInterval = 15 * time.Second
const maxSelfRetries = 30

// updateBannerDuration is how long the update notice occupies the footer
// exclusively at startup before the normal contextual footer returns.
const updateBannerDuration = 60 * time.Second

// checkUpdateCmd queries the GitHub releases API once and reports the latest
// tag. Ordinary failures are swallowed so a missing network never disturbs the
// UI. A rate limit whose gh fallback also failed produces a quiet notice.
func checkUpdateCmd() tea.Cmd {
	return func() tea.Msg {
		tag, err := version.LatestRelease(version.GithubReleasesURL)
		if err != nil {
			if errors.Is(err, version.ErrRateLimited) {
				return updateCheckMsg{notice: "Update check unavailable: GitHub rate limit"}
			}
			return updateCheckMsg{}
		}
		return updateCheckMsg{latest: tag}
	}
}

// updateNoticeExpireCmd hides the quiet rate-limit notice after the same
// window used by the update banner.
func updateNoticeExpireCmd() tea.Cmd {
	return tea.Tick(updateBannerDuration, func(time.Time) tea.Msg {
		return updateNoticeExpiredMsg{}
	})
}

// updateBannerExpireCmd fires once after updateBannerDuration so the update
// notice stops being the exclusive footer content.
func updateBannerExpireCmd() tea.Cmd {
	return tea.Tick(updateBannerDuration, func(t time.Time) tea.Msg {
		return updateBannerExpiredMsg{}
	})
}

// installUpdateCmd re-reads release metadata after confirmation, so the
// selected tag cannot silently change between the startup check and install.
func installUpdateCmd(tag string) tea.Cmd {
	return func() tea.Msg { return updateInstallMsg{err: runUIUpdate(tag)} }
}

var runUIUpdate = func(tag string) error {
	info, err := version.LatestReleaseInfo(version.GithubReleasesURL)
	if err != nil {
		return err
	}
	if info.TagName != tag {
		return fmt.Errorf("latest release changed from %s to %s; restart LazyTeams to check again", tag, info.TagName)
	}
	selfExe, err := version.ExecutablePath()
	if err != nil {
		return err
	}
	authExe, err := version.ResolveAuthHelperPath(selfExe)
	if err != nil {
		return err
	}
	updated, err := info.UpdateCmd(version.Version, selfExe, authExe, nil, nil)
	if err != nil {
		return err
	}
	if !updated {
		return fmt.Errorf("release %s was not installed", tag)
	}
	return nil
}

var updateRestartDelay = 1200 * time.Millisecond

func scheduleRestartCmd() tea.Cmd {
	return tea.Tick(updateRestartDelay, func(time.Time) tea.Msg {
		return updateRestartMsg{}
	})
}

func reloadChannelsAfterDelayCmd() tea.Cmd {
	return tea.Tick(2*time.Second, func(t time.Time) tea.Msg {
		return delayedReloadChannelsMsg{}
	})
}

func reloadTeamsAfterShortDelayCmd() tea.Cmd {
	return tea.Tick(3*time.Second, func(t time.Time) tea.Msg {
		return delayedReloadTeamsMsg{}
	})
}

func loadTeamInfoCmd(client *graph.Client, teamID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return teamInfoErrMsg{err}
		}
		team, err := client.GetTeamInfo(teamID)
		if err != nil {
			return teamInfoErrMsg{err}
		}
		return teamInfoMsg{team}
	}
}

func loadChannelInfoCmd(client *graph.Client, teamID, channelID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return channelInfoErrMsg{err}
		}
		ch, err := client.GetChannelInfo(teamID, channelID)
		if err != nil {
			return channelInfoErrMsg{err}
		}
		return channelInfoMsg{ch}
	}
}

func loadChannelMembersCmd(client *graph.Client, channelThreadID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapabilities(client, CapabilityGraph, CapabilityWeb); err != nil {
			return channelMembersErrMsg{err}
		}
		members, err := client.GetChannelMembers(channelThreadID)
		if err != nil {
			return channelMembersErrMsg{err}
		}
		return channelMembersMsg{members}
	}
}

func loadTeamMembersCmd(client *graph.Client, teamGUID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return teamMembersErrMsg{err}
		}
		members, err := client.GetTeamMembers(teamGUID)
		if err != nil {
			return teamMembersErrMsg{err}
		}
		return teamMembersMsg{members}
	}
}

func addMemberCmd(client *graph.Client, teamThreadID, teamGUID, userMRI string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilitySpaces); err != nil {
			return addMemberMsg{err}
		}
		err := client.AddTeamMember(teamThreadID, teamGUID, userMRI)
		return addMemberMsg{err}
	}
}

func removeMemberCmd(client *graph.Client, teamThreadID, teamGUID, userID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilitySpaces); err != nil {
			return removeMemberMsg{err}
		}
		err := client.RemoveTeamMember(teamThreadID, teamGUID, userID)
		return removeMemberMsg{err}
	}
}

func addChannelMemberCmd(client *graph.Client, teamGUID, channelThreadID string, target graph.TeamMember) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapabilities(client, CapabilityWeb, CapabilityFabric); err != nil {
			return addChannelMemberMsg{err: err, member: target}
		}
		tenantID := client.GetTenantID()
		err := client.AddChannelMember(teamGUID, channelThreadID, target.ID, tenantID)
		return addChannelMemberMsg{err: err, member: target}
	}
}

func removeChannelMemberCmd(client *graph.Client, teamGUID, channelThreadID, userID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapabilities(client, CapabilityWeb, CapabilityFabric); err != nil {
			return removeChannelMemberMsg{err: err, userID: userID}
		}
		tenantID := client.GetTenantID()
		err := client.RemoveChannelMember(teamGUID, channelThreadID, userID, tenantID)
		return removeChannelMemberMsg{err: err, userID: userID}
	}
}

func updateChannelMemberRoleCmd(client *graph.Client, teamGUID, channelThreadID string, member graph.TeamMember, role string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapabilities(client, CapabilityWeb, CapabilityFabric); err != nil {
			return updateChannelMemberRoleMsg{err: err, userID: member.ID, role: role}
		}
		tenantID := client.GetTenantID()
		err := client.UpdateChannelMemberRole(teamGUID, channelThreadID, member.ID, role, tenantID)
		return updateChannelMemberRoleMsg{err: err, userID: member.ID, role: role}
	}
}

func createTeamCmd(client *graph.Client, name string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return createTeamMsg{err}
		}
		err := client.CreateTeam(name)
		return createTeamMsg{err}
	}
}

func createChannelCmd(client *graph.Client, teamGUID, teamThreadID, name, channelType string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilitySpaces); err != nil {
			return createChannelMsg{err}
		}
		err := client.CreateChannel(teamGUID, teamThreadID, name, channelType)
		return createChannelMsg{err}
	}
}

func deleteChannelCmd(client *graph.Client, teamThreadID, channelThreadID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilitySpaces); err != nil {
			return deleteChannelMsg{err}
		}
		err := client.DeleteChannel(teamThreadID, channelThreadID)
		return deleteChannelMsg{err}
	}
}

func deleteTeamCmd(client *graph.Client, teamThreadID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilitySpaces); err != nil {
			return deleteTeamMsg{err}
		}
		err := client.DeleteTeam(teamThreadID)
		return deleteTeamMsg{err}
	}
}

func reloadTeamsAfterDelayCmd() tea.Cmd {
	return tea.Tick(35*time.Second, func(t time.Time) tea.Msg {
		return reloadTeamsAfterCreateMsg{}
	})
}

func renewalTimeout(tokenType string) time.Duration {
	switch tokenType {
	case "edu":
		return 180 * time.Second
	case "web", "notif":
		return 90 * time.Second
	default:
		return 0
	}
}

func renewalSpinnerTickCmd() tea.Cmd {
	return tea.Tick(tokenRenewalSpinnerInterval, func(time.Time) tea.Msg {
		return tokenRenewalTickMsg{}
	})
}

var authHelperExecutable = func() (string, error) {
	selfExe, err := version.ExecutablePath()
	if err != nil {
		return "", err
	}
	return version.ResolveAuthHelperPath(selfExe)
}

// authHelperEngineArgs propagates user preferences to lazyteams-auth whenever
// environment variables (or CLI overrides mapped to env) do not take precedence.
func authHelperEngineArgs(p Preferences) []string {
	var args []string
	if strings.TrimSpace(os.Getenv("LAZYTEAMS_AUTH_ENGINE")) == "" {
		if engine, ok := helpers.NormalizeAuthEngine(p.AuthEngine); ok {
			args = append(args, "--engine", engine)
		}
	}
	if strings.TrimSpace(os.Getenv("LAZYTEAMS_AUTH_BROWSER")) == "" {
		if browser, ok := helpers.NormalizeAuthBrowser(p.AuthBrowser); ok {
			args = append(args, "--browser", browser)
		}
	}
	if strings.TrimSpace(os.Getenv("LAZYTEAMS_BROWSER_PATH")) == "" {
		if browserPath := strings.TrimSpace(p.BrowserPath); browserPath != "" {
			args = append(args, "--browser-path", browserPath)
		}
	}
	return args
}

type eofCloseReader struct{ r io.ReadCloser }

func (e eofCloseReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil {
		_ = e.r.Close()
	}
	return n, err
}

func authHelperBatch(m *Model, jobs []string) tea.Cmd {
	return authHelperBatchWithFlags(m, jobs, "--headless")
}

func authHelperBatchWithFlags(m *Model, jobs []string, extraFlags ...string) tea.Cmd {
	authHelper, err := authHelperExecutable()
	if err != nil {
		return func() tea.Msg { return tokenRenewedMsg{tokenType: "batch", err: err} }
	}
	args := []string{"--events", "--renew-batch", strings.Join(jobs, ",")}
	args = append(args, authHelperEngineArgs(m.prefs)...)
	args = append(args, extraFlags...)
	if m.debug {
		args = append(args, "--debug")
	}
	// #nosec G204 -- authHelper is derived from the current executable and jobs are normalized flags.
	//nolint:gosec -- the executable is the sibling helper of this binary.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.Command(authHelper, args...)
	// An OS pipe (not StdoutPipe) keeps event reading independent of Wait, so
	// the terminal event is never lost to process cleanup. Stderr stays nil
	// unless --debug is active: an io.Discard writer creates a pipe that
	// surviving browser/driver children can hold open.
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		return func() tea.Msg { return tokenRenewedMsg{tokenType: "batch", err: err} }
	}
	cmd.Stdout = stdoutWrite
	var logFile *os.File
	if m.debug {
		if mkErr := os.MkdirAll(helpers.ConfigDir(), 0o700); mkErr == nil {
			if f, openErr := os.OpenFile(filepath.Join(helpers.ConfigDir(), "auth-helper.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); openErr == nil {
				logFile = f
				cmd.Stderr = f
			}
		}
	}
	if m.renewal == nil {
		m.renewal = &renewalOwner{}
	}
	timeout := batchRenewalTimeout(jobs)
	for _, flag := range extraFlags {
		if flag == "--show" {
			// Interactive login waits for the user until closed.
			timeout = 0
			break
		}
	}
	process, err := m.renewal.start(cmd, timeout)
	_ = stdoutWrite.Close()
	if err != nil {
		_ = stdoutRead.Close()
		if logFile != nil {
			_ = logFile.Close()
		}
		return func() tea.Msg { return tokenRenewedMsg{tokenType: "batch", err: err} }
	}
	m.batchProcess = process
	m.renewalBatch = true
	m.batchID = ""
	m.batchStarted = false
	m.batchTerminal = false
	m.batchTerminalState = ""
	m.batchGeneration = 0
	m.batchReadyProvider = ""
	m.batchPublishedProviders = make(map[string]bool)
	m.batchRequestedProviders = make(map[string]bool)
	for _, job := range jobs {
		switch job {
		case "web", "notif":
			m.batchRequestedProviders["web"] = true
			m.batchRequestedProviders["notif"] = true
		default:
			m.batchRequestedProviders[job] = true
		}
	}
	m.batchDraining = false
	m.batchStreamErr = nil
	m.batchEventScanner = bufio.NewScanner(eofCloseReader{r: stdoutRead})
	m.batchEventScanner.Buffer(make([]byte, 4096), 64*1024)
	wait := make(chan error, 1)
	m.batchEventWait = wait
	go func() {
		// Wait returns once the helper's process group / Job Object is gone,
		// which also ends the event stream for the reader.
		waitErr := process.Wait()
		if logFile != nil {
			_ = logFile.Close()
		}
		wait <- waitErr
	}()
	return readBatchEventCmd(m)
}

// batchRenewalTimeout bounds unattended batches. Graph may fall back to a
// visible window that waits for the user, so it has no automatic deadline.
func batchRenewalTimeout(jobs []string) time.Duration {
	var total time.Duration
	seen := map[string]bool{}
	for _, job := range jobs {
		if job == "notif" {
			job = "web"
		}
		if seen[job] {
			continue
		}
		seen[job] = true
		timeout := renewalTimeout(job)
		if timeout == 0 {
			return 0
		}
		total += timeout
	}
	return total
}

func batchProviderRequested(m *Model, provider string) bool {
	if m.batchRequestedProviders[provider] {
		return true
	}
	return (provider == "cookie" || provider == "spaces") && (m.batchRequestedProviders["web"] || m.batchRequestedProviders["notif"])
}

func validateBatchEvent(m *Model, event auth.AuthEvent) error {
	if !m.batchStarted {
		if event.Event != "started" || event.Provider != "batch" || event.State != "running" || event.ErrorCode != "" {
			return fmt.Errorf("auth event stream must start with started/batch")
		}
		m.batchStarted = true
		m.batchID = event.BatchID
		m.batchGeneration = event.Generation
		return nil
	}
	if event.BatchID != m.batchID {
		return fmt.Errorf("auth event batch id changed")
	}
	if event.Event == "started" {
		return fmt.Errorf("duplicate auth batch start")
	}
	if m.batchTerminal {
		return fmt.Errorf("auth event after terminal event")
	}
	if event.Generation < m.batchGeneration {
		return fmt.Errorf("auth event generation regressed")
	}
	m.batchGeneration = event.Generation
	if event.Event == "credential_ready" {
		if event.Provider == "batch" || event.State != "ready" || event.Generation == 0 || !batchProviderRequested(m, event.Provider) || event.ErrorCode != "" {
			return fmt.Errorf("invalid credential_ready event")
		}
	}
	if event.Event == "interaction_required" {
		if event.Provider == "batch" || event.State != "interaction_required" || event.ErrorCode != "interaction_required" || !batchProviderRequested(m, event.Provider) {
			return fmt.Errorf("invalid interaction_required event")
		}
	}
	if event.Event == "provider_failed" {
		if event.Provider == "batch" || event.State == "ready" || event.ErrorCode == "" || !batchProviderRequested(m, event.Provider) {
			return fmt.Errorf("invalid provider_failed event")
		}
	}
	if event.Event == "completed" || event.Event == "cancelled" {
		valid := event.Provider == "batch"
		if event.Event == "cancelled" {
			valid = valid && event.State == "cancelled" && event.ErrorCode == "cancelled"
		} else {
			valid = valid && (event.State == "completed" && event.ErrorCode == "" || event.State == "partial_failure" && event.ErrorCode != "")
		}
		if !valid {
			return fmt.Errorf("invalid terminal auth event")
		}
		m.batchTerminal = true
		m.batchTerminalState = event.State
	}
	return nil
}

func abortBatchStream(m *Model, err error) tea.Cmd {
	m.batchStreamErr = err
	m.batchDraining = true
	if process := m.batchProcess; process != nil {
		// Close signals the helper, then kills its process group after a grace
		// period. Draining continues meanwhile so the helper can exit cleanly.
		go process.Close()
	}
	return readBatchEventCmd(m)
}

func readBatchEventCmd(m *Model) tea.Cmd {
	return func() tea.Msg {
		for m.batchEventScanner != nil && m.batchEventScanner.Scan() {
			// Once the stream is known-bad, keep draining it so the child can
			// observe the signal and release its browser/lock before Wait.
			event, err := auth.DecodeAuthEvent(m.batchEventScanner.Bytes())
			if m.batchDraining {
				if err == nil && (event.Event == "completed" || event.Event == "cancelled") {
					m.batchTerminal = true
					m.batchTerminalState = event.State
				}
				continue
			}
			if err != nil {
				return authEventMsg{err: fmt.Errorf("invalid auth event: %w", err)}
			}
			return authEventMsg{event: event}
		}
		if m.batchEventWait != nil {
			err := <-m.batchEventWait
			if m.batchStreamErr != nil {
				return tokenRenewedMsg{tokenType: "batch", err: m.batchStreamErr}
			}
			if !m.batchTerminal {
				return tokenRenewedMsg{tokenType: "batch", err: fmt.Errorf("auth event stream closed without terminal event")}
			}
			if err != nil {
				return tokenRenewedMsg{tokenType: "batch", err: err}
			}
			if m.batchTerminalState != "completed" {
				return tokenRenewedMsg{tokenType: "batch", err: fmt.Errorf("auth batch ended with %s", m.batchTerminalState)}
			}
			return tokenRenewedMsg{tokenType: "batch"}
		}
		return tokenRenewedMsg{tokenType: "batch", err: fmt.Errorf("auth event stream closed")}
	}
}

// authHelperRenewal starts a background lazyteams-auth --renew process, records
// it on the model (so it is killed on quit), and returns a cmd that resolves
// with the result once the process exits.
func authHelperRenewalArgs(expiredToken string) []string {
	if expiredToken == "graph" {
		// Graph must use the shared headless-first JSONL lifecycle; the legacy
		// wrapper is visible-first and duplicates acquisition behavior.
		return []string{"--events", "--renew-batch", "graph"}
	}
	args := []string{"--renew", expiredToken}
	if expiredToken != "fabric" {
		args = append(args, "--headless")
	}
	return args
}

func authHelperRenewal(m *Model, expiredToken string) tea.Cmd {
	authHelper, err := authHelperExecutable()
	if err != nil {
		return func() tea.Msg { return tokenRenewedMsg{tokenType: expiredToken, err: err} }
	}

	args := authHelperRenewalArgs(expiredToken)
	args = append(args, authHelperEngineArgs(m.prefs)...)
	if m.debug {
		args = append(args, "--debug")
	}

	logPath := filepath.Join(helpers.ConfigDir(), "auth-helper.log")
	var logFile *os.File
	if m.debug {
		if err := os.MkdirAll(helpers.ConfigDir(), 0700); err != nil {
			return func() tea.Msg { return tokenRenewedMsg{tokenType: expiredToken, err: err} }
		}
		logFile, err = os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return func() tea.Msg { return tokenRenewedMsg{tokenType: expiredToken, err: err} }
		}
	}

	// #nosec G204 -- authHelper is derived from the current executable and args are fixed flags.
	//nolint:gosec -- the executable is the sibling helper of this binary.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.Command(authHelper, args...)
	// Nil streams are connected directly to the null device by os/exec. An
	// io.Discard writer instead creates pipes that surviving node children
	// can hold open after the helper itself exits.
	if logFile != nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	if m.renewal == nil {
		m.renewal = &renewalOwner{}
	}
	process, err := m.renewal.start(cmd, renewalTimeout(expiredToken))
	if err != nil {
		if logFile != nil {
			logFile.Close()
		}
		return func() tea.Msg { return tokenRenewedMsg{tokenType: expiredToken, err: err} }
	}

	return func() tea.Msg {
		err := process.Wait()
		if logFile != nil {
			logFile.Close()
			if err != nil {
				err = fmt.Errorf("%w (see %s)", err, logPath)
			}
		}
		return tokenRenewedMsg{tokenType: expiredToken, err: err}
	}
}

type tokensReloadedMsg struct {
	tokenType string
	err       error
}

func reloadTokensCmd(client *graph.Client, tokenType string) tea.Cmd {
	return func() tea.Msg {
		err := client.ReloadCredentials()
		return tokensReloadedMsg{tokenType: tokenType, err: err}
	}
}

func requireCapabilities(client *graph.Client, capabilities ...string) error {
	credentials := client.Credentials()
	available := map[string]string{
		CapabilityGraph:  credentials.Graph.Token,
		CapabilityWeb:    credentials.Web.Token,
		CapabilityNotif:  credentials.Notif.Token,
		CapabilityEDU:    credentials.EDU.Token,
		CapabilitySpaces: credentials.Spaces.Token,
		CapabilityFabric: credentials.Fabric.Token,
	}
	for _, capability := range capabilities {
		if available[capability] == "" {
			return fmt.Errorf("capability %s unavailable: missing credential", capability)
		}
		if capability == CapabilityEDU && credentials.EDUCookie.Token == "" && credentials.Cookie.Token == "" {
			return fmt.Errorf("capability %s unavailable: missing cookie", capability)
		}
	}
	return nil
}

func requireCapability(client *graph.Client, capability string) error {
	return requireCapabilities(client, capability)
}

func searchUsersCmd(client *graph.Client, query string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return searchUsersErrMsg{err}
		}
		results, err := client.SearchUsers(query)
		if err != nil {
			return searchUsersErrMsg{err}
		}
		return searchUsersMsg{results}
	}
}

func createDMCmd(client *graph.Client, selfID, targetID, targetDisplayName string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return createDMErrMsg{err}
		}
		chat, err := client.CreateOneOnOneChat(selfID, targetID)
		if err != nil {
			return createDMErrMsg{err}
		}
		// Ensure the chat has the user's display name so it doesn't show as Legacy
		if len(chat.Members) == 0 {
			chat.Members = []graph.ChatMember{
				{UserID: selfID},
				{UserID: targetID, DisplayName: targetDisplayName},
			}
		}
		return createDMMsg{chat}
	}
}

func uploadFileCmd(client *graph.Client, teamID, channelName, filePath string, isDM bool) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return uploadDoneMsg{err: err}
		}
		if strings.HasPrefix(filePath, "~/") {
			home, _ := os.UserHomeDir()
			filePath = filepath.Join(home, filePath[2:])
		}
		var item graph.DriveItem
		var err error
		if isDM {
			item, err = client.UploadFileToOneDrive(filePath)
		} else {
			item, err = client.UploadFileToChannel(teamID, channelName, filePath)
		}
		return uploadDoneMsg{item: item, err: err}
	}
}

func uploadFileToFolderCmd(client *graph.Client, teamID, folderID, filePath string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return uploadDoneMsg{err: err}
		}
		if strings.HasPrefix(filePath, "~/") {
			home, _ := os.UserHomeDir()
			filePath = filepath.Join(home, filePath[2:])
		}
		item, err := client.UploadFileToFolder(teamID, folderID, filePath)
		return uploadDoneMsg{item: item, err: err}
	}
}

func reloadCurrentFolderCmd(client *graph.Client, teamID string, node FolderNode) tea.Cmd {
	cacheKey := node.ID
	if node.DriveID != "" {
		return func() tea.Msg {
			if err := requireCapability(client, CapabilityGraph); err != nil {
				return filesErrMsg{err}
			}
			items, err := client.GetItemChildren(node.DriveID, node.ID)
			if err != nil {
				return filesErrMsg{err}
			}
			return filesMsg{files: items, folderID: cacheKey}
		}
	}
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return filesErrMsg{err}
		}
		items, err := client.GetFolderChildren(teamID, node.ID)
		if err != nil {
			return filesErrMsg{err}
		}
		return filesMsg{files: items, folderID: cacheKey}
	}
}

func is401(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "401") || strings.Contains(s, "Lifetime validation failed")
}

func detectExpiredToken(err error) string {
	s := err.Error()
	if strings.Contains(s, "Lifetime validation failed") || strings.Contains(s, "MS_GRAPH") {
		return "graph"
	}
	if strings.Contains(s, "TEAMS_FABRIC_TOKEN") {
		return "fabric"
	}
	return "web"
}

func refreshTickCmd() tea.Cmd {
	return tea.Tick(pollInterval*time.Second, func(t time.Time) tea.Msg {
		return tickMsg{}
	})
}

// unreadSweepCmd periodically re-checks every chat's consumption horizon so a
// new DM surfaces the unread badge without a restart.
func unreadSweepCmd() tea.Cmd {
	return tea.Tick(unreadSweepInterval*time.Second, func(t time.Time) tea.Msg {
		return unreadSweepMsg{}
	})
}

// unreadSweepWaveCmd checks chats in batches of unreadSweepBatchSize, delayed by
// unreadSweepDelay between batches. This avoids opening dozens of simultaneous
// connections to the chat service when the user has many DMs/groups; if a batch
// hits a rate limit the remaining batches still run.
func unreadSweepWaveCmd(client *graph.Client, chats []graph.Chat) tea.Cmd {
	if len(chats) == 0 {
		return nil
	}
	n := len(chats)
	if n > unreadSweepBatchSize {
		n = unreadSweepBatchSize
	}
	var cmds []tea.Cmd
	for _, ch := range chats[:n] {
		cmds = append(cmds, checkUnreadCmd(client, ch))
	}
	if len(chats) > n {
		cmds = append(cmds,
			tea.Tick(unreadSweepDelay, func(t time.Time) tea.Msg {
				return unreadSweepWaveMsg{chats: chats[n:]}
			}),
		)
	}
	return tea.Batch(cmds...)
}

// filesRefreshTickCmd periodically reloads the currently shown drive folder
// so files uploaded by teammates appear without a restart.
func filesRefreshTickCmd() tea.Cmd {
	return tea.Tick(filesRefreshInterval*time.Second, func(t time.Time) tea.Msg {
		return filesRefreshMsg{}
	})
}

func refreshPresenceTickCmd() tea.Cmd {
	return tea.Tick(presenceInterval*time.Second, func(t time.Time) tea.Msg {
		return presenceTickMsg{}
	})
}

func initialPresenceTickCmd() tea.Cmd {
	return tea.Tick(5*time.Second, func(t time.Time) tea.Msg {
		return presenceTickMsg{}
	})
}

func loadMeCmd(client *graph.Client) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return meErrMsg{err}
		}
		id, err := client.GetMe()
		if err != nil {
			return meErrMsg{err}
		}
		return meMsg{id}
	}
}

func loadChatsCmd(client *graph.Client) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return chatsErrMsg{err}
		}
		chats, err := client.GetChats()
		if err != nil {
			return chatsErrMsg{err}
		}
		return chatsMsg{chats}
	}
}

func pollChatsCmd(client *graph.Client) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return nil
		}
		chats, err := client.GetChats()
		return pollChatsMsg{chats: chats, err: err}
	}
}

func setPresenceCmd(client *graph.Client, userID, availability string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return setPresenceMsg{err}
		}
		var err error
		if availability == "Reset (Automatic)" {
			err = client.ClearPresence(userID)
		} else {
			err = client.SetPresence(userID, availability, availability)
		}
		return setPresenceMsg{err}
	}
}

func pollPresenceCmd(client *graph.Client, userIDs []string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return nil
		}
		if len(userIDs) == 0 {
			return nil
		}
		presences, err := client.GetPresences(userIDs)
		if err != nil {
			return nil
		}
		return presenceTickResultMsg{presences}
	}
}

func loadNotificationsCmd(client *graph.Client) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityNotif); err != nil {
			return notificationsErrMsg{err}
		}
		items, err := client.FetchNotifications()
		if err != nil {
			return notificationsErrMsg{err}
		}
		return notificationsMsg{items}
	}
}

func pollNotificationsCmd(client *graph.Client) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityNotif); err != nil {
			return nil
		}
		items, err := client.FetchNotifications()
		return pollNotificationsMsg{items: items, err: err}
	}
}

func loadAssignmentsCmd(client *graph.Client, afterRenewal bool, generation uint64) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityEDU); err != nil {
			return assignmentsErrMsg{err: err, afterRenewal: afterRenewal, generation: generation}
		}
		items, err := client.FetchAssignments()
		if err != nil {
			return assignmentsErrMsg{err: err, afterRenewal: afterRenewal, generation: generation}
		}
		return assignmentsMsg{items: items, afterRenewal: afterRenewal, generation: generation}
	}
}

func loadAssignmentDetailCmd(client *graph.Client, classID, assignmentID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityEDU); err != nil {
			return assignmentDetailMsg{assignmentID: assignmentID, err: err}
		}
		refFiles, myFiles, resourcesFolderUrl, err := client.FetchAssignmentFiles(classID, assignmentID)
		return assignmentDetailMsg{
			assignmentID:       assignmentID,
			refFiles:           refFiles,
			myFiles:            myFiles,
			resourcesFolderUrl: resourcesFolderUrl,
			err:                err,
		}
	}
}

func uploadAssignmentFileCmd(client *graph.Client, a graph.Assignment, filePath string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapabilities(client, CapabilityGraph, CapabilityEDU); err != nil {
			return assignmentUploadDoneMsg{assignmentID: a.ID, err: err}
		}
		item, err := client.UploadFileToSubmissionFolder(a.ResourcesFolderUrl, filePath)
		if err != nil {
			return assignmentUploadDoneMsg{assignmentID: a.ID, err: err}
		}
		fileURL := fmt.Sprintf("https://graph.microsoft.com/v1.0/drives/%s/items/%s",
			item.ParentReference.DriveID, item.ID)
		err = client.RegisterAssignmentResource(a.ClassID, a.ID, a.SubmissionID, fileURL, filepath.Base(filePath))
		return assignmentUploadDoneMsg{assignmentID: a.ID, fileName: filepath.Base(filePath), err: err}
	}
}

func submitAssignmentCmd(client *graph.Client, a graph.Assignment) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityEDU); err != nil {
			return assignmentSubmitDoneMsg{assignmentID: a.ID, err: err}
		}
		err := client.SubmitAssignment(a.ClassID, a.ID, a.SubmissionID)
		return assignmentSubmitDoneMsg{assignmentID: a.ID, err: err}
	}
}

func undoSubmitAssignmentCmd(client *graph.Client, a graph.Assignment) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityEDU); err != nil {
			return assignmentUndoSubmitDoneMsg{assignmentID: a.ID, err: err}
		}
		err := client.UndoSubmitAssignment(a.ClassID, a.ID, a.SubmissionID)
		return assignmentUndoSubmitDoneMsg{assignmentID: a.ID, err: err}
	}
}

func removeAssignmentResourceCmd(client *graph.Client, a graph.Assignment, resourceID string, fileName string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityEDU); err != nil {
			return assignmentRemoveResourceDoneMsg{assignmentID: a.ID, resourceID: resourceID, fileName: fileName, err: err}
		}
		err := client.RemoveAssignmentResource(a.ClassID, a.ID, a.SubmissionID, resourceID)
		return assignmentRemoveResourceDoneMsg{assignmentID: a.ID, resourceID: resourceID, fileName: fileName, err: err}
	}
}

func navigateToThreadCmd(client *graph.Client, teams []graph.Team, threadID string, rootMsgID string, requestID int) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return nil
		}
		for _, team := range teams {
			channels, err := client.GetChannels(team.ID)
			if err != nil {
				continue
			}
			for _, ch := range channels {
				if ch.ID == threadID {
					return navigateToThreadMsg{
						threadID:  threadID,
						teamID:    team.ID,
						channels:  channels,
						rootMsgID: rootMsgID,
						requestID: requestID,
					}
				}
			}
		}
		// Not a channel — the notification may have come from a 1:1/group chat.
		chats, err := client.GetChats()
		if err == nil {
			for _, chat := range chats {
				if chat.ID == threadID {
					return navigateToChatMsg{chatID: threadID, chats: chats, rootMsgID: rootMsgID, requestID: requestID}
				}
			}
		}
		return nil
	}
}

func openAssignmentFileCmd(client *graph.Client, file graph.AssignmentFile) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return downloadDoneMsg{results: []string{"✗ " + err.Error()}}
		}
		// FileUrl comes from the assignments API; only send the GraphToken to
		// Microsoft-owned hosts to avoid leaking it to a malicious URL.
		if err := graph.ValidateMicrosoftURL(file.FileUrl); err != nil {
			return downloadDoneMsg{results: []string{"✗ " + file.Name + ": untrusted URL"}}
		}
		req, _ := http.NewRequest("GET", file.FileUrl, nil)
		req.Header.Set("Authorization", "Bearer "+client.Credentials().Graph.Token)
		resp, err := client.HTTPClient.Do(req)
		if err != nil {
			return nil
		}
		defer resp.Body.Close()
		var item struct {
			WebUrl string `json:"webUrl"`
		}
		json.NewDecoder(resp.Body).Decode(&item)
		if item.WebUrl != "" {
			openBrowser(buildSharePointViewerURL(item.WebUrl))
			return downloadDoneMsg{results: []string{"⟳ " + file.Name + ": opened in browser"}}
		}
		return downloadDoneMsg{results: []string{"✗ " + file.Name + ": could not resolve URL"}}
	}
}

func getUniquePath(baseDir, name string) string {
	name = filepath.Base(name)
	destPath := filepath.Join(baseDir, name)
	if _, err := os.Stat(destPath); os.IsNotExist(err) {
		return destPath
	}

	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)

	for i := 1; ; i++ {
		newName := fmt.Sprintf("%s (%d)%s", base, i, ext)
		newPath := filepath.Join(baseDir, newName)
		if _, err := os.Stat(newPath); os.IsNotExist(err) {
			return newPath
		}
	}
}

func openAttachmentsCmd(client *graph.Client, attachments []graph.Attachment) tea.Cmd {
	return func() tea.Msg {
		var results []string
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return downloadDoneMsg{results: []string{"✗ " + err.Error()}}
		}
		tmpDir := filepath.Join(os.TempDir(), "lazyteams-attachments")
		if strings.TrimSpace(os.Getenv("LAZYTEAMS_CONFIG_DIR")) != "" {
			tmpDir = filepath.Join(helpers.ConfigDir(), "tmp-attachments")
		}
		os.MkdirAll(tmpDir, 0700)

		for _, att := range attachments {
			var body io.ReadCloser
			var err error

			if att.Type == "ams_image" {
				body, err = client.DownloadAMSImage(att.URL)
			} else if att.Type == "file" || att.Type == "link" {
				// Links and files without content in AMS can be opened in browser
				openBrowser(att.URL)
				results = append(results, fmt.Sprintf("⟳ %s: opened in browser", att.Name))
				continue
			}

			if err != nil {
				results = append(results, fmt.Sprintf("✗ %s: %v", att.Name, err))
				continue
			}

			destPath := getUniquePath(tmpDir, att.Name)
			out, ferr := os.Create(destPath)
			if ferr != nil {
				body.Close()
				results = append(results, fmt.Sprintf("✗ %s: %v", att.Name, ferr))
				continue
			}

			_, cerr := io.Copy(out, body)
			body.Close()
			out.Close()

			if cerr != nil {
				results = append(results, fmt.Sprintf("✗ %s: %v", att.Name, cerr))
			} else {
				// Open the local file directly using the OS default application.
				// We bypass the openBrowser() security filter here because we specifically
				// authored this safe file in our /tmp directory.
				var openErr error
				switch runtime.GOOS {
				case "linux":
					openErr = exec.Command("xdg-open", destPath).Start()
				case "windows":
					openErr = exec.Command("rundll32", "url.dll,FileProtocolHandler", destPath).Start()
				case "darwin":
					openErr = exec.Command("open", destPath).Start()
				}
				if openErr != nil {
					results = append(results, fmt.Sprintf("✗ %s: %v", att.Name, openErr))
				} else {
					results = append(results, fmt.Sprintf("✓ %s: opened locally", att.Name))
				}
			}
		}

		return downloadDoneMsg{results: results}
	}
}

func downloadFilesCmd(client *graph.Client, teamID, driveID string, items []graph.DriveItem, destDir string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return downloadDoneMsg{results: []string{"✗ " + err.Error()}}
		}
		if destDir == "" {
			home, _ := os.UserHomeDir()
			destDir = filepath.Join(home, "Downloads")
		}
		os.MkdirAll(destDir, 0755)

		var results []string
		for _, item := range items {
			var body io.ReadCloser
			var err error

			if strings.HasPrefix(item.WebUrl, "https://graph.microsoft.com") {
				body, err = client.DownloadGraphItem(item.WebUrl)
			} else if item.ID != "" {
				if driveID != "" {
					body, err = client.DownloadRemoteItem(driveID, item.ID)
				} else {
					body, err = client.DownloadItem(teamID, item.ID)
				}
			} else if item.WebUrl != "" {
				resolved, resolveErr := client.ResolveSharedItem(item.WebUrl)
				if resolveErr == nil && resolved != nil && resolved.ID != "" {
					resolvedDriveID := ""
					if resolved.RemoteItem != nil {
						resolvedDriveID = resolved.RemoteItem.ParentReference.DriveID
					}
					if resolvedDriveID != "" {
						body, err = client.DownloadRemoteItem(resolvedDriveID, resolved.ID)
					} else {
						body, err = client.DownloadItem(teamID, resolved.ID)
					}
				} else {
					if isSharePointURL(item.WebUrl) {
						results = append(results, fmt.Sprintf("✗ %s: not found on SharePoint", item.Name))
					} else {
						link := item.DownloadUrl
						if link == "" {
							link = item.WebUrl
						}
						openBrowser(link)
						results = append(results, fmt.Sprintf("⟳ %s: opened in browser", item.Name))
					}
					continue
				}
			} else {
				err = fmt.Errorf("no ID or download URL")
			}
			if err != nil {
				if item.WebUrl != "" {
					link := item.DownloadUrl
					if link == "" {
						link = item.WebUrl
					}
					openBrowser(link)
					results = append(results, fmt.Sprintf("⟳ %s: opened in browser", item.Name))
				} else {
					results = append(results, fmt.Sprintf("✗ %s: %v", item.Name, err))
				}
				continue
			}

			destPath := getUniquePath(destDir, item.Name)
			out, ferr := os.Create(destPath)
			if ferr != nil {
				body.Close()
				results = append(results, fmt.Sprintf("✗ %s: %v", item.Name, ferr))
				continue
			}
			_, cerr := io.Copy(out, body)
			body.Close()
			out.Close()
			if cerr != nil {
				results = append(results, fmt.Sprintf("✗ %s: %v", item.Name, cerr))
			} else {
				results = append(results, fmt.Sprintf("✓ %s → %s", item.Name, destPath))
			}
		}
		return downloadDoneMsg{results: results}
	}
}

func clearStatusAfter(id int) tea.Cmd {
	return tea.Tick(5*time.Second, func(t time.Time) tea.Msg {
		return clearDownloadStatusMsg{id: id}
	})
}

func discoverSelfChatCmd(client *graph.Client, selfID, cachedID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return nil
		}
		if selfID == "" {
			return nil
		}

		if cachedID != "" {
			return selfChatDiscoveredMsg{id: cachedID, newlyDiscovered: false}
		}

		id := client.DiscoverSelfChatID(selfID)
		if id != "" {
			return selfChatDiscoveredMsg{id: id, newlyDiscovered: true}
		}

		return nil
	}
}

func loadTeamsCmd(client *graph.Client) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return teamsErrMsg{err}
		}
		teams, err := client.GetJoinedTeams()
		if err != nil {
			return teamsErrMsg{err}
		}
		return teamsMsg{teams}
	}
}

func loadChannelsCmd(client *graph.Client, teamID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return channelsErrMsg{teamID: teamID, err: err}
		}
		channels, err := client.GetChannels(teamID)
		if err != nil {
			return channelsErrMsg{teamID: teamID, err: err}
		}
		return channelsMsg{teamID: teamID, channels: channels}
	}
}

func loadMessagesCmd(client *graph.Client, teamID, channelID string, pageSize int) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return messagesErrMsg{err: err, conversationID: channelID}
		}
		msgs, link, err := client.GetMessagesWithLink(teamID, channelID, pageSize)
		if err != nil {
			return messagesErrMsg{err: err, conversationID: channelID, partialMsgs: msgs}
		}

		return messagesMsg{messages: msgs, backwardLink: link, conversationID: channelID}
	}
}

func loadMoreMessagesCmd(client *graph.Client, backwardLink string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return loadMoreMessagesMsg{err: err}
		}
		page, err := client.GetMessagesFromLink(backwardLink)
		return loadMoreMessagesMsg{
			messages:     page.Messages,
			backwardLink: page.BackwardLink,
			err:          err,
		}
	}
}

// editMessageCmd saves an edit, uploading newImage first when there is one.
func editMessageCmd(client *graph.Client, channelID, messageID string, edit graph.EditableMessage, newImage *PendingImage) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return editMessageMsg{err}
		}
		if newImage != nil {
			img, err := client.UploadInlineImage(context.Background(), channelID, newImage.Data, newImage.ContentType)
			if err != nil {
				return editMessageMsg{fmt.Errorf("AMS upload error: %w", err)}
			}
			tag := graph.InlineImageTag(img, len(newImage.Data))
			edit.Images = append(append([]string(nil), edit.Images...), tag)
		}
		err := client.EditMessage(channelID, messageID, edit)
		return editMessageMsg{err}
	}
}

func deleteMessageCmd(client *graph.Client, channelID, messageID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return deleteMessageMsg{err}
		}
		err := client.DeleteMessage(channelID, messageID)
		return deleteMessageMsg{err}
	}
}

func getReactionsCmd(client *graph.Client, channelID, messageID, selfID string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return reactionsLoadedMsg{messageID: messageID, err: err}
		}
		reactions, err := client.GetMessageReactions(channelID, messageID, selfID)
		return reactionsLoadedMsg{messageID: messageID, reactions: reactions, err: err}
	}
}

func addReactionCmd(client *graph.Client, channelID, messageID, key string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return addReactionMsg{err}
		}
		err := client.AddReaction(channelID, messageID, key)
		return addReactionMsg{err}
	}
}

func removeReactionCmd(client *graph.Client, channelID, messageID, key string) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return removeReactionMsg{err}
		}
		err := client.RemoveReaction(channelID, messageID, key)
		return removeReactionMsg{err}
	}
}

func sendReplyCmd(client *graph.Client, channelID, parentID, content string, mentions []graph.MentionedUser) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return threadReplySendErrMsg{err}
		}
		err := client.SendReply(channelID, parentID, content, mentions)
		if err != nil {
			return threadReplySendErrMsg{err}
		}
		return threadReplySentMsg{}
	}
}

func sendMessageCmd(client *graph.Client, channelID, content string, mentions []graph.MentionedUser, replyTo *graph.Message) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return messageSendErrMsg{err}
		}
		err := client.SendMessage(channelID, content, mentions, replyTo)
		if err != nil {
			return messageSendErrMsg{err}
		}
		return messageSentMsg{}
	}
}

func loadChannelRootCmd(client *graph.Client, teamID, channelID, channelName string, isPrivate bool) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return channelRootMsg{channelID: channelID, err: err}
		}
		folder, err := client.GetChannelFolder(teamID, channelID, channelName, isPrivate)
		if err != nil {
			return channelRootMsg{channelID: channelID, err: err}
		}
		return channelRootMsg{
			channelID: channelID,
			node: FolderNode{
				ID:      folder.ID,
				Name:    folder.Name,
				DriveID: folder.ParentReference.DriveID,
			},
		}
	}
}

func loadFilesCmd(client *graph.Client, teamID, channelID, channelName string, isPrivate bool, rootNode FolderNode) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return filesErrMsg{err}
		}
		var files []graph.DriveItem
		var err error
		if isPrivate && rootNode.DriveID != "" {
			files, err = client.GetItemChildren(rootNode.DriveID, rootNode.ID)
		} else {
			files, err = client.GetChannelFiles(teamID, channelName)
		}
		if err != nil {
			return filesErrMsg{err}
		}
		return filesMsg{files: files, folderID: "root:" + channelID}
	}
}

// refreshFilesCmd is loadFilesCmd for background auto-refresh: it keeps the
// current selection instead of resetting to the top of the list.
func refreshFilesCmd(client *graph.Client, teamID, channelID, channelName string, isPrivate bool, rootNode FolderNode) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return filesRefreshErrMsg{err: err}
		}
		var files []graph.DriveItem
		var err error
		if isPrivate && rootNode.DriveID != "" {
			files, err = client.GetItemChildren(rootNode.DriveID, rootNode.ID)
		} else {
			files, err = client.GetChannelFiles(teamID, channelName)
		}
		if err != nil {
			return filesRefreshErrMsg{err: err}
		}
		return filesMsg{files: files, folderID: "root:" + channelID, preserve: true}
	}
}

// refreshFolderCmd is loadFolderCmd for background auto-refresh: it keeps the
// current selection instead of resetting to the top of the list.
func refreshFolderCmd(client *graph.Client, teamID string, node FolderNode) tea.Cmd {
	cacheKey := node.ID
	if node.DriveID != "" {
		return func() tea.Msg {
			if err := requireCapability(client, CapabilityGraph); err != nil {
				return filesRefreshErrMsg{err: err}
			}
			items, err := client.GetItemChildren(node.DriveID, node.ID)
			if err != nil {
				return filesRefreshErrMsg{err: err}
			}
			return filesMsg{files: items, folderID: cacheKey, preserve: true}
		}
	}
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return filesRefreshErrMsg{err: err}
		}
		items, err := client.GetFolderChildren(teamID, node.ID)
		if err != nil {
			return filesRefreshErrMsg{err: err}
		}
		return filesMsg{files: items, folderID: cacheKey, preserve: true}
	}
}

func loadFolderCmd(client *graph.Client, teamID string, node FolderNode) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityGraph); err != nil {
			return filesErrMsg{err}
		}
		var (
			files []graph.DriveItem
			err   error
		)
		if node.DriveID != "" {
			files, err = client.GetItemChildren(node.DriveID, node.ID)
		} else {
			files, err = client.GetFolderChildren(teamID, node.ID)
		}
		if err != nil {
			return filesErrMsg{err}
		}
		return filesMsg{files: files, folderID: node.ID}
	}
}

type markAsReadMsg struct{ err error }

func markAsReadCmd(client *graph.Client, conversationID string, lastMsg graph.Message) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return markAsReadMsg{err}
		}
		err := client.MarkConversationAsRead(conversationID, lastMsg)
		return markAsReadMsg{err}
	}
}

type unreadStatusMsg struct {
	chatID    string
	hasUnread bool
}

func checkUnreadCmd(client *graph.Client, chat graph.Chat) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return nil
		}
		expectedSelfChatID := ""
		if client.SelfID != "" {
			expectedSelfChatID = fmt.Sprintf("19:%s_%s@unq.gbl.spaces", client.SelfID, client.SelfID)
		}
		if (expectedSelfChatID != "" && chat.ID == expectedSelfChatID) ||
			chat.Topic == "Personal notes (You)" ||
			(client.SelfID != "" && chat.DisplayName(client.SelfID) == "Personal notes (You)") {
			return unreadStatusMsg{
				chatID:    chat.ID,
				hasUnread: false,
			}
		}

		result, err := client.GetConsumptionHorizon(chat.ID)
		if err != nil {
			return nil
		}

		if result.LastReadTs == 0 {
			return unreadStatusMsg{
				chatID:    chat.ID,
				hasUnread: false,
			}
		}

		return unreadStatusMsg{
			chatID:    chat.ID,
			hasUnread: !result.LastMessageFromSelf && result.LastMessageTs > result.LastReadTs,
		}
	}
}

func sendPendingMessageCmd(
	client *graph.Client,
	conversationID string,
	text string,
	pending []PendingImage,
	_ []graph.MentionedUser,
	replyTo *graph.Message,
) tea.Cmd {
	return func() tea.Msg {
		if err := requireCapability(client, CapabilityWeb); err != nil {
			return messageSendErrMsg{err}
		}
		ctx := context.Background()

		// Upload first image via AMS (only single image supported for now)
		img, err := client.UploadInlineImage(ctx, conversationID, pending[0].Data, pending[0].ContentType)
		if err != nil {
			return messageSendErrMsg{fmt.Errorf("AMS upload error: %w", err)}
		}

		// Send message with inline image
		if err := client.SendMessageWithInlineImage(conversationID, text, img, len(pending[0].Data), replyTo); err != nil {
			return messageSendErrMsg{err}
		}

		return messageSentMsg{}
	}
}

// readEditImageCmd reads the clipboard image to add to the message being edited.
func readEditImageCmd(messageID string) tea.Cmd {
	return func() tea.Msg {
		data, err := getClipboardImage()
		if err == nil && len(data) == 0 {
			err = fmt.Errorf("no image in the clipboard")
		}
		return editImageMsg{messageID: messageID, data: data, err: err}
	}
}

func readClipboardImageCmd() tea.Cmd {
	return func() tea.Msg {
		data, err := getClipboardImage()
		if err != nil {
			return clipboardImageErrMsg{err: err}
		}

		return clipboardImageLoadedMsg{
			Data:        data,
			ContentType: "image/png", // fixed for now; can be detected later
		}
	}
}
