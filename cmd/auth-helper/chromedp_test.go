package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	playwright "github.com/mxschmitt/playwright-go"

	"github.com/agmonetti/lazyteams/internal/auth"
)

func makeTestJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	body, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	return hdr + "." + payload + ".sig"
}

func TestResolveAuthConfigPrecedence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
	t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
	t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

	// Default -> chromedp + auto
	cfg, err := resolveAuthConfig(nil, dir)
	if err != nil {
		t.Fatalf("default config: %v", err)
	}
	if cfg.Engine != engineChromedp || cfg.Browser != "auto" || cfg.EngineSource != "default" {
		t.Fatalf("default = %+v, want chromedp/auto/default", cfg)
	}

	// prefs.json overrides default
	if err := os.WriteFile(filepath.Join(dir, "prefs.json"), []byte(`{"auth_engine":"playwright","auth_browser":"firefox"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = resolveAuthConfig(nil, dir)
	if err != nil {
		t.Fatalf("prefs config: %v", err)
	}
	if cfg.Engine != enginePlaywright || cfg.Browser != "firefox" || cfg.EngineSource != "prefs" {
		t.Fatalf("prefs = %+v, want playwright/firefox/prefs", cfg)
	}

	// env overrides prefs.json
	t.Setenv("LAZYTEAMS_AUTH_ENGINE", "chromedp")
	t.Setenv("LAZYTEAMS_AUTH_BROWSER", "chrome")
	cfg, err = resolveAuthConfig(nil, dir)
	if err != nil {
		t.Fatalf("env config: %v", err)
	}
	if cfg.Engine != engineChromedp || cfg.Browser != "chrome" || cfg.EngineSource != "env" {
		t.Fatalf("env = %+v, want chromedp/chrome/env", cfg)
	}

	// CLI overrides env
	cfg, err = resolveAuthConfig([]string{"--engine=playwright", "--browser", "firefox"}, dir)
	if err != nil {
		t.Fatalf("cli config: %v", err)
	}
	if cfg.Engine != enginePlaywright || cfg.Browser != "firefox" || cfg.EngineSource != "cli" {
		t.Fatalf("cli = %+v, want playwright/firefox/cli", cfg)
	}

	// Invalid combinations rejected
	if _, err := resolveAuthConfig([]string{"--engine", "unknown"}, dir); err == nil {
		t.Fatal("expected error for unknown engine")
	}
	if _, err := resolveAuthConfig([]string{"--engine", "chromedp", "--browser", "firefox"}, dir); err == nil {
		t.Fatal("expected error for chromedp + firefox")
	}
}

func TestSelectChromiumBrowserFailsClosedWithoutSilentDownload(t *testing.T) {
	old := discoverChromiumBrowsersFn
	t.Cleanup(func() { discoverChromiumBrowsersFn = old })
	discoverChromiumBrowsersFn = func() []browserCandidate { return nil }

	_, err := selectChromiumBrowser(authConfig{Engine: engineChromedp, Browser: "auto"})
	if err == nil || !strings.Contains(err.Error(), "--engine playwright") {
		t.Fatalf("missing browser error = %v, want actionable fallback hint", err)
	}
}

func TestChromedpSessionIsolationAndMetaPinning(t *testing.T) {
	configDir := t.TempDir()
	sessDir, lockPath, metaPath := chromedpSessionPaths(configDir, "chrome")
	if !strings.HasPrefix(sessDir, filepath.Join(configDir, "sessions")) {
		t.Fatalf("sessionDir = %q, expected under sessions/", sessDir)
	}
	if filepath.Dir(lockPath) != filepath.Join(configDir, "sessions") {
		t.Fatalf("lockPath = %q, expected under sessions/", lockPath)
	}
	if err := verifyAndPinBrowserMeta(metaPath, "chrome", "/usr/bin/google-chrome-stable"); err != nil {
		t.Fatalf("verifyAndPinBrowserMeta: %v", err)
	}
	info, err := os.Stat(metaPath)
	if err != nil {
		t.Fatalf("stat meta: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("meta perms = %#o, want 0600", info.Mode().Perm())
	}
}

func TestDiscoverAccountIdentityAndGraphBinding(t *testing.T) {
	dir := t.TempDir()
	exp := time.Now().Add(time.Hour).Unix()
	webTok := makeTestJWT(t, map[string]any{
		"oid": "oid-1", "tid": "tid-1", "upn": "alice@contoso.test", "exp": exp,
	})
	spacesSame := makeTestJWT(t, map[string]any{
		"oid": "oid-1", "tid": "tid-1", "upn": "alice@contoso.test", "exp": exp,
	})
	spacesOther := makeTestJWT(t, map[string]any{
		"oid": "oid-2", "tid": "tid-1", "upn": "bob@contoso.test", "exp": exp,
	})

	id := discoverAccountIdentity(&tokens{webToken: webTok, spacesToken: spacesSame}, dir)
	if !id.Consistent || id.AccountHint != "alice@contoso.test" || id.OID != "oid-1" || id.TID != "tid-1" {
		t.Fatalf("consistent identity = %+v", id)
	}

	mismatch := discoverAccountIdentity(&tokens{webToken: webTok, spacesToken: spacesOther}, dir)
	if mismatch.Consistent {
		t.Fatalf("mismatched Teams JWTs must not be consistent: %+v", mismatch)
	}

	graphGood := auth.GraphCandidate{Token: makeTestJWT(t, map[string]any{"oid": "oid-1", "tid": "tid-1"})}
	if err := validateGraphIdentityBinding(graphGood, id); err != nil {
		t.Fatalf("matching Graph oid/tid rejected: %v", err)
	}

	graphBad := auth.GraphCandidate{Token: makeTestJWT(t, map[string]any{"oid": "oid-9", "tid": "tid-1"})}
	if err := validateGraphIdentityBinding(graphBad, id); !errors.Is(err, auth.ErrIncompatibleCredential) {
		t.Fatalf("mismatched Graph oid = %v, want ErrIncompatibleCredential", err)
	}
}

func TestChromedpRunFabricStaysClosed(t *testing.T) {
	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	dir := t.TempDir()
	t.Setenv("LAZYTEAMS_CONFIG_DIR", dir)
	os.Args = []string{"lazyteams-auth", "--engine", "chromedp", "--renew", "fabric"}

	if code := run(); code == 0 {
		t.Fatal("chromedp --renew fabric returned 0; Stage 7B must fail closed")
	}
	if _, err := os.Stat(filepath.Join(dir, "tokens.env")); !os.IsNotExist(err) {
		t.Fatal("chromedp --renew fabric wrote tokens.env")
	}
}

func TestChromedpListBrowsersExitsCleanly(t *testing.T) {
	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	t.Setenv("LAZYTEAMS_CONFIG_DIR", t.TempDir())
	os.Args = []string{"lazyteams-auth", "--list-browsers"}
	if code := run(); code != 0 {
		t.Fatalf("--list-browsers exit = %d, want 0", code)
	}
}

// TestChromedpOfflineLoopbackEndToEnd verifies the real chromedp engine with
// headless Chrome against a 100% local loopback fixture (zero external network):
// Worker Web/Notif tokens, Spaces token, HttpOnly cookie, cross-origin OOPIF
// EDU token + EDU_COOKIE, language-independent Graph popup selection, Fabric
// Stage 7B exclusion, JSONL event sequence, atomic tokens.env persistence, and
// zero stray browser PIDs after close.
func TestChromedpOfflineLoopbackEndToEnd(t *testing.T) {
	browser, err := selectChromiumBrowser(authConfig{Engine: engineChromedp, Browser: "auto"})
	if err != nil {
		t.Skipf("no Chromium browser available for loopback CDP test: %v", err)
	}

	exp := time.Now().Add(time.Hour).Unix()
	nbf := time.Now().Add(-time.Minute).Unix()
	webTok := makeTestJWT(t, map[string]any{
		"aud": "https://ic3.teams.office.com",
		"oid": "user-oid-1", "tid": "tenant-tid-1", "upn": "alice@contoso.test",
		"exp": exp, "nbf": nbf,
	})
	notifTok := makeTestJWT(t, map[string]any{
		"aud": "https://ic3.teams.office.com",
		"oid": "user-oid-1", "tid": "tenant-tid-1", "upn": "alice@contoso.test",
		"exp": exp, "nbf": nbf, "scope": "notif",
	})
	spacesTok := makeTestJWT(t, map[string]any{
		"aud": "https://api.spaces.skype.com",
		"oid": "user-oid-1", "tid": "tenant-tid-1", "upn": "alice@contoso.test",
		"exp": exp, "nbf": nbf,
	})
	eduTok := makeTestJWT(t, map[string]any{
		"aud": "api://" + eduAppIDPrefix,
		"oid": "user-oid-1", "tid": "tenant-tid-1",
		"exp": exp, "nbf": nbf,
	})
	graphTok := makeTestJWT(t, map[string]any{
		"aud":   "https://graph.microsoft.com",
		"appid": auth.GraphExplorerClientID,
		"oid":   "user-oid-1", "tid": "tenant-tid-1",
		"scp": "User.Read Team.ReadBasic.All Channel.ReadBasic.All Chat.ReadBasic",
		"exp": exp, "nbf": nbf,
	})
	fabricTok := makeTestJWT(t, map[string]any{
		"aud": "https://api.fabric.microsoft.com", "exp": exp,
	})

	// Secondary origin (localhost) for cross-origin OOPIF Assignments frame.
	var eduOrigin string
	eduMux := http.NewServeMux()
	eduMux.HandleFunc("/frame", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "edu_sess", Value: "edu-cookie-val", Path: "/", HttpOnly: true})
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><script>
			setTimeout(() => {
				fetch('/api/v1.0/edu/me/work', { headers: { 'Authorization': 'Bearer %s' } });
			}, 250);
		</script><div>Assignments OOPIF</div>`, eduTok)
	})
	eduMux.HandleFunc("/api/v1.0/edu/me/work", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+eduTok {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"value":[]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	eduSrv := httptest.NewServer(eduMux)
	defer eduSrv.Close()
	eduURL, _ := url.Parse(eduSrv.URL)
	eduOrigin = "http://localhost:" + eduURL.Port()

	// Primary origin (127.0.0.1) for Teams + Worker + Entra popup + Graph Explorer.
	mainMux := http.NewServeMux()
	mainMux.HandleFunc("/worker.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprintf(w, `setTimeout(() => {
			fetch('/api/chatsvc/amer/v1/users/ME/properties', { headers: { 'Authorization': 'Bearer %s' } });
			fetch('/api/chatsvc/amer/v1/users/ME/conversations/48:notifications/messages', { headers: { 'Authorization': 'Bearer %s' } });
			fetch('/api/spaces/list', { headers: { 'Authorization': 'Bearer %s' } });
			fetch('/api/mt/amer/beta/teams/fabric/amer/templates', { headers: { 'Authorization': 'Bearer %s' } });
		}, 250);`, webTok, notifTok, spacesTok, fabricTok)
	})
	mainMux.HandleFunc("/v2/", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "teams_httponly", Value: "secret-cookie", Path: "/", HttpOnly: true})
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html>
			<div role="navigation">
				<button data-tid="app-bar-edu-assignments" onclick="openEdu()">Assignments</button>
			</div>
			<div id="mount"></div>
			<script>
				new Worker('/worker.js');
				function openEdu() {
					const f = document.createElement('iframe');
					f.src = '%s/frame';
					document.getElementById('mount').appendChild(f);
				}
			</script>`, eduOrigin)
	})
	mainMux.HandleFunc("/api/chatsvc/amer/v1/users/ME/properties", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+webTok {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	mainMux.HandleFunc("/api/chatsvc/amer/v1/users/ME/conversations/48:notifications/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+notifTok {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	mainMux.HandleFunc("/api/spaces/list", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mainMux.HandleFunc("/api/mt/amer/beta/teams/fabric/amer/templates", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mainMux.HandleFunc("/en-us/graph/graph-explorer", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html>
			<button aria-label="Sign in to Graph Explorer" onclick="window.open('/login/popup','entra','width=500,height=600')">Sign in</button>
			<button aria-label="Run query" onclick="runQ()">Run query</button>
			<script>
				window.addEventListener('message', (e) => {
					if (e.data === 'signed_in') {
						const btn = document.querySelector('button[aria-label="Sign in to Graph Explorer"]');
						if (btn) btn.remove();
					}
				});
				function runQ() {
					fetch('/v1.0/me', { headers: { 'Authorization': 'Bearer %s' } });
				}
			</script>`, graphTok)
	})
	mainMux.HandleFunc("/login/popup", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		// Spanish "Conectado" card proves language-independent account selection!
		fmt.Fprint(w, `<!doctype html>
			<div role="button" onclick="window.opener.postMessage('signed_in','*'); window.close();">
				<div>alice@contoso.test</div>
				<div>Conectado</div>
			</div>`)
	})
	mainMux.HandleFunc("/v1.0/me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"user-oid-1"}`))
	})
	mainSrv := httptest.NewServer(mainMux)
	defer mainSrv.Close()
	mainURL, _ := url.Parse(mainSrv.URL)

	configDir := t.TempDir()
	t.Setenv("LAZYTEAMS_CONFIG_DIR", configDir)
	sessionDir := filepath.Join(configDir, "sessions", "chromedp-test")

	// Override persistGraphCandidate to normalize the loopback URLs onto the
	// official HTTPS Graph/Graph Explorer origin before delegating to the real
	// auth.PersistGraphCandidate validator + atomic writer.
	oldPersistGraph := persistGraphCandidate
	t.Cleanup(func() { persistGraphCandidate = oldPersistGraph })
	persistGraphCandidate = func(dir string, c auth.GraphCandidate) (*auth.CredentialSet, error) {
		c.RequestURL = "https://graph.microsoft.com/v1.0/me"
		c.PageURL = "https://developer.microsoft.com/en-us/graph/graph-explorer"
		return auth.PersistGraphCandidate(dir, c)
	}

	withBatchEvents(t)
	if err := emitEvent("started", "batch", "running", ""); err != nil {
		t.Fatal(err)
	}

	ep := cdpEndpoints{
		TeamsStartURL:      mainSrv.URL + "/v2/",
		TeamsSectionURL:    mainSrv.URL + "/v2/#/teams/",
		TeamsActivityURL:   mainSrv.URL + "/v2/",
		GraphExplorerURL:   mainSrv.URL + "/en-us/graph/graph-explorer",
		GraphHost:          mainURL.Hostname(),
		GraphExplorerHost:  mainURL.Hostname(),
		GraphExplorerPath:  "/graph/graph-explorer",
		AssignmentsHost:    "localhost",
		LoginOrigin:        mainSrv.URL + "/login",
		TeamsHost:          mainURL.Hostname(),
		WebCheckEP:         mainSrv.URL + "/api/chatsvc/amer/v1/users/ME/properties",
		NotifCheckEP:       mainSrv.URL + "/api/chatsvc/amer/v1/users/ME/conversations/48:notifications/messages",
		AssignmentsCheckEP: eduOrigin + "/api/v1.0/edu/me/work",
		AllowInsecureHTTP:  true,
	}

	sess, err := openCDPSession(context.Background(), cdpSessionOptions{
		ExecPath:    browser.Path,
		UserDataDir: sessionDir,
		Headless:    true,
	})
	if err != nil {
		t.Fatalf("openCDPSession: %v", err)
	}
	pid := sess.PID()
	captured := &tokens{browserVisible: false}
	mon, err := startCDPMonitor(sess.BrowserCtx, captured, ep)
	if err != nil {
		_ = sess.Close()
		t.Fatalf("startCDPMonitor: %v", err)
	}

	batchErr := cdpRunBatchJobs(&sess, &mon, browser.Path, sessionDir, "web,notif,edu,graph", captured, configDir, ep)
	mon.Stop()
	_ = sess.Close()

	// Verify clean process exit (zero stray Chrome PID).
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if pid <= 0 {
			break
		}
		if proc, findErr := os.FindProcess(pid); findErr == nil {
			if proc.Signal(syscall.Signal(0)) != nil {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pid > 0 {
		if proc, findErr := os.FindProcess(pid); findErr == nil && proc.Signal(syscall.Signal(0)) == nil {
			t.Fatalf("Chrome PID %d remained alive after Close()", pid)
		}
	}

	if batchErr != nil {
		t.Fatalf("cdpRunBatchJobs failed: %v", batchErr)
	}
	if code := finishBatch(batchErr, false); code != 0 {
		t.Fatalf("finishBatch = %d, want 0", code)
	}

	// Verify persisted tokens.env in isolated configDir.
	set, err := auth.LoadCredentialSet()
	if err != nil {
		t.Fatalf("LoadCredentialSet: %v", err)
	}
	if set.Web.Token != webTok || set.Notif.Token != notifTok || set.Spaces.Token != spacesTok || set.EDU.Token != eduTok || set.Graph.Token != graphTok {
		t.Fatalf("persisted tokens mismatch: web=%t notif=%t spaces=%t edu=%t graph=%t",
			set.Web.Token == webTok, set.Notif.Token == notifTok, set.Spaces.Token == spacesTok, set.EDU.Token == eduTok, set.Graph.Token == graphTok)
	}
	if set.Cookie.Token == "" {
		t.Fatal("expected TEAMS_COOKIE persisted")
	}
	if set.Fabric.Token != "" {
		t.Fatal("Fabric token must NEVER be captured or persisted (Stage 7B)")
	}

	// Verify JSONL event stream has started -> credential_ready(s) -> completed.
	events := decodeBatchEvents(t)
	if len(events) < 4 || events[0].Event != "started" || events[len(events)-1].Event != "completed" || events[len(events)-1].State != "completed" {
		t.Fatalf("unexpected JSONL stream: %+v", events)
	}
	seenReady := map[string]bool{}
	for _, ev := range events {
		if ev.Event == "credential_ready" {
			seenReady[ev.Provider] = true
		}
	}
	for _, want := range []string{"web", "notif", "edu", "graph"} {
		if !seenReady[want] {
			t.Fatalf("missing credential_ready event for %q in %+v", want, events)
		}
	}
	_ = bytes.Buffer{}
}

func TestChromedpHeadlessDetectsLoginRedirectAsInteractionRequired(t *testing.T) {
	browser, err := selectChromiumBrowser(authConfig{Engine: engineChromedp, Browser: "auto"})
	if err != nil {
		t.Skipf("no Chromium browser available: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v2/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/login/oauth2/authorize", http.StatusFound)
	})
	mux.HandleFunc("/login/oauth2/authorize", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<input type="password" placeholder="Password"><div>Verify your identity</div>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	sess, err := openCDPSession(context.Background(), cdpSessionOptions{
		ExecPath:    browser.Path,
		UserDataDir: filepath.Join(t.TempDir(), "sess"),
		Headless:    true,
	})
	if err != nil {
		t.Fatalf("openCDPSession: %v", err)
	}
	defer sess.Close()

	ep := cdpEndpoints{
		TeamsStartURL:     srv.URL + "/v2/",
		LoginOrigin:       srv.URL + "/login",
		TeamsHost:         u.Hostname(),
		AllowInsecureHTTP: true,
	}
	captured := &tokens{}
	mon, err := startCDPMonitor(sess.BrowserCtx, captured, ep)
	if err != nil {
		t.Fatal(err)
	}
	defer mon.Stop()

	err = cdpRenewWebNotif(sess, mon, captured, ep, true, 5*time.Second)
	if !errors.Is(err, errSessionInteractionRequired) {
		t.Fatalf("headless login redirect err = %v, want errSessionInteractionRequired", err)
	}
}

func TestChromedpGraphAccountAutoSelectMatrix(t *testing.T) {
	browser, err := selectChromiumBrowser(authConfig{Engine: engineChromedp, Browser: "auto"})
	if err != nil {
		t.Skipf("no Chromium browser available: %v", err)
	}

	cases := []struct {
		name        string
		hint        string
		delayedOpen bool
		popupHTML   string
		wantOutcome string
		wantReason  string
		wantMatches int
	}{
		{
			name: "spanish_popup_conectado",
			hint: "Alice@Contoso.Test",
			popupHTML: `<!doctype html><h1>Elige una cuenta</h1>
				<div role="button" onclick="window.opener.postMessage('signed_in','*'); window.close();">
					<div>alice@contoso.test</div><div>Conectado</div>
				</div>`,
			wantOutcome: "popup_account_selected",
			wantReason:  "popup_account_selected",
			wantMatches: 1,
		},
		{
			name: "english_popup_pick_an_account",
			hint: "alice@contoso.test",
			popupHTML: `<!doctype html><h1>Pick an account</h1>
				<button onclick="window.opener.postMessage('signed_in','*'); window.close();">
					<div>alice@contoso.test</div><div>Signed in</div>
				</button>`,
			wantOutcome: "popup_account_selected",
			wantReason:  "popup_account_selected",
			wantMatches: 1,
		},
		{
			name: "multiple_distinct_accounts_selects_unique_upn",
			hint: "alice@contoso.test",
			popupHTML: `<!doctype html><h1>Pick an account</h1>
				<div role="button" onclick="window.opener.postMessage('wrong_account','*'); window.close();">
					<div>other@contoso.test</div><div>Signed in</div>
				</div>
				<div role="button" onclick="window.opener.postMessage('signed_in','*'); window.close();">
					<div>alice@contoso.test</div><div>Conectado</div>
				</div>`,
			wantOutcome: "popup_account_selected",
			wantReason:  "popup_account_selected",
			wantMatches: 1,
		},
		{
			name: "multiple_duplicate_matches_fail_closed",
			hint: "alice@contoso.test",
			popupHTML: `<!doctype html><h1>Pick an account</h1>
				<button><div>alice@contoso.test</div><div>Signed in</div></button>
				<button><div>alice@contoso.test</div><div>Signed in</div></button>`,
			wantOutcome: "interaction_required",
			wantReason:  "account_ambiguous",
			wantMatches: 2,
		},
		{
			name: "zero_matching_accounts_fail_closed",
			hint: "alice@contoso.test",
			popupHTML: `<!doctype html><h1>Pick an account</h1>
				<button><div>someoneelse@contoso.test</div><div>Signed in</div></button>`,
			wantOutcome: "interaction_required",
			wantReason:  "account_not_found",
			wantMatches: 0,
		},
		{
			name:        "delayed_target_about_blank_then_late_dom",
			hint:        "alice@contoso.test",
			delayedOpen: true,
			popupHTML: `<!doctype html><h1>Pick an account</h1><div id="root"></div><script>
				setTimeout(() => {
					document.getElementById('root').innerHTML =
						'<div role="button" onclick="window.opener.postMessage(\'signed_in\',\'*\'); window.close();"><div>alice@contoso.test</div><div>Conectado</div></div>';
				}, 250);
			</script>`,
			wantOutcome: "popup_account_selected",
			wantReason:  "popup_account_selected",
			wantMatches: 1,
		},
		{
			name: "mfa_challenge_remains_interactive",
			hint: "alice@contoso.test",
			popupHTML: `<!doctype html><h1>Verify your identity</h1>
				<input type="text" name="otc" autocomplete="one-time-code">
				<button><div>alice@contoso.test</div><div>Signed in</div></button>`,
			wantOutcome: "interaction_required",
			wantReason:  "popup_challenge",
			wantMatches: 0,
		},
		{
			name:        "missing_account_hint_fails_closed",
			hint:        "",
			popupHTML:   `<!doctype html><div>unused</div>`,
			wantOutcome: "interaction_required",
			wantReason:  "account_hint_missing",
			wantMatches: 0,
		},
	}

	sess, err := openCDPSession(context.Background(), cdpSessionOptions{
		ExecPath:    browser.Path,
		UserDataDir: filepath.Join(t.TempDir(), "sess"),
		Headless:    true,
	})
	if err != nil {
		t.Fatalf("openCDPSession: %v", err)
	}
	defer sess.Close()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/en-us/graph/graph-explorer", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				if tc.delayedOpen {
					fmt.Fprint(w, `<!doctype html>
						<button id="signin" aria-label="Sign in to Graph Explorer" onclick="startSignIn()">Sign in</button>
						<button aria-label="Run query">Run query</button>
						<script>
							function startSignIn() {
								const btn = document.getElementById('signin');
								if (btn) btn.remove();
								const pop = window.open('about:blank', 'entra', 'width=500,height=600');
								setTimeout(() => { if (pop && !pop.closed) pop.location.href = '/login/popup'; }, 450);
							}
						</script>`)
					return
				}
				fmt.Fprint(w, `<!doctype html>
					<button aria-label="Sign in to Graph Explorer" style="display:none">Hidden</button>
					<button id="signin" aria-label="Sign in to Graph Explorer" onclick="window.open('/login/popup','entra','width=500,height=600')">Sign in</button>
					<button aria-label="Run query">Run query</button>
					<script>
						window.addEventListener('message', (e) => {
							if (e.data === 'signed_in') {
								const btn = document.getElementById('signin');
								if (btn) btn.remove();
							}
						});
					</script>`)
			})
			mux.HandleFunc("/login/popup", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(tc.popupHTML))
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			u, _ := url.Parse(srv.URL)

			ep := cdpEndpoints{
				GraphExplorerURL:  srv.URL + "/en-us/graph/graph-explorer",
				GraphHost:         u.Hostname(),
				GraphExplorerHost: u.Hostname(),
				GraphExplorerPath: "/graph/graph-explorer",
				LoginOrigin:       srv.URL + "/login",
				AllowInsecureHTTP: true,
			}
			captured := &tokens{}
			mon, err := startCDPMonitor(sess.BrowserCtx, captured, ep)
			if err != nil {
				t.Fatal(err)
			}
			defer mon.Stop()

			// Close any leftover popup from a prior fail-closed subtest.
			if infos, err := chromedp.Targets(sess.BrowserCtx); err == nil {
				for _, info := range infos {
					if info.Type == "page" && info.OpenerID != "" {
						pctx, pcancel := chromedp.NewContext(sess.BrowserCtx, chromedp.WithTargetID(info.TargetID))
						_ = chromedp.Cancel(pctx)
						pcancel()
					}
				}
			}

			mon.SetMainPageURL(ep.GraphExplorerURL)
			if err := chromedp.Do(sess.BrowserCtx, chromedp.Navigate(ep.GraphExplorerURL)); err != nil {
				t.Fatal(err)
			}

			timeout := 4 * time.Second
			if tc.wantOutcome == "popup_account_selected" {
				timeout = 8 * time.Second
			}
			outcome, diag := cdpTryGraphSignIn(sess.BrowserCtx, mon, captured, tc.hint, ep.LoginOrigin, timeout)
			if outcome != tc.wantOutcome {
				t.Fatalf("outcome = %q (diag=%+v), want %q", outcome, diag, tc.wantOutcome)
			}
			if diag.Reason != tc.wantReason {
				t.Fatalf("diag.Reason = %q, want %q (diag=%+v)", diag.Reason, tc.wantReason, diag)
			}
			if diag.Matches != tc.wantMatches {
				t.Fatalf("diag.Matches = %d, want %d (diag=%+v)", diag.Matches, tc.wantMatches, diag)
			}
		})
	}
}

