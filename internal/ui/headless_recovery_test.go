package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agmonetti/lazyteams/internal/auth"
	"github.com/agmonetti/lazyteams/internal/graph"
	tea "github.com/charmbracelet/bubbletea"
)

// driveHeadlessRecoveryBatch executes a Bubble Tea command chain strictly
// offline against loopback fixtures, processing auth events, credential
// reloads, batch completion, and post-renewal API loads (Teams, Me, Chats,
// Notifications, Assignments) without running infinite poll/spinner tickers.
func driveHeadlessRecoveryBatch(t *testing.T, m Model, firstCmd tea.Cmd) Model {
	t.Helper()
	queue := []tea.Cmd{firstCmd}
	for steps := 0; len(queue) > 0 && steps < 128; steps++ {
		cmd := queue[0]
		queue = queue[1:]
		if cmd == nil {
			continue
		}
		done := make(chan tea.Msg, 1)
		go func(c tea.Cmd) { done <- c() }(cmd)
		var msg tea.Msg
		select {
		case msg = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Bubble Tea command in headless recovery test")
		}
		if msg == nil {
			continue
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, batch...)
			continue
		}
		switch msg.(type) {
		case tokenRenewalTickMsg, tickMsg, presenceTickMsg, unreadSweepMsg,
			filesRefreshMsg, updateCheckMsg, renewalTimerMsg:
			continue
		case authEventMsg, tokensReloadedMsg, tokenRenewedMsg,
			teamsMsg, teamsErrMsg, channelsMsg, channelsErrMsg,
			meMsg, meErrMsg, chatsMsg, chatsErrMsg,
			notificationsMsg, notificationsErrMsg,
			assignmentsMsg, assignmentsErrMsg:
			updated, next := m.Update(msg)
			m = updated.(Model)
			if next != nil {
				queue = append(queue, next)
			}
		}
	}
	return m
}

