package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	playwright "github.com/mxschmitt/playwright-go"

	"github.com/agmonetti/lazyteams/internal/auth"
)

func unusedLocalPortURL(t *testing.T, path string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return "http://" + addr + path
}

func requireChromedpBrowser(t *testing.T) browserCandidate {
	t.Helper()
	browser, err := selectChromiumBrowser(authConfig{Engine: engineChromedp, Browser: "auto"})
	if err != nil {
		t.Skipf("no Chromium browser available: %v", err)
	}
	return browser
}

// Test 1 & Test 2: Chromedp Graph headless hitting a login screen or MFA prompt
// emits interaction_required and NEVER opens a visible browser window.
func TestFallbackChromedpGraphLoginAndMFANeverOpenVisibleBrowser(t *testing.T) {
	browser := requireChromedpBrowser(t)

	for _, tc := range []struct {
		name      string
		graphHTML string
		loginHTML string
		redirect  bool
	}{
		{
			name:     "login_screen_redirect",
			redirect: true,
			loginHTML: `<!doctype html><h1>Sign in</h1>
				<form><input type="email" name="loginfmt"><input type="password" name="passwd"></form>`,
		},
		{
			name: "mfa_challenge_page",
			graphHTML: `<!doctype html><h1>Verify your identity</h1>
				<p>More information required — enter code</p>
				<input type="text" name="otc" autocomplete="one-time-code">`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withBatchEvents(t)
			oldOpen := openCDPSessionFn
			t.Cleanup(func() { openCDPSessionFn = oldOpen })

			var visibleOpens atomic.Int32
			openCDPSessionFn = func(parent context.Context, opts cdpSessionOptions) (*cdpSession, error) {
				if !opts.Headless {
					visibleOpens.Add(1)
					return nil, errors.New("unexpected visible browser launch during headless fallback")
				}
				return openCDPSession(parent, opts)
			}

			mux := http.NewServeMux()
			mux.HandleFunc("/en-us/graph/graph-explorer", func(w http.ResponseWriter, r *http.Request) {
				if tc.redirect {
					http.Redirect(w, r, "/login/oauth2/authorize", http.StatusFound)
					return
				}
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, tc.graphHTML)
			})
			mux.HandleFunc("/login/oauth2/authorize", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, tc.loginHTML)
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			u, _ := url.Parse(srv.URL)

			sessDir := filepath.Join(t.TempDir(), "sess")
			sess, err := openCDPSession(context.Background(), cdpSessionOptions{
				ExecPath:    browser.Path,
				UserDataDir: sessDir,
				Headless:    true,
			})
			if err != nil {
				t.Fatalf("openCDPSession: %v", err)
			}
			defer func() {
				if sess != nil {
					_ = sess.Close()
				}
			}()

			ep := cdpEndpoints{
				GraphExplorerURL:  srv.URL + "/en-us/graph/graph-explorer",
				GraphHost:         u.Hostname(),
				GraphExplorerHost: u.Hostname(),
				GraphExplorerPath: "/graph/graph-explorer",
				LoginOrigin:       srv.URL + "/login",
				AllowInsecureHTTP: true,
			}
			captured := &tokens{browserVisible: false, headlessOnly: true}
			mon, err := startCDPMonitor(sess.BrowserCtx, captured, ep)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if mon != nil {
					mon.Stop()
				}
			}()

			err = cdpRunBatchJobs(&sess, &mon, browser.Path, sessDir, "graph", captured, t.TempDir(), ep)
			if !errors.Is(err, errGraphInteractionRequired) {
				t.Fatalf("cdpRunBatchJobs err = %v, want errGraphInteractionRequired", err)
			}
			if visibleOpens.Load() != 0 {
				t.Fatalf("visible browser opened %d times, want 0", visibleOpens.Load())
			}
			if code := finishBatch(err, false); code != 1 {
				t.Fatalf("finishBatch exit code = %d, want 1", code)
			}
			events := decodeBatchEvents(t)
			assertBatchEvents(t, events, []auth.AuthEvent{
				{Version: auth.EventVersion, BatchID: "batch", Provider: "graph", Generation: 1, Event: "interaction_required", State: "interaction_required", ErrorCode: "interaction_required"},
				{Version: auth.EventVersion, BatchID: "batch", Provider: "batch", Generation: 1, Event: "completed", State: "partial_failure", ErrorCode: "acquisition_failed"},
			})
		})
	}
}

