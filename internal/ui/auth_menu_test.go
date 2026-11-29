package ui

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/agmonetti/lazyteams/internal/auth"
	"github.com/agmonetti/lazyteams/internal/graph"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func makeUIJWT(t *testing.T, name string) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
	body, _ := json.Marshal(map[string]string{"name": name})
	return hdr + "." + base64.RawURLEncoding.EncodeToString(body) + ".sig"
}

func TestAuthMenuSwitchEnginesAndPersistPrefs(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
	t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
	t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
	t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

	client := graph.NewClient(&auth.CredentialSet{})
	m := New(client, "", false)

	// Open Auth menu via Ctrl+L
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlL})
	m = updated.(Model)
	if !m.showAuthMenu {
		t.Fatal("Ctrl+L did not open auth menu")
	}

	// Select option 3: Use Playwright engine (opt-in)
	m.authMenuCursor = 3
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.prefs.AuthEngine != "playwright" {
		t.Fatalf("prefs.AuthEngine = %q, want playwright", m.prefs.AuthEngine)
	}
	if got := authHelperEngineArgs(m.prefs); strings.Join(got, " ") != "--engine playwright" {
		t.Fatalf("authHelperEngineArgs = %v, want [--engine playwright]", got)
	}
	// Reload from disk to confirm prefs.json persistence in isolated LAZYTEAMS_CONFIG_DIR
	reloaded := loadPrefs()
	if reloaded.AuthEngine != "playwright" {
		t.Fatalf("reloaded prefs.AuthEngine = %q, want playwright", reloaded.AuthEngine)
	}

	// Env override takes precedence over prefs.json
	t.Setenv("LAZYTEAMS_AUTH_ENGINE", "chromedp")
	if got := authHelperEngineArgs(m.prefs); len(got) != 0 {
		t.Fatalf("env override should suppress prefs --engine flag, got %v", got)
	}
	if eng, src := effectiveAuthEngine(m.prefs); eng != "chromedp" || src != "env/cli" {
		t.Fatalf("effectiveAuthEngine = (%q, %q), want (chromedp, env/cli)", eng, src)
	}

	// Switch back to chromedp via option 2
	t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
	m.authMenuCursor = 2
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.prefs.AuthEngine != "chromedp" {
		t.Fatalf("prefs.AuthEngine = %q, want chromedp", m.prefs.AuthEngine)
	}
}

func TestAuthMenuTriggersInteractiveLoginAndHeadlessRenewal(t *testing.T) {
	oldInteractive := startInteractiveAuth
	oldBatch := startBatchRenewal
	t.Cleanup(func() {
		startInteractiveAuth = oldInteractive
		startBatchRenewal = oldBatch
	})

	var interactiveJobs, headlessJobs []string
	startInteractiveAuth = func(_ *Model, jobs []string) tea.Cmd {
		interactiveJobs = append([]string(nil), jobs...)
		return func() tea.Msg { return nil }
	}
	startBatchRenewal = func(_ *Model, jobs []string) tea.Cmd {
		headlessJobs = append([]string(nil), jobs...)
		return func() tea.Msg { return nil }
	}

	client := graph.NewClient(&auth.CredentialSet{})
	m := New(client, "", false)
	m.showAuthMenu = true
	m.authMenuCursor = 0

	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if cmd == nil || !m.tokenRenewing || m.tokenRenewingType != "login" || len(interactiveJobs) != 4 {
		t.Fatalf("interactive login did not start: renewing=%v type=%q jobs=%v", m.tokenRenewing, m.tokenRenewingType, interactiveJobs)
	}

	// Finish first run, then test silent headless renewal (option 1)
	m.tokenRenewing = false
	m.showAuthMenu = true
	m.authMenuCursor = 1
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if cmd == nil || !m.tokenRenewing || len(headlessJobs) != 4 {
		t.Fatalf("headless renewal did not start: renewing=%v jobs=%v", m.tokenRenewing, headlessJobs)
	}
}

func TestTUIInteractiveAuthPropagatesFlagsAndReloadsCredentials(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
	t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")

	graphTok := makeUIJWT(t, "Alice Dev")
	set, err := auth.PersistTokenValues(configDir, auth.TokenValues{
		Graph:  graphTok,
		Web:    "web-tok",
		Notif:  "notif-tok",
		EDU:    "edu-tok",
		Cookie: "teams-cookie",
	})
	if err != nil {
		t.Fatal(err)
	}

	argsFile := filepath.Join(t.TempDir(), "args.txt")
	helper := filepath.Join(t.TempDir(), "fake-lazyteams-auth")
	started := fmt.Sprintf(`{"version":1,"event":"started","batch_id":"tui1","provider":"batch","generation":%d,"state":"running","duration_ms":0,"error_code":""}`, set.Generation)
	ready := fmt.Sprintf(`{"version":1,"event":"credential_ready","batch_id":"tui1","provider":"graph","generation":%d,"state":"ready","duration_ms":1,"error_code":""}`, set.Generation)
	completed := fmt.Sprintf(`{"version":1,"event":"completed","batch_id":"tui1","provider":"batch","generation":%d,"state":"completed","duration_ms":2,"error_code":""}`, set.Generation)
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" > %q\nprintf '%s\\n'\nprintf '%s\\n'\nprintf '%s\\n'\n", argsFile, started, ready, completed)
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	oldExe := authHelperExecutable
	authHelperExecutable = func() (string, error) { return helper, nil }
	t.Cleanup(func() { authHelperExecutable = oldExe })

	// Start with empty credentials (simulating first login from TUI)
	m := New(graph.NewClient(&auth.CredentialSet{}), "", false)
	m.prefs.AuthEngine = "playwright"

	cmd := authHelperBatchWithFlags(&m, []string{"web", "notif", "edu", "graph"}, "--show")
	msg := cmd() // started
	updated, next := m.Update(msg)
	m = updated.(Model)
	if next == nil || !m.batchStarted {
		t.Fatal("TUI did not process started event")
	}

	msg = next() // credential_ready graph
	updated, next = m.Update(msg)
	m = updated.(Model)
	if next == nil {
		t.Fatal("TUI did not trigger reloadTokensCmd")
	}

	msg = next() // tokensReloadedMsg
	updated, _ = m.Update(msg)
	m = updated.(Model)
	if m.capabilities[CapabilityGraph] != CapabilityReady {
		t.Fatalf("graph capability = %q, want ready", m.capabilities[CapabilityGraph])
	}
	if m.userName != "Alice Dev" {
		t.Fatalf("userName after first login = %q, want Alice Dev", m.userName)
	}

	// Verify exact CLI flags received by helper
	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read args file: %v", err)
	}
	gotArgs := strings.TrimSpace(string(rawArgs))
	for _, want := range []string{"--events", "--renew-batch web,notif,edu,graph", "--engine playwright", "--show"} {
		if !strings.Contains(gotArgs, want) {
			t.Fatalf("helper args = %q, missing %q", gotArgs, want)
		}
	}
}

