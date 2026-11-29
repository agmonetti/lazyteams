package ui

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agmonetti/lazyteams/internal/auth"
	"github.com/agmonetti/lazyteams/internal/graph"
	tea "github.com/charmbracelet/bubbletea"
)

// graphExpiredTransport answers Graph requests with 401 and leaves other
// services untouched, emulating a startup where MS_GRAPH_TOKEN was revoked or
// expired while the stored snapshot is still present.
func graphExpiredTransport() http.RoundTripper {
	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		status := http.StatusOK
		body := `{"value":[],"id":"local-user"}`
		if strings.Contains(req.URL.Host, "graph.microsoft.com") {
			status = http.StatusUnauthorized
			body = `{"error":{"message":"Lifetime validation failed, the token is expired."}}`
		}
		return &http.Response{
			StatusCode: status,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})
}

func runStartupGraphLoads(t *testing.T, client *graph.Client) (Model, []string) {
	t.Helper()
	m := New(client, "user", false)

	var jobs []string
	old := startBatchRenewal
	startBatchRenewal = func(m *Model, requested []string) tea.Cmd {
		jobs = append([]string(nil), requested...)
		// Mirror the state authHelperBatch establishes before the first event.
		m.renewalBatch = true
		m.batchRequestedProviders = make(map[string]bool, len(requested))
		for _, job := range requested {
			m.batchRequestedProviders[job] = true
		}
		return func() tea.Msg { return tokenRenewedMsg{tokenType: "batch"} }
	}
	t.Cleanup(func() { startBatchRenewal = old })

	for _, cmd := range []tea.Cmd{loadTeamsCmd(client), loadChatsCmd(client), loadMeCmd(client)} {
		msg := cmd()
		updated, _ := m.Update(msg)
		m = updated.(Model)
	}
	return m, jobs
}

// TestStartupExpiredGraphLaunchesBatchRenewal covers the TUI start with an
// expired MS_GRAPH_TOKEN: the first Graph loads fail with 401 and the model must
// hand the renewal to the existing batch lifecycle, not to another provider.
func TestStartupExpiredGraphLaunchesBatchRenewal(t *testing.T) {
	client := graph.NewClient(&auth.CredentialSet{
		Generation: 3,
		Graph:      auth.Credential{Token: "expired-graph-token"},
	})
	client.HTTPClient = &http.Client{Transport: graphExpiredTransport()}

	m, jobs := runStartupGraphLoads(t, client)

	if len(jobs) == 0 || !sameStrings(jobs, []string{CapabilityGraph}) {
		t.Fatalf("startup renewal jobs = %v, want [graph]", jobs)
	}
	if !m.tokenRenewing || m.tokenRenewingType != CapabilityGraph {
		t.Fatalf("renewal state = %v/%q, want graph renewing", m.tokenRenewing, m.tokenRenewingType)
	}
}