// Test 3: Web, Notif, and EDU requiring authentication emit interaction_required
// for every affected provider without opening a visible window.
func TestFallbackChromedpWebNotifEduAuthRequiredEmitsInteraction(t *testing.T) {
	browser := requireChromedpBrowser(t)

	withBatchEvents(t)
	oldOpen := openCDPSessionFn
	t.Cleanup(func() { openCDPSessionFn = oldOpen })

	var visibleOpens atomic.Int32
	openCDPSessionFn = func(parent context.Context, opts cdpSessionOptions) (*cdpSession, error) {
		if !opts.Headless {
			visibleOpens.Add(1)
			return nil, errors.New("unexpected visible browser launch")
		}
		return openCDPSession(parent, opts)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v2/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/login/oauth2/authorize", http.StatusFound)
	})
	mux.HandleFunc("/login/oauth2/authorize", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><h1>Sign in</h1><input type="password" name="passwd">`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	sessDir := filepath.Join(t.TempDir(), "sess")
	sess, err := openCDPSession(context.Background(), cdpSessionOptions{
		ExecPath:    browser.Path,
		UserDataDir: sessDir,
		Headless:    true,
	})
	if err != nil {
		t.Fatalf("openCDPSession: %v", err)
	}
	defer sess.Close()

	ep := cdpEndpoints{
		TeamsStartURL:     srv.URL + "/v2/",
		TeamsActivityURL:  srv.URL + "/v2/",
		LoginOrigin:       srv.URL + "/login",
		TeamsHost:         u.Hostname(),
		AllowInsecureHTTP: true,
	}
	captured := &tokens{browserVisible: false, headlessOnly: true, eduValidationRequired: true}
	mon, err := startCDPMonitor(sess.BrowserCtx, captured, ep)
	if err != nil {
		t.Fatal(err)
	}
	defer mon.Stop()

	err = cdpRunBatchJobs(&sess, &mon, browser.Path, sessDir, "web,notif,edu", captured, t.TempDir(), ep)
	if !errors.Is(err, errSessionInteractionRequired) {
		t.Fatalf("cdpRunBatchJobs err = %v, want errSessionInteractionRequired", err)
	}
	if visibleOpens.Load() != 0 {
		t.Fatalf("visible browser opened %d times, want 0", visibleOpens.Load())
	}
	if code := finishBatch(err, false); code != 1 {
		t.Fatalf("finishBatch exit code = %d, want 1", code)
	}
	assertBatchEvents(t, decodeBatchEvents(t), []auth.AuthEvent{
		{Version: auth.EventVersion, BatchID: "batch", Provider: "web", Generation: 1, Event: "interaction_required", State: "interaction_required", ErrorCode: "interaction_required"},
		{Version: auth.EventVersion, BatchID: "batch", Provider: "notif", Generation: 1, Event: "interaction_required", State: "interaction_required", ErrorCode: "interaction_required"},
		{Version: auth.EventVersion, BatchID: "batch", Provider: "edu", Generation: 1, Event: "interaction_required", State: "interaction_required", ErrorCode: "interaction_required"},
		{Version: auth.EventVersion, BatchID: "batch", Provider: "batch", Generation: 1, Event: "completed", State: "partial_failure", ErrorCode: "interaction_required"},
	})
}

// Test 7 (helper side): Temporary network errors emit provider_failed with
// network_unavailable and NEVER emit interaction_required or open a visible browser.
func TestFallbackChromedpTemporaryNetworkErrorNeverRequestsLogin(t *testing.T) {
	browser := requireChromedpBrowser(t)

	withBatchEvents(t)
	oldOpen := openCDPSessionFn
	t.Cleanup(func() { openCDPSessionFn = oldOpen })
	var visibleOpens atomic.Int32
	openCDPSessionFn = func(parent context.Context, opts cdpSessionOptions) (*cdpSession, error) {
		if !opts.Headless {
			visibleOpens.Add(1)
			return nil, errors.New("unexpected visible browser launch on network error")
		}
		return openCDPSession(parent, opts)
	}

	deadBase := unusedLocalPortURL(t, "")
	sessDir := filepath.Join(t.TempDir(), "sess")
	sess, err := openCDPSession(context.Background(), cdpSessionOptions{
		ExecPath:    browser.Path,
		UserDataDir: sessDir,
		Headless:    true,
	})
	if err != nil {
		t.Fatalf("openCDPSession: %v", err)
	}
	defer sess.Close()

	ep := cdpEndpoints{
		TeamsStartURL:     deadBase + "/v2/",
		TeamsActivityURL:  deadBase + "/v2/",
		GraphExplorerURL:  deadBase + "/en-us/graph/graph-explorer",
		LoginOrigin:       "https://login.microsoftonline.com",
		TeamsHost:         "unreachable.invalid",
		AllowInsecureHTTP: true,
	}
	captured := &tokens{browserVisible: false, headlessOnly: true, eduValidationRequired: true}
	mon, err := startCDPMonitor(sess.BrowserCtx, captured, ep)
	if err != nil {
		t.Fatal(err)
	}
	defer mon.Stop()

	err = cdpRunBatchJobs(&sess, &mon, browser.Path, sessDir, "web,notif,edu,graph", captured, t.TempDir(), ep)
	if !errors.Is(err, errGraphNetwork) {
		t.Fatalf("network error batch err = %v, want errGraphNetwork", err)
	}
	if visibleOpens.Load() != 0 {
		t.Fatalf("visible browser opened %d times on network error, want 0", visibleOpens.Load())
	}
	_ = finishBatch(err, false)
	events := decodeBatchEvents(t)
	for _, ev := range events {
		if ev.Event == "interaction_required" {
			t.Fatalf("temporary network error emitted interaction_required: %+v", ev)
		}
	}
	assertBatchEvents(t, events, []auth.AuthEvent{
		{Version: auth.EventVersion, BatchID: "batch", Provider: "web", Generation: 1, Event: "provider_failed", State: "unknown", ErrorCode: "network_unavailable"},
		{Version: auth.EventVersion, BatchID: "batch", Provider: "notif", Generation: 1, Event: "provider_failed", State: "unknown", ErrorCode: "network_unavailable"},
		{Version: auth.EventVersion, BatchID: "batch", Provider: "edu", Generation: 1, Event: "provider_failed", State: "unknown", ErrorCode: "network_unavailable"},
		{Version: auth.EventVersion, BatchID: "batch", Provider: "graph", Generation: 1, Event: "provider_failed", State: "unknown", ErrorCode: "network_unavailable"},
		{Version: auth.EventVersion, BatchID: "batch", Provider: "batch", Generation: 1, Event: "completed", State: "partial_failure", ErrorCode: "network_unavailable"},
	})
}

// Test 8 (helper side): Normal headless silent renewal continues to work
// automatically across web, notif, edu, and graph without opening a visible window.
func TestFallbackChromedpNormalSilentRenewalWorksHeadless(t *testing.T) {
	browser := requireChromedpBrowser(t)

	withBatchEvents(t)
	oldPersistGraph := persistGraphCandidate
	oldPersistBatch := persistBatchTokenValues
	oldOpen := openCDPSessionFn
	t.Cleanup(func() {
		persistGraphCandidate = oldPersistGraph
		persistBatchTokenValues = oldPersistBatch
		openCDPSessionFn = oldOpen
	})

	var visibleOpens atomic.Int32
	openCDPSessionFn = func(parent context.Context, opts cdpSessionOptions) (*cdpSession, error) {
		if !opts.Headless {
			visibleOpens.Add(1)
			return nil, errors.New("unexpected visible browser during normal silent renewal")
		}
		return openCDPSession(parent, opts)
	}

	exp := time.Now().Add(time.Hour).Unix()
	nbf := time.Now().Add(-time.Minute).Unix()
	webJWT := makeTestJWT(t, map[string]any{"aud": "https://ic3.teams.office.com", "upn": "alice@contoso.test", "oid": "oid-1", "tid": "tid-1", "exp": exp, "nbf": nbf})
	eduJWT := makeTestJWT(t, map[string]any{"aud": "api://" + eduAppIDPrefix, "oid": "oid-1", "tid": "tid-1", "exp": exp, "nbf": nbf})
	graphJWT := makeTestJWT(t, map[string]any{
		"aud":   "https://graph.microsoft.com",
		"appid": auth.GraphExplorerClientID,
		"scp":   "User.Read Chat.ReadBasic Files.Read Team.ReadBasic.All Channel.ReadBasic.All",
		"upn":   "alice@contoso.test",
		"oid":   "oid-1",
		"tid":   "tid-1",
		"exp":   exp,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("/v2/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html>
			<nav role="navigation">
				<button data-tid="app-bar-edu-assignments" onclick="triggerEdu()">Assignments</button>
			</nav>
			<script>
				fetch("/api/chatsvc/amer/v1/users/ME/properties", {headers: {"Authorization": "Bearer %s"}});
				fetch("/api/chatsvc/amer/v1/users/ME/conversations/48:notifications/messages", {headers: {"Authorization": "Bearer %s"}});
				function triggerEdu() {
					fetch("/api/v1.0/edu/me/work?$top=1", {headers: {"Authorization": "Bearer %s"}});
				}
			</script>`, webJWT, webJWT, eduJWT)
	})
	mux.HandleFunc("/api/chatsvc/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{}`)
	})
	mux.HandleFunc("/api/v1.0/edu/me/work", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"value":[]}`)
	})
	mux.HandleFunc("/en-us/graph/graph-explorer", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html>
			<button aria-label="Run query" onclick="fetch('/v1.0/me',{headers:{'Authorization':'Bearer %s'}})">Run query</button>`, graphJWT)
	})
	mux.HandleFunc("/v1.0/me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"displayName":"Alice"}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	configDir := t.TempDir()
	var gen uint64 = 1
	persistBatchTokenValues = func(dir string, values auth.TokenValues) (*auth.CredentialSet, error) {
		gen++
		return &auth.CredentialSet{Generation: gen}, nil
	}
	persistGraphCandidate = func(dir string, candidate auth.GraphCandidate) (*auth.CredentialSet, error) {
		gen++
		return &auth.CredentialSet{Generation: gen, Graph: auth.Credential{Token: candidate.Token}}, nil
	}

	sessDir := filepath.Join(t.TempDir(), "sess")
	sess, err := openCDPSession(context.Background(), cdpSessionOptions{
		ExecPath:    browser.Path,
		UserDataDir: sessDir,
		Headless:    true,
	})
	if err != nil {
		t.Fatalf("openCDPSession: %v", err)
	}
	defer sess.Close()

	ep := cdpEndpoints{
		TeamsStartURL:      srv.URL + "/v2/",
		TeamsSectionURL:    "",
		TeamsActivityURL:   srv.URL + "/v2/",
		GraphExplorerURL:   srv.URL + "/en-us/graph/graph-explorer",
		GraphHost:          u.Hostname(),
		GraphExplorerHost:  u.Hostname(),
		GraphExplorerPath:  "/graph/graph-explorer",
		AssignmentsHost:    u.Hostname(),
		LoginOrigin:        srv.URL + "/login",
		TeamsHost:          u.Hostname(),
		WebCheckEP:         srv.URL + "/api/chatsvc/amer/v1/users/ME/properties",
		NotifCheckEP:       srv.URL + "/api/chatsvc/amer/v1/users/ME/conversations/48:notifications/messages",
		AssignmentsCheckEP: srv.URL + "/api/v1.0/edu/me/work?$top=1",
		AllowInsecureHTTP:  true,
	}
	captured := &tokens{browserVisible: false, headlessOnly: true, eduValidationRequired: true}
	mon, err := startCDPMonitor(sess.BrowserCtx, captured, ep)
	if err != nil {
		t.Fatal(err)
	}
	defer mon.Stop()

	err = cdpRunBatchJobs(&sess, &mon, browser.Path, sessDir, "web,notif,edu,graph", captured, configDir, ep)
	if err != nil {
		t.Fatalf("normal silent renewal failed: %v", err)
	}
	if visibleOpens.Load() != 0 {
		t.Fatalf("normal silent renewal opened visible browser %d times", visibleOpens.Load())
	}
	if code := finishBatch(nil, false); code != 0 {
		t.Fatalf("finishBatch exit = %d, want 0", code)
	}
	gotReady := map[string]bool{}
	for _, ev := range decodeBatchEvents(t) {
		if ev.Event == "interaction_required" || ev.Event == "provider_failed" {
			t.Fatalf("unexpected failure event during normal silent renewal: %+v", ev)
		}
		if ev.Event == "credential_ready" {
			gotReady[ev.Provider] = true
		}
	}
	for _, p := range []string{"web", "notif", "edu", "graph"} {
		if !gotReady[p] {
			t.Fatalf("provider %q did not publish credential_ready (got=%v)", p, gotReady)
		}
	}
}