func TestTUIBannersForMissingAndInteractionRequired(t *testing.T) {
	m := New(graph.NewClient(&auth.CredentialSet{}), "", false)
	m.width, m.height, m.ready = 140, 40, true

	v := m.View()
	if !strings.Contains(v, "Ctrl+L") {
		t.Fatalf("missing-credentials view should guide user to Ctrl+L")
	}
	if strings.Contains(v, "graph:missing") {
		t.Fatalf("normal main screen must not display permanent credential matrix")
	}

	m.capabilities[CapabilityGraph] = CapabilityInteractionNeeded
	v = m.View()
	if !strings.Contains(v, "MFA required") || !strings.Contains(v, "Ctrl+L") {
		t.Fatalf("interaction_required view should warn user to press Ctrl+L")
	}
}

func TestSplashNeverShowsCapabilityIndicatorsEvenInDebugOrLoading(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
	t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")

	creds := &auth.CredentialSet{
		Graph:  auth.Credential{Token: "g"},
		Web:    auth.Credential{Token: "w"},
		Notif:  auth.Credential{Token: "n"},
		EDU:    auth.Credential{Token: "e"},
		Cookie: auth.Credential{Token: "c"},
	}

	for _, tc := range []struct {
		name    string
		creds   *auth.CredentialSet
		debug   bool
		loading bool
	}{
		{"normal_ready", creds, false, false},
		{"debug_ready", creds, true, false},
		{"normal_loading", creds, false, true},
		{"debug_loading", creds, true, true},
		{"before_login", &auth.CredentialSet{}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(graph.NewClient(tc.creds), "Alice", tc.debug)
			m.loading = tc.loading
			m.width, m.height, m.ready = 140, 40, true
			v := m.View()
			for _, forbidden := range []string{"graph:ready", "web:ready", "notif:ready", "edu:ready", "graph:missing"} {
				if strings.Contains(v, forbidden) {
					t.Fatalf("%s: splash view must not render %q", tc.name, forbidden)
				}
			}
		})
	}

	// Auth menu (Ctrl+L): keeps structured summary + full options without per-provider breakdown
	m := New(graph.NewClient(creds), "Alice", false)
	m.width, m.height, m.ready = 140, 40, true
	m.showAuthMenu = true
	menuView := m.View()
	for _, want := range []string{
		"Engine:         chromedp (default)",
		"Silent renewal: Setup required",
		"Credentials:    Ready",
		"Sign in / Re-authenticate (visible browser)",
	} {
		if !strings.Contains(menuView, want) {
			t.Fatalf("Ctrl+L menu missing %q\nview:\n%s", want, menuView)
		}
	}
	for _, forbidden := range []string{"Providers:", "graph:ready", "web:ready", "notif:ready", "edu:ready"} {
		if strings.Contains(menuView, forbidden) {
			t.Fatalf("Ctrl+L menu must not render %q\nview:\n%s", forbidden, menuView)
		}
	}
}