func TestResolveAuthConfigValidationAndInvalidPrefsSafety(t *testing.T) {
	t.Run("rejects_playwright_with_chromium_browsers_and_invalid_cli_or_env", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
		t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

		for _, brw := range []string{"chrome", "chromium", "edge", "brave"} {
			if _, err := resolveAuthConfig([]string{"--engine", "playwright", "--browser", brw}, dir); err == nil || !strings.Contains(err.Error(), "--engine chromedp") {
				t.Fatalf("playwright + %s err = %v, want --engine chromedp error", brw, err)
			}
		}
		if _, err := resolveAuthConfig([]string{"--engine"}, dir); err == nil {
			t.Fatal("expected error for missing --engine value")
		}
		if _, err := resolveAuthConfig([]string{"--engine="}, dir); err == nil {
			t.Fatal("expected error for empty --engine=")
		}
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "bogus")
		if _, err := resolveAuthConfig(nil, dir); err == nil {
			t.Fatal("expected error for invalid LAZYTEAMS_AUTH_ENGINE")
		}
	})

	t.Run("invalid_prefs_engine_falls_back_to_chromedp_without_rewriting_file", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
		t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

		prefsPath := filepath.Join(dir, "prefs.json")
		orig := `{"auth_engine":"invalid-engine","auth_browser":"auto"}`
		if err := os.WriteFile(prefsPath, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}

		cfg, err := resolveAuthConfig(nil, dir)
		if err != nil {
			t.Fatalf("resolveAuthConfig with invalid prefs.json returned unexpected error: %v", err)
		}
		if cfg.Engine != engineChromedp || cfg.EngineSource != "default" {
			t.Fatalf("cfg = %+v, want chromedp/default", cfg)
		}
		after, err := os.ReadFile(prefsPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != orig {
			t.Fatalf("resolveAuthConfig modified prefs.json: got %q, want %q", string(after), orig)
		}
	})
}

