package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"github.com/agmonetti/lazyteams/internal/auth"
)

const eduAppIDPrefix = "8f348934-64be-4bb2-bc16-c54c96789f43"

var errSessionInteractionRequired = errors.New("interactive login required")

// cdpEndpoints holds the Microsoft URLs used by the chromedp engine. Tests
// override this struct to run full end-to-end CDP suites against httptest.Server.
type cdpEndpoints struct {
	TeamsStartURL      string
	TeamsSectionURL    string
	TeamsActivityURL   string
	GraphExplorerURL   string
	GraphHost          string
	GraphExplorerHost  string
	GraphExplorerPath  string
	AssignmentsHost    string
	LoginOrigin        string
	TeamsHost          string
	WebCheckEP         string
	NotifCheckEP       string
	AssignmentsCheckEP string
	AllowInsecureHTTP  bool
}

func defaultCDPEndpoints() cdpEndpoints {
	return cdpEndpoints{
		TeamsStartURL:      "https://teams.microsoft.com",
		TeamsSectionURL:    "https://teams.microsoft.com/v2/#/teams/",
		TeamsActivityURL:   "https://teams.microsoft.com/v2/",
		GraphExplorerURL:   "https://developer.microsoft.com/en-us/graph/graph-explorer",
		GraphHost:          "graph.microsoft.com",
		GraphExplorerHost:  "developer.microsoft.com",
		GraphExplorerPath:  "/graph/graph-explorer",
		AssignmentsHost:    "assignments.edu.cloud.microsoft",
		LoginOrigin:        "https://login.microsoftonline.com",
		TeamsHost:          "teams.microsoft.com",
		WebCheckEP:         "https://teams.microsoft.com/api/chatsvc/amer/v1/users/ME/properties",
		NotifCheckEP:       "https://teams.microsoft.com/api/chatsvc/amer/v1/users/ME/conversations/48:notifications/messages?startTime=0&pageSize=1&view=msnp24Equivalent&targetType=Passport",
		AssignmentsCheckEP: "https://assignments.edu.cloud.microsoft/api/v1.0/edu/me/work?$top=1",
		AllowInsecureHTTP:  false,
	}
}

var activeCDPEndpoints = defaultCDPEndpoints()

