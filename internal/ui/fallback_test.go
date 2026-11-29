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

// runBatchCmdToCompletion drives a Bubble Tea batch command strictly offline
// (advancing only authEventMsg, tokensReloadedMsg, and tokenRenewedMsg without
// running spinner ticks or live Graph/Teams data reloads).
func runBatchCmdToCompletion(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	// Extract the event-reader sub-command from the initial tea.Batch(renewalCmd, spinnerTick).
	nextCmd := cmd
	if nextCmd == nil {
		return m
	}
	steps := 0
	for nextCmd != nil {
		steps++
		if steps > 64 {
			t.Fatal("exceeded max steps draining batch commands (possible loop)")
		}
		done := make(chan tea.Msg, 1)
		go func(c tea.Cmd) { done <- c() }(nextCmd)
		var msg tea.Msg
		select {
		case msg = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Bubble Tea command")
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			// The first command in startNextTokenRenewal / startManualAuthBatch is
			// always the batch event reader; skip spinner tick sub-commands.
			nextCmd = nil
			for _, sub := range batch {
				if sub != nil {
					nextCmd = sub
					break
				}
			}
			continue
		}
		switch msg.(type) {
		case authEventMsg:
			updated, follow := m.Update(msg)
			m = updated.(Model)
			nextCmd = follow
		case tokensReloadedMsg:
			updated, _ := m.Update(msg)
			m = updated.(Model)
			// Advance the batch event stream directly without executing live HTTP reloads.
			nextCmd = readBatchEventCmd(&m)
		case tokenRenewedMsg:
			updated, _ := m.Update(msg)
			return updated.(Model)
		default:
			nextCmd = nil
		}
	}
	return m
}