// TestStartupExpiredGraphDoesNotRenewWeb guards the regression where a Graph
// 401 (even without "Lifetime validation failed") was attributed to Teams Web.
func TestStartupExpiredGraphDoesNotRenewWeb(t *testing.T) {
	client := graph.NewClient(&auth.CredentialSet{
		Generation: 3,
		Graph:      auth.Credential{Token: "expired-graph-token"},
		Web:        auth.Credential{Token: "valid-web-token"},
	})
	client.HTTPClient = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusUnauthorized,
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"InvalidAuthenticationToken"}}`)),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})}

	m, jobs := runStartupGraphLoads(t, client)

	if !sameStrings(jobs, []string{CapabilityGraph}) {
		t.Fatalf("startup renewal jobs = %v, want [graph] only", jobs)
	}
	if !m.tokenRenewing {
		t.Fatal("expired Graph token did not enter renewal state")
	}
}

// TestStartupGraphRenewalRecoveryCompletes covers the rest of the startup
// recovery: once the helper publishes the renewed Graph credential, the model
// reloads the Graph data, clears the renewal state and never touches another
// provider.
func TestStartupGraphRenewalRecoveryCompletes(t *testing.T) {
	client := graph.NewClient(&auth.CredentialSet{
		Generation: 4,
		Graph:      auth.Credential{Token: "expired-graph-token"},
	})
	client.HTTPClient = &http.Client{Transport: graphExpiredTransport()}

	m, jobs := runStartupGraphLoads(t, client)
	if !sameStrings(jobs, []string{CapabilityGraph}) {
		t.Fatalf("startup renewal jobs = %v, want [graph]", jobs)
	}

	updated, _ := m.Update(authEventMsg{event: stage4Event("started", "batch", "running", 4)})
	m = updated.(Model)
	updated, cmd := m.Update(authEventMsg{event: stage4Event("credential_ready", CapabilityGraph, "ready", 4)})
	m = updated.(Model)
	if cmd == nil || m.batchReadyProvider != CapabilityGraph {
		t.Fatalf("credential_ready did not request a Graph reload: cmd=%v provider=%q", cmd, m.batchReadyProvider)
	}

	updated, cmd = m.Update(tokensReloadedMsg{tokenType: CapabilityGraph})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("renewed Graph credential did not reload Graph data")
	}
	if m.capabilities[CapabilityGraph] != CapabilityReady {
		t.Fatalf("Graph capability = %q, want ready", m.capabilities[CapabilityGraph])
	}

	updated, _ = m.Update(authEventMsg{event: stage4Event("completed", "batch", "completed", 4)})
	m = updated.(Model)
	updated, _ = m.Update(tokenRenewedMsg{tokenType: "batch"})
	m = updated.(Model)

	if m.tokenRenewing || len(m.tokenRenewalQueue) != 0 {
		t.Fatalf("renewal did not finish: renewing=%v queue=%v", m.tokenRenewing, m.tokenRenewalQueue)
	}
	if !sameStrings(jobs, []string{CapabilityGraph}) {
		t.Fatalf("recovery launched extra jobs: %v", jobs)
	}
}

// TestStartupLegacySnapshotRenewsGraph covers a tokens.env written before
// credential metadata existed: generation stays zero, so an empty failure map
// must not be mistaken for "graph already failed at generation zero".
func TestStartupLegacySnapshotRenewsGraph(t *testing.T) {
	client := graph.NewClient(&auth.CredentialSet{
		Graph: auth.Credential{Token: "expired-graph-token"},
	})
	client.HTTPClient = &http.Client{Transport: graphExpiredTransport()}

	m, jobs := runStartupGraphLoads(t, client)

	if !sameStrings(jobs, []string{CapabilityGraph}) {
		t.Fatalf("startup renewal jobs = %v, want [graph]", jobs)
	}
	if !m.tokenRenewing || m.tokenRenewingType != CapabilityGraph {
		t.Fatalf("renewal state = %v/%q, want graph renewing", m.tokenRenewing, m.tokenRenewingType)
	}
}

// TestStartupSimultaneous401sDrainSequentiallyWithoutDroppingProviders simulates
// returning after 24h when Graph, Notif and EDU all fail with 401 at startup.
func TestStartupSimultaneous401sDrainSequentiallyWithoutDroppingProviders(t *testing.T) {
	client := graph.NewClient(&auth.CredentialSet{
		Generation: 5,
		Graph:      auth.Credential{Token: "expired-graph"},
		Notif:      auth.Credential{Token: "expired-notif"},
		EDU:        auth.Credential{Token: "expired-edu"},
		Cookie:     auth.Credential{Token: "teams-cookie"},
	})
	m := New(client, "user", false)

	var batches [][]string
	old := startBatchRenewal
	startBatchRenewal = func(m *Model, requested []string) tea.Cmd {
		batches = append(batches, append([]string(nil), requested...))
		m.renewalBatch = true
		m.batchRequestedProviders = make(map[string]bool, len(requested))
		for _, job := range requested {
			m.batchRequestedProviders[job] = true
		}
		return func() tea.Msg { return nil }
	}
	t.Cleanup(func() { startBatchRenewal = old })

	// First 401 starts batch 1 ([graph]); remaining 401s arrive while batch 1 runs.
	updated, _ := m.Update(teamsErrMsg{err: fmt.Errorf("HTTP 401: expired")})
	m = updated.(Model)
	updated, _ = m.Update(notificationsErrMsg{err: fmt.Errorf("HTTP 401: expired")})
	m = updated.(Model)
	updated, _ = m.Update(assignmentsErrMsg{err: fmt.Errorf("HTTP 401: expired"), generation: m.assignGeneration})
	m = updated.(Model)

	if len(batches) != 1 || !sameStrings(batches[0], []string{"graph"}) {
		t.Fatalf("first batch = %v, want [[graph]] (no concurrent launches)", batches)
	}
	if !sameStrings(m.tokenRenewalQueue, []string{"graph", "notif", "edu"}) {
		t.Fatalf("queue during batch 1 = %v, want [graph notif edu]", m.tokenRenewalQueue)
	}

	// Batch 1 ends -> must automatically launch batch 2 for [notif edu].
	updated, cmd := m.Update(tokenRenewedMsg{tokenType: "batch"})
	m = updated.(Model)
	if cmd == nil || len(batches) != 2 || !sameStrings(batches[1], []string{"notif", "edu"}) {
		t.Fatalf("batches after batch 1 = %v, want [[graph] [notif edu]]", batches)
	}
	if !m.tokenRenewing || m.tokenRenewingType != "notif" {
		t.Fatalf("batch 2 renewing state = %v/%q, want true/notif", m.tokenRenewing, m.tokenRenewingType)
	}

	// Batch 2 ends -> queue completely drained and idle.
	updated, _ = m.Update(tokenRenewedMsg{tokenType: "batch"})
	m = updated.(Model)
	if m.tokenRenewing || len(m.tokenRenewalQueue) != 0 {
		t.Fatalf("after batch 2: renewing=%v queue=%v", m.tokenRenewing, m.tokenRenewalQueue)
	}
}

// TestContinuousPollingRenewsGraphNotifAndWebWithoutCtrlL covers natural token
// expiry during active use across Graph (3s chat poll), Notif (3s notif poll)
// and Web (messages load).
func TestContinuousPollingRenewsGraphNotifAndWebWithoutCtrlL(t *testing.T) {
	t.Run("graph 401 in pollChatsCmd", func(t *testing.T) {
		client := graph.NewClient(&auth.CredentialSet{
			Generation: 2,
			Graph:      auth.Credential{Token: "expired-graph"},
		})
		client.HTTPClient = &http.Client{Transport: graphExpiredTransport()}
		m := New(client, "user", false)

		var jobs []string
		old := startBatchRenewal
		startBatchRenewal = func(_ *Model, requested []string) tea.Cmd {
			jobs = append([]string(nil), requested...)
			return func() tea.Msg { return nil }
		}
		t.Cleanup(func() { startBatchRenewal = old })

		msg := pollChatsCmd(client)()
		pollMsg, ok := msg.(pollChatsMsg)
		if !ok || pollMsg.err == nil {
			t.Fatalf("pollChatsCmd returned %#v, want pollChatsMsg with 401 error", msg)
		}
		updated, cmd := m.Update(pollMsg)
		m = updated.(Model)
		if cmd == nil || !sameStrings(jobs, []string{CapabilityGraph}) || !m.tokenRenewing {
			t.Fatalf("pollChats 401 did not trigger Graph renewal: jobs=%v renewing=%v", jobs, m.tokenRenewing)
		}
	})

	t.Run("notif 401 in pollNotificationsMsg", func(t *testing.T) {
		client := graph.NewClient(&auth.CredentialSet{Generation: 2, Notif: auth.Credential{Token: "expired-notif"}})
		m := New(client, "user", false)
		var jobs []string
		old := startBatchRenewal
		startBatchRenewal = func(_ *Model, requested []string) tea.Cmd {
			jobs = append([]string(nil), requested...)
			return func() tea.Msg { return nil }
		}
		t.Cleanup(func() { startBatchRenewal = old })

		updated, cmd := m.Update(pollNotificationsMsg{err: fmt.Errorf("HTTP 401: expired")})
		m = updated.(Model)
		if cmd == nil || !sameStrings(jobs, []string{CapabilityNotif}) {
			t.Fatalf("pollNotifications 401 jobs = %v, want [notif]", jobs)
		}
	})

	t.Run("web 401 in messagesErrMsg", func(t *testing.T) {
		client := graph.NewClient(&auth.CredentialSet{Generation: 2, Web: auth.Credential{Token: "expired-web"}})
		m := New(client, "user", false)
		var jobs []string
		old := startBatchRenewal
		startBatchRenewal = func(_ *Model, requested []string) tea.Cmd {
			jobs = append([]string(nil), requested...)
			return func() tea.Msg { return nil }
		}
		t.Cleanup(func() { startBatchRenewal = old })

		updated, cmd := m.Update(messagesErrMsg{err: fmt.Errorf("chatsvc error 401: expired")})
		m = updated.(Model)
		if cmd == nil || !sameStrings(jobs, []string{CapabilityWeb}) {
			t.Fatalf("messagesErrMsg 401 jobs = %v, want [web]", jobs)
		}
	})
}

// TestHeaderProgressExactV016MessagesAndPriority guards the original v0.1.6
// top-left renewal progress texts, failure banners, and Assignments panel text.
func TestHeaderProgressExactV016MessagesAndPriority(t *testing.T) {
	creds := &auth.CredentialSet{
		Generation: 3,
		Graph:      auth.Credential{Token: "g"},
		Web:        auth.Credential{Token: "w"},
		Notif:      auth.Credential{Token: "n"},
		EDU:        auth.Credential{Token: "e"},
		Cookie:     auth.Credential{Token: "c"},
	}

	for _, tc := range []struct {
		tokenType string
		want      string
	}{
		{"graph", "Renewing MS_GRAPH_TOKEN..."},
		{"web", "Renewing TEAMS_WEB_TOKEN..."},
		{"notif", "Renewing TEAMS_NOTIF_TOKEN..."},
		{"edu", "Renewing EDU_TOKEN..."},
		{"", "Renewing tokens..."},
	} {
		t.Run("progress_"+tc.tokenType, func(t *testing.T) {
			m := New(graph.NewClient(creds), "Alice", false)
			m.width, m.height, m.ready = 140, 40, true
			m.tokenRenewing = true
			m.tokenRenewingType = tc.tokenType
			v := m.View()
			if !strings.Contains(v, tc.want) {
				t.Fatalf("header did not contain %q", tc.want)
			}
		})
	}

	// Definitive renewal failure keeps exact v0.1.6 text and takes priority over interaction notice.
	m := New(graph.NewClient(creds), "Alice", false)
	m.width, m.height, m.ready = 140, 40, true
	m.tokenRenewFailures = []string{"edu"}
	m.capabilities[CapabilityGraph] = CapabilityInteractionNeeded
	v := m.View()
	if !strings.Contains(v, "⚠ Token renewals failed: EDU_TOKEN") {
		t.Fatalf("expected exact v0.1.6 failure banner, got:\n%s", v)
	}

	// Without definitive failures, interaction_required shows Ctrl+L prompt.
	m.tokenRenewFailures = nil
	v = m.View()
	if !strings.Contains(v, "⚠ Sign-in / MFA required — press [Ctrl+L]") {
		t.Fatalf("expected interaction banner, got:\n%s", v)
	}

	// Network error without interaction block must not ask for interactive login or legacy CLI helper.
	m.capabilities[CapabilityGraph] = CapabilityNetworkUnavailable
	m.tokenRenewErr = "network error"
	v = m.View()
	if !strings.Contains(v, "⚠ Token renewal failed (network error) — retry later") {
		t.Fatalf("expected network error banner, got:\n%s", v)
	}
	if strings.Contains(v, "run ./lazyteams-auth") || strings.Contains(v, "Sign-in / MFA required") {
		t.Fatalf("network error banner must not suggest legacy helper or login:\n%s", v)
	}

	// Non-network generic error points to Ctrl+L instead of legacy ./lazyteams-auth.
	m.capabilities[CapabilityGraph] = CapabilityReady
	m.tokenRenewErr = "acquisition_failed"
	v = m.View()
	if !strings.Contains(v, "⚠ Token renewal failed — press [Ctrl+L]") {
		t.Fatalf("expected Ctrl+L recovery banner, got:\n%s", v)
	}
	if strings.Contains(v, "run ./lazyteams-auth") {
		t.Fatalf("generic error banner still suggests legacy ./lazyteams-auth:\n%s", v)
	}

	// Clearing renewal state removes the banner cleanly.
	m.tokenRenewErr = ""
	v = m.View()
	if strings.Contains(v, "Renewing") || strings.Contains(v, "failed") {
		t.Fatalf("header did not clear renewal status")
	}

	// Assignments panel EDU renewal states.
	m.tokenRenewing = true
	m.tokenRenewingType = "edu"
	if got := renderAssignList(m); !strings.Contains(got, "Renewing EDU token for Assignments...") {
		t.Fatalf("renderAssignList during EDU renewal = %q", got)
	}
	m.tokenRenewing = false
	m.eduRenewalPending = true
	if got := renderAssignList(m); !strings.Contains(got, "Validating renewed EDU token with Assignments...") {
		t.Fatalf("renderAssignList during EDU validation = %q", got)
	}
}

// TestAutomaticRenewalPropagatesConfiguredEngine verifies that startup 401,
// timer renewal, and continuous-poll 401 all pass the active engine/browser
// preferences and env overrides to lazyteams-auth without manual Ctrl+L.
func TestAutomaticRenewalPropagatesConfiguredEngine(t *testing.T) {
	for _, tc := range []struct {
		name      string
		prefEng   string
		envEng    string
		trigger   string // "startup", "timer", "poll"
		wantFlag  string
		wantNoFlg bool
	}{
		{"startup_default_chromedp", "", "", "startup", "", true},
		{"startup_prefs_playwright", "playwright", "", "startup", "--engine playwright", false},
		{"timer_prefs_chromedp", "chromedp", "", "timer", "--engine chromedp", false},
		{"poll_env_overrides_prefs", "playwright", "chromedp", "poll", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configDir := t.TempDir()
			t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
			t.Setenv("LAZYTEAMS_AUTH_ENGINE", tc.envEng)
			t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
			t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

			argsFile := filepath.Join(t.TempDir(), "args.txt")
			envFile := filepath.Join(t.TempDir(), "env.txt")
			helper := filepath.Join(t.TempDir(), "fake-auth-helper")
			started := `{"version":1,"event":"started","batch_id":"eng1","provider":"batch","generation":2,"state":"running","duration_ms":0,"error_code":""}`
			completed := `{"version":1,"event":"completed","batch_id":"eng1","provider":"batch","generation":2,"state":"completed","duration_ms":1,"error_code":""}`
			script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" > %q\nprintf '%%s\\n' \"$LAZYTEAMS_AUTH_ENGINE\" > %q\nprintf '%s\\n'\nprintf '%s\\n'\n", argsFile, envFile, started, completed)
			if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			oldExe := authHelperExecutable
			authHelperExecutable = func() (string, error) { return helper, nil }
			t.Cleanup(func() { authHelperExecutable = oldExe })

			expires := time.Now().Add(time.Hour)
			client := graph.NewClient(&auth.CredentialSet{
				Generation: 2,
				Graph:      auth.Credential{Token: "expired-graph", ExpiresAt: expires},
			})
			m := New(client, "user", false)
			m.prefs.AuthEngine = tc.prefEng
			defer m.Close()

			var cmd tea.Cmd
			var updated tea.Model
			switch tc.trigger {
			case "startup":
				updated, cmd = m.Update(teamsErrMsg{err: fmt.Errorf("HTTP 401: expired")})
			case "timer":
				updated, cmd = m.Update(renewalTimerMsg{provider: CapabilityGraph, generation: 2, expiresAt: expires})
			case "poll":
				updated, cmd = m.Update(pollChatsMsg{err: fmt.Errorf("HTTP 401: expired")})
			}
			m = updated.(Model)
			if cmd == nil || !m.tokenRenewing {
				t.Fatalf("%s did not launch automatic renewal", tc.trigger)
			}
			// Execute batch command to start and wait for fake helper.
			drainTeaCmd(t, cmd)

			rawArgs, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatalf("helper was not invoked: %v", err)
			}
			gotArgs := strings.TrimSpace(string(rawArgs))
			if !strings.Contains(gotArgs, "--events --renew-batch graph") {
				t.Fatalf("args = %q, missing batch flags", gotArgs)
			}
			if tc.wantNoFlg && strings.Contains(gotArgs, "--engine") {
				t.Fatalf("args = %q, unexpected --engine flag", gotArgs)
			}
			if tc.wantFlag != "" && !strings.Contains(gotArgs, tc.wantFlag) {
				t.Fatalf("args = %q, want %q", gotArgs, tc.wantFlag)
			}
			if tc.envEng != "" {
				rawEnv, _ := os.ReadFile(envFile)
				if strings.TrimSpace(string(rawEnv)) != tc.envEng {
					t.Fatalf("child LAZYTEAMS_AUTH_ENGINE = %q, want %q", strings.TrimSpace(string(rawEnv)), tc.envEng)
				}
			}
		})
	}
}

func drainTeaCmd(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			// Skip infinite spinner ticks.
			if sub == nil {
				continue
			}
			done := make(chan tea.Msg, 1)
			go func(c tea.Cmd) { done <- c() }(sub)
			select {
			case subMsg := <-done:
				if _, isTick := subMsg.(tokenRenewalTickMsg); isTick {
					continue
				}
			case <-time.After(3 * time.Second):
				t.Fatal("command timed out")
			}
		}
	}
}

// TestGraphReloadRefreshesProfileName covers the recovery of an unreadable
// startup token: the displayed name is parsed once from the credential, so a
// successful Graph renewal must refresh it instead of showing "Me" forever.
func TestGraphReloadRefreshesProfileName(t *testing.T) {
	client := graph.NewClient(&auth.CredentialSet{
		Generation: 2,
		Graph:      auth.Credential{Token: unsignedTokenNamed(t, "Ada Lovelace")},
	})
	m := New(client, "", false)

	updated, _ := m.Update(tokensReloadedMsg{tokenType: CapabilityGraph})
	m = updated.(Model)

	if m.userName != "Ada Lovelace" {
		t.Fatalf("userName = %q after Graph reload, want %q", m.userName, "Ada Lovelace")
	}
}

// TestMeMsgRefreshesSelfPresence covers the recovered profile: presence is
// keyed by self ID, so applying the profile must poll it immediately instead
// of leaving the status bar on "Offline" until the next presence tick.
func TestMeMsgRefreshesSelfPresence(t *testing.T) {
	client := graph.NewClient(&auth.CredentialSet{
		Graph: auth.Credential{Token: "graph-token"},
	})
	client.HTTPClient = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		body := `{"availability":"Available"}`
		if strings.Contains(req.URL.Path, "/me") {
			body = `{"id":"user-42"}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})}
	m := New(client, "", false)

	updated, cmd := m.Update(meMsg{id: "user-42"})
	m = updated.(Model)

	presences := collectPresenceResults(t, cmd)
	updated, _ = m.Update(presenceTickResultMsg{presences: presences})
	m = updated.(Model)
	if m.presence["user-42"] != "Available" {
		t.Fatalf("presence = %q after profile load, want Available", m.presence["user-42"])
	}
}