// Test 9 (helper side): runGraphLifecycle with nil visible callback stops
// immediately after emitting interaction_required (no loop) and respects cancellation.
func TestFallbackGraphLifecycleHeadlessOnlyStopsWithoutLoopOrVisible(t *testing.T) {
	headlessCalls, interactionCalls := 0, 0
	err := runGraphLifecycle(
		time.Second,
		func() (string, error) { headlessCalls++; return "interaction_required", nil },
		nil,
		func() error { t.Fatal("persist must not be called"); return nil },
		func() error { interactionCalls++; return nil },
		func() bool { return false },
	)
	if !errors.Is(err, errGraphInteractionRequired) {
		t.Fatalf("err = %v, want errGraphInteractionRequired", err)
	}
	if headlessCalls != 1 || interactionCalls != 1 {
		t.Fatalf("calls = headless:%d interaction:%d, want 1/1", headlessCalls, interactionCalls)
	}

	// Cancellation halts before any attempt.
	headlessCalls = 0
	err = runGraphLifecycle(
		time.Second,
		func() (string, error) { headlessCalls++; return "ready", nil },
		nil,
		func() error { return nil },
		func() error { return nil },
		func() bool { return true },
	)
	if !errors.Is(err, errGraphCancelled) || headlessCalls != 0 {
		t.Fatalf("cancelled lifecycle = (%v, %d), want (errGraphCancelled, 0)", err, headlessCalls)
	}
}