// Test 4 & Test 6: TUI receives interaction_required during automatic renewal,
// displays actionable Ctrl+L notice (without legacy ./lazyteams-auth), then
// recovers via Ctrl+L visible login, reloading credentials and clearing notice.
func TestFallbackTUIInteractionRequiredAndCtrlLRecovery(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
	t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
	t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
	t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

	initial, err := auth.PersistTokenValues(configDir, auth.TokenValues{
		Graph:  makeUIJWT(t, "Old User"),
		Web:    "old-web",
		Notif:  "old-notif",
		EDU:    "old-edu",
		Cookie: "old-cookie",
	})
	if err != nil {
		t.Fatal(err)
	}

	recoveredGraph := makeUIJWT(t, "Recovered Alice")
	argsLog := filepath.Join(t.TempDir(), "invocations.log")
	helper := filepath.Join(t.TempDir(), "fake-auth-helper")

	// Fake helper:
	// - Without --show: emits interaction_required for graph and exits 1.
	// - With --show: persists fresh tokens (gen+1) to LAZYTEAMS_CONFIG_DIR and
	//   emits credential_ready for web/notif/edu/graph + completed.
	script := fmt.Sprintf(`#!/usr/bin/python3
import json, os, sys
args = sys.argv[1:]
with open(%q, "a") as f:
    f.write(" ".join(args) + "\n")

def emit(ev, prov, state, gen, code=""):
    print(json.dumps({
        "version": 1, "event": ev, "batch_id": "fb1",
        "provider": prov, "generation": gen, "state": state,
        "duration_ms": 1, "error_code": code,
    }), flush=True)

cfg = os.environ["LAZYTEAMS_CONFIG_DIR"]
if "--show" in args:
    gen = %d
    env_path = os.path.join(cfg, "tokens.env")
    meta = json.dumps({"version": 1, "generation": gen})
    with open(env_path, "w") as f:
        f.write(f"LAZYTEAMS_CREDENTIAL_METADATA={json.dumps(meta)}\n")
        f.write("MS_GRAPH_TOKEN=%s\n")
        f.write("TEAMS_WEB_TOKEN=fresh-web\n")
        f.write("TEAMS_NOTIF_TOKEN=fresh-notif\n")
        f.write("EDU_TOKEN=fresh-edu\n")
        f.write("TEAMS_COOKIE=fresh-cookie\n")
    os.chmod(env_path, 0o600)
    emit("started", "batch", "running", gen)
    for p in ("web", "notif", "edu", "graph"):
        emit("credential_ready", p, "ready", gen)
    emit("completed", "batch", "completed", gen)
    sys.exit(0)
else:
    gen = %d
    emit("started", "batch", "running", gen)
    emit("interaction_required", "graph", "interaction_required", gen, "interaction_required")
    emit("completed", "batch", "partial_failure", gen, "acquisition_failed")
    sys.exit(1)
`, argsLog, initial.Generation+1, recoveredGraph, initial.Generation)
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	oldExe := authHelperExecutable
	authHelperExecutable = func() (string, error) { return helper, nil }
	t.Cleanup(func() { authHelperExecutable = oldExe })

	client := graph.NewClient(initial)
	m := New(client, "Old User", false)
	m.width, m.height, m.ready = 140, 40, true
	defer m.Close()

	// Step 1: Automatic renewal triggered by HTTP 401 on Graph.
	updated, cmd := m.Update(teamsErrMsg{err: fmt.Errorf("HTTP 401: expired")})
	m = updated.(Model)
	if cmd == nil || !m.tokenRenewing || m.tokenRenewingType != CapabilityGraph {
		t.Fatalf("auto renewal did not start cleanly: cmd=%v renewing=%v type=%q", cmd != nil, m.tokenRenewing, m.tokenRenewingType)
	}
	// Exact v0.1.6 progress text preserved during renewal.
	if v := m.View(); !strings.Contains(v, "Renewing MS_GRAPH_TOKEN...") {
		t.Fatalf("progress banner missing exact v0.1.6 text:\n%s", v)
	}

	m = runBatchCmdToCompletion(t, m, cmd)

	if m.capabilities[CapabilityGraph] != CapabilityInteractionNeeded {
		t.Fatalf("graph capability = %q, want %q", m.capabilities[CapabilityGraph], CapabilityInteractionNeeded)
	}
	if m.silentRenewalStatus != SilentRenewalInteractionRequired {
		t.Fatalf("silentRenewalStatus = %q, want %q", m.silentRenewalStatus, SilentRenewalInteractionRequired)
	}
	viewAfterFail := m.View()
	if !strings.Contains(viewAfterFail, "⚠ Sign-in / MFA required — press [Ctrl+L]") {
		t.Fatalf("expected actionable Ctrl+L notice, got:\n%s", viewAfterFail)
	}
	if strings.Contains(viewAfterFail, "run ./lazyteams-auth") {
		t.Fatalf("legacy ./lazyteams-auth hint still rendered:\n%s", viewAfterFail)
	}

	// Step 2: Recovery initiated explicitly by user via Ctrl+L -> Option 0 (visible browser).
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlL})
	m = updated.(Model)
	if !m.showAuthMenu || m.authMenuCursor != 0 {
		t.Fatalf("Ctrl+L did not open auth menu on option 0: open=%v cursor=%d", m.showAuthMenu, m.authMenuCursor)
	}
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if cmd == nil || !m.tokenRenewing || m.tokenRenewingType != "login" {
		t.Fatalf("Ctrl+L visible login did not start: renewing=%v type=%q", m.tokenRenewing, m.tokenRenewingType)
	}
	if v := m.View(); !strings.Contains(v, "Signing in (browser open)...") {
		t.Fatalf("visible login progress banner missing:\n%s", v)
	}

	m = runBatchCmdToCompletion(t, m, cmd)

	// Step 3: Credentials reloaded and interaction notice cleared.
	if got := m.client.Credentials().Graph.Token; got != recoveredGraph {
		t.Fatalf("graph token not reloaded after recovery")
	}
	if m.userName != "Recovered Alice" {
		t.Fatalf("userName = %q, want Recovered Alice", m.userName)
	}
	if m.capabilities[CapabilityGraph] != CapabilityReady {
		t.Fatalf("graph capability after recovery = %q, want ready", m.capabilities[CapabilityGraph])
	}
	if m.tokenRenewErr != "" || m.interactionEngine != "" {
		t.Fatalf("residual error state after recovery: err=%q engine=%q", m.tokenRenewErr, m.interactionEngine)
	}
	viewRecovered := m.View()
	if strings.Contains(viewRecovered, "MFA required") || strings.Contains(viewRecovered, "Token renewal failed") {
		t.Fatalf("interaction notice was not cleared after recovery:\n%s", viewRecovered)
	}

	// Verify exact CLI distinction between automatic (--headless) and Ctrl+L visible (--show).
	rawLog, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	if len(lines) != 2 {
		t.Fatalf("invocations = %d (%v), want 2", len(lines), lines)
	}
	if !strings.Contains(lines[0], "--headless") || strings.Contains(lines[0], "--show") {
		t.Fatalf("automatic renewal args = %q, want --headless without --show", lines[0])
	}
	if !strings.Contains(lines[1], "--show") || strings.Contains(lines[1], "--headless") {
		t.Fatalf("Ctrl+L visible args = %q, want --show without --headless", lines[1])
	}
}