func makeValidChromedpProfile(t *testing.T, configDir, kind, fakeBin string) {
	t.Helper()
	sessDir := filepath.Join(configDir, "sessions", "chromedp-"+kind)
	if err := os.MkdirAll(filepath.Join(sessDir, "Default"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessDir, "Default", "Cookies"), []byte("sqlite-placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(sessionProfileMeta{
		Engine:        "chromedp",
		BrowserKind:   kind,
		CanonicalPath: fakeBin,
	})
	if err := os.WriteFile(filepath.Join(configDir, "sessions", "chromedp-"+kind+".meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
}

func makeFakeBrowserBin(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEvaluateSilentRenewalStatusRules(t *testing.T) {
	t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
	t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
	t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

	t.Run("missing_profile_reports_setup_required", func(t *testing.T) {
		dir := t.TempDir()
		if got := evaluateSilentRenewalStatus(dir, Preferences{}, false); got != SilentRenewalSetupRequired {
			t.Fatalf("missing chromedp profile = %q, want %q", got, SilentRenewalSetupRequired)
		}
		if got := evaluateSilentRenewalStatus(dir, Preferences{AuthEngine: "playwright"}, false); got != SilentRenewalSetupRequired {
			t.Fatalf("missing playwright profile = %q, want %q", got, SilentRenewalSetupRequired)
		}
	})

	t.Run("lock_file_alone_is_not_reusable_session", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sessions", "chromedp-chrome.lock"), []byte(`{"pid":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "browser-session.lock"), []byte(`{"pid":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := evaluateSilentRenewalStatus(dir, Preferences{}, false); got != SilentRenewalSetupRequired {
			t.Fatalf("chromedp lock-only = %q, want %q", got, SilentRenewalSetupRequired)
		}
		if got := evaluateSilentRenewalStatus(dir, Preferences{AuthEngine: "playwright"}, false); got != SilentRenewalSetupRequired {
			t.Fatalf("playwright lock-only = %q, want %q", got, SilentRenewalSetupRequired)
		}
	})

	t.Run("valid_chromedp_profile_reports_available", func(t *testing.T) {
		dir := t.TempDir()
		fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
		makeValidChromedpProfile(t, dir, "chrome", fakeChrome)
		if got := evaluateSilentRenewalStatus(dir, Preferences{}, false); got != SilentRenewalAvailable {
			t.Fatalf("valid chromedp profile = %q, want %q", got, SilentRenewalAvailable)
		}
	})

	t.Run("incompatible_or_incomplete_chromedp_profile_never_reports_available", func(t *testing.T) {
		// 1. Missing meta.json
		dirNoMeta := t.TempDir()
		fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
		makeValidChromedpProfile(t, dirNoMeta, "chrome", fakeChrome)
		_ = os.Remove(filepath.Join(dirNoMeta, "sessions", "chromedp-chrome.meta.json"))
		if got := evaluateSilentRenewalStatus(dirNoMeta, Preferences{}, false); got != SilentRenewalUnknown {
			t.Fatalf("missing meta = %q, want %q", got, SilentRenewalUnknown)
		}

		// 2. Pinned browser binary no longer exists
		dirBadBin := t.TempDir()
		makeValidChromedpProfile(t, dirBadBin, "chrome", filepath.Join(t.TempDir(), "missing-chrome"))
		if got := evaluateSilentRenewalStatus(dirBadBin, Preferences{}, false); got != SilentRenewalUnknown {
			t.Fatalf("missing pinned binary = %q, want %q", got, SilentRenewalUnknown)
		}

		// 3. Explicit BrowserPath differs from pinned canonical_path
		dirMismatch := t.TempDir()
		otherBin := makeFakeBrowserBin(t, "other-chrome")
		makeValidChromedpProfile(t, dirMismatch, "chrome", fakeChrome)
		if got := evaluateSilentRenewalStatus(dirMismatch, Preferences{BrowserPath: otherBin}, false); got != SilentRenewalUnknown {
			t.Fatalf("mismatched BrowserPath = %q, want %q", got, SilentRenewalUnknown)
		}

		// 4. Profile directory exists without Cookies DB
		dirNoCookies := t.TempDir()
		makeValidChromedpProfile(t, dirNoCookies, "chrome", fakeChrome)
		_ = os.Remove(filepath.Join(dirNoCookies, "sessions", "chromedp-chrome", "Default", "Cookies"))
		if got := evaluateSilentRenewalStatus(dirNoCookies, Preferences{}, false); got != SilentRenewalUnknown {
			t.Fatalf("profile without Cookies = %q, want %q", got, SilentRenewalUnknown)
		}

		// 5. Incompatible browser pref ("firefox" under chromedp)
		dirCompat := t.TempDir()
		makeValidChromedpProfile(t, dirCompat, "chrome", fakeChrome)
		if got := evaluateSilentRenewalStatus(dirCompat, Preferences{AuthBrowser: "firefox"}, false); got != SilentRenewalUnknown {
			t.Fatalf("chromedp + firefox pref = %q, want %q", got, SilentRenewalUnknown)
		}
	})

	t.Run("playwright_profile_checks_cookies_sqlite", func(t *testing.T) {
		dir := t.TempDir()
		sessDir := filepath.Join(dir, "browser-session")
		if err := os.MkdirAll(sessDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sessDir, "prefs.js"), []byte("// empty"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := evaluateSilentRenewalStatus(dir, Preferences{AuthEngine: "playwright"}, false); got != SilentRenewalUnknown {
			t.Fatalf("playwright without cookies.sqlite = %q, want %q", got, SilentRenewalUnknown)
		}
		if err := os.WriteFile(filepath.Join(sessDir, "cookies.sqlite"), []byte("sqlite"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := evaluateSilentRenewalStatus(dir, Preferences{AuthEngine: "playwright"}, false); got != SilentRenewalAvailable {
			t.Fatalf("playwright with cookies.sqlite = %q, want %q", got, SilentRenewalAvailable)
		}
	})

	t.Run("interaction_blocked_reports_interaction_required", func(t *testing.T) {
		dir := t.TempDir()
		fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
		makeValidChromedpProfile(t, dir, "chrome", fakeChrome)
		if got := evaluateSilentRenewalStatus(dir, Preferences{}, true); got != SilentRenewalInteractionRequired {
			t.Fatalf("interaction blocked = %q, want %q", got, SilentRenewalInteractionRequired)
		}
	})
}

func TestAuthMenuRecalculatesSilentRenewalOnEngineSwitchAndAuthEvents(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LAZYTEAMS_CONFIG_DIR", dir)
	t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
	t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
	t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

	fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
	makeValidChromedpProfile(t, dir, "chrome", fakeChrome)

	// Start with valid credentials AND valid chromedp profile (no playwright profile)
	creds := &auth.CredentialSet{
		Graph:  auth.Credential{Token: "g"},
		Web:    auth.Credential{Token: "w"},
		Notif:  auth.Credential{Token: "n"},
		EDU:    auth.Credential{Token: "e"},
		Cookie: auth.Credential{Token: "c"},
	}
	m := New(graph.NewClient(creds), "Alice", false)
	if m.silentRenewalStatus != SilentRenewalAvailable {
		t.Fatalf("initial chromedp silentRenewalStatus = %q, want %q", m.silentRenewalStatus, SilentRenewalAvailable)
	}

	// Open Ctrl+L and switch to Playwright -> recalculates to Setup required while Credentials remain Ready!
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlL})
	m = updated.(Model)
	m.authMenuCursor = 3 // Use Playwright engine (opt-in)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.silentRenewalStatus != SilentRenewalSetupRequired {
		t.Fatalf("after switching to Playwright, silentRenewalStatus = %q, want %q", m.silentRenewalStatus, SilentRenewalSetupRequired)
	}
	if m.credentialsSummary() != "Ready" {
		t.Fatalf("credentialsSummary = %q, want Ready (must not confuse credentials with session)", m.credentialsSummary())
	}

	// Switch back to chromedp -> recalculates back to Available
	m.authMenuCursor = 2
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.silentRenewalStatus != SilentRenewalAvailable {
		t.Fatalf("after switching back to chromedp, silentRenewalStatus = %q, want %q", m.silentRenewalStatus, SilentRenewalAvailable)
	}

	// Simulate interaction_required event from batch helper -> updates to Interaction required
	m.batchStarted = true
	m.batchID = "b1"
	m.batchGeneration = 1
	m.batchRequestedProviders = map[string]bool{CapabilityGraph: true}
	ev := auth.AuthEvent{
		Version: auth.EventVersion, Event: "interaction_required", BatchID: "b1",
		Provider: CapabilityGraph, Generation: 1, State: "interaction_required", ErrorCode: "interaction_required",
	}
	updated, _ = m.Update(authEventMsg{event: ev})
	m = updated.(Model)
	if m.silentRenewalStatus != SilentRenewalInteractionRequired {
		t.Fatalf("after interaction_required event, silentRenewalStatus = %q, want %q", m.silentRenewalStatus, SilentRenewalInteractionRequired)
	}

	// Switching to Playwright does NOT carry chromedp's interaction block onto an uninitialized engine
	m.showAuthMenu = true
	m.authMenuCursor = 3
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.silentRenewalStatus != SilentRenewalSetupRequired {
		t.Fatalf("Playwright without session after chromedp MFA = %q, want %q", m.silentRenewalStatus, SilentRenewalSetupRequired)
	}

	// Switch back to chromedp -> still Interaction required until resolved by successful renewal
	m.authMenuCursor = 2
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.silentRenewalStatus != SilentRenewalInteractionRequired {
		t.Fatalf("chromedp still blocked before login = %q, want %q", m.silentRenewalStatus, SilentRenewalInteractionRequired)
	}

	// Successful completion restores Available
	m.capabilities[CapabilityGraph] = CapabilityReady
	updated, _ = m.Update(tokenRenewedMsg{tokenType: "batch", err: nil})
	m = updated.(Model)
	if m.silentRenewalStatus != SilentRenewalAvailable {
		t.Fatalf("after successful batch completion, silentRenewalStatus = %q, want %q", m.silentRenewalStatus, SilentRenewalAvailable)
	}
}

func TestBatchCompletionClearsTransientRenewalError(t *testing.T) {
	m := New(graph.NewClient(&auth.CredentialSet{}), "", false)
	m.tokenRenewing = true
	m.tokenRenewErr = "previous failure"
	updated, _ := m.Update(tokenRenewedMsg{tokenType: "batch", err: nil})
	got := updated.(Model)
	if got.tokenRenewErr != "" {
		t.Fatalf("tokenRenewErr = %q after clean batch completion, want empty", got.tokenRenewErr)
	}
}

func driveManualBatch(t *testing.T, m Model, firstCmd tea.Cmd) (Model, []tea.Msg) {
	t.Helper()
	var sideMsgs []tea.Msg
	queue := []tea.Cmd{firstCmd}
	for steps := 0; len(queue) > 0 && steps < 64; steps++ {
		cmd := queue[0]
		queue = queue[1:]
		if cmd == nil {
			continue
		}
		msg := cmd()
		if msg == nil {
			continue
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, batch...)
			continue
		}
		switch msg.(type) {
		case tokenRenewalTickMsg:
			continue
		case authEventMsg, tokensReloadedMsg, tokenRenewedMsg, assignmentsMsg, assignmentsErrMsg:
			updated, next := m.Update(msg)
			m = updated.(Model)
			if next != nil {
				queue = append(queue, next)
			}
		default:
			sideMsgs = append(sideMsgs, msg)
		}
	}
	return m, sideMsgs
}