func collectPresenceResults(t *testing.T, cmd tea.Cmd) map[string]string {
	t.Helper()
	presences := make(map[string]string)
	var walk func(tea.Cmd)
	walk = func(c tea.Cmd) {
		if c == nil {
			return
		}
		msg := c()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				walk(sub)
			}
			return
		}
		if result, ok := msg.(presenceTickResultMsg); ok {
			for id, availability := range result.presences {
				presences[id] = availability
			}
		}
	}
	walk(cmd)
	return presences
}

func unsignedTokenNamed(t *testing.T, name string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		t.Fatal(err)
	}
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(payload) + "."
}

// TestStartupValidGraphDoesNotRenew keeps the complementary invariant: a live
// credential must not start the helper at all.
func TestStartupValidGraphDoesNotRenew(t *testing.T) {
	client := graph.NewClient(&auth.CredentialSet{
		Generation: 3,
		Graph:      auth.Credential{Token: "valid-graph-token"},
	})
	var requests atomic.Int32
	client.HTTPClient = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"value":[],"id":"local-user"}`)),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})}

	m, jobs := runStartupGraphLoads(t, client)

	if len(jobs) != 0 || m.tokenRenewing {
		t.Fatalf("valid Graph token launched renewal: jobs=%v renewing=%v", jobs, m.tokenRenewing)
	}
	if requests.Load() == 0 {
		t.Fatal("startup loads did not reach the API")
	}
}