// Test 5: Ctrl+L clearly differentiates automatic renewal, manual headless
// renewal (option 1), and explicit visible browser login (option 0).
func TestFallbackDistinguishesAutoHeadlessManualHeadlessAndVisibleLogin(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
	t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")

	argsLog := filepath.Join(t.TempDir(), "modes.log")
	helper := filepath.Join(t.TempDir(), "fake-auth-helper")
	started := `{"version":1,"event":"started","batch_id":"m1","provider":"batch","generation":1,"state":"running","duration_ms":0,"error_code":""}`
	completed := `{"version":1,"event":"completed","batch_id":"m1","provider":"batch","generation":1,"state":"completed","duration_ms":1,"error_code":""}`
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nprintf '%s\\n'\nprintf '%s\\n'\n", argsLog, started, completed)
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	oldExe := authHelperExecutable
	authHelperExecutable = func() (string, error) { return helper, nil }
	t.Cleanup(func() { authHelperExecutable = oldExe })

	m := New(graph.NewClient(&auth.CredentialSet{Generation: 1, Graph: auth.Credential{Token: "g"}}), "Alice", false)
	defer m.Close()

	// 1) Automatic renewal -> --headless
	updated, cmd := m.Update(teamsErrMsg{err: fmt.Errorf("HTTP 401")})
	m = runBatchCmdToCompletion(t, updated.(Model), cmd)

	// 2) Ctrl+L manual headless renewal (option 1) -> --headless with full batch, resetting guards
	m.showAuthMenu = true
	m.authMenuCursor = 1
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = runBatchCmdToCompletion(t, updated.(Model), cmd)

	// 3) Ctrl+L explicit visible login (option 0) -> --show with full batch
	m.showAuthMenu = true
	m.authMenuCursor = 0
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = runBatchCmdToCompletion(t, updated.(Model), cmd)

	raw, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d invocations (%v), want 3", len(lines), lines)
	}
	if !strings.Contains(lines[0], "--renew-batch graph") || !strings.Contains(lines[0], "--headless") || strings.Contains(lines[0], "--show") {
		t.Fatalf("auto renewal args = %q", lines[0])
	}
	if !strings.Contains(lines[1], "--renew-batch web,notif,edu,graph") || !strings.Contains(lines[1], "--headless") || strings.Contains(lines[1], "--show") {
		t.Fatalf("Ctrl+L manual headless args = %q", lines[1])
	}
	if !strings.Contains(lines[2], "--renew-batch web,notif,edu,graph") || !strings.Contains(lines[2], "--show") || strings.Contains(lines[2], "--headless") {
		t.Fatalf("Ctrl+L visible login args = %q", lines[2])
	}
}