// writeTestHarnessHelper creates a test-only lazyteams-auth wrapper mirroring
// the isolated real-test harness:
//   - Automatic renewals (any --renew-batch != "web,notif,edu,graph") are
//     intercepted without modifying tokens or emitting interaction_required,
//     so production automatic renewal remains untouched while isolating the
//     manual Ctrl+L headless recovery path.
//   - Explicit Ctrl+L manual headless renewals (--renew-batch web,notif,edu,graph
//     with --headless and no --show) execute the configured recovery outcome.
func writeTestHarnessHelper(t *testing.T, argsLog, pidFile, mode, freshGraph, freshEDU string, nextGen uint64) string {
	t.Helper()
	helper := filepath.Join(t.TempDir(), "harness-auth-helper")
	script := fmt.Sprintf(`#!/usr/bin/python3
import json, os, sys

args = sys.argv[1:]
cfg = os.environ["LAZYTEAMS_CONFIG_DIR"]
env_path = os.path.join(cfg, "tokens.env")
mode = %q
args_log = %q
pid_file = %q
fresh_graph = %q
fresh_edu = %q
next_gen = %d

def current_gen():
    try:
        with open(env_path) as f:
            for line in f:
                line = line.strip()
                if line.startswith("export "):
                    line = line[len("export "):]
                if line.startswith("LAZYTEAMS_CREDENTIAL_METADATA="):
                    raw = line.split("=", 1)[1].strip()
                    meta = json.loads(json.loads(raw))
                    return int(meta.get("generation", 1))
    except Exception:
        pass
    return 1

def emit(ev, prov, state, gen, code=""):
    print(json.dumps({
        "version": 1, "event": ev, "batch_id": "hr1",
        "provider": prov, "generation": gen, "state": state,
        "duration_ms": 1, "error_code": code,
    }, separators=(",", ":")), flush=True)

batch_arg = ""
for i, a in enumerate(args):
    if a == "--renew-batch" and i + 1 < len(args):
        batch_arg = args[i + 1]

is_manual_headless = (batch_arg == "web,notif,edu,graph" and "--headless" in args and "--show" not in args)

with open(args_log, "a") as lf:
    tag = "MANUAL_HEADLESS" if is_manual_headless else "AUTO_DEFERRED"
    lf.write(f"{tag} {' '.join(args)}\n")

if pid_file:
    with open(pid_file, "w") as pf:
        pf.write(str(os.getpid()))

if not is_manual_headless:
    gen = current_gen()
    emit("started", "batch", "running", gen)
    for p in [x.strip() for x in batch_arg.split(",") if x.strip()]:
        emit("provider_failed", p, "expired_or_revoked", gen, "acquisition_failed")
    emit("completed", "batch", "partial_failure", gen, "acquisition_failed")
    sys.exit(1)

if mode == "interaction_required":
    gen = current_gen()
    emit("started", "batch", "running", gen)
    for p in ("web", "notif", "edu", "graph"):
        emit("interaction_required", p, "interaction_required", gen, "interaction_required")
    emit("completed", "batch", "partial_failure", gen, "interaction_required")
    sys.exit(1)

# Persist fresh generation tokens (preserving chromedp session profile).
meta = json.dumps({
    "version": 1,
    "generation": next_gen,
    "graph": {"origin": "graph_explorer"},
    "web": {"origin": "browser"},
    "notif": {"origin": "browser"},
    "edu": {"origin": "browser"},
}, separators=(",", ":"))
with open(env_path, "w") as f:
    f.write(f"export MS_GRAPH_TOKEN={json.dumps(fresh_graph)}\n")
    f.write('export TEAMS_WEB_TOKEN="fresh-web"\n')
    f.write('export TEAMS_NOTIF_TOKEN="fresh-notif"\n')
    f.write(f"export EDU_TOKEN={json.dumps(fresh_edu)}\n")
    f.write('export TEAMS_COOKIE="fresh-cookie"\n')
    f.write(f"export LAZYTEAMS_CREDENTIAL_METADATA={json.dumps(meta)}\n")
os.chmod(env_path, 0o600)

emit("started", "batch", "running", current_gen())
if mode == "partial_edu_failed":
    for p in ("web", "notif", "graph"):
        emit("credential_ready", p, "ready", next_gen)
    emit("provider_failed", "edu", "expired_or_revoked", next_gen, "acquisition_failed")
    emit("completed", "batch", "partial_failure", next_gen, "acquisition_failed")
    sys.exit(1)

for p in ("web", "notif", "edu", "graph"):
    emit("credential_ready", p, "ready", next_gen)
emit("completed", "batch", "completed", next_gen)
sys.exit(0)
`, mode, argsLog, pidFile, freshGraph, freshEDU, nextGen)
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return helper
}