var cdpHTTPClient = &http.Client{
	Timeout: 12 * time.Second,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type cdpAttachedTarget struct {
	ctx    context.Context
	cancel context.CancelFunc
	kind   string // "iframe" or "worker"
	url    string
}

// cdpMonitor attaches Network instrumentation to the main page, cross-origin
// iframes (OOPIFs), and web/shared/service workers, feeding into the shared
// tokens struct while enforcing the Stage 7B Fabric guard.
type cdpMonitor struct {
	browserCtx context.Context
	captured   *tokens
	endpoints  cdpEndpoints

	mu           sync.Mutex
	seenTargets  map[target.ID]bool
	attached     map[target.ID]cdpAttachedTarget
	popups       map[target.ID]string
	reqURLByID   map[network.RequestID]string
	pageURL      string
	mainFrameID  string
	webChatsvc   bool
	notifNative  bool
	targetQueue  chan *target.Info
	stopCh       chan struct{}
	graphEnabled bool
}

func startCDPMonitor(browserCtx context.Context, captured *tokens, ep cdpEndpoints) (*cdpMonitor, error) {
	m := &cdpMonitor{
		browserCtx:  browserCtx,
		captured:    captured,
		endpoints:   ep,
		seenTargets: make(map[target.ID]bool),
		attached:    make(map[target.ID]cdpAttachedTarget),
		popups:      make(map[target.ID]string),
		reqURLByID:  make(map[network.RequestID]string),
		targetQueue: make(chan *target.Info, 128),
		stopCh:      make(chan struct{}),
	}

	if err := chromedp.Listen(browserCtx, func(ev any) {
		switch e := ev.(type) {
		case *target.EventAttachedToTarget:
			m.enqueueTarget(e.TargetInfo)
		case *target.EventTargetCreated:
			m.enqueueTarget(e.TargetInfo)
		case *target.EventTargetInfoChanged:
			m.enqueueTarget(e.TargetInfo)
		default:
			m.handleNetworkEvent(ev, "page")
		}
	}); err != nil {
		return nil, fmt.Errorf("listen main target: %w", err)
	}

	if _, err := chromedp.CallBrowser(browserCtx, target.SetDiscoverTargets, target.SetDiscoverTargetsParams{
		Discover: true,
	}); err != nil {
		return nil, fmt.Errorf("target.SetDiscoverTargets: %w", err)
	}

	if err := chromedp.ListenBrowser(browserCtx, func(ev any) {
		switch e := ev.(type) {
		case *target.EventTargetCreated:
			m.enqueueTarget(e.TargetInfo)
		case *target.EventTargetInfoChanged:
			m.enqueueTarget(e.TargetInfo)
		case *target.EventTargetDestroyed:
			m.mu.Lock()
			att, ok := m.attached[e.TargetID]
			delete(m.attached, e.TargetID)
			delete(m.popups, e.TargetID)
			m.mu.Unlock()
			if ok {
				go att.cancel()
			}
		}
	}); err != nil {
		return nil, fmt.Errorf("listen browser targets: %w", err)
	}

	go m.attachLoop()

	if existing, err := chromedp.Targets(browserCtx); err == nil {
		for _, info := range existing {
			m.enqueueTarget(info)
		}
	}
	return m, nil
}

func (m *cdpMonitor) SetMainPageURL(u string) {
	m.mu.Lock()
	m.pageURL = u
	m.mu.Unlock()
}

func (m *cdpMonitor) SetGraphCaptureEnabled(enabled bool) {
	m.mu.Lock()
	m.graphEnabled = enabled
	m.mu.Unlock()
}

func (m *cdpMonitor) Stop() {
	select {
	case <-m.stopCh:
	default:
		close(m.stopCh)
	}
	m.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(m.attached))
	for id, att := range m.attached {
		cancels = append(cancels, att.cancel)
		delete(m.attached, id)
	}
	m.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (m *cdpMonitor) enqueueTarget(info *target.Info) {
	if info == nil {
		return
	}
	select {
	case m.targetQueue <- info:
	default:
	}
}

func (m *cdpMonitor) attachLoop() {
	for {
		select {
		case <-m.stopCh:
			return
		case <-m.browserCtx.Done():
			return
		case info := <-m.targetQueue:
			m.processTarget(info)
		}
	}
}

func (m *cdpMonitor) processTarget(info *target.Info) {
	m.mu.Lock()
	m.seenTargets[info.TargetID] = true
	m.mu.Unlock()

	switch info.Type {
	case "iframe", "worker", "shared_worker", "service_worker":
		if strings.HasPrefix(info.URL, "chrome://") || strings.HasPrefix(info.URL, "chrome-extension://") {
			return
		}
		kind := "iframe"
		if info.Type != "iframe" {
			kind = "worker"
		}
		m.mu.Lock()
		if att, already := m.attached[info.TargetID]; already {
			att.url = info.URL
			m.attached[info.TargetID] = att
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()

		// Bind target lifetime to childCtx directly (never a short-lived WithTimeout).
		childCtx, cancel := chromedp.NewContext(m.browserCtx,
			chromedp.WithTargetID(info.TargetID),
			chromedp.WithDetachOnCancel(),
			chromedp.WithListener(func(ev any) {
				if e, ok := ev.(*target.EventAttachedToTarget); ok {
					m.enqueueTarget(e.TargetInfo)
					return
				}
				m.handleNetworkEvent(ev, kind)
			}),
		)
		if err := chromedp.Do(childCtx); err != nil {
			cancel()
			return
		}

		m.mu.Lock()
		m.attached[info.TargetID] = cdpAttachedTarget{ctx: childCtx, cancel: cancel, kind: kind, url: info.URL}
		m.mu.Unlock()

	case "page":
		if info.OpenerID != "" {
			m.mu.Lock()
			m.popups[info.TargetID] = info.URL
			m.mu.Unlock()
		}
	}
}

func (m *cdpMonitor) handleNetworkEvent(ev any, source string) {
	m.mu.Lock()
	pageURL := m.pageURL
	graphEnabled := m.graphEnabled
	m.mu.Unlock()

	switch e := ev.(type) {
	case *network.EventRequestWillBeSent:
		if e.Request == nil {
			return
		}
		isMainFrame := source == "page" && m.isMainFrame(string(e.FrameID), e.DocumentURL, pageURL)
		m.recordRequest(e.RequestID, e.Request.URL, pageURL, e.Request.Headers, isMainFrame, graphEnabled)
	case *network.EventRequestWillBeSentExtraInfo:
		m.recordRequest(e.RequestID, "", pageURL, e.Headers, source == "page", graphEnabled)
	}
}

func (m *cdpMonitor) isMainFrame(frameID, docURL, pageURL string) bool {
	if docURL != "" && pageURL != "" {
		du, err1 := url.Parse(docURL)
		pu, err2 := url.Parse(pageURL)
		if err1 == nil && err2 == nil && du.Hostname() == pu.Hostname() {
			return true
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.mainFrameID == "" && frameID != "" {
		m.mainFrameID = frameID
	}
	return frameID != "" && frameID == m.mainFrameID
}

func (m *cdpMonitor) isAssignmentsHost(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() == m.endpoints.AssignmentsHost
}

func (m *cdpMonitor) isGraphHost(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() == m.endpoints.GraphHost
}

func (m *cdpMonitor) recordRequest(reqID network.RequestID, rawURL, pageURL string, headers map[string]any, isMainFrame, graphEnabled bool) {
	m.mu.Lock()
	if reqID != "" && rawURL != "" {
		m.reqURLByID[reqID] = rawURL
	}
	if rawURL == "" && reqID != "" {
		rawURL = m.reqURLByID[reqID]
	}
	m.mu.Unlock()

	// Stage 7B invariant: NEVER capture, persist, or process Fabric tokens.
	if strings.Contains(rawURL, "/fabric/") {
		return
	}

	var authHeader, cookieHeader string
	for k, v := range headers {
		sv, ok := v.(string)
		if !ok || sv == "" {
			continue
		}
		switch strings.ToLower(k) {
		case "authorization":
			authHeader = sv
		case "cookie":
			cookieHeader = sv
		}
	}

	if cookieHeader != "" {
		m.captured.mu.Lock()
		if m.isAssignmentsHost(rawURL) && m.captured.eduCookie == "" {
			m.captured.eduCookie = cookieHeader
		} else if m.captured.cookie == "" && (strings.Contains(rawURL, "teams.microsoft.com") ||
			strings.Contains(rawURL, "ic3.teams.office.com") ||
			strings.Contains(rawURL, "chatsvc") ||
			m.endpoints.AllowInsecureHTTP) {
			m.captured.cookie = cookieHeader
			notifyTokenCaptured("TEAMS_COOKIE")
		}
		m.captured.mu.Unlock()
	}

	if m.isAssignmentsHost(rawURL) {
		m.captured.mu.Lock()
		firstEdu := !m.captured.eduRequestSeen
		m.captured.eduRequestSeen = true
		m.captured.mu.Unlock()
		if firstEdu {
			debugPrintf("→ EDU request observed\n")
		}
	}

	if !strings.HasPrefix(authHeader, "Bearer ") {
		return
	}
	token := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
	claims, ok := parseJWTIdentity(token)
	if !ok {
		return
	}

	switch {
	case (claims.AUD == "https://graph.microsoft.com" || claims.AUD == "00000003-0000-0000-c000-000000000000") &&
		m.isGraphHost(rawURL):
		if !graphEnabled || !isMainFrame {
			return
		}
		if !m.endpoints.AllowInsecureHTTP {
			u, err := url.Parse(rawURL)
			if err != nil || u.Scheme != "https" || u.Hostname() != m.endpoints.GraphHost {
				return
			}
		}
		m.captured.mu.Lock()
		if !m.captured.graphPersisted {
			m.captured.graphCandidate = &auth.GraphCandidate{
				Token:      token,
				RequestURL: rawURL,
				PageURL:    pageURL,
				ClientID:   auth.GraphExplorerClientID,
			}
			seq := m.captured.graphSeq
			m.captured.mu.Unlock()
			if seq != nil {
				seq.candidate()
			}
			return
		}
		m.captured.mu.Unlock()

	case strings.Contains(claims.AUD, "ic3.teams.office.com"):
		m.captured.mu.Lock()
		if strings.Contains(rawURL, "48:notifications") || strings.Contains(rawURL, "48%3Anotifications") {
			if m.captured.notifToken == "" || !m.notifNative {
				m.captured.notifToken = token
				m.notifNative = true
				notifyTokenCaptured("TEAMS_NOTIF_TOKEN")
			}
		} else if strings.Contains(rawURL, "chatsvc") {
			if m.captured.webToken == "" || !m.webChatsvc {
				m.captured.webToken = token
				m.webChatsvc = true
				notifyTokenCaptured("TEAMS_WEB_TOKEN")
			}
		} else if m.captured.webToken == "" && (strings.Contains(rawURL, "msg.teams.microsoft.com") ||
			strings.Contains(rawURL, "ic3.teams.office.com") ||
			strings.Contains(rawURL, "teams.microsoft.com")) {
			m.captured.webToken = token
			notifyTokenCaptured("TEAMS_WEB_TOKEN")
		}
		m.captured.mu.Unlock()

	case (strings.Contains(claims.AUD, eduAppIDPrefix) || m.isAssignmentsHost(rawURL)) &&
		freshEduToken(token, time.Now()):
		m.captured.mu.Lock()
		if m.captured.eduToken == "" {
			m.captured.eduToken = token
			notifyTokenCaptured("EDU_TOKEN")
		}
		m.captured.mu.Unlock()

	case strings.Contains(claims.AUD, "api.spaces.skype.com"):
		m.captured.mu.Lock()
		if m.captured.spacesToken == "" {
			m.captured.spacesToken = token
			notifyTokenCaptured("TEAMS_SPACES_TOKEN")
		}
		m.captured.mu.Unlock()
	}
}

func (m *cdpMonitor) RefreshPageURL(ctx context.Context) string {
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	loc, err := chromedp.Run(tctx, chromedp.Location())
	if err == nil && loc != "" {
		m.SetMainPageURL(loc)
		return loc
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pageURL
}

func (m *cdpMonitor) SnapshotCookies(ctx context.Context) error {
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := chromedp.CallBrowser(tctx, storage.GetCookies, storage.GetCookiesParams{})
	if err != nil {
		return err
	}
	var teamsParts, eduParts []string
	for _, c := range res.Cookies {
		if c.Name == "" || c.Value == "" {
			continue
		}
		domain := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		kv := c.Name + "=" + c.Value
		switch {
		case m.endpoints.AssignmentsHost != "" && (domain == m.endpoints.AssignmentsHost || strings.HasSuffix(domain, "."+m.endpoints.AssignmentsHost)):
			eduParts = append(eduParts, kv)
		// Never copy login.microsoftonline.com SSO cookies into TEAMS_COOKIE.
		case domain == "teams.microsoft.com" || strings.HasSuffix(domain, ".teams.microsoft.com") ||
			domain == "ic3.teams.office.com" || domain == "teams.cloud.microsoft" ||
			(m.endpoints.TeamsHost != "" && (domain == m.endpoints.TeamsHost || strings.HasSuffix(domain, "."+m.endpoints.TeamsHost))):
			teamsParts = append(teamsParts, kv)
		}
	}
	m.captured.mu.Lock()
	if len(teamsParts) > 0 && m.captured.cookie == "" {
		m.captured.cookie = strings.Join(teamsParts, "; ")
		notifyTokenCaptured("TEAMS_COOKIE")
	}
	if len(eduParts) > 0 && m.captured.eduCookie == "" {
		m.captured.eduCookie = strings.Join(eduParts, "; ")
	}
	m.captured.mu.Unlock()
	return nil
}

const cdpEduStorageScript = `(() => {
	const tokens = [];
	for (const storageName of ['localStorage', 'sessionStorage']) {
		try {
			const storage = window[storageName];
			for (const key of Object.keys(storage)) {
				if (!key.toLowerCase().includes('accesstoken')) continue;
				try {
					const entry = JSON.parse(storage.getItem(key));
					if (typeof entry.secret === 'string') tokens.push(entry.secret);
				} catch (_) {}
			}
		} catch (_) {}
	}
	return tokens;
})()`

func (m *cdpMonitor) ScanEduStorage() {
	evalOne := func(ctx context.Context) bool {
		tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		vals, err := chromedp.Run(tctx, chromedp.Evaluate[[]string](cdpEduStorageScript))
		if err != nil {
			return false
		}
		for _, tok := range vals {
			if !freshEduToken(tok, time.Now()) {
				continue
			}
			m.captured.mu.Lock()
			if m.captured.eduToken == "" {
				m.captured.eduToken = tok
				notifyTokenCaptured("EDU_TOKEN")
			}
			m.captured.mu.Unlock()
			return true
		}
		return false
	}

	if evalOne(m.browserCtx) {
		return
	}
	m.mu.Lock()
	iframes := make([]context.Context, 0, len(m.attached))
	for _, att := range m.attached {
		if att.kind == "iframe" {
			iframes = append(iframes, att.ctx)
		}
	}
	m.mu.Unlock()
	for _, ictx := range iframes {
		if evalOne(ictx) {
			return
		}
	}
}

func (m *cdpMonitor) InspectPopups(ctx context.Context, mainURL, origin string) (target.ID, int, int) {
	want, err := url.Parse(origin)
	if err != nil {
		return "", 0, 0
	}
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	infos, err := chromedp.Targets(tctx)

	var match target.ID
	matchCount := 0
	anyPopupCount := 0

	if err == nil {
		mainHost := ""
		if mu, merr := url.Parse(mainURL); merr == nil {
			mainHost = mu.Hostname()
		}
		for _, info := range infos {
			if info.Type != "page" {
				continue
			}
			isPopup := info.OpenerID != ""
			if !isPopup && mainHost != "" {
				if u, uerr := url.Parse(info.URL); uerr == nil && u.Hostname() != "" && u.Hostname() != mainHost {
					isPopup = true
				}
			}
			if !isPopup {
				continue
			}
			anyPopupCount++
			u, uerr := url.Parse(info.URL)
			if uerr == nil && u.Scheme == want.Scheme && u.Host == want.Host && strings.HasPrefix(u.Path, want.Path) {
				match = info.TargetID
				matchCount++
			}
		}
		return match, matchCount, anyPopupCount
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for id, rawURL := range m.popups {
		anyPopupCount++
		u, uerr := url.Parse(rawURL)
		if uerr == nil && u.Scheme == want.Scheme && u.Host == want.Host && strings.HasPrefix(u.Path, want.Path) {
			match = id
			matchCount++
		}
	}
	return match, matchCount, anyPopupCount
}

// cdpChallengeTextRe detects MFA, consent, and credential-entry prompts.
// It intentionally excludes "pick an account" / "select an account" because
// those are the normal Entra account-picker headings under --lang=en-US.
var cdpChallengeTextRe = regexp.MustCompile(`(?i)more information required|verify your identity|enter code|sign in another way|permissions requested|stay signed in|consent|approve|multi-factor authentication|consent required`)

func cdpCheckChallenge(ctx context.Context) (bool, error) {
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	v, err := chromedp.Run(tctx, chromedp.Evaluate[struct {
		HasSensitiveInput bool   `json:"hasSensitiveInput"`
		BodyText          string `json:"bodyText"`
	}](`(() => {
		const inputs = document.querySelectorAll('input[type="password"], input[type="email"], input[name="loginfmt"], input[autocomplete="one-time-code"], input[name="otc"]');
		let visible = false;
		for (const el of inputs) {
			const r = el.getBoundingClientRect();
			if (r.width > 0 && r.height > 0) { visible = true; break; }
		}
		return { hasSensitiveInput: visible, bodyText: (document.body && document.body.innerText) || "" };
	})()`))
	if err != nil {
		return false, err
	}
	return v.HasSensitiveInput || cdpChallengeTextRe.MatchString(v.BodyText), nil
}

func cdpHasChallenge(ctx context.Context) bool {
	challenge, err := cdpCheckChallenge(ctx)
	return err != nil || challenge
}

const cdpVisibleSignInCountScript = `(() => {
	const btns = Array.from(document.querySelectorAll('button[aria-label="Sign in"], button[aria-label="Sign in to Graph Explorer"]'));
	let visible = 0;
	for (const b of btns) {
		const r = b.getBoundingClientRect();
		if (r.width > 0 && r.height > 0) visible++;
	}
	return visible;
})()`

func cdpVisibleSignInCount(ctx context.Context) (int, error) {
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return chromedp.Run(tctx, chromedp.Evaluate[int](cdpVisibleSignInCountScript))
}

func cdpHasVisibleRunQuery(ctx context.Context) bool {
	const script = `(() => {
		const direct = document.querySelectorAll('button[aria-label="Run query"], [data-testid="run-query-button"]');
		for (const b of direct) {
			const r = b.getBoundingClientRect();
			if (r.width > 0 && r.height > 0) return true;
		}
		for (const b of document.querySelectorAll('button')) {
			if ((b.innerText || "").trim().toLowerCase() === "run query") {
				const r = b.getBoundingClientRect();
				if (r.width > 0 && r.height > 0) return true;
			}
		}
		return false;
	})()`
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ok, err := chromedp.Run(tctx, chromedp.Evaluate[bool](script))
	return err == nil && ok
}

func cdpIsLoginURL(raw, loginOrigin string) bool {
	u, err1 := url.Parse(raw)
	o, err2 := url.Parse(loginOrigin)
	return err1 == nil && err2 == nil && u.Hostname() != "" && u.Hostname() == o.Hostname() && strings.HasPrefix(u.Path, o.Path)
}

func cdpWaitForTeamsShell(ctx context.Context, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return false
		}
		n, err := chromedp.Run(ctx, chromedp.Evaluate[int](`document.querySelectorAll('[role="navigation"]').length`))
		if err == nil && n > 0 {
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

func cdpClickAssignmentsSidebar(ctx context.Context, timeout time.Duration) bool {
	const clickScript = `(() => {
		const exactSelectors = [
			'[data-tid="app-bar-edu-assignments"]',
			'[role="navigation"] [aria-label="Assignments"]',
			'[role="navigation"] [aria-label="Tareas"]',
		];
		for (const sel of exactSelectors) {
			const el = document.querySelector(sel);
			if (el) { el.click(); return true; }
		}
		const scopes = [document.querySelector('[role="navigation"]'), document.body].filter(Boolean);
		for (const root of scopes) {
			for (const el of root.querySelectorAll('span, button, a')) {
				const t = (el.textContent || "").trim();
				if (t === "Assignments" || t === "Tareas") {
					(el.closest('button, a, [role="button"]') || el).click();
					return true;
				}
			}
		}
		return false;
	})()`

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return false
		}
		ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](clickScript))
		if err == nil && ok {
			return true
		}
		time.Sleep(400 * time.Millisecond)
	}
	return false
}

func cdpClickRunQuery(ctx context.Context) bool {
	const script = `(() => {
		const direct = document.querySelector('button[aria-label="Run query"], [data-testid="run-query-button"]');
		if (direct) { direct.click(); return true; }
		for (const b of document.querySelectorAll('button')) {
			if ((b.innerText || "").trim().toLowerCase() === "run query") {
				b.click();
				return true;
			}
		}
		return false;
	})()`
	tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ok, err := chromedp.Run(tctx, chromedp.Evaluate[bool](script))
	return err == nil && ok
}

// cdpGraphSignInDiag holds strictly non-secret categorical diagnostics
// explaining why Graph account auto-selection succeeded or fell back.
type cdpGraphSignInDiag struct {
	Outcome string
	Reason  string
	Matches int
}

// cdpTryGraphSignIn reproduces the P2a/engine-bench fail-closed Graph Explorer
// sign-in flow: language-independent account picker matching exact normalized
// UPN with strict uniqueness (=== 1), proper chromedp target lifetime binding,
// popup lifecycle tracking, and MFA/consent challenge detection.
func cdpTryGraphSignIn(mainCtx context.Context, mon *cdpMonitor, captured *tokens, accountHint, loginOrigin string, timeout time.Duration) (string, cdpGraphSignInDiag) {
	finish := func(outcome, reason string, matches int) (string, cdpGraphSignInDiag) {
		graphDiagnostic("account_select", reason)
		debugPrintf("  · Graph account auto-select: outcome=%s reason=%s matches=%d\n", outcome, reason, matches)
		return outcome, cdpGraphSignInDiag{Outcome: outcome, Reason: reason, Matches: matches}
	}

	if cdpHasChallenge(mainCtx) {
		return finish("interaction_required", "main_page_challenge", 0)
	}

	btnWait := minCDPDuration(timeout, 6*time.Second)
	btnDeadline := time.Now().Add(btnWait)
	signInCount := -1
	for time.Now().Before(btnDeadline) {
		if mainCtx.Err() != nil {
			return finish("cancelled", "context_cancelled", 0)
		}
		if hasGraphCandidate(captured) {
			return finish("already_signed_in", "already_signed_in", 0)
		}
		n, err := cdpVisibleSignInCount(mainCtx)
		if err == nil {
			signInCount = n
			if n > 1 {
				return finish("interaction_required", "signin_button_ambiguous", 0)
			}
			if n == 1 {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
	}

	if signInCount == 0 {
		if cdpHasChallenge(mainCtx) {
			return finish("interaction_required", "main_page_challenge", 0)
		}
		if cdpHasVisibleRunQuery(mainCtx) {
			return finish("already_signed_in", "already_signed_in", 0)
		}
		return finish("interaction_required", "signin_button_missing", 0)
	}
	if signInCount != 1 {
		return finish("interaction_required", "signin_button_missing", 0)
	}
	if accountHint == "" {
		return finish("interaction_required", "account_hint_missing", 0)
	}

	clicked, err := chromedp.Run(mainCtx, chromedp.Evaluate[bool](`(() => {
		const buttons = Array.from(document.querySelectorAll('button[aria-label="Sign in"], button[aria-label="Sign in to Graph Explorer"]')).filter(b => {
			const r = b.getBoundingClientRect();
			return r.width > 0 && r.height > 0;
		});
		if (buttons.length !== 1) return false;
		buttons[0].click();
		return true;
	})()`))
	if err != nil || !clicked {
		return finish("interaction_required", "signin_click_failed", 0)
	}
	if captured.graphSeq != nil {
		captured.graphSeq.event("signin_clicked")
	}

	mainURL := mon.RefreshPageURL(mainCtx)
	deadline := time.Now().Add(timeout)
	popupWaitEnd := time.Now().Add(minCDPDuration(timeout, 12*time.Second))
	var popupID target.ID
	sawAnyPopup := false

	for time.Now().Before(popupWaitEnd) {
		if mainCtx.Err() != nil {
			return finish("cancelled", "context_cancelled", 0)
		}
		if hasGraphCandidate(captured) {
			return finish("popup_self_completed", "popup_self_completed", 0)
		}
		id, matchCount, anyCount := mon.InspectPopups(mainCtx, mainURL, loginOrigin)
		if anyCount > 0 {
			sawAnyPopup = true
		}
		if matchCount > 1 {
			return finish("interaction_required", "popup_ambiguous", 0)
		}
		if matchCount == 1 {
			popupID = id
			break
		}
		if sawAnyPopup && anyCount == 0 {
			if n, err := cdpVisibleSignInCount(mainCtx); err == nil && n == 0 && !cdpHasChallenge(mainCtx) {
				return finish("popup_self_completed", "popup_self_completed", 0)
			}
		}
		time.Sleep(150 * time.Millisecond)
	}

	if popupID == "" {
		_, _, anyCount := mon.InspectPopups(mainCtx, mainURL, loginOrigin)
		if anyCount > 0 {
			return finish("interaction_required", "popup_origin_mismatch", 0)
		}
		if hasGraphCandidate(captured) {
			return finish("popup_self_completed", "popup_self_completed", 0)
		}
		if sawAnyPopup {
			if n, err := cdpVisibleSignInCount(mainCtx); err == nil && n == 0 && !cdpHasChallenge(mainCtx) {
				return finish("popup_self_completed", "popup_self_completed", 0)
			}
		}
		return finish("interaction_required", "popup_not_found", 0)
	}

	popupCtx, cancel := chromedp.NewContext(mainCtx, chromedp.WithTargetID(popupID), chromedp.WithDetachOnCancel())
	defer cancel()
	// Bind target lifetime to popupCtx before running short-lived timeout
	// evaluations (chromedp docs/API.md §21); otherwise the first timeout
	// cancel detaches the popup target before selectScript executes.
	if err := chromedp.Do(popupCtx); err != nil {
		return finish("interaction_required", "popup_attach_failed", 0)
	}

	encodedAccount, _ := json.Marshal(accountHint)
	selectScript := fmt.Sprintf(`((want) => {
		const target = String(want || "").trim().toLowerCase();
		if (!target) return 0;
		const walker = document.createTreeWalker(document.body || document.documentElement, NodeFilter.SHOW_TEXT);
		const controls = new Set();
		let node;
		while ((node = walker.nextNode())) {
			if ((node.nodeValue || "").trim().toLowerCase() !== target) continue;
			const el = node.parentElement;
			if (!el) continue;
			const ctrl = el.closest('button, [role="button"]');
			if (!ctrl || ctrl.disabled || ctrl.getAttribute('aria-disabled') === 'true') continue;
			const r = ctrl.getBoundingClientRect();
			if (r.width <= 0 || r.height <= 0) continue;
			controls.add(ctrl);
		}
		const matches = Array.from(controls);
		if (matches.length !== 1) return matches.length;
		matches[0].click();
		return 1;
	})(%s)`, string(encodedAccount))

	lastMatches := 0
	for time.Now().Before(deadline) {
		if mainCtx.Err() != nil {
			return finish("cancelled", "context_cancelled", 0)
		}
		_, matchCount, anyCount := mon.InspectPopups(mainCtx, mainURL, loginOrigin)
		if matchCount == 0 && anyCount == 0 {
			if hasGraphCandidate(captured) {
				return finish("popup_self_completed", "popup_self_completed", 0)
			}
			if n, err := cdpVisibleSignInCount(mainCtx); err == nil && n == 0 && !cdpHasChallenge(mainCtx) {
				return finish("popup_self_completed", "popup_self_completed", 0)
			}
			return finish("interaction_required", "popup_closed_unauthenticated", 0)
		}

		// Distinguish a real challenge from a transient mid-navigation eval error
		// while the popup is still rendering its DOM.
		challenge, chErr := cdpCheckChallenge(popupCtx)
		if chErr != nil {
			time.Sleep(150 * time.Millisecond)
			continue
		}
		if challenge {
			return finish("interaction_required", "popup_challenge", 0)
		}

		evalCtx, evalCancel := context.WithTimeout(popupCtx, 2*time.Second)
		n, err := chromedp.Run(evalCtx, chromedp.Evaluate[int](selectScript))
		evalCancel()
		if err != nil {
			// Clicking or self-SSO can close the popup before Evaluate returns.
			_, _, remaining := mon.InspectPopups(mainCtx, mainURL, loginOrigin)
			if remaining == 0 {
				if hasGraphCandidate(captured) {
					return finish("popup_account_selected", "popup_account_selected", 1)
				}
				if vis, e2 := cdpVisibleSignInCount(mainCtx); e2 == nil && vis == 0 && !cdpHasChallenge(mainCtx) {
					return finish("popup_account_selected", "popup_account_selected", 1)
				}
			}
			time.Sleep(150 * time.Millisecond)
			continue
		}
		lastMatches = n
		if n > 1 {
			return finish("interaction_required", "account_ambiguous", n)
		}
		if n == 1 {
			if captured.graphSeq != nil {
				captured.graphSeq.event("account_selected")
			}
			settle := time.Now().Add(minCDPDuration(time.Until(deadline), 10*time.Second))
			for time.Now().Before(settle) {
				_, _, remaining := mon.InspectPopups(mainCtx, mainURL, loginOrigin)
				if remaining > 0 {
					if postChallenge, pErr := cdpCheckChallenge(popupCtx); pErr == nil && postChallenge {
						return finish("interaction_required", "popup_post_click_challenge", 1)
					}
					time.Sleep(150 * time.Millisecond)
					continue
				}
				if hasGraphCandidate(captured) {
					return finish("popup_account_selected", "popup_account_selected", 1)
				}
				if vis, err := cdpVisibleSignInCount(mainCtx); err == nil && vis == 0 && !cdpHasChallenge(mainCtx) {
					return finish("popup_account_selected", "popup_account_selected", 1)
				}
				time.Sleep(150 * time.Millisecond)
			}
			return finish("interaction_required", "popup_did_not_close", 1)
		}
		time.Sleep(150 * time.Millisecond)
	}
	return finish("interaction_required", "account_not_found", lastMatches)
}

func minCDPDuration(a, b time.Duration) time.Duration {
	if a <= 0 || b < a {
		return b
	}
	return a
}

// validateBearerHTTP performs a lightweight read-only GET check and returns an
// error ONLY on explicit HTTP 401/403 auth rejection. Transient 5xx/network
// errors do not discard a freshly captured token.
func validateBearerHTTP(endpoint, token, cookie string) error {
	if endpoint == "" || token == "" {
		return nil
	}
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", "https://teams.microsoft.com")
	req.Header.Set("Referer", "https://teams.microsoft.com/")
	req.Header.Set("X-Ms-Client-Type", "web")
	req.Header.Set("X-Ms-ClientType", "web")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := cdpHTTPClient.Do(req)
	if err != nil {
		debugPrintf("  · HTTP validation skipped (network): %v\n", err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("endpoint rejected token with HTTP %d", resp.StatusCode)
	}
	return nil
}

// cdpRenewWebNotif executes the P2a Teams Web + Notif + Spaces + Cookie flow.
func cdpRenewWebNotif(sess *cdpSession, mon *cdpMonitor, captured *tokens, ep cdpEndpoints, headless bool, waitTimeout time.Duration) error {
	mon.SetMainPageURL(ep.TeamsStartURL)
	if err := chromedp.Do(sess.BrowserCtx, chromedp.Navigate(ep.TeamsStartURL)); err != nil {
		if activeContexts.isClosing() || sess.BrowserCtx.Err() != nil {
			return errGraphCancelled
		}
		return fmt.Errorf("navigate to Teams: %w: %v", errGraphNetwork, err)
	}

	deadline := time.Now().Add(waitTimeout)
	for time.Now().Before(deadline) {
		if activeContexts.isClosing() || sess.BrowserCtx.Err() != nil {
			return errGraphCancelled
		}
		curURL := mon.RefreshPageURL(sess.BrowserCtx)
		if isNetworkErrorURL(curURL) {
			return errGraphNetwork
		}
		if headless {
			if cdpIsLoginURL(curURL, ep.LoginOrigin) {
				return errSessionInteractionRequired
			}
			if ch, err := cdpCheckChallenge(sess.BrowserCtx); err == nil && ch {
				return errSessionInteractionRequired
			}
		}
		captured.mu.Lock()
		hasWeb := captured.webToken != ""
		captured.mu.Unlock()
		if hasWeb {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}

	captured.mu.Lock()
	needSpacesOrWeb := captured.spacesToken == "" || captured.webToken == ""
	captured.mu.Unlock()
	if needSpacesOrWeb && ep.TeamsSectionURL != "" {
		mon.SetMainPageURL(ep.TeamsSectionURL)
		_ = chromedp.Do(sess.BrowserCtx, chromedp.Navigate(ep.TeamsSectionURL))
		spDeadline := time.Now().Add(minCDPDuration(waitTimeout, 15*time.Second))
		for time.Now().Before(spDeadline) {
			if activeContexts.isClosing() || sess.BrowserCtx.Err() != nil {
				return errGraphCancelled
			}
			curURL := mon.RefreshPageURL(sess.BrowserCtx)
			if headless && cdpIsLoginURL(curURL, ep.LoginOrigin) {
				return errSessionInteractionRequired
			}
			captured.mu.Lock()
			done := captured.spacesToken != "" && captured.webToken != "" && captured.notifToken != ""
			captured.mu.Unlock()
			if done {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
	}

	captured.mu.Lock()
	needActivity := captured.webToken == "" || captured.notifToken == ""
	captured.mu.Unlock()
	if needActivity && ep.TeamsActivityURL != "" {
		mon.SetMainPageURL(ep.TeamsActivityURL)
		_ = chromedp.Do(sess.BrowserCtx, chromedp.Navigate(ep.TeamsActivityURL))
		actDeadline := time.Now().Add(minCDPDuration(waitTimeout, 12*time.Second))
		for time.Now().Before(actDeadline) {
			if activeContexts.isClosing() || sess.BrowserCtx.Err() != nil {
				return errGraphCancelled
			}
			captured.mu.Lock()
			done := captured.webToken != "" && captured.notifToken != ""
			captured.mu.Unlock()
			if done {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
	}

	// Probe 48:notifications via in-page fetch if we have webToken but not notifToken yet.
	captured.mu.Lock()
	wt := captured.webToken
	hasNotif := captured.notifToken != ""
	captured.mu.Unlock()
	if wt != "" && !hasNotif && ep.NotifCheckEP != "" {
		encodedURL, _ := json.Marshal(ep.NotifCheckEP)
		encodedTok, _ := json.Marshal(wt)
		tctx, cancel := context.WithTimeout(sess.BrowserCtx, 3*time.Second)
		_, _ = chromedp.Run(tctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			fetch(%s, { headers: { "Authorization": "Bearer " + %s, "X-Ms-Client-Type": "web" } }).catch(() => {});
			return true;
		})()`, string(encodedURL), string(encodedTok))))
		cancel()
		time.Sleep(800 * time.Millisecond)
	}

	// Apply NOTIF fallback (same as v0.1.6 and P2a)
	captured.mu.Lock()
	if captured.notifToken == "" && captured.webToken != "" {
		captured.notifToken = captured.webToken
		notifyTokenCaptured("TEAMS_NOTIF_TOKEN")
	}
	webTok, notifTok := captured.webToken, captured.notifToken
	captured.mu.Unlock()

	_ = mon.SnapshotCookies(sess.BrowserCtx)

	if webTok == "" {
		if headless {
			curURL := mon.RefreshPageURL(sess.BrowserCtx)
			if cdpIsLoginURL(curURL, ep.LoginOrigin) {
				return errSessionInteractionRequired
			}
		}
		return errors.New("TEAMS_WEB_TOKEN was not captured")
	}
	if err := validateBearerHTTP(ep.WebCheckEP, webTok, ""); err != nil {
		captured.mu.Lock()
		captured.webToken = ""
		captured.mu.Unlock()
		return fmt.Errorf("TEAMS_WEB_TOKEN validation failed: %w", err)
	}
	if err := validateBearerHTTP(ep.NotifCheckEP, notifTok, ""); err != nil {
		captured.mu.Lock()
		captured.notifToken = ""
		captured.mu.Unlock()
		return fmt.Errorf("TEAMS_NOTIF_TOKEN validation failed: %w", err)
	}
	return nil
}

// cdpRenewEdu navigates Teams (if not already on Teams), clicks Assignments,
// observes OOPIF network + MSAL storage recovery, and validates HTTP acceptance.
func cdpRenewEdu(sess *cdpSession, mon *cdpMonitor, captured *tokens, ep cdpEndpoints, headless bool) error {
	curURL := mon.RefreshPageURL(sess.BrowserCtx)
	if !strings.Contains(curURL, ep.TeamsHost) {
		mon.SetMainPageURL(ep.TeamsActivityURL)
		if err := chromedp.Do(sess.BrowserCtx, chromedp.Navigate(ep.TeamsActivityURL)); err != nil {
			if activeContexts.isClosing() || sess.BrowserCtx.Err() != nil {
				return errGraphCancelled
			}
			return fmt.Errorf("navigate to Teams: %w: %v", errGraphNetwork, err)
		}
		curURL = mon.RefreshPageURL(sess.BrowserCtx)
	}
	if isNetworkErrorURL(curURL) {
		return errGraphNetwork
	}

	if cdpIsLoginURL(curURL, ep.LoginOrigin) || (headless && func() bool { ch, err := cdpCheckChallenge(sess.BrowserCtx); return err == nil && ch }()) {
		if headless {
			return errSessionInteractionRequired
		}
		fmt.Println("→ Waiting for interactive login and 2FA...")
		loginEnd := time.Now().Add(5 * time.Minute)
		for time.Now().Before(loginEnd) {
			if activeContexts.isClosing() || sess.BrowserCtx.Err() != nil {
				return errGraphCancelled
			}
			u := mon.RefreshPageURL(sess.BrowserCtx)
			if strings.Contains(u, ep.TeamsHost) && !cdpIsLoginURL(u, ep.LoginOrigin) {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
	}

	cdpWaitForTeamsShell(sess.BrowserCtx, 15*time.Second)
	clicked := cdpClickAssignmentsSidebar(sess.BrowserCtx, 20*time.Second)

	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		if activeContexts.isClosing() || sess.BrowserCtx.Err() != nil {
			return errGraphCancelled
		}
		if headless {
			u := mon.RefreshPageURL(sess.BrowserCtx)
			if isNetworkErrorURL(u) {
				return errGraphNetwork
			}
			if cdpIsLoginURL(u, ep.LoginOrigin) {
				return errSessionInteractionRequired
			}
		}
		captured.mu.Lock()
		hasEdu := captured.eduToken != ""
		captured.mu.Unlock()
		if hasEdu {
			break
		}
		mon.ScanEduStorage()
		captured.mu.Lock()
		hasEdu = captured.eduToken != ""
		captured.mu.Unlock()
		if hasEdu {
			break
		}
		time.Sleep(400 * time.Millisecond)
	}
	_ = mon.SnapshotCookies(sess.BrowserCtx)

	captured.mu.Lock()
	eduTok := captured.eduToken
	eduCookie := captured.eduCookie
	teamsCookie := captured.cookie
	reqSeen := captured.eduRequestSeen
	captured.mu.Unlock()

	if eduTok == "" {
		if headless && cdpIsLoginURL(mon.RefreshPageURL(sess.BrowserCtx), ep.LoginOrigin) {
			return errSessionInteractionRequired
		}
		return fmt.Errorf("EDU_TOKEN was not captured (clicked=%t request_observed=%t)", clicked, reqSeen)
	}

	// Require HTTP 200 acceptance from Assignments (matching v0.1.6 validateEduToken):
	// Bearer-only first, falling back to EDU_COOKIE / TEAMS_COOKIE if needed.
	if ep.AssignmentsCheckEP != "" {
		if err := validateEduTokenAt(cdpHTTPClient, ep.AssignmentsCheckEP, eduTok, ""); err != nil {
			cookie := eduCookie
			if cookie == "" {
				cookie = teamsCookie
			}
			if cookie == "" || validateEduTokenAt(cdpHTTPClient, ep.AssignmentsCheckEP, eduTok, cookie) != nil {
				captured.mu.Lock()
				captured.eduToken = ""
				captured.mu.Unlock()
				return fmt.Errorf("EDU_TOKEN validation failed: %w", err)
			}
		}
	}
	captured.mu.Lock()
	captured.eduValidated = true
	captured.mu.Unlock()
	fmt.Println("  " + symOK + "  Assignments API accepted EDU token.")
	return nil
}

// cdpRunGraph executes Graph Explorer acquisition using the shared
// runGraphLifecycle state machine (headless -> interaction_required -> visible),
// reusing auth.PersistGraphCandidate and enforcing Teams (oid, tid) binding.
func cdpRunGraph(
	sess **cdpSession,
	mon **cdpMonitor,
	execPath string,
	sessionDir string,
	captured *tokens,
	configDir string,
	ep cdpEndpoints,
) error {
	runAttempt := func(headless bool) (string, error) {
		curSess := *sess
		curMon := *mon
		seq := &graphSequence{}
		captured.mu.Lock()
		captured.graphSeq = seq
		captured.graphCandidate = nil
		captured.mu.Unlock()

		curMon.SetGraphCaptureEnabled(true)
		defer curMon.SetGraphCaptureEnabled(false)

		curMon.SetMainPageURL(ep.GraphExplorerURL)
		if err := chromedp.Do(curSess.BrowserCtx, chromedp.Navigate(ep.GraphExplorerURL)); err != nil {
			if activeContexts.isClosing() || curSess.BrowserCtx.Err() != nil {
				return "cancelled", nil
			}
			return "", errGraphNetwork
		}
		curURL := curMon.RefreshPageURL(curSess.BrowserCtx)
		if isNetworkErrorURL(curURL) {
			return "", errGraphNetwork
		}
		if headless && cdpIsLoginURL(curURL, ep.LoginOrigin) {
			return "interaction_required", nil
		}

		accountID := discoverAccountIdentity(captured, configDir)
		if accountID.Source == "mismatch_oid" || accountID.Source == "mismatch_tid" {
			graphDiagnostic("account_select", "account_hint_mismatch")
		}
		signInOutcome, _ := cdpTryGraphSignIn(curSess.BrowserCtx, curMon, captured, accountID.AccountHint, ep.LoginOrigin, 20*time.Second)
		if signInOutcome == "cancelled" {
			return "cancelled", nil
		}

		if signInOutcome != "interaction_required" {
			curMon.RefreshPageURL(curSess.BrowserCtx)
			if !hasGraphCandidate(captured) {
				seq.mu.Lock()
				seq.helperAttempt = true
				seq.mu.Unlock()
				if cdpClickRunQuery(curSess.BrowserCtx) {
					seq.markQuery("run_query_helper")
				}
				capEnd := time.Now().Add(20 * time.Second)
				for time.Now().Before(capEnd) {
					if activeContexts.isClosing() || curSess.BrowserCtx.Err() != nil {
						return "cancelled", nil
					}
					if hasGraphCandidate(captured) {
						return "ready", nil
					}
					time.Sleep(300 * time.Millisecond)
				}
			} else {
				return "ready", nil
			}
		}

		if headless {
			if signInOutcome == "interaction_required" || cdpHasChallenge(curSess.BrowserCtx) || cdpIsLoginURL(curMon.RefreshPageURL(curSess.BrowserCtx), ep.LoginOrigin) {
				return "interaction_required", nil
			}
			return "interaction_required", nil
		}

		// Visible mode interactive completion: wait for user MFA/consent/account
		// selection and Run query (auto-clicking Run query once signed in).
		fmt.Println("→ Graph Explorer requires interactive completion.")
		fmt.Println("  Sign in (if needed) and click 'Run query' to capture the token.")
		waitEnd := time.Now().Add(2 * time.Minute)
		for time.Now().Before(waitEnd) {
			if activeContexts.isClosing() || curSess.BrowserCtx.Err() != nil {
				return "cancelled", nil
			}
			curMon.RefreshPageURL(curSess.BrowserCtx)
			if hasGraphCandidate(captured) {
				return "ready", nil
			}
			_, _, openPopups := curMon.InspectPopups(curSess.BrowserCtx, curMon.pageURL, ep.LoginOrigin)
			if openPopups == 0 {
				signInBtns, err := cdpVisibleSignInCount(curSess.BrowserCtx)
				if err == nil && signInBtns == 0 && !cdpHasChallenge(curSess.BrowserCtx) {
					if cdpClickRunQuery(curSess.BrowserCtx) {
						seq.markQuery("run_query_helper")
					}
				}
			}
			time.Sleep(600 * time.Millisecond)
		}
		graphDiagnostic("timeout", "waiting_for_candidate")
		return "timeout", nil
	}

	eventStateMu.Lock()
	graphInteractionEmitted = false
	eventStateMu.Unlock()

	captured.mu.Lock()
	allowVisible := captured.browserVisible || (!captured.headlessOnly && !eventMode)
	captured.mu.Unlock()

	var visibleFn func() (string, error)
	if allowVisible {
		visibleFn = func() (string, error) {
			captured.mu.Lock()
			alreadyVisible := captured.browserVisible
			captured.mu.Unlock()
			if alreadyVisible {
				return runAttempt(false)
			}

			// Close headless Chrome completely before reopening visible Chrome
			// on the SAME profile directory (prevents Chromium SingletonLock clash).
			captured.markIntentionalClose()
			if err := transitionGraphContext(
				func() error {
					if *mon != nil {
						(*mon).Stop()
						*mon = nil
					}
					if *sess != nil {
						activeContexts.removeCloser(*sess)
						err := (*sess).Close()
						*sess = nil
						time.Sleep(250 * time.Millisecond)
						return err
					}
					return nil
				},
				func() error {
					newSess, err := openCDPSessionFn(context.Background(), cdpSessionOptions{
						ExecPath:    execPath,
						UserDataDir: sessionDir,
						Headless:    false,
					})
					if err != nil {
						return errGraphInteractionRequired
					}
					activeContexts.addCloser(newSess)
					newMon, err := startCDPMonitor(newSess.BrowserCtx, captured, ep)
					if err != nil {
						activeContexts.removeCloser(newSess)
						_ = newSess.Close()
						return errGraphInteractionRequired
					}
					*sess = newSess
					*mon = newMon
					captured.mu.Lock()
					captured.browserVisible = true
					captured.mu.Unlock()
					return nil
				},
			); err != nil {
				return "", err
			}
			return runAttempt(false)
		}
	}

	return runGraphLifecycleRunner(
		2*time.Minute+30*time.Second,
		func() (string, error) {
			captured.mu.Lock()
			visible := captured.browserVisible
			captured.mu.Unlock()
			return runAttempt(!visible)
		},
		visibleFn,
		func() error {
			captured.mu.Lock()
			candidate := captured.graphCandidate
			captured.graphCandidate = nil
			captured.mu.Unlock()
			if candidate == nil {
				return errGraphTimeout
			}
			// Enforce Teams (oid, tid) binding before v0.1.6 ValidateGraphCandidate + Persist.
			teamsID := discoverAccountIdentity(captured, configDir)
			if err := validateGraphIdentityBinding(*candidate, teamsID); err != nil {
				graphDiagnostic("candidate_rejected", "baseline_metadata")
				if eventMode || graphSequenceMode {
					fmt.Fprintln(os.Stderr, "graph_validation=baseline_metadata")
				}
				return err
			}
			set, err := persistGraphCandidate(configDir, *candidate)
			if err != nil {
				stage, reason := graphPersistenceDiagnosis(err)
				graphDiagnostic(stage, reason)
				if eventMode || graphSequenceMode {
					if stage == "candidate_rejected" {
						fmt.Fprintln(os.Stderr, "graph_validation="+reason)
					} else {
						fmt.Fprintln(os.Stderr, "graph_validation=unknown")
					}
				}
				return err
			}
			if eventMode || graphSequenceMode {
				fmt.Fprintln(os.Stderr, "graph_validation=accepted")
			}
			rememberGraphAccount(configDir, candidate.Token)
			captured.mu.Lock()
			captured.graphToken = candidate.Token
			captured.graphPersisted = true
			captured.mu.Unlock()
			notifyTokenCaptured("MS_GRAPH_TOKEN")
			eventStateMu.Lock()
			eventGeneration = set.Generation
			eventStateMu.Unlock()
			return nil
		},
		func() error {
			eventStateMu.Lock()
			graphInteractionEmitted = true
			eventStateMu.Unlock()
			return emitEvent("interaction_required", "graph", "interaction_required", "interaction_required")
		},
		activeContexts.isClosing,
	)
}

func cdpRunBatchJobs(
	sess **cdpSession,
	mon **cdpMonitor,
	execPath, sessionDir, raw string,
	captured *tokens,
	configDir string,
	ep cdpEndpoints,
) error {
	captureValues := func() auth.TokenValues {
		captured.mu.Lock()
		defer captured.mu.Unlock()
		return auth.TokenValues{
			Graph:     captured.graphToken,
			Web:       captured.webToken,
			Notif:     captured.notifToken,
			EDU:       captured.eduToken,
			Cookie:    captured.cookie,
			EDUCookie: captured.eduCookie,
			Spaces:    captured.spacesToken,
			Fabric:    captured.fabricToken,
		}
	}

	// When web_notif is part of the batch, run Teams first -> EDU -> Graph so
	// interactive login happens once on Teams and Graph gets the live Teams JWT
	// account hint (upn/oid/tid) and SSO session automatically.
	order := []string{"graph", "web_notif", "edu"}
	if jobs, err := normalizeBatchJobs(raw); err == nil {
		for _, j := range jobs {
			if j == "web_notif" {
				order = []string{"web_notif", "edu", "graph"}
				break
			}
		}
	}

	return runBatchJobSequenceOrdered(raw, order, captureValues, func(job string) error {
		captured.mu.Lock()
		visible := captured.browserVisible
		captured.mu.Unlock()
		switch job {
		case "graph":
			return cdpRunGraph(sess, mon, execPath, sessionDir, captured, configDir, ep)
		case "web_notif":
			timeout := 45 * time.Second
			if visible {
				timeout = 5 * time.Minute
			}
			return cdpRenewWebNotif(*sess, *mon, captured, ep, !visible, timeout)
		case "edu":
			return cdpRenewEdu(*sess, *mon, captured, ep, !visible)
		}
		return nil
	}, func(job string, values auth.TokenValues, last map[string]string) (bool, error) {
		if job == "graph" {
			captured.mu.Lock()
			persisted := captured.graphPersisted
			captured.mu.Unlock()
			if persisted {
				last["graph"] = values.Graph
				if err := emitEvent("credential_ready", "graph", "ready", ""); err != nil {
					return false, err
				}
				return true, nil
			}
		}
		return persistBatchCheckpointWithCandidate(configDir, job, values, last, nil)
	}, func() string {
		if *mon != nil && *sess != nil {
			return (*mon).RefreshPageURL((*sess).BrowserCtx)
		}
		return ""
	})
}

func runChromedpFlow(
	cfg authConfig,
	configDir string,
	renewOnly, batchJobs string,
	showBrowser, forceHeadless, clearSession, clearTokens bool,
	interrupted *atomic.Bool,
) int {
	// Resolve browser before creating/locking profile so --clear-session can
	// still work even if no browser is installed.
	browser, browserErr := selectChromiumBrowser(cfg)
	browserKind := cfg.Browser
	if browserErr == nil {
		browserKind = browser.Kind
	} else if browserKind == "" || browserKind == "auto" {
		browserKind = "chrome"
	}
	sessionDir, lockPath, metaPath := chromedpSessionPaths(configDir, browserKind)

	if clearSession {
		fmt.Printf("→ Clearing chromedp session (%s)...\n", sessionDir)
		_ = os.Remove(metaPath)
		if err := os.RemoveAll(sessionDir); err != nil {
			fmt.Printf("  ⚠ Error clearing session: %v\n", err)
		} else {
			fmt.Println("  " + symOK + "  Browser session cleared.")
			fmt.Println("  Next run will require login.")
		}
		if !clearTokens {
			return 0
		}
	}

	if clearTokens {
		fmt.Println("→ Clearing saved tokens...")
		tokensPath := filepath.Join(configDir, "tokens.env")
		if err := os.Remove(tokensPath); err != nil && !os.IsNotExist(err) {
			fmt.Printf("  ⚠ Error clearing tokens: %v\n", err)
		} else {
			fmt.Println("  " + symOK + "  Tokens cleared.")
		}
		return 0
	}

	if browserErr != nil {
		fmt.Printf("Error: %v\n", browserErr)
		return 1
	}

	if interrupted.Load() {
		return 1
	}
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		fmt.Printf("Error creating session directory: %v\n", err)
		return 1
	}

	profileLock, err := acquireProfileLockAtFn(lockPath)
	if err != nil {
		if errors.Is(err, errProfileInUseSentinel) {
			fmt.Println("profile_in_use: another authentication helper owns the browser session")
			if eventMode && !eventIsTerminal() {
				_ = emitEvent("completed", "batch", "partial_failure", "profile_in_use")
			}
		} else {
			fmt.Printf("Error acquiring profile ownership: %v\n", err)
		}
		return 1
	}
	defer profileLock.Release()

	if err := verifyAndPinBrowserMeta(metaPath, browser.Kind, browser.Path); err != nil {
		fmt.Printf("Error: %v\n", err)
		return 1
	}
	if interrupted.Load() {
		return 1
	}

	if renewOnly == "fabric" {
		// Stage 7B invariant: Fabric remains closed without writing credentials.
		fmt.Println("→ Renewing FABRIC token...")
		fmt.Println("⚠ Fabric write policy is not established (Stage 7B); candidate capture is disabled and nothing was persisted.")
		return 1
	}

	firstRun := !sessionExists(sessionDir)
	if forceHeadless {
		showBrowser = false
	}
	if firstRun && batchJobs == "" && !forceHeadless {
		showBrowser = true
	}

	fmt.Printf("  ● Engine: chromedp (%s — %s)\n", browser.Name, browser.Version)
	if firstRun && showBrowser {
		fmt.Println("  ● First run — browser will open for login")
	} else if showBrowser {
		fmt.Println("  ● Running with visible browser")
	} else {
		fmt.Println("  ● Session found — running headless (--headless=new)")
	}
	fmt.Println()

	sess, err := openCDPSessionFn(context.Background(), cdpSessionOptions{
		ExecPath:    browser.Path,
		UserDataDir: sessionDir,
		Headless:    !showBrowser,
	})
	if err != nil {
		fmt.Printf("Error launching browser: %v\n", err)
		return 1
	}
	activeContexts.addCloser(sess)
	defer func() {
		if sess != nil {
			activeContexts.removeCloser(sess)
			_ = sess.Close()
		}
	}()

	captured := &tokens{
		browserVisible:        showBrowser,
		headlessOnly:          forceHeadless || (eventMode && !showBrowser),
		eduValidationRequired: renewOnly == "edu" || batchRequestsEdu(batchJobs),
	}
	ep := activeCDPEndpoints
	mon, err := startCDPMonitor(sess.BrowserCtx, captured, ep)
	if err != nil {
		fmt.Printf("Error starting CDP monitor: %v\n", err)
		return 1
	}
	defer func() {
		if mon != nil {
			mon.Stop()
		}
	}()

	if interrupted.Load() {
		return 1
	}

	var opErr error
	switch {
	case batchJobs != "":
		opErr = cdpRunBatchJobs(&sess, &mon, browser.Path, sessionDir, batchJobs, captured, configDir, ep)
	case renewOnly == "web" || renewOnly == "notif":
		fmt.Println("→ Renewing WEB + NOTIF tokens...")
		timeout := 45 * time.Second
		if showBrowser {
			timeout = 5 * time.Minute
		}
		opErr = cdpRenewWebNotif(sess, mon, captured, ep, !showBrowser, timeout)
	case renewOnly == "edu":
		fmt.Println("→ Renewing EDU token...")
		opErr = cdpRenewEdu(sess, mon, captured, ep, !showBrowser)
	case renewOnly == "graph":
		fmt.Println("→ Renewing GRAPH token...")
		opErr = cdpRunGraph(&sess, &mon, browser.Path, sessionDir, captured, configDir, ep)
	default:
		fmt.Println("→ Full token capture (chromedp)...")
		if firstRun {
			fmt.Println("→ Sign in to Microsoft Teams in the browser window.")
			fmt.Println("  Tokens will be captured automatically after login.")
		}
		timeout := 45 * time.Second
		if showBrowser {
			timeout = 5 * time.Minute
		}
		if err := cdpRenewWebNotif(sess, mon, captured, ep, !showBrowser, timeout); err != nil {
			opErr = err
		} else {
			if eduErr := cdpRenewEdu(sess, mon, captured, ep, !showBrowser); eduErr != nil {
				fmt.Printf("  ⚠ EDU capture warning: %v\n", eduErr)
			}
			if graphErr := cdpRunGraph(&sess, &mon, browser.Path, sessionDir, captured, configDir, ep); graphErr != nil {
				opErr = graphErr
			}
		}
	}

	if eventMode && batchJobs != "" {
		return finishBatch(opErr, interrupted.Load())
	}

	if interrupted.Load() {
		fmt.Println("\n  · Capture cancelled; preserving existing credentials.")
		return 1
	}
	if opErr != nil {
		fmt.Printf("Renewal failed: %v\n", opErr)
		return 1
	}

	fmt.Println()
	if captured.allCaptured() {
		fmt.Println(symOK + " All tokens captured.")
	} else {
		fmt.Println("⚠ Partial tokens — saving what's available.")
	}
	printTokenStatus(captured)

	if err := runSaveTokens(captured, configDir); err != nil {
		fmt.Printf("Error saving tokens: %v\n", err)
		return 1
	}

	fmt.Println()
	fmt.Println("→ Session saved. Next time no login is required.")
	fmt.Println("→ You can now run: ./lazyteams")
	return 0
}