// Test 7 (TUI side): Temporary network error must NOT request interactive login
// as first response, avoids same-generation loops, and stays retryable on resume.
func TestFallbackTUITemporaryNetworkErrorDoesNotPromptForLogin(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)

	helper := filepath.Join(t.TempDir(), "fake-net-helper")
	started := `{"version":1,"event":"started","batch_id":"net1","provider":"batch","generation":3,"state":"running","duration_ms":0,"error_code":""}`
	failed := `{"version":1,"event":"provider_failed","batch_id":"net1","provider":"graph","generation":3,"state":"unknown","duration_ms":1,"error_code":"network_unavailable"}`
	completed := `{"version":1,"event":"completed","batch_id":"net1","provider":"batch","generation":3,"state":"partial_failure","duration_ms":2,"error_code":"network_unavailable"}`
	script := fmt.Sprintf("#!/bin/sh\nprintf '%s\\n'\nprintf '%s\\n'\nprintf '%s\\n'\nexit 1\n", started, failed, completed)
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	oldExe := authHelperExecutable
	authHelperExecutable = func() (string, error) { return helper, nil }
	t.Cleanup(func() { authHelperExecutable = oldExe })

	m := New(graph.NewClient(&auth.CredentialSet{Generation: 3, Graph: auth.Credential{Token: "g"}}), "Alice", false)
	m.width, m.height, m.ready = 140, 40, true
	defer m.Close()

	updated, cmd := m.Update(teamsErrMsg{err: fmt.Errorf("HTTP 401")})
	m = runBatchCmdToCompletion(t, updated.(Model), cmd)

	if m.capabilities[CapabilityGraph] != CapabilityNetworkUnavailable {
		t.Fatalf("graph capability = %q, want %q", m.capabilities[CapabilityGraph], CapabilityNetworkUnavailable)
	}
	if m.silentRenewalStatus == SilentRenewalInteractionRequired {
		t.Fatalf("temporary network error wrongly set silentRenewalStatus = %q", m.silentRenewalStatus)
	}
	v := m.View()
	if strings.Contains(v, "Sign-in / MFA required") || strings.Contains(v, "run ./lazyteams-auth") {
		t.Fatalf("network error view wrongly requested login/helper:\n%s", v)
	}
	if !strings.Contains(v, "network error") {
		t.Fatalf("expected network error banner, got:\n%s", v)
	}
	// Retryable on ResumeMsg, but NOT immediately re-triggered in same generation.
	key := renewalAttemptKey(CapabilityGraph, 3)
	if !m.renewalRetryable[key] {
		t.Fatalf("network_unavailable was not marked retryable for resume")
	}
	_, dupCmd := m.Update(teamsErrMsg{err: fmt.Errorf("HTTP 401")})
	if dupCmd != nil {
		t.Fatal("same-generation 401 re-launched renewal after network error")
	}
}

// Test 8 (TUI side): Normal silent automatic renewal reloads fresh tokens without Ctrl+L.
func TestFallbackTUINormalSilentRenewalWorksAutomatically(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)

	initial, err := auth.PersistTokenValues(configDir, auth.TokenValues{Graph: makeUIJWT(t, "Old")})
	if err != nil {
		t.Fatal(err)
	}
	fresh := makeUIJWT(t, "Silent Bob")
	helper := filepath.Join(t.TempDir(), "fake-silent-helper")
	script := fmt.Sprintf(`#!/usr/bin/python3
import json, os, sys
cfg = os.environ["LAZYTEAMS_CONFIG_DIR"]
gen = %d
meta = json.dumps({"version": 1, "generation": gen})
env_path = os.path.join(cfg, "tokens.env")
with open(env_path, "w") as f:
    f.write(f"LAZYTEAMS_CREDENTIAL_METADATA={json.dumps(meta)}\nMS_GRAPH_TOKEN=%s\n")
os.chmod(env_path, 0o600)
for ev in [
    {"version":1,"event":"started","batch_id":"s1","provider":"batch","generation":gen,"state":"running","duration_ms":0,"error_code":""},
    {"version":1,"event":"credential_ready","batch_id":"s1","provider":"graph","generation":gen,"state":"ready","duration_ms":1,"error_code":""},
    {"version":1,"event":"completed","batch_id":"s1","provider":"batch","generation":gen,"state":"completed","duration_ms":2,"error_code":""},
]:
    print(json.dumps(ev), flush=True)
`, initial.Generation+1, fresh)
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	oldExe := authHelperExecutable
	authHelperExecutable = func() (string, error) { return helper, nil }
	t.Cleanup(func() { authHelperExecutable = oldExe })

	m := New(graph.NewClient(initial), "Old", false)
	m.width, m.height, m.ready = 140, 40, true
	defer m.Close()

	updated, cmd := m.Update(teamsErrMsg{err: fmt.Errorf("HTTP 401")})
	m = runBatchCmdToCompletion(t, updated.(Model), cmd)

	if m.client.Credentials().Graph.Token != fresh || m.userName != "Silent Bob" {
		t.Fatalf("silent renewal did not reload credentials: name=%q", m.userName)
	}
	if m.capabilities[CapabilityGraph] != CapabilityReady {
		t.Fatalf("capability = %q, want ready", m.capabilities[CapabilityGraph])
	}
}