func TestManualHeadlessRenewalFromAuthMenuEndToEnd(t *testing.T) {
	t.Run("chromedp_default_renews_already_valid_credentials_and_validates_edu", func(t *testing.T) {
		configDir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
		t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

		fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
		makeValidChromedpProfile(t, configDir, "chrome", fakeChrome)

		// Loopback Assignments API validates EDU HTTP 200 on fresh token.
		eduSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Fixture-Original-Host") == "assignments.edu.cloud.microsoft" {
				if r.Header.Get("Authorization") == "Bearer edu-gen2" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"value":[]}`))
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"u1","value":[]}`))
		}))
		defer eduSrv.Close()
		t.Setenv("LAZYTEAMS_FIXTURE_API_URL", eduSrv.URL)

		// Seed already-valid gen-1 credentials on disk.
		gen1Graph := makeUIJWT(t, "Alice Gen1")
		gen1, err := auth.PersistTokenValues(configDir, auth.TokenValues{
			Graph:  gen1Graph,
			Web:    "web-gen1",
			Notif:  "notif-gen1",
			EDU:    "edu-gen1",
			Cookie: "cookie-gen1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if gen1.Generation != 1 {
			t.Fatalf("seed generation = %d, want 1", gen1.Generation)
		}

		// Fake helper writes gen-2 tokens into isolated configDir and emits JSONL.
		gen2Graph := makeUIJWT(t, "Alice Gen2")
		gen2Meta := `{"version":1,"generation":2,"graph":{"origin":"graph_explorer"},"web":{"origin":"browser"},"notif":{"origin":"browser"},"edu":{"origin":"browser"}}`
		argsFile := filepath.Join(t.TempDir(), "args.txt")
		countFile := filepath.Join(t.TempDir(), "count.txt")
		pidFile := filepath.Join(t.TempDir(), "pid.txt")
		helper := filepath.Join(t.TempDir(), "fake-lazyteams-auth")
		script := fmt.Sprintf(`#!/bin/sh
echo "$$" > %q
echo "run" >> %q
printf '%%s\n' "$*" > %q
cat > "$LAZYTEAMS_CONFIG_DIR/tokens.env" <<'EOF'
export MS_GRAPH_TOKEN=%q
export TEAMS_WEB_TOKEN="web-gen2"
export TEAMS_NOTIF_TOKEN="notif-gen2"
export EDU_TOKEN="edu-gen2"
export TEAMS_COOKIE="cookie-gen2"
export LAZYTEAMS_CREDENTIAL_METADATA=%q
EOF
chmod 600 "$LAZYTEAMS_CONFIG_DIR/tokens.env"
printf '{"version":1,"event":"started","batch_id":"m1","provider":"batch","generation":1,"state":"running","duration_ms":0,"error_code":""}\n'
printf '{"version":1,"event":"credential_ready","batch_id":"m1","provider":"web","generation":2,"state":"ready","duration_ms":1,"error_code":""}\n'
printf '{"version":1,"event":"credential_ready","batch_id":"m1","provider":"notif","generation":2,"state":"ready","duration_ms":2,"error_code":""}\n'
printf '{"version":1,"event":"credential_ready","batch_id":"m1","provider":"edu","generation":2,"state":"ready","duration_ms":3,"error_code":""}\n'
printf '{"version":1,"event":"credential_ready","batch_id":"m1","provider":"graph","generation":2,"state":"ready","duration_ms":4,"error_code":""}\n'
printf '{"version":1,"event":"completed","batch_id":"m1","provider":"batch","generation":2,"state":"completed","duration_ms":5,"error_code":""}\n'
`, pidFile, countFile, argsFile, gen2Graph, gen2Meta)
		if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		oldExe := authHelperExecutable
		authHelperExecutable = func() (string, error) { return helper, nil }
		t.Cleanup(func() { authHelperExecutable = oldExe })

		loaded, err := auth.LoadCredentialSet()
		if err != nil {
			t.Fatal(err)
		}
		m := New(graph.NewClient(loaded), "Alice Gen1", false)
		m.width, m.height, m.ready = 140, 40, true
		if m.silentRenewalStatus != SilentRenewalAvailable {
			t.Fatalf("initial silentRenewalStatus = %q, want Available", m.silentRenewalStatus)
		}

		// Open Ctrl+L, navigate down to option 1 (Renew tokens silently), press Enter.
		updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlL})
		m = updated.(Model)
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
		m = updated.(Model)
		if m.authMenuCursor != 1 {
			t.Fatalf("cursor after Down = %d, want 1", m.authMenuCursor)
		}
		updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)
		if cmd == nil || !m.tokenRenewing {
			t.Fatalf("manual headless renewal did not start: cmd=%v renewing=%v", cmd, m.tokenRenewing)
		}

		// Re-triggering option 1 while renewing must NOT start a duplicate process.
		m.showAuthMenu = true
		m.authMenuCursor = 1
		updated, dupCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)
		if dupCmd != nil {
			t.Fatal("duplicate manual renewal started while renewal was already active")
		}

		m, _ = driveManualBatch(t, m, cmd)

		// Verify CLI flags: --headless, NO --show, default chromedp (no playwright flag).
		rawArgs, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatalf("read args: %v", err)
		}
		gotArgs := strings.TrimSpace(string(rawArgs))
		for _, want := range []string{"--events", "--renew-batch web,notif,edu,graph", "--headless"} {
			if !strings.Contains(gotArgs, want) {
				t.Fatalf("helper args = %q, missing %q", gotArgs, want)
			}
		}
		if strings.Contains(gotArgs, "--show") {
			t.Fatalf("manual headless renewal must never pass --show: %q", gotArgs)
		}
		if strings.Contains(gotArgs, "playwright") {
			t.Fatalf("default engine should be chromedp, got args %q", gotArgs)
		}

		// Verify single invocation and no orphan helper PID.
		countData, _ := os.ReadFile(countFile)
		if n := len(strings.Fields(string(countData))); n != 1 {
			t.Fatalf("helper invocation count = %d, want 1", n)
		}
		pidBytes, _ := os.ReadFile(pidFile)
		if pid, convErr := strconv.Atoi(strings.TrimSpace(string(pidBytes))); convErr == nil && pid > 0 {
			if err := syscall.Kill(pid, 0); err == nil {
				t.Fatalf("helper pid %d still alive after batch completion", pid)
			}
		}

		// Verify credentials updated in memory, generation advanced, EDU validated, profile preserved.
		creds := m.client.Credentials()
		if creds.Generation != 2 {
			t.Fatalf("credentials generation = %d, want 2", creds.Generation)
		}
		if creds.Graph.Token != gen2Graph || creds.Web.Token != "web-gen2" || creds.Notif.Token != "notif-gen2" || creds.EDU.Token != "edu-gen2" {
			t.Fatalf("in-memory credentials were not updated to gen 2")
		}
		if m.userName != "Alice Gen2" {
			t.Fatalf("userName = %q, want Alice Gen2", m.userName)
		}
		if m.eduRenewalPending || m.capabilities[CapabilityEDU] != CapabilityReady {
			t.Fatalf("EDU state after HTTP 200 validation: pending=%v cap=%q", m.eduRenewalPending, m.capabilities[CapabilityEDU])
		}
		if m.tokenRenewErr != "" || len(m.tokenRenewFailures) != 0 {
			t.Fatalf("unexpected errors after clean renewal: err=%q failures=%v", m.tokenRenewErr, m.tokenRenewFailures)
		}
		if m.silentRenewalStatus != SilentRenewalAvailable {
			t.Fatalf("silentRenewalStatus = %q, want Available", m.silentRenewalStatus)
		}
		if _, statErr := os.Stat(filepath.Join(configDir, "sessions", "chromedp-chrome", "Default", "Cookies")); statErr != nil {
			t.Fatalf("chromedp profile was not preserved: %v", statErr)
		}
	})

	t.Run("playwright_selected_propagates_engine_and_headless_without_show", func(t *testing.T) {
		configDir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
		t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

		pwDir := filepath.Join(configDir, "browser-session")
		if err := os.MkdirAll(pwDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pwDir, "cookies.sqlite"), []byte("pw-cookies"), 0o600); err != nil {
			t.Fatal(err)
		}

		argsFile := filepath.Join(t.TempDir(), "args.txt")
		helper := filepath.Join(t.TempDir(), "fake-lazyteams-auth")
		script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" > %q
printf '{"version":1,"event":"started","batch_id":"pw1","provider":"batch","generation":1,"state":"running","duration_ms":0,"error_code":""}\n'
printf '{"version":1,"event":"completed","batch_id":"pw1","provider":"batch","generation":1,"state":"completed","duration_ms":1,"error_code":""}\n'
`, argsFile)
		if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		oldExe := authHelperExecutable
		authHelperExecutable = func() (string, error) { return helper, nil }
		t.Cleanup(func() { authHelperExecutable = oldExe })

		m := New(graph.NewClient(&auth.CredentialSet{Generation: 1}), "Alice", false)
		updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlL})
		m = updated.(Model)
		m.authMenuCursor = 3 // Use Playwright engine (opt-in)
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)
		if m.silentRenewalStatus != SilentRenewalAvailable {
			t.Fatalf("Playwright silentRenewalStatus = %q, want Available", m.silentRenewalStatus)
		}

		m.authMenuCursor = 1 // Renew tokens silently (headless)
		updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)
		m, _ = driveManualBatch(t, m, cmd)

		rawArgs, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatalf("read args: %v", err)
		}
		gotArgs := strings.TrimSpace(string(rawArgs))
		for _, want := range []string{"--engine playwright", "--headless", "--renew-batch web,notif,edu,graph"} {
			if !strings.Contains(gotArgs, want) {
				t.Fatalf("Playwright helper args = %q, missing %q", gotArgs, want)
			}
		}
		if strings.Contains(gotArgs, "--show") {
			t.Fatalf("Playwright headless renewal passed --show: %q", gotArgs)
		}
		if _, statErr := os.Stat(filepath.Join(pwDir, "cookies.sqlite")); statErr != nil {
			t.Fatalf("Playwright profile was not preserved: %v", statErr)
		}
	})

	t.Run("edu_http_401_after_manual_headless_keeps_error_visible", func(t *testing.T) {
		configDir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")

		// Assignments rejects the renewed EDU token with HTTP 401.
		eduSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Fixture-Original-Host") == "assignments.edu.cloud.microsoft" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"u1","value":[]}`))
		}))
		defer eduSrv.Close()
		t.Setenv("LAZYTEAMS_FIXTURE_API_URL", eduSrv.URL)

		if _, err := auth.PersistTokenValues(configDir, auth.TokenValues{
			Graph: makeUIJWT(t, "Alice"), Web: "w1", Notif: "n1", EDU: "e1", Cookie: "c1",
		}); err != nil {
			t.Fatal(err)
		}
		gen2Meta := `{"version":1,"generation":2,"graph":{"origin":"graph_explorer"},"web":{"origin":"browser"},"notif":{"origin":"browser"},"edu":{"origin":"browser"}}`
		helper := filepath.Join(t.TempDir(), "fake-lazyteams-auth")
		script := fmt.Sprintf(`#!/bin/sh
cat > "$LAZYTEAMS_CONFIG_DIR/tokens.env" <<'EOF'
export MS_GRAPH_TOKEN=%q
export TEAMS_WEB_TOKEN="w2"
export TEAMS_NOTIF_TOKEN="n2"
export EDU_TOKEN="bad-edu"
export TEAMS_COOKIE="c2"
export LAZYTEAMS_CREDENTIAL_METADATA=%q
EOF
chmod 600 "$LAZYTEAMS_CONFIG_DIR/tokens.env"
printf '{"version":1,"event":"started","batch_id":"e1","provider":"batch","generation":1,"state":"running","duration_ms":0,"error_code":""}\n'
printf '{"version":1,"event":"credential_ready","batch_id":"e1","provider":"web","generation":2,"state":"ready","duration_ms":1,"error_code":""}\n'
printf '{"version":1,"event":"credential_ready","batch_id":"e1","provider":"notif","generation":2,"state":"ready","duration_ms":2,"error_code":""}\n'
printf '{"version":1,"event":"credential_ready","batch_id":"e1","provider":"edu","generation":2,"state":"ready","duration_ms":3,"error_code":""}\n'
printf '{"version":1,"event":"credential_ready","batch_id":"e1","provider":"graph","generation":2,"state":"ready","duration_ms":4,"error_code":""}\n'
printf '{"version":1,"event":"completed","batch_id":"e1","provider":"batch","generation":2,"state":"completed","duration_ms":5,"error_code":""}\n'
`, makeUIJWT(t, "Alice"), gen2Meta)
		if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		oldExe := authHelperExecutable
		authHelperExecutable = func() (string, error) { return helper, nil }
		t.Cleanup(func() { authHelperExecutable = oldExe })

		loaded, _ := auth.LoadCredentialSet()
		m := New(graph.NewClient(loaded), "Alice", false)
		m.width, m.height, m.ready = 140, 40, true
		m.showAuthMenu = true
		m.authMenuCursor = 1
		updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)
		m, _ = driveManualBatch(t, m, cmd)

		if m.capabilities[CapabilityEDU] == CapabilityReady {
			t.Fatal("EDU must not be marked ready when Assignments API returns HTTP 401")
		}
		if !containsString(m.tokenRenewFailures, "edu") {
			t.Fatalf("tokenRenewFailures = %v, want edu", m.tokenRenewFailures)
		}
		v := m.View()
		if !strings.Contains(v, "⚠ Token renewals failed: EDU_TOKEN") {
			t.Fatalf("expected EDU failure banner to remain visible, got:\n%s", v)
		}
	})

	t.Run("interaction_required_updates_silent_renewal_and_recovers_on_success", func(t *testing.T) {
		configDir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
		makeValidChromedpProfile(t, configDir, "chrome", fakeChrome)

		argsFile := filepath.Join(t.TempDir(), "args.txt")
		helper := filepath.Join(t.TempDir(), "fake-lazyteams-auth")
		script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" > %q
printf '{"version":1,"event":"started","batch_id":"ir1","provider":"batch","generation":1,"state":"running","duration_ms":0,"error_code":""}\n'
printf '{"version":1,"event":"interaction_required","batch_id":"ir1","provider":"web","generation":1,"state":"interaction_required","duration_ms":1,"error_code":"interaction_required"}\n'
printf '{"version":1,"event":"interaction_required","batch_id":"ir1","provider":"notif","generation":1,"state":"interaction_required","duration_ms":2,"error_code":"interaction_required"}\n'
printf '{"version":1,"event":"interaction_required","batch_id":"ir1","provider":"edu","generation":1,"state":"interaction_required","duration_ms":3,"error_code":"interaction_required"}\n'
printf '{"version":1,"event":"interaction_required","batch_id":"ir1","provider":"graph","generation":1,"state":"interaction_required","duration_ms":4,"error_code":"interaction_required"}\n'
printf '{"version":1,"event":"completed","batch_id":"ir1","provider":"batch","generation":1,"state":"partial_failure","duration_ms":5,"error_code":"interaction_required"}\n'
exit 1
`, argsFile)
		if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		oldExe := authHelperExecutable
		authHelperExecutable = func() (string, error) { return helper, nil }
		t.Cleanup(func() { authHelperExecutable = oldExe })

		creds := &auth.CredentialSet{Generation: 1, Graph: auth.Credential{Token: "g"}, Web: auth.Credential{Token: "w"}, Notif: auth.Credential{Token: "n"}, EDU: auth.Credential{Token: "e"}, Cookie: auth.Credential{Token: "c"}}
		m := New(graph.NewClient(creds), "Alice", false)
		m.width, m.height, m.ready = 140, 40, true
		if m.silentRenewalStatus != SilentRenewalAvailable {
			t.Fatalf("before interaction_required: status = %q, want Available", m.silentRenewalStatus)
		}

		m.showAuthMenu = true
		m.authMenuCursor = 1
		updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)
		m, _ = driveManualBatch(t, m, cmd)

		rawArgs, _ := os.ReadFile(argsFile)
		if strings.Contains(string(rawArgs), "--show") {
			t.Fatalf("interaction_required path must never open visible browser: %q", string(rawArgs))
		}
		if m.silentRenewalStatus != SilentRenewalInteractionRequired {
			t.Fatalf("after interaction_required: silentRenewalStatus = %q, want Interaction required", m.silentRenewalStatus)
		}
		if v := m.View(); !strings.Contains(v, "⚠ Sign-in / MFA required — press [Ctrl+L]") {
			t.Fatalf("expected Ctrl+L MFA banner, got:\n%s", v)
		}
	})

	t.Run("partial_network_failure_preserves_tokens_and_does_not_claim_login_required", func(t *testing.T) {
		configDir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
		makeValidChromedpProfile(t, configDir, "chrome", fakeChrome)

		if _, err := auth.PersistTokenValues(configDir, auth.TokenValues{
			Graph: makeUIJWT(t, "Alice"), Web: "w1", Notif: "n1", EDU: "e1", Cookie: "c1",
		}); err != nil {
			t.Fatal(err)
		}
		helper := filepath.Join(t.TempDir(), "fake-lazyteams-auth")
		script := `#!/bin/sh
printf '{"version":1,"event":"started","batch_id":"net1","provider":"batch","generation":1,"state":"running","duration_ms":0,"error_code":""}\n'
printf '{"version":1,"event":"provider_failed","batch_id":"net1","provider":"edu","generation":1,"state":"unknown","duration_ms":1,"error_code":"network_unavailable"}\n'
printf '{"version":1,"event":"completed","batch_id":"net1","provider":"batch","generation":1,"state":"partial_failure","duration_ms":2,"error_code":"network_unavailable"}\n'
exit 1
`
		if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		oldExe := authHelperExecutable
		authHelperExecutable = func() (string, error) { return helper, nil }
		t.Cleanup(func() { authHelperExecutable = oldExe })

		loaded, _ := auth.LoadCredentialSet()
		m := New(graph.NewClient(loaded), "Alice", false)
		m.width, m.height, m.ready = 140, 40, true
		m.showAuthMenu = true
		m.authMenuCursor = 1
		updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)
		m, _ = driveManualBatch(t, m, cmd)

		if m.capabilities[CapabilityEDU] != CapabilityNetworkUnavailable {
			t.Fatalf("EDU capability = %q, want network_unavailable", m.capabilities[CapabilityEDU])
		}
		if m.client.Credentials().Graph.Token == "" || m.client.Credentials().EDU.Token != "e1" {
			t.Fatal("temporary network error must preserve existing usable credentials")
		}
		if m.silentRenewalStatus != SilentRenewalAvailable {
			t.Fatalf("network error must not reclassify Silent renewal as interaction required: got %q", m.silentRenewalStatus)
		}
		v := m.View()
		if !strings.Contains(v, "⚠ Token renewal failed (network error) — retry later") {
			t.Fatalf("expected network error banner, got:\n%s", v)
		}
		if strings.Contains(v, "Sign-in / MFA required") {
			t.Fatalf("network error banner must not ask for sign-in:\n%s", v)
		}
	})
}

func TestAuthMenuVisualHierarchyColorsAndResponsiveWidths(t *testing.T) {
	// 1. Verify status palette mapping for all four Silent renewal states.
	wantGreen := lipgloss.AdaptiveColor{Light: "2", Dark: "10"}
	wantYellow := lipgloss.AdaptiveColor{Light: "3", Dark: "11"}

	if st := silentRenewalStatusStyle(SilentRenewalAvailable); st.GetForeground() != wantGreen || !st.GetBold() {
		t.Fatalf("Available style = (fg=%#v bold=%v), want green bold", st.GetForeground(), st.GetBold())
	}
	if st := silentRenewalStatusStyle(SilentRenewalInteractionRequired); st.GetForeground() != wantYellow || !st.GetBold() {
		t.Fatalf("Interaction required style = (fg=%#v bold=%v), want yellow bold", st.GetForeground(), st.GetBold())
	}
	for _, mutedState := range []string{SilentRenewalSetupRequired, SilentRenewalUnknown} {
		if st := silentRenewalStatusStyle(mutedState); st.GetForeground() != colorMuted || st.GetBold() {
			t.Fatalf("%q style = (fg=%#v bold=%v), want muted non-bold", mutedState, st.GetForeground(), st.GetBold())
		}
	}
	if authPrimaryLabelStyle.GetForeground() != colorText {
		t.Fatalf("primary label fg = %#v, want colorText", authPrimaryLabelStyle.GetForeground())
	}
	if splashSubStyle.GetForeground() != colorMuted || splashHintStyle.GetForeground() != colorDim {
		t.Fatalf("secondary/complementary styles drifted: sub=%#v hint=%#v", splashSubStyle.GetForeground(), splashHintStyle.GetForeground())
	}

	// 2. Verify visual hierarchy order and rendering of all four states across terminal widths.
	creds := &auth.CredentialSet{
		Graph:  auth.Credential{Token: "g"},
		Web:    auth.Credential{Token: "w"},
		Notif:  auth.Credential{Token: "n"},
		EDU:    auth.Credential{Token: "e"},
		Cookie: auth.Credential{Token: "c"},
	}
	states := []string{
		SilentRenewalAvailable,
		SilentRenewalInteractionRequired,
		SilentRenewalSetupRequired,
		SilentRenewalUnknown,
	}
	widths := []struct {
		name   string
		width  int
		height int
	}{
		{"narrow_mobile", 48, 24},
		{"medium", 80, 28},
		{"wide", 160, 45},
	}

	for _, status := range states {
		for _, sz := range widths {
			t.Run(fmt.Sprintf("%s_%s", strings.ReplaceAll(strings.ToLower(status), " ", "_"), sz.name), func(t *testing.T) {
				m := New(graph.NewClient(creds), "Alice", false)
				m.width = sz.width
				m.height = sz.height
				m.mobileMode = sz.width < 80
				m.ready = true
				m.showAuthMenu = true
				m.silentRenewalStatus = status

				v := m.View()
				for _, want := range []string{
					"Authentication",
					"Engine:",
					"Silent renewal: " + status,
					"Credentials:",
					"Sign in / Re-authenticate",
					"Renew tokens silently (headless)",
					"Use chromedp engine (default)",
					"Use Playwright engine (opt-in)",
				} {
					if !strings.Contains(v, want) {
						t.Fatalf("width=%d status=%q missing %q in:\n%s", sz.width, status, want, v)
					}
				}
				for _, forbidden := range []string{"Providers:", "graph:ready", "web:ready", "notif:ready", "edu:ready"} {
					if strings.Contains(v, forbidden) {
						t.Fatalf("width=%d status=%q must not render %q in:\n%s", sz.width, status, forbidden, v)
					}
				}
				if sz.width >= 120 && !strings.Contains(v, "Sign in / Re-authenticate (visible browser)") {
					t.Fatalf("wide width=%d wrapped option 0 unexpectedly:\n%s", sz.width, v)
				}
				// Hierarchy order: Engine -> Silent renewal -> Credentials.
				idxEngine := strings.Index(v, "Engine:")
				idxSilent := strings.Index(v, "Silent renewal:")
				idxCreds := strings.Index(v, "Credentials:")
				if !(idxEngine < idxSilent && idxSilent < idxCreds) {
					t.Fatalf("unexpected hierarchy order: engine=%d silent=%d creds=%d", idxEngine, idxSilent, idxCreds)
				}
			})
		}
	}
}

func TestAuthMenuOverrideWarningInvalidPrefsAndBrowserCoherence(t *testing.T) {
	t.Run("ctrl_l_warns_when_selection_masked_by_override_while_persisting_pref", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", dir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "chromedp")
		t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
		t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

		fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
		makeValidChromedpProfile(t, dir, "chrome", fakeChrome)

		m := New(graph.NewClient(&auth.CredentialSet{}), "Alice", false)
		m.width, m.height, m.ready = 140, 40, true

		// Open Ctrl+L and choose Playwright (option 3) while env/cli overrides to chromedp.
		updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlL})
		m = updated.(Model)
		m.authMenuCursor = 3
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)

		// Preference is persisted in prefs.json, override stays untouched, effective remains chromedp.
		if reloaded := loadPrefs(); reloaded.AuthEngine != "playwright" {
			t.Fatalf("reloaded prefs.AuthEngine = %q, want playwright", reloaded.AuthEngine)
		}
		if eng, src := effectiveAuthEngine(m.prefs); eng != "chromedp" || src != "env/cli" {
			t.Fatalf("effectiveAuthEngine = (%q, %q), want (chromedp, env/cli)", eng, src)
		}
		if m.silentRenewalStatus != SilentRenewalAvailable {
			t.Fatalf("silentRenewalStatus = %q, want Available (for effective chromedp)", m.silentRenewalStatus)
		}
		wantNotice := "Saved playwright preference. Session uses chromedp (override)."
		if m.authStatusNotice != wantNotice {
			t.Fatalf("authStatusNotice = %q, want %q", m.authStatusNotice, wantNotice)
		}
		v := m.View()
		if !strings.Contains(v, "Engine:         chromedp (env/cli)") || !strings.Contains(v, wantNotice) {
			t.Fatalf("popup missing effective engine or override notice:\n%s", v)
		}
	})

	t.Run("invalid_prefs_engine_is_ignored_safely_without_overwriting_prefs_json", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", dir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
		t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

		prefsFile := filepath.Join(dir, "prefs.json")
		orig := "{\n  \"auth_engine\": \"bogus-engine\"\n}\n"
		if err := os.WriteFile(prefsFile, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}

		m := New(graph.NewClient(&auth.CredentialSet{}), "Alice", false)
		m.width, m.height, m.ready = 140, 40, true

		if eng, src := effectiveAuthEngine(m.prefs); eng != "chromedp" || src != "default" {
			t.Fatalf("effectiveAuthEngine = (%q, %q), want (chromedp, default)", eng, src)
		}
		if got := authHelperEngineArgs(m.prefs); len(got) != 0 {
			t.Fatalf("invalid prefs.json auth_engine must not be forwarded as CLI arg: %v", got)
		}

		updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlL})
		m = updated.(Model)
		v := m.View()
		if strings.Contains(v, "bogus-engine") {
			t.Fatalf("Ctrl+L menu must never display invalid engine as active:\n%s", v)
		}
		if !strings.Contains(v, "Engine:         chromedp (default)") || !strings.Contains(v, "Invalid auth_engine in prefs.json ignored; using chromedp.") {
			t.Fatalf("Ctrl+L menu missing safe default or invalid-prefs notice:\n%s", v)
		}

		// File on disk must remain untouched until user explicitly chooses a valid engine.
		after, err := os.ReadFile(prefsFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != orig {
			t.Fatalf("opening TUI/Ctrl+L silently rewrote prefs.json:\n%s", string(after))
		}
	})

	t.Run("browser_and_engine_coherence_preserves_profiles_and_preferences", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", dir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
		t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

		// Create BOTH independent engine profiles.
		fakeChrome := makeFakeBrowserBin(t, "google-chrome-stable")
		makeValidChromedpProfile(t, dir, "chrome", fakeChrome)
		pwDir := filepath.Join(dir, "browser-session")
		if err := os.MkdirAll(pwDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pwDir, "cookies.sqlite"), []byte("pw"), 0o600); err != nil {
			t.Fatal(err)
		}

		// playwright + chrome -> Silent renewal must report Unknown (coherent with helper rejection).
		if got := evaluateSilentRenewalStatus(dir, Preferences{AuthEngine: "playwright", AuthBrowser: "chrome"}, false); got != SilentRenewalUnknown {
			t.Fatalf("playwright + chrome silent renewal = %q, want Unknown", got)
		}
		// chromedp + firefox -> Silent renewal must report Unknown (coherent with helper rejection).
		if got := evaluateSilentRenewalStatus(dir, Preferences{AuthEngine: "chromedp", AuthBrowser: "firefox"}, false); got != SilentRenewalUnknown {
			t.Fatalf("chromedp + firefox silent renewal = %q, want Unknown", got)
		}

		// Switching engine in Ctrl+L with incompatible auth_browser warns without deleting auth_browser or profiles.
		if err := os.WriteFile(filepath.Join(dir, "prefs.json"), []byte(`{"auth_engine":"playwright","auth_browser":"firefox"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		m := New(graph.NewClient(&auth.CredentialSet{}), "Alice", false)
		m.showAuthMenu = true
		m.authMenuCursor = 2 // Use chromedp
		updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = updated.(Model)
		if m.silentRenewalStatus != SilentRenewalUnknown {
			t.Fatalf("chromedp + persisted firefox silentRenewalStatus = %q, want Unknown", m.silentRenewalStatus)
		}
		if !strings.Contains(m.authStatusNotice, `browser "firefox" requires --engine playwright`) {
			t.Fatalf("authStatusNotice = %q, want browser incompatibility warning", m.authStatusNotice)
		}
		reloaded := loadPrefs()
		if reloaded.AuthBrowser != "firefox" {
			t.Fatalf("switching engine silently deleted auth_browser: %q", reloaded.AuthBrowser)
		}
		// Both independent profiles still exist intact on disk.
		if _, err := os.Stat(filepath.Join(dir, "sessions", "chromedp-chrome", "Default", "Cookies")); err != nil {
			t.Fatalf("chromedp profile lost: %v", err)
		}
		if _, err := os.Stat(filepath.Join(pwDir, "cookies.sqlite")); err != nil {
			t.Fatalf("playwright profile lost: %v", err)
		}
	})
}