func TestPlaywrightBrowsersPathCacheDetectionOffline(t *testing.T) {
	t.Run("custom_PLAYWRIGHT_BROWSERS_PATH_detects_firefox_and_ignores_default_when_empty", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("XDG_CACHE_HOME", "")

		// Put a firefox dir in the default cache so we verify custom path takes strict precedence.
		if err := os.MkdirAll(filepath.Join(home, ".cache", "ms-playwright", "firefox-1500"), 0o700); err != nil {
			t.Fatal(err)
		}

		// Custom empty directory -> must report false (respecting PLAYWRIGHT_BROWSERS_PATH).
		emptyCustom := t.TempDir()
		t.Setenv("PLAYWRIGHT_BROWSERS_PATH", emptyCustom)
		if playwrightFirefoxInstalled() {
			t.Fatal("empty PLAYWRIGHT_BROWSERS_PATH wrongly reported Firefox installed via default cache")
		}

		// Custom directory with only chromium -> must still report false for Firefox.
		if err := os.MkdirAll(filepath.Join(emptyCustom, "chromium-1200"), 0o700); err != nil {
			t.Fatal(err)
		}
		if playwrightFirefoxInstalled() {
			t.Fatal("chromium-only PLAYWRIGHT_BROWSERS_PATH wrongly reported Firefox installed")
		}

		// Custom directory with firefox-* -> must report true.
		if err := os.MkdirAll(filepath.Join(emptyCustom, "firefox-1532"), 0o700); err != nil {
			t.Fatal(err)
		}
		if !playwrightFirefoxInstalled() {
			t.Fatal("PLAYWRIGHT_BROWSERS_PATH with firefox-1532 reported false")
		}
	})

	t.Run("unset_PLAYWRIGHT_BROWSERS_PATH_uses_default_cache", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("XDG_CACHE_HOME", "")
		t.Setenv("PLAYWRIGHT_BROWSERS_PATH", "")

		if playwrightFirefoxInstalled() {
			t.Fatal("empty default cache reported Firefox installed")
		}
		if err := os.MkdirAll(filepath.Join(home, ".cache", "ms-playwright", "firefox-1532"), 0o700); err != nil {
			t.Fatal(err)
		}
		if !playwrightFirefoxInstalled() {
			t.Fatal("default cache with firefox-1532 reported false")
		}
	})

	t.Run("run_skips_browser_download_when_custom_PLAYWRIGHT_BROWSERS_PATH_has_firefox", func(t *testing.T) {
		customCache := t.TempDir()
		if err := os.MkdirAll(filepath.Join(customCache, "firefox-1532"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PLAYWRIGHT_BROWSERS_PATH", customCache)
		t.Setenv("LAZYTEAMS_CONFIG_DIR", t.TempDir())
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "")
		t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")

		oldArgs, oldInstall := os.Args, runPlaywrightInstall
		t.Cleanup(func() { os.Args, runPlaywrightInstall = oldArgs, oldInstall })

		var gotSkipBrowsers bool
		var gotBrowsers []string
		runPlaywrightInstall = func(opts ...*playwright.RunOptions) error {
			if len(opts) > 0 && opts[0] != nil {
				gotSkipBrowsers = opts[0].SkipInstallBrowsers
				gotBrowsers = append([]string(nil), opts[0].Browsers...)
			}
			return errors.New("stop offline before launching driver")
		}
		os.Args = []string{"lazyteams-auth", "--engine", "playwright"}
		if code := run(); code != 1 {
			t.Fatalf("run() exit = %d, want 1", code)
		}
		if !gotSkipBrowsers || len(gotBrowsers) != 0 {
			t.Fatalf("expected SkipInstallBrowsers=true and no browser download when cached, got skip=%v browsers=%v", gotSkipBrowsers, gotBrowsers)
		}
	})
}