// TestManualHeadlessRecoveryFromRejectedCredential validates offline (with
// loopback HTTP fixtures and an isolated chromedp profile) that Ctrl+L ->
// "Renew tokens silently (headless)" genuinely recovers a rejected credential
// when automatic renewal is isolated by the test harness, without modifying
// production auto-renewal or weakening real validations.
func TestManualHeadlessRecoveryFromRejectedCredential(t *testing.T) {
	t.Run("graph_401_auto_isolated_then_ctrl_l_headless_recovers_all", func(t *testing.T) {
		configDir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
		t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

		// Reusable persistent chromedp SSO profile.
		fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
		makeValidChromedpProfile(t, configDir, "chrome", fakeChrome)

		tamperedGraph := makeUIJWT(t, "Alice Initial") + "tampered"
		freshGraph := makeUIJWT(t, "Alice Recovered")

		// Loopback API: rejects tampered Graph token with HTTP 401 (tampered
		// signature, distinct from natural expiry) while Web/Notif/EDU work.
		// Accepts gen-2 tokens with HTTP 200 across all providers.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := r.Header.Get("X-Fixture-Original-Host")
			authHdr := r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			switch host {
			case "graph.microsoft.com":
				if authHdr != "Bearer "+freshGraph {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":{"code":"InvalidAuthenticationToken","message":"Signature validation failed"}}`))
					return
				}
				switch {
				case r.URL.Path == "/v1.0/me":
					_, _ = w.Write([]byte(`{"id":"user-alice-1","displayName":"Alice Recovered"}`))
				case strings.HasPrefix(r.URL.Path, "/v1.0/me/joinedTeams"):
					_, _ = w.Write([]byte(`{"value":[{"id":"team-1","displayName":"Engineering"}]}`))
				case strings.HasPrefix(r.URL.Path, "/v1.0/teams/team-1/channels"):
					_, _ = w.Write([]byte(`{"value":[{"id":"19:gen@thread.tacv2","displayName":"General"}]}`))
				default:
					_, _ = w.Write([]byte(`{"value":[]}`))
				}
			case "assignments.edu.cloud.microsoft":
				if authHdr == "Bearer edu-gen1" || authHdr == "Bearer fresh-edu" {
					_, _ = w.Write([]byte(`{"value":[]}`))
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
			default:
				_, _ = w.Write([]byte(`{"messages":[]}`))
			}
		}))
		defer srv.Close()
		t.Setenv("LAZYTEAMS_FIXTURE_API_URL", srv.URL)

		initial, err := auth.PersistTokenValues(configDir, auth.TokenValues{
			Graph:  tamperedGraph,
			Web:    "web-gen1",
			Notif:  "notif-gen1",
			EDU:    "edu-gen1",
			Cookie: "cookie-gen1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if initial.Generation != 1 {
			t.Fatalf("initial generation = %d, want 1", initial.Generation)
		}

		argsLog := filepath.Join(t.TempDir(), "invocations.log")
		pidFile := filepath.Join(t.TempDir(), "helper.pid")
		helper := writeTestHarnessHelper(t, argsLog, pidFile, "recover_all", freshGraph, "fresh-edu", initial.Generation+1)
		oldExe := authHelperExecutable
		authHelperExecutable = func() (string, error) { return helper, nil }
		t.Cleanup(func() { authHelperExecutable = oldExe })

		loaded, err := auth.LoadCredentialSet()
		if err != nil {
			t.Fatal(err)
		}
		m := New(graph.NewClient(loaded), "Alice Initial", false)
		m.width, m.height, m.ready = 140, 40, true
		defer m.Close()

		// Step 1 (Before Ctrl+L): Startup Graph requests hit real HTTP 401 ->
		// production auto-renewal fires and is isolated by the test harness.
		m = driveHeadlessRecoveryBatch(t, m, loadTeamsCmd(m.client))
		// Subsequent same-generation 401s (chats/me/poll) must NOT trigger a loop.
		chatsMsg := loadChatsCmd(m.client)()
		updated, dupCmd := m.Update(chatsMsg)
		m = updated.(Model)
		if dupCmd != nil {
			t.Fatal("same-generation 401 re-launched auto-renewal after harness deferral")
		}

		// Assert BEFORE-Ctrl+L observables:
		if m.client.Credentials().Generation != 1 {
			t.Fatalf("generation before Ctrl+L = %d, want 1 (auto-renewal must not have repaired it)", m.client.Credentials().Generation)
		}
		if m.capabilities[CapabilityGraph] == CapabilityReady {
			t.Fatalf("graph capability before Ctrl+L = %q, want non-ready", m.capabilities[CapabilityGraph])
		}
		if m.silentRenewalStatus != SilentRenewalAvailable {
			t.Fatalf("silentRenewalStatus before Ctrl+L = %q, want %q", m.silentRenewalStatus, SilentRenewalAvailable)
		}
		if m.tokenRenewErr == "" {
			t.Fatal("expected visible renewal error before Ctrl+L")
		}
		if v := m.View(); !strings.Contains(v, "⚠ Token renewal failed — press [Ctrl+L]") {
			t.Fatalf("missing failure banner before Ctrl+L:\n%s", v)
		}
		if m.teamsLoaded {
			t.Fatal("teams must not be loaded while Graph credential is rejected")
		}

		// Step 2: User opens Ctrl+L and selects option 1: "Renew tokens silently (headless)".
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlL})
		m = updated.(Model)
		menuView := m.View()
		if !strings.Contains(menuView, "Silent renewal: Available") {
			t.Fatalf("Ctrl+L menu must show reusable SSO session before recovery:\n%s", menuView)
		}
		if !strings.Contains(menuView, "Credentials:    Partial (graph unavailable)") {
			t.Fatalf("Ctrl+L menu must show graph unavailable before recovery:\n%s", menuView)
		}

		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
		m = updated.(Model)
		if m.authMenuCursor != 1 {
			t.Fatalf("authMenuCursor = %d, want 1", m.authMenuCursor)
		}
		updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)
		if cmd == nil || !m.tokenRenewing {
			t.Fatalf("Ctrl+L manual headless renewal did not start: cmd=%v renewing=%v", cmd != nil, m.tokenRenewing)
		}

		m = driveHeadlessRecoveryBatch(t, m, cmd)

		// Step 3 (After Ctrl+L): Verify strict headless args, generation bump,
		// live recovery, error removal after validation, profile preservation,
		// and zero orphan helper processes.
		rawLog, err := os.ReadFile(argsLog)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
		if len(lines) != 2 {
			t.Fatalf("invocations = %d (%v), want 2 (1 auto deferred + 1 manual headless)", len(lines), lines)
		}
		if !strings.HasPrefix(lines[0], "AUTO_DEFERRED ") || !strings.Contains(lines[0], "--renew-batch graph") {
			t.Fatalf("first invocation = %q, want AUTO_DEFERRED --renew-batch graph", lines[0])
		}
		if !strings.HasPrefix(lines[1], "MANUAL_HEADLESS ") || !strings.Contains(lines[1], "--renew-batch web,notif,edu,graph") || !strings.Contains(lines[1], "--headless") {
			t.Fatalf("second invocation = %q, want MANUAL_HEADLESS full batch --headless", lines[1])
		}
		if strings.Contains(lines[1], "--show") || strings.Contains(lines[1], "playwright") {
			t.Fatalf("manual headless invocation leaked visible/playwright flag: %q", lines[1])
		}

		creds := m.client.Credentials()
		if creds.Generation != 2 {
			t.Fatalf("generation after Ctrl+L = %d, want 2", creds.Generation)
		}
		if creds.Graph.Token != freshGraph || creds.EDU.Token != "fresh-edu" || creds.Web.Token != "fresh-web" || creds.Notif.Token != "fresh-notif" {
			t.Fatal("in-memory client credentials were not updated to generation 2")
		}
		if !m.teamsLoaded || len(m.teams) != 1 || m.teams[0].DisplayName != "Engineering" {
			t.Fatalf("Teams did not recover live after Ctrl+L: loaded=%v teams=%+v", m.teamsLoaded, m.teams)
		}
		if m.selfID != "user-alice-1" || m.userName != "Alice Recovered" {
			t.Fatalf("user identity did not recover live: selfID=%q userName=%q", m.selfID, m.userName)
		}
		for _, capName := range []string{CapabilityGraph, CapabilityWeb, CapabilityNotif, CapabilityEDU} {
			if m.capabilities[capName] != CapabilityReady {
				t.Fatalf("capability %s = %q, want ready", capName, m.capabilities[capName])
			}
		}
		if m.eduRenewalPending || m.assignErr != nil || m.tokenRenewErr != "" || len(m.tokenRenewFailures) != 0 {
			t.Fatalf("residual error state after validated recovery: pending=%v assignErr=%v renewErr=%q failures=%v",
				m.eduRenewalPending, m.assignErr, m.tokenRenewErr, m.tokenRenewFailures)
		}
		if v := m.View(); strings.Contains(v, "Token renewal") || strings.Contains(v, "MFA required") {
			t.Fatalf("error banner was not cleared after validated recovery:\n%s", v)
		}
		if m.silentRenewalStatus != SilentRenewalAvailable {
			t.Fatalf("silentRenewalStatus after recovery = %q, want Available", m.silentRenewalStatus)
		}
		if _, err := os.Stat(filepath.Join(configDir, "sessions", "chromedp-chrome", "Default", "Cookies")); err != nil {
			t.Fatalf("persistent chromedp profile was not preserved: %v", err)
		}
		if pidRaw, err := os.ReadFile(pidFile); err == nil {
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(pidRaw))); convErr == nil && pid > 0 {
				if err := syscall.Kill(pid, 0); err == nil {
					t.Fatalf("helper pid %d still running (orphan process)", pid)
				}
			}
		}
	})

	t.Run("edu_error_clears_only_after_assignments_http_200_and_persists_on_401", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			eduAccepted bool
		}{
			{"assignments_http_200_clears_error", true},
			{"assignments_http_401_keeps_edu_error", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				configDir := t.TempDir()
				t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
				t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
				fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
				makeValidChromedpProfile(t, configDir, "chrome", fakeChrome)

				freshGraph := makeUIJWT(t, "Alice EDU")
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					host := r.Header.Get("X-Fixture-Original-Host")
					authHdr := r.Header.Get("Authorization")
					w.Header().Set("Content-Type", "application/json")
					if host == "assignments.edu.cloud.microsoft" {
						if tc.eduAccepted && authHdr == "Bearer fresh-edu" {
							_, _ = w.Write([]byte(`{"value":[]}`))
							return
						}
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					_, _ = w.Write([]byte(`{"id":"u1","value":[]}`))
				}))
				defer srv.Close()
				t.Setenv("LAZYTEAMS_FIXTURE_API_URL", srv.URL)

				initial, err := auth.PersistTokenValues(configDir, auth.TokenValues{
					Graph:  freshGraph,
					Web:    "web-gen1",
					Notif:  "notif-gen1",
					EDU:    "tampered-edu",
					Cookie: "cookie-gen1",
				})
				if err != nil {
					t.Fatal(err)
				}

				argsLog := filepath.Join(t.TempDir(), "edu-invocations.log")
				helper := writeTestHarnessHelper(t, argsLog, "", "recover_all", freshGraph, "fresh-edu", initial.Generation+1)
				oldExe := authHelperExecutable
				authHelperExecutable = func() (string, error) { return helper, nil }
				t.Cleanup(func() { authHelperExecutable = oldExe })

				loaded, _ := auth.LoadCredentialSet()
				m := New(graph.NewClient(loaded), "Alice EDU", false)
				m.width, m.height, m.ready = 140, 40, true
				defer m.Close()

				// Initial EDU 401 -> auto-renewal deferred by harness.
				m = driveHeadlessRecoveryBatch(t, m, loadAssignmentsCmd(m.client, false, m.assignGeneration))
				if m.assignErr == nil || m.capabilities[CapabilityEDU] == CapabilityReady {
					t.Fatalf("expected EDU error before Ctrl+L: err=%v cap=%q", m.assignErr, m.capabilities[CapabilityEDU])
				}

				// Ctrl+L -> Renew tokens silently (headless).
				m.showAuthMenu = true
				m.authMenuCursor = 1
				updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
				m = updated.(Model)

				// Drive ONLY the helper batch first (without running Assignments API)
				// to prove EDU is NOT marked ready before Assignments HTTP validation.
				m = runBatchCmdToCompletion(t, m, cmd)
				if !m.eduRenewalPending {
					t.Fatal("eduRenewalPending = false before post-renewal Assignments HTTP validation")
				}
				if m.capabilities[CapabilityEDU] == CapabilityReady {
					t.Fatal("EDU was marked ready before Assignments HTTP validation completed")
				}

				// Now execute the real post-renewal Assignments API validation.
				assignResult := loadAssignmentsCmd(m.client, true, m.assignGeneration)()
				updated, _ = m.Update(assignResult)
				m = updated.(Model)

				if m.eduRenewalPending {
					t.Fatal("eduRenewalPending remained true after Assignments response")
				}
				if tc.eduAccepted {
					if m.capabilities[CapabilityEDU] != CapabilityReady || m.assignErr != nil || m.tokenRenewErr != "" || len(m.tokenRenewFailures) != 0 {
						t.Fatalf("EDU did not clear cleanly after HTTP 200: cap=%q assignErr=%v renewErr=%q failures=%v",
							m.capabilities[CapabilityEDU], m.assignErr, m.tokenRenewErr, m.tokenRenewFailures)
					}
				} else {
					if m.capabilities[CapabilityEDU] != CapabilityExpiredOrRevoked || m.assignErr == nil || !containsString(m.tokenRenewFailures, "edu") {
						t.Fatalf("rejected EDU did not preserve error: cap=%q assignErr=%v failures=%v",
							m.capabilities[CapabilityEDU], m.assignErr, m.tokenRenewFailures)
					}
					if v := m.View(); !strings.Contains(v, "⚠ Token renewals failed: EDU_TOKEN") {
						t.Fatalf("expected EDU failure banner to remain visible:\n%s", v)
					}
				}
			})
		}
	})

	t.Run("preserves_errors_of_other_unrecovered_providers", func(t *testing.T) {
		configDir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
		makeValidChromedpProfile(t, configDir, "chrome", fakeChrome)

		tamperedGraph := makeUIJWT(t, "Alice") + "tampered"
		freshGraph := makeUIJWT(t, "Alice Recovered")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := r.Header.Get("X-Fixture-Original-Host")
			authHdr := r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			if host == "graph.microsoft.com" {
				if authHdr == "Bearer "+freshGraph {
					_, _ = w.Write([]byte(`{"id":"u1","value":[{"id":"t1","displayName":"Team"}]}`))
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if host == "assignments.edu.cloud.microsoft" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"messages":[]}`))
		}))
		defer srv.Close()
		t.Setenv("LAZYTEAMS_FIXTURE_API_URL", srv.URL)

		initial, err := auth.PersistTokenValues(configDir, auth.TokenValues{
			Graph:  tamperedGraph,
			Web:    "web-gen1",
			Notif:  "notif-gen1",
			EDU:    "tampered-edu",
			Cookie: "cookie-gen1",
		})
		if err != nil {
			t.Fatal(err)
		}

		argsLog := filepath.Join(t.TempDir(), "partial-invocations.log")
		// Helper recovers web, notif, graph (gen 2), but EDU emits provider_failed.
		helper := writeTestHarnessHelper(t, argsLog, "", "partial_edu_failed", freshGraph, "tampered-edu", initial.Generation+1)
		oldExe := authHelperExecutable
		authHelperExecutable = func() (string, error) { return helper, nil }
		t.Cleanup(func() { authHelperExecutable = oldExe })

		loaded, _ := auth.LoadCredentialSet()
		m := New(graph.NewClient(loaded), "Alice", false)
		m.width, m.height, m.ready = 140, 40, true
		defer m.Close()

		// Both Graph and EDU fail with 401; auto-renewal deferred by harness.
		m = driveHeadlessRecoveryBatch(t, m, loadTeamsCmd(m.client))
		m = driveHeadlessRecoveryBatch(t, m, loadAssignmentsCmd(m.client, false, m.assignGeneration))

		// User triggers Ctrl+L -> Renew tokens silently (headless).
		m.showAuthMenu = true
		m.authMenuCursor = 1
		updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = driveHeadlessRecoveryBatch(t, updated.(Model), cmd)

		// Graph recovered live, generation incremented, while EDU kept its failure.
		if m.client.Credentials().Generation != 2 {
			t.Fatalf("generation = %d, want 2", m.client.Credentials().Generation)
		}
		if m.capabilities[CapabilityGraph] != CapabilityReady || !m.teamsLoaded {
			t.Fatalf("Graph should have recovered: cap=%q teamsLoaded=%v", m.capabilities[CapabilityGraph], m.teamsLoaded)
		}
		if m.capabilities[CapabilityEDU] == CapabilityReady || m.assignErr == nil {
			t.Fatalf("unrecovered EDU provider error was lost: cap=%q assignErr=%v", m.capabilities[CapabilityEDU], m.assignErr)
		}
		if m.tokenRenewErr == "" {
			t.Fatal("batch partial failure error was prematurely cleared despite unrecovered EDU")
		}
		if v := m.View(); !strings.Contains(v, "⚠ Token renewal failed — press [Ctrl+L]") {
			t.Fatalf("expected error banner to remain visible for unrecovered provider:\n%s", v)
		}
	})

	t.Run("interaction_required_reports_actionable_state_without_claiming_recovery", func(t *testing.T) {
		configDir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
		makeValidChromedpProfile(t, configDir, "chrome", fakeChrome)

		initial, err := auth.PersistTokenValues(configDir, auth.TokenValues{
			Graph:  makeUIJWT(t, "Alice") + "tampered",
			Web:    "web-gen1",
			Notif:  "notif-gen1",
			EDU:    "edu-gen1",
			Cookie: "cookie-gen1",
		})
		if err != nil {
			t.Fatal(err)
		}

		argsLog := filepath.Join(t.TempDir(), "ir-invocations.log")
		helper := writeTestHarnessHelper(t, argsLog, "", "interaction_required", "", "", initial.Generation+1)
		oldExe := authHelperExecutable
		authHelperExecutable = func() (string, error) { return helper, nil }
		t.Cleanup(func() { authHelperExecutable = oldExe })

		loaded, _ := auth.LoadCredentialSet()
		m := New(graph.NewClient(loaded), "Alice", false)
		m.width, m.height, m.ready = 140, 40, true
		defer m.Close()

		// Graph 401 -> auto-renewal deferred by harness.
		updated, autoCmd := m.Update(teamsErrMsg{err: fmt.Errorf("HTTP 401: InvalidAuthenticationToken")})
		m = driveHeadlessRecoveryBatch(t, updated.(Model), autoCmd)

		// Ctrl+L -> Renew tokens silently (headless) hits Microsoft login/MFA -> interaction_required.
		m.showAuthMenu = true
		m.authMenuCursor = 1
		updated, manualCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = driveHeadlessRecoveryBatch(t, updated.(Model), manualCmd)

		rawLog, _ := os.ReadFile(argsLog)
		if strings.Contains(string(rawLog), "--show") {
			t.Fatalf("headless interaction_required path must never open visible browser: %q", string(rawLog))
		}
		if m.client.Credentials().Generation != 1 {
			t.Fatalf("generation = %d, want 1 (must not claim recovery)", m.client.Credentials().Generation)
		}
		if m.capabilities[CapabilityGraph] != CapabilityInteractionNeeded {
			t.Fatalf("graph capability = %q, want %q", m.capabilities[CapabilityGraph], CapabilityInteractionNeeded)
		}
		if m.silentRenewalStatus != SilentRenewalInteractionRequired {
			t.Fatalf("silentRenewalStatus = %q, want %q", m.silentRenewalStatus, SilentRenewalInteractionRequired)
		}
		if v := m.View(); !strings.Contains(v, "⚠ Sign-in / MFA required — press [Ctrl+L]") {
			t.Fatalf("expected MFA/Ctrl+L banner:\n%s", v)
		}
	})

	t.Run("clean_cancellation_kills_manual_headless_helper_and_grandchild", func(t *testing.T) {
		configDir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")

		childPIDFile := filepath.Join(t.TempDir(), "grandchild.pid")
		helper := filepath.Join(t.TempDir(), "slow-headless-helper")
		started := `{"version":1,"event":"started","batch_id":"hc1","provider":"batch","generation":1,"state":"running","duration_ms":0,"error_code":""}`
		script := fmt.Sprintf(`#!/usr/bin/python3
import os, subprocess, time
child = subprocess.Popen(["sleep", "60"])
with open(%q, "w") as f:
    f.write(str(child.pid))
print(%q, flush=True)
while True:
    time.sleep(10)
`, childPIDFile, started)
		if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		oldExe := authHelperExecutable
		authHelperExecutable = func() (string, error) { return helper, nil }
		t.Cleanup(func() { authHelperExecutable = oldExe })

		m := New(graph.NewClient(&auth.CredentialSet{Generation: 1}), "Alice", false)
		m.showAuthMenu = true
		m.authMenuCursor = 1
		updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)
		if cmd == nil || !m.tokenRenewing {
			t.Fatal("manual headless renewal did not start")
		}
		// Consume the initial started event from the batch reader sub-command.
		batchMsg := cmd().(tea.BatchMsg)
		var evMsg tea.Msg
		for _, sub := range batchMsg {
			if sub == nil {
				continue
			}
			msg := sub()
			if _, ok := msg.(authEventMsg); ok {
				evMsg = msg
				break
			}
		}
		if evMsg == nil {
			t.Fatal("did not receive started event from manual headless helper")
		}
		updated, _ = m.Update(evMsg)
		m = updated.(Model)

		// Cancel via Ctrl+C (invokes m.Close() -> process group termination).
		updated, quitCmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
		m = updated.(Model)
		if quitCmd == nil {
			t.Fatal("Ctrl+C did not return quit command")
		}
		<-m.batchEventWait

		rawPID, err := os.ReadFile(childPIDFile)
		if err != nil {
			t.Fatalf("read grandchild pid: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
		if err != nil {
			t.Fatalf("parse grandchild pid: %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if err := syscall.Kill(pid, 0); err != nil {
				return // grandchild reaped cleanly — zero orphans!
			}
			time.Sleep(50 * time.Millisecond)
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("grandchild pid %d survived Ctrl+C cancellation (orphan process)", pid)
	})
}