// Test 9 (TUI side): No retry loops in the same generation after interaction_required
// (including startup tokenCheckDoneMsg, 401s, timer, and ResumeMsg), and cancellation
// reaps helper + grandchild processes cleanly with no orphans.
func TestFallbackNoRetryLoopsAndCleanCancellationNoOrphans(t *testing.T) {
	t.Run("no_same_generation_loops_after_interaction_required", func(t *testing.T) {
		oldBatch := startBatchRenewal
		launches := 0
		startBatchRenewal = func(m *Model, jobs []string) tea.Cmd {
			launches++
			m.renewalBatch = true
			m.batchStarted = true
			m.batchID = "loop1"
			m.batchGeneration = 4
			m.batchRequestedProviders = map[string]bool{CapabilityGraph: true}
			return func() tea.Msg { return nil }
		}
		t.Cleanup(func() { startBatchRenewal = oldBatch })

		expires := time.Now().Add(time.Hour)
		m := New(graph.NewClient(&auth.CredentialSet{
			Generation: 4,
			Graph:      auth.Credential{Token: "exp", ExpiresAt: expires},
		}), "Alice", false)

		// Startup check triggers first renewal.
		updated, _ := m.Update(tokenCheckDoneMsg{expired: []string{CapabilityGraph}})
		m = updated.(Model)
		if launches != 1 {
			t.Fatalf("launches = %d, want 1", launches)
		}

		// Helper reports interaction_required and finishes with partial_failure.
		ev := stage4Event("interaction_required", CapabilityGraph, "interaction_required", 4)
		ev.BatchID = "loop1"
		ev.ErrorCode = "interaction_required"
		updated, _ = m.Update(authEventMsg{event: ev})
		m = updated.(Model)
		updated, _ = m.Update(tokenRenewedMsg{tokenType: "batch", err: fmt.Errorf("partial_failure")})
		m = updated.(Model)

		// Subsequent 401, expiry timer, and tea.ResumeMsg in the SAME generation must NOT loop!
		updated, cmd1 := m.Update(teamsErrMsg{err: fmt.Errorf("HTTP 401")})
		m = updated.(Model)
		updated, cmd2 := m.Update(renewalTimerMsg{provider: CapabilityGraph, generation: 4, expiresAt: expires})
		m = updated.(Model)
		updated, _ = m.Update(tea.ResumeMsg{})
		m = updated.(Model)
		updated, cmd3 := m.Update(teamsErrMsg{err: fmt.Errorf("HTTP 401")})
		m = updated.(Model)

		if launches != 1 || cmd1 != nil || cmd2 != nil || cmd3 != nil {
			t.Fatalf("unexpected retry loop in same generation: launches=%d cmds=%v/%v/%v", launches, cmd1 != nil, cmd2 != nil, cmd3 != nil)
		}
	})

	t.Run("cancellation_kills_helper_and_child_without_orphans", func(t *testing.T) {
		configDir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)

		childPIDFile := filepath.Join(t.TempDir(), "child.pid")
		helper := filepath.Join(t.TempDir(), "fake-orphan-helper")
		started := `{"version":1,"event":"started","batch_id":"c1","provider":"batch","generation":1,"state":"running","duration_ms":0,"error_code":""}`
		script := fmt.Sprintf(`#!/usr/bin/python3
import os, subprocess, sys, time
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
		cmd := authHelperBatch(&m, []string{"graph"})
		msg := cmd() // consumes started event
		updated, _ := m.Update(msg)
		m = updated.(Model)
		if !m.batchStarted {
			t.Fatal("helper did not start")
		}

		// Close cancels helper + entire process group (including child sleep process).
		m.Close()
		<-m.batchEventWait

		rawPID, err := os.ReadFile(childPIDFile)
		if err != nil {
			t.Fatalf("read child pid: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
		if err != nil {
			t.Fatalf("parse child pid: %v", err)
		}
		// Give OS a short moment to reap the terminated grandchild.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if err := syscall.Kill(pid, 0); err != nil {
				return // child process is gone — no orphan!
			}
			time.Sleep(50 * time.Millisecond)
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("grandchild process %d survived helper cancellation (orphan process)", pid)
	})
}

// TestFallbackEDUPostRenewalValidationCleanVsRejected verifies BOTH:
//   - When EDU passes post-renewal Assignments API HTTP 200 validation, EDU
//     moves to ready and all renewal failure notices clear completely.
//   - When EDU fails post-renewal Assignments API HTTP 401 validation (or when
//     a manual Ctrl+L batch does not recover EDU), the EDU failure notice is
//     strictly preserved and never hidden even if Graph/Web/Notif succeeded.
func TestFallbackEDUPostRenewalValidationCleanVsRejected(t *testing.T) {
	for _, tc := range []struct {
		name        string
		eduAccepted bool
		wantClean   bool
		wantEduCap  CapabilityState
		wantBanner  string
	}{
		{
			name:        "edu_accepted_clears_all_errors",
			eduAccepted: true,
			wantClean:   true,
			wantEduCap:  CapabilityReady,
		},
		{
			name:        "edu_rejected_keeps_edu_failure_banner",
			eduAccepted: false,
			wantClean:   false,
			wantEduCap:  CapabilityExpiredOrRevoked,
			wantBanner:  "⚠ Token renewals failed: EDU_TOKEN",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configDir := t.TempDir()
			t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
			t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Fixture-Original-Host") == "assignments.edu.cloud.microsoft" {
					if tc.eduAccepted && r.Header.Get("Authorization") == "Bearer fresh-edu" {
						w.WriteHeader(http.StatusOK)
						fmt.Fprint(w, `{"value":[]}`)
						return
					}
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, `{"value":[]}`)
			}))
			defer srv.Close()
			t.Setenv("LAZYTEAMS_FIXTURE_API_URL", srv.URL)

			initial, err := auth.PersistTokenValues(configDir, auth.TokenValues{
				Graph:  makeUIJWT(t, "Old User"),
				Web:    "old-web",
				Notif:  "old-notif",
				EDU:    "old-edu",
				Cookie: "old-cookie",
			})
			if err != nil {
				t.Fatal(err)
			}

			recoveredGraph := makeUIJWT(t, "Fixture Recovered User")
			helper := filepath.Join(t.TempDir(), "fake-edu-recovery-helper")
			script := fmt.Sprintf(`#!/usr/bin/python3
import json, os, sys
cfg = os.environ["LAZYTEAMS_CONFIG_DIR"]
gen = %d
meta = json.dumps({"version": 1, "generation": gen})
env_path = os.path.join(cfg, "tokens.env")
with open(env_path, "w") as f:
    f.write(f"LAZYTEAMS_CREDENTIAL_METADATA={json.dumps(meta)}\n")
    f.write("MS_GRAPH_TOKEN=%s\n")
    f.write("TEAMS_WEB_TOKEN=fresh-web\n")
    f.write("TEAMS_NOTIF_TOKEN=fresh-notif\n")
    f.write("EDU_TOKEN=fresh-edu\n")
    f.write("TEAMS_COOKIE=fresh-cookie\n")
os.chmod(env_path, 0o600)
for ev in [
    {"version":1,"event":"started","batch_id":"edu1","provider":"batch","generation":gen,"state":"running","duration_ms":0,"error_code":""},
    {"version":1,"event":"credential_ready","batch_id":"edu1","provider":"web","generation":gen,"state":"ready","duration_ms":1,"error_code":""},
    {"version":1,"event":"credential_ready","batch_id":"edu1","provider":"notif","generation":gen,"state":"ready","duration_ms":1,"error_code":""},
    {"version":1,"event":"credential_ready","batch_id":"edu1","provider":"edu","generation":gen,"state":"ready","duration_ms":1,"error_code":""},
    {"version":1,"event":"credential_ready","batch_id":"edu1","provider":"graph","generation":gen,"state":"ready","duration_ms":1,"error_code":""},
    {"version":1,"event":"completed","batch_id":"edu1","provider":"batch","generation":gen,"state":"completed","duration_ms":2,"error_code":""},
]:
    print(json.dumps(ev), flush=True)
`, initial.Generation+1, recoveredGraph)
			if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			oldExe := authHelperExecutable
			authHelperExecutable = func() (string, error) { return helper, nil }
			t.Cleanup(func() { authHelperExecutable = oldExe })

			m := New(graph.NewClient(initial), "Old User", false)
			m.width, m.height, m.ready = 140, 40, true
			m.capabilities[CapabilityGraph] = CapabilityInteractionNeeded
			m.capabilities[CapabilityEDU] = CapabilityInteractionNeeded
			m.tokenRenewFailures = []string{"edu"}
			defer m.Close()

			// User initiates Ctrl+L visible login.
			m.showAuthMenu = true
			m.authMenuCursor = 0
			updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
			m = runBatchCmdToCompletion(t, updated.(Model), cmd)

			// Before Assignments responds, EDU must still be pending (not silently ready).
			if !m.eduRenewalPending {
				t.Fatal("eduRenewalPending = false before post-renewal Assignments check")
			}

			// Execute the real post-renewal Assignments API validation against loopback stub.
			assignMsg := loadAssignmentsCmd(m.client, true, m.assignGeneration)()
			updated, _ = m.Update(assignMsg)
			m = updated.(Model)

			if m.eduRenewalPending {
				t.Fatal("eduRenewalPending still true after Assignments response")
			}
			if m.capabilities[CapabilityGraph] != CapabilityReady || m.capabilities[CapabilityWeb] != CapabilityReady || m.capabilities[CapabilityNotif] != CapabilityReady {
				t.Fatalf("non-EDU capabilities not ready: %+v", m.capabilities)
			}
			if m.capabilities[CapabilityEDU] != tc.wantEduCap {
				t.Fatalf("EDU capability = %q, want %q", m.capabilities[CapabilityEDU], tc.wantEduCap)
			}
			v := m.View()
			if tc.wantClean {
				if len(m.tokenRenewFailures) != 0 || m.tokenRenewErr != "" {
					t.Fatalf("residual error state after clean recovery: failures=%v err=%q", m.tokenRenewFailures, m.tokenRenewErr)
				}
				if strings.Contains(v, "Token renewals failed") || strings.Contains(v, "MFA required") {
					t.Fatalf("header did not clear after full valid recovery:\n%s", v)
				}
			} else {
				if !containsString(m.tokenRenewFailures, "edu") {
					t.Fatalf("rejected EDU token missing from tokenRenewFailures: %v", m.tokenRenewFailures)
				}
				if !strings.Contains(v, tc.wantBanner) {
					t.Fatalf("expected %q in banner, got:\n%s", tc.wantBanner, v)
				}
			}
		})
	}
}

// TestFallbackManualRecoveryDoesNotWipeUnrecoveredProviderFailure verifies that
// starting Ctrl+L recovery only clears failures of providers that actually recover.
func TestFallbackManualRecoveryDoesNotWipeUnrecoveredProviderFailure(t *testing.T) {
	oldInteractive := startInteractiveAuth
	t.Cleanup(func() { startInteractiveAuth = oldInteractive })
	startInteractiveAuth = func(_ *Model, _ []string) tea.Cmd { return func() tea.Msg { return nil } }

	m := New(graph.NewClient(&auth.CredentialSet{Generation: 1}), "Alice", false)
	m.tokenRenewFailures = []string{"edu"}

	// Start Ctrl+L visible login, then simulate user closing browser before recovery completes.
	m.showAuthMenu = true
	m.authMenuCursor = 0
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	updated, _ = m.Update(tokenRenewedMsg{tokenType: "batch", err: fmt.Errorf("cancelled")})
	m = updated.(Model)

	if !containsString(m.tokenRenewFailures, "edu") {
		t.Fatalf("unrecovered edu failure was prematurely erased: %v", m.tokenRenewFailures)
	}
}