// Test 5 (helper side) & Test 10: Playwright opt-in follows the exact same
// controlled fallback contract (headless stays headless on login/MFA/Web/Notif/EDU,
// network errors report network_unavailable, and explicit --show opens visible).
type fallbackStubPage struct {
	playwright.Page
	url      string
	gotoErr  error
	bodyText string
}

func (p *fallbackStubPage) URL() string { return p.url }
func (p *fallbackStubPage) Goto(string, ...playwright.PageGotoOptions) (playwright.Response, error) {
	return nil, p.gotoErr
}
func (p *fallbackStubPage) Evaluate(string, ...interface{}) (interface{}, error) {
	return p.bodyText, nil
}
func (p *fallbackStubPage) On(string, interface{}) {}
func (p *fallbackStubPage) IsClosed() bool         { return false }

func TestFallbackPlaywrightOptInMatchesControlledFallbackContract(t *testing.T) {
	t.Run("graph_headless_mfa_never_opens_visible", func(t *testing.T) {
		oldArgs := os.Args
		oldSetup, oldInstall, oldPlaywrightRun := runSetupHook, runPlaywrightInstall, runPlaywrightRun
		oldOpen, oldPages, oldNewPage := runOpenPersistentContext, runContextPages, runContextNewPage
		oldViewport, oldOnClose, oldRegister, oldClose := runPageSetViewport, runContextOnClose, runRegisterInterceptor, runCloseContext
		oldCapture, oldOutcome := runBatchGraphCapture, runBatchGraphOutcome
		oldEventMode, oldWriter, oldTerminal, oldWriteErr, oldGen := eventMode, eventWriter, eventTerminal, eventWriteErr, eventGeneration
		t.Cleanup(func() {
			os.Args = oldArgs
			runSetupHook, runPlaywrightInstall, runPlaywrightRun = oldSetup, oldInstall, oldPlaywrightRun
			runOpenPersistentContext, runContextPages, runContextNewPage = oldOpen, oldPages, oldNewPage
			runPageSetViewport, runContextOnClose, runRegisterInterceptor, runCloseContext = oldViewport, oldOnClose, oldRegister, oldClose
			runBatchGraphCapture, runBatchGraphOutcome = oldCapture, oldOutcome
			eventMode, eventWriter, eventTerminal, eventWriteErr, eventGeneration = oldEventMode, oldWriter, oldTerminal, oldWriteErr, oldGen
		})
		t.Setenv("LAZYTEAMS_CONFIG_DIR", t.TempDir())
		var out bytes.Buffer
		var openedHeadless []bool
		runSetupHook = func() {}
		runPlaywrightInstall = func(...*playwright.RunOptions) error { return nil }
		runPlaywrightRun = func(...*playwright.RunOptions) (*playwright.Playwright, error) { return nil, nil }
		runOpenPersistentContext = func(_ *playwright.Playwright, _ string, headless bool) (playwright.BrowserContext, error) {
			openedHeadless = append(openedHeadless, headless)
			return &fakeBrowserContext{id: "pw-headless"}, nil
		}
		runContextPages = func(playwright.BrowserContext) []playwright.Page { return nil }
		runContextNewPage = func(playwright.BrowserContext) (playwright.Page, error) {
			return &fallbackStubPage{url: "https://login.microsoftonline.com/common"}, nil
		}
		runPageSetViewport = func(playwright.Page, int, int) error { return nil }
		runContextOnClose = func(playwright.BrowserContext, func()) {}
		runRegisterInterceptor = func(playwright.BrowserContext, *tokens) {}
		runCloseContext = func(playwright.BrowserContext) error { return nil }
		runBatchGraphCapture = func(playwright.Page, *tokens, bool) error { return errGraphInteractionRequired }
		runBatchGraphOutcome = func(playwright.Page, *tokens, time.Duration) string { return "interaction_required" }

		eventMode, eventWriter = true, &out
		eventTerminal, eventWriteErr, eventGeneration = false, nil, 0
		eventStarted = time.Now()
		os.Args = []string{"lazyteams-auth", "--engine", "playwright", "--events", "--renew-batch", "graph", "--headless"}

		if code := run(); code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		if len(openedHeadless) != 1 || !openedHeadless[0] {
			t.Fatalf("openedHeadless = %v, want [true] (must never open visible)", openedHeadless)
		}
		got := out.String()
		if !strings.Contains(got, `"event":"interaction_required"`) || !strings.Contains(got, `"provider":"graph"`) {
			t.Fatalf("missing interaction_required for graph: %s", got)
		}
	})

	t.Run("web_notif_edu_first_run_stays_headless_and_emits_interaction", func(t *testing.T) {
		oldArgs := os.Args
		oldSetup, oldInstall, oldPlaywrightRun := runSetupHook, runPlaywrightInstall, runPlaywrightRun
		oldOpen, oldPages, oldNewPage := runOpenPersistentContext, runContextPages, runContextNewPage
		oldViewport, oldOnClose, oldRegister, oldClose := runPageSetViewport, runContextOnClose, runRegisterInterceptor, runCloseContext
		oldEventMode, oldWriter, oldTerminal, oldWriteErr, oldGen := eventMode, eventWriter, eventTerminal, eventWriteErr, eventGeneration
		t.Cleanup(func() {
			os.Args = oldArgs
			runSetupHook, runPlaywrightInstall, runPlaywrightRun = oldSetup, oldInstall, oldPlaywrightRun
			runOpenPersistentContext, runContextPages, runContextNewPage = oldOpen, oldPages, oldNewPage
			runPageSetViewport, runContextOnClose, runRegisterInterceptor, runCloseContext = oldViewport, oldOnClose, oldRegister, oldClose
			eventMode, eventWriter, eventTerminal, eventWriteErr, eventGeneration = oldEventMode, oldWriter, oldTerminal, oldWriteErr, oldGen
		})
		// Fresh empty config dir (firstRun == true, no browser-session)
		t.Setenv("LAZYTEAMS_CONFIG_DIR", t.TempDir())
		var out bytes.Buffer
		var openedHeadless []bool
		loginPage := &fallbackStubPage{url: "https://login.microsoftonline.com/oauth2/authorize"}
		runSetupHook = func() {}
		runPlaywrightInstall = func(...*playwright.RunOptions) error { return nil }
		runPlaywrightRun = func(...*playwright.RunOptions) (*playwright.Playwright, error) { return nil, nil }
		runOpenPersistentContext = func(_ *playwright.Playwright, _ string, headless bool) (playwright.BrowserContext, error) {
			openedHeadless = append(openedHeadless, headless)
			return &fakeBrowserContext{id: "pw-headless"}, nil
		}
		runContextPages = func(playwright.BrowserContext) []playwright.Page { return []playwright.Page{loginPage} }
		runContextNewPage = func(playwright.BrowserContext) (playwright.Page, error) { return loginPage, nil }
		runPageSetViewport = func(playwright.Page, int, int) error { return nil }
		runContextOnClose = func(playwright.BrowserContext, func()) {}
		runRegisterInterceptor = func(playwright.BrowserContext, *tokens) {}
		runCloseContext = func(playwright.BrowserContext) error { return nil }

		eventMode, eventWriter = true, &out
		eventTerminal, eventWriteErr, eventGeneration = false, nil, 0
		eventStarted = time.Now()
		os.Args = []string{"lazyteams-auth", "--engine", "playwright", "--events", "--renew-batch", "web,notif,edu"}

		if code := run(); code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		if len(openedHeadless) != 1 || !openedHeadless[0] {
			t.Fatalf("firstRun batch openedHeadless = %v, want [true]", openedHeadless)
		}
		got := out.String()
		for _, provider := range []string{"web", "notif", "edu"} {
			want := fmt.Sprintf(`"event":"interaction_required"`)
			if !strings.Contains(got, want) || !strings.Contains(got, fmt.Sprintf(`"provider":"%s"`, provider)) {
				t.Fatalf("missing interaction_required for %s in:\n%s", provider, got)
			}
		}
		if strings.Contains(got, "lazyteams-auth --renew edu --show") {
			t.Fatalf("legacy CLI hint leaked into Playwright EDU output:\n%s", got)
		}
	})

	t.Run("playwright_network_error_emits_network_unavailable_not_login", func(t *testing.T) {
		withBatchEvents(t)
		netPage := &fallbackStubPage{url: "about:neterror", gotoErr: errors.New("net::ERR_INTERNET_DISCONNECTED")}
		err := renewWebNotif(netPage, nil, &tokens{browserVisible: false, headlessOnly: true})
		if !errors.Is(err, errGraphNetwork) {
			t.Fatalf("renewWebNotif network err = %v, want errGraphNetwork", err)
		}
		err = renewEdu(netPage, nil, &tokens{browserVisible: false, headlessOnly: true}, false)
		if !errors.Is(err, errGraphNetwork) {
			t.Fatalf("renewEdu network err = %v, want errGraphNetwork", err)
		}
		if got := batchErrorCode(err); got != "network_unavailable" {
			t.Fatalf("batchErrorCode(network) = %q, want network_unavailable", got)
		}
	})

	t.Run("playwright_explicit_show_opens_visible_browser", func(t *testing.T) {
		oldArgs := os.Args
		oldSetup, oldInstall, oldPlaywrightRun := runSetupHook, runPlaywrightInstall, runPlaywrightRun
		oldOpen, oldPages, oldNewPage := runOpenPersistentContext, runContextPages, runContextNewPage
		oldViewport, oldOnClose, oldRegister, oldClose := runPageSetViewport, runContextOnClose, runRegisterInterceptor, runCloseContext
		oldCapture, oldVisibleOutcome, oldPersist := runBatchGraphCapture, runBatchVisibleGraphOutcome, persistGraphCandidate
		oldEventMode, oldWriter, oldTerminal, oldWriteErr, oldGen := eventMode, eventWriter, eventTerminal, eventWriteErr, eventGeneration
		t.Cleanup(func() {
			os.Args = oldArgs
			runSetupHook, runPlaywrightInstall, runPlaywrightRun = oldSetup, oldInstall, oldPlaywrightRun
			runOpenPersistentContext, runContextPages, runContextNewPage = oldOpen, oldPages, oldNewPage
			runPageSetViewport, runContextOnClose, runRegisterInterceptor, runCloseContext = oldViewport, oldOnClose, oldRegister, oldClose
			runBatchGraphCapture, runBatchVisibleGraphOutcome, persistGraphCandidate = oldCapture, oldVisibleOutcome, oldPersist
			eventMode, eventWriter, eventTerminal, eventWriteErr, eventGeneration = oldEventMode, oldWriter, oldTerminal, oldWriteErr, oldGen
		})
		t.Setenv("LAZYTEAMS_CONFIG_DIR", t.TempDir())
		var out bytes.Buffer
		var openedHeadless []bool
		runSetupHook = func() {}
		runPlaywrightInstall = func(...*playwright.RunOptions) error { return nil }
		runPlaywrightRun = func(...*playwright.RunOptions) (*playwright.Playwright, error) { return nil, nil }
		runOpenPersistentContext = func(_ *playwright.Playwright, _ string, headless bool) (playwright.BrowserContext, error) {
			openedHeadless = append(openedHeadless, headless)
			return &fakeBrowserContext{id: "pw-visible"}, nil
		}
		runContextPages = func(playwright.BrowserContext) []playwright.Page { return nil }
		runContextNewPage = func(playwright.BrowserContext) (playwright.Page, error) {
			return &fallbackStubPage{url: "https://developer.microsoft.com/en-us/graph/graph-explorer"}, nil
		}
		runPageSetViewport = func(playwright.Page, int, int) error { return nil }
		runContextOnClose = func(playwright.BrowserContext, func()) {}
		runRegisterInterceptor = func(playwright.BrowserContext, *tokens) {}
		runCloseContext = func(playwright.BrowserContext) error { return nil }
		runBatchGraphCapture = func(_ playwright.Page, _ *tokens, autoClick bool) error {
			if autoClick {
				t.Fatal("--show run used autoClick=true")
			}
			return nil
		}
		runBatchVisibleGraphOutcome = func(_ playwright.Page, captured *tokens, _ time.Duration) string {
			captureGraphCandidate(captured, "recovered-graph", "https://graph.microsoft.com/v1.0/me", "https://developer.microsoft.com/en-us/graph/graph-explorer")
			return "ready"
		}
		persistGraphCandidate = func(string, auth.GraphCandidate) (*auth.CredentialSet, error) {
			return &auth.CredentialSet{Generation: 9}, nil
		}

		eventMode, eventWriter = true, &out
		eventTerminal, eventWriteErr, eventGeneration = false, nil, 0
		eventStarted = time.Now()
		os.Args = []string{"lazyteams-auth", "--engine", "playwright", "--events", "--renew-batch", "graph", "--show"}

		if code := run(); code != 0 {
			t.Fatalf("--show exit = %d, want 0 (out=%s)", code, out.String())
		}
		if len(openedHeadless) != 1 || openedHeadless[0] {
			t.Fatalf("--show openedHeadless = %v, want [false] (visible browser)", openedHeadless)
		}
	})
}
