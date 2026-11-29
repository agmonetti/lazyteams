package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agmonetti/lazyteams/internal/auth"
	"github.com/mxschmitt/playwright-go"
)

func syntheticGraphCandidate(claims map[string]string) auth.GraphCandidate {
	payload, _ := json.Marshal(claims)
	return auth.GraphCandidate{
		Token:      "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature",
		RequestURL: "https://graph.microsoft.com/v1.0/me",
		PageURL:    "https://developer.microsoft.com/en-us/graph/graph-explorer",
		ClientID:   auth.GraphExplorerClientID,
	}
}

func TestGraphPersistenceDiagnosisMatchesValidatorClauses(t *testing.T) {
	base := map[string]string{"aud": "https://graph.microsoft.com", "appid": auth.GraphExplorerClientID,
		"oid": "fixture-account", "tid": "fixture-tenant", "scp": "User.Read Team.ReadBasic.All Channel.ReadBasic.All Chat.ReadBasic"}
	cases := []struct {
		name, wantStage, wantReason string
		change                      func(*auth.GraphCandidate, map[string]string, *auth.Credential)
	}{
		{"request", "candidate_rejected", "request_origin", func(c *auth.GraphCandidate, _ map[string]string, _ *auth.Credential) {
			c.RequestURL = "https://evil.invalid/me"
		}},
		{"page", "candidate_rejected", "page_origin", func(c *auth.GraphCandidate, _ map[string]string, _ *auth.Credential) {
			c.PageURL = "https://evil.invalid/graph/graph-explorer"
		}},
		{"audience", "candidate_rejected", "audience", func(_ *auth.GraphCandidate, claims map[string]string, _ *auth.Credential) {
			claims["aud"] = "fixture-audience"
		}},
		{"application", "candidate_rejected", "application", func(_ *auth.GraphCandidate, claims map[string]string, _ *auth.Credential) {
			claims["appid"] = "fixture-app"
		}},
		{"bootstrap", "candidate_rejected", "bootstrap_scopes", func(_ *auth.GraphCandidate, claims map[string]string, _ *auth.Credential) {
			claims["scp"] = "User.Read Chat.ReadBasic"
		}},
		{"chat", "candidate_rejected", "chat_scope", func(_ *auth.GraphCandidate, claims map[string]string, _ *auth.Credential) {
			claims["scp"] = "User.Read Team.ReadBasic.All Channel.ReadBasic.All"
		}},
		{"identity", "candidate_rejected", "baseline_missing_identity", func(_ *auth.GraphCandidate, claims map[string]string, baseline *auth.Credential) {
			delete(claims, "oid")
			baseline.Token = "old"
		}},
		{"metadata", "candidate_rejected", "baseline_metadata", func(_ *auth.GraphCandidate, _ map[string]string, baseline *auth.Credential) {
			baseline.Token = "old"
			baseline.Account = "other-account"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claims := make(map[string]string, len(base))
			for key, value := range base {
				claims[key] = value
			}
			baseline := &auth.Credential{}
			candidate := syntheticGraphCandidate(claims)
			tc.change(&candidate, claims, baseline)
			// Recreate the synthetic token after changing claims, not the URLs.
			candidate.Token = syntheticGraphCandidate(claims).Token
			var previous *auth.Credential
			if baseline.Token != "" {
				previous = baseline
			}
			_, err := auth.ValidateGraphCandidate(candidate, previous)
			if !errors.Is(err, auth.ErrIncompatibleCredential) {
				t.Fatalf("expected rejection: %v", err)
			}
			stage, reason := graphPersistenceDiagnosis(err)
			if stage != tc.wantStage || reason != tc.wantReason {
				t.Fatalf("diagnosis = %s/%s, want %s/%s", stage, reason, tc.wantStage, tc.wantReason)
			}
		})
	}
	for _, tc := range []struct {
		err           error
		stage, reason string
	}{
		{errors.New("write error fixture-identifier"), "persistence_error", "other"},
		{errors.New(auth.ErrIncompatibleCredential.Error() + " metadata"), "persistence_error", "other"},
		{auth.ErrIncompatibleCredential, "persistence_error", "other"},
	} {
		stage, reason := graphPersistenceDiagnosis(tc.err)
		if stage != tc.stage || reason != tc.reason {
			t.Fatalf("unknown diagnosis = %s/%s", stage, reason)
		}
	}
	stage, reason := graphPersistenceDiagnosis(errors.Join(auth.ErrIncompatibleCredential, errors.New("metadata")))
	if stage != "persistence_error" || reason != "other" {
		t.Fatal("unknown wrapped error misclassified")
	}
	stage, reason = graphPersistenceDiagnosis(fmt.Errorf("%w metadata", auth.ErrIncompatibleCredential))
	if stage != "persistence_error" || reason != "baseline_metadata" {
		t.Fatal("merge error misclassified")
	}
}

func TestGraphListenerSelectsFirstBearerBeforeScopeValidation(t *testing.T) {
	candidate := syntheticGraphCandidate(map[string]string{
		"aud": "https://graph.microsoft.com", "appid": auth.GraphExplorerClientID,
		"scp": "User.Read", // A Graph Explorer /me request can be narrower than the validator requires.
	})
	selected, ok := graphRequestCandidate(candidate.Token, candidate.RequestURL, candidate.PageURL, "Bearer "+candidate.Token, true)
	if !ok {
		t.Fatal("listener no longer accepts the first main-frame Graph request")
	}
	if _, err := auth.ValidateGraphCandidate(selected, nil); !errors.Is(err, auth.ErrIncompatibleCredential) {
		t.Fatal("bootstrap-only candidate unexpectedly passed validation")
	} else if stage, reason := graphPersistenceDiagnosis(err); stage != "candidate_rejected" || reason != "bootstrap_scopes" {
		t.Fatalf("unexpected rejection category: %s/%s", stage, reason)
	}
}

func TestProductionGraphLifecycleDoesNotReopenAfterScopesRejection(t *testing.T) {
	oldRunner, oldCapture, oldOutcome, oldPersist := runGraphLifecycleRunner, runBatchGraphCapture, runBatchGraphOutcome, persistGraphCandidate
	t.Cleanup(func() {
		runGraphLifecycleRunner, runBatchGraphCapture, runBatchGraphOutcome, persistGraphCandidate = oldRunner, oldCapture, oldOutcome, oldPersist
	})
	bad := syntheticGraphCandidate(map[string]string{"aud": "https://graph.microsoft.com", "appid": auth.GraphExplorerClientID, "scp": "User.Read"})
	captured := &tokens{}
	captureCalls := 0
	runBatchGraphCapture = func(_ playwright.Page, got *tokens, _ bool) error {
		captureCalls++
		candidate := bad
		selected, ok := graphRequestCandidate(candidate.Token, candidate.RequestURL, candidate.PageURL, "Bearer "+candidate.Token, true)
		if !ok {
			t.Fatal("synthetic Graph request was not accepted by listener")
		}
		captureGraphCandidate(got, selected.Token, selected.RequestURL, selected.PageURL)
		return nil
	}
	runBatchGraphOutcome = func(playwright.Page, *tokens, time.Duration) string { return "ready" }
	persisted := ""
	persistGraphCandidate = func(_ string, candidate auth.GraphCandidate) (*auth.CredentialSet, error) {
		if _, err := auth.ValidateGraphCandidate(candidate, nil); err != nil {
			return nil, err
		}
		persisted = candidate.Token
		return &auth.CredentialSet{Generation: 2}, nil
	}
	runGraphLifecycleRunner = runGraphLifecycle
	_, _, err := runBatchJobsState(nil, t.TempDir(), "graph", nil, nil, captured, t.TempDir())
	if !errors.Is(err, auth.ErrIncompatibleCredential) {
		t.Fatalf("lifecycle error = %v, want scopes rejection", err)
	}
	if captureCalls != 1 || persisted != "" || captured.graphToken != "" {
		t.Fatalf("captures=%d persisted=%v graph token persisted=%v", captureCalls, persisted != "", captured.graphToken != "")
	}
}

func TestGraphAlreadyVisibleWaitsInPlaceAndEmitsInteraction(t *testing.T) {
	withBatchEvents(t)
	oldRunner, oldCapture, oldOutcome, oldVisibleOutcome := runGraphLifecycleRunner, runBatchGraphCapture, runBatchGraphOutcome, runBatchVisibleGraphOutcome
	oldPersist, oldClose, oldNewPage := persistGraphCandidate, runBatchContextClose, runBatchContextNewPage
	t.Cleanup(func() {
		runGraphLifecycleRunner, runBatchGraphCapture, runBatchGraphOutcome, runBatchVisibleGraphOutcome = oldRunner, oldCapture, oldOutcome, oldVisibleOutcome
		persistGraphCandidate, runBatchContextClose, runBatchContextNewPage = oldPersist, oldClose, oldNewPage
	})
	captureCalls, closeCalls, newPageCalls, waits := 0, 0, 0, 0
	runGraphLifecycleRunner = runGraphLifecycle
	runBatchGraphCapture = func(_ playwright.Page, _ *tokens, autoClick bool) error {
		captureCalls++
		if autoClick {
			t.Fatal("visible start used headless capture mode")
		}
		return nil
	}
	runBatchGraphOutcome = func(playwright.Page, *tokens, time.Duration) string {
		t.Fatal("visible start used headless outcome wait")
		return ""
	}
	runBatchVisibleGraphOutcome = func(_ playwright.Page, captured *tokens, _ time.Duration) string {
		waits++
		captureGraphCandidate(captured, "synthetic", "https://graph.microsoft.com/v1.0/me", "https://developer.microsoft.com/en-us/graph/graph-explorer")
		return "ready"
	}
	persistGraphCandidate = func(string, auth.GraphCandidate) (*auth.CredentialSet, error) {
		return &auth.CredentialSet{Generation: 2}, nil
	}
	runBatchContextClose = func(playwright.BrowserContext) error { closeCalls++; return nil }
	runBatchContextNewPage = func(playwright.BrowserContext) (playwright.Page, error) { newPageCalls++; return nil, nil }
	captured := &tokens{browserVisible: true}
	_, _, err := runBatchJobsState(nil, t.TempDir(), "graph", nil, nil, captured, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if finishBatch(nil, false) != 0 {
		t.Fatal("visible capture did not complete")
	}
	if captureCalls != 1 || waits != 1 || closeCalls != 0 || newPageCalls != 0 || captured.graphToken != "synthetic" {
		t.Fatalf("capture=%d waits=%d close=%d newPage=%d graphCaptured=%v", captureCalls, waits, closeCalls, newPageCalls, captured.graphToken == "synthetic")
	}
	assertBatchEvents(t, decodeBatchEvents(t), []auth.AuthEvent{
		{Version: auth.EventVersion, BatchID: "batch", Provider: "graph", Generation: 1, Event: "interaction_required", State: "interaction_required", ErrorCode: "interaction_required"},
		{Version: auth.EventVersion, BatchID: "batch", Provider: "graph", Generation: 2, Event: "credential_ready", State: "ready"},
		{Version: auth.EventVersion, BatchID: "batch", Provider: "batch", Generation: 2, Event: "completed", State: "completed"},
	})
}

type graphPagesContext struct {
	playwright.BrowserContext
	pages []playwright.Page
}

func (c *graphPagesContext) Pages() []playwright.Page                { return c.pages }
func (c *graphPagesContext) OnClose(func(playwright.BrowserContext)) {}

func TestVisibleFallbackReusesPersistentContextPage(t *testing.T) {
	oldRunner, oldCapture, oldOutcome, oldVisibleOutcome := runGraphLifecycleRunner, runBatchGraphCapture, runBatchGraphOutcome, runBatchVisibleGraphOutcome
	oldPersist, oldOpen, oldClose, oldPages, oldNewPage, oldRegister := persistGraphCandidate, runOpenPersistentContext, runBatchContextClose, runBatchContextPages, runBatchContextNewPage, runBatchRegisterInterceptor
	t.Cleanup(func() {
		runGraphLifecycleRunner, runBatchGraphCapture, runBatchGraphOutcome, runBatchVisibleGraphOutcome = oldRunner, oldCapture, oldOutcome, oldVisibleOutcome
		persistGraphCandidate, runOpenPersistentContext = oldPersist, oldOpen
		runBatchContextClose, runBatchContextPages, runBatchContextNewPage, runBatchRegisterInterceptor = oldClose, oldPages, oldNewPage, oldRegister
	})
	initialPage := &graphTestPage{}
	visiblePage := &graphTestPage{}
	visibleCtx := &graphPagesContext{pages: []playwright.Page{visiblePage}}
	captureCalls, closeCalls, newPageCalls := 0, 0, 0
	runGraphLifecycleRunner = runGraphLifecycle
	runBatchGraphCapture = func(_ playwright.Page, captured *tokens, autoClick bool) error {
		captureCalls++
		if captureCalls == 1 && autoClick {
			return errGraphInteractionRequired
		}
		if autoClick {
			t.Fatal("visible fallback used headless capture mode")
		}
		captureGraphCandidate(captured, "synthetic", "https://graph.microsoft.com/v1.0/me", "https://developer.microsoft.com/en-us/graph/graph-explorer")
		return nil
	}
	runBatchGraphOutcome = func(playwright.Page, *tokens, time.Duration) string { return "timeout" }
	runBatchVisibleGraphOutcome = func(page playwright.Page, _ *tokens, _ time.Duration) string {
		if page != visiblePage {
			t.Fatal("fallback did not reuse the persistent context's existing page")
		}
		return "ready"
	}
	persistGraphCandidate = func(string, auth.GraphCandidate) (*auth.CredentialSet, error) {
		return &auth.CredentialSet{Generation: 3}, nil
	}
	runOpenPersistentContext = func(*playwright.Playwright, string, bool) (playwright.BrowserContext, error) { return visibleCtx, nil }
	runBatchContextClose = func(playwright.BrowserContext) error { closeCalls++; return nil }
	runBatchContextPages = func(ctx playwright.BrowserContext) []playwright.Page { return ctx.Pages() }
	runBatchContextNewPage = func(playwright.BrowserContext) (playwright.Page, error) { newPageCalls++; return &graphTestPage{}, nil }
	runBatchRegisterInterceptor = func(playwright.BrowserContext, *tokens) {}
	captured := &tokens{}
	_, _, err := runBatchJobsState(nil, t.TempDir(), "graph", initialPage, &graphPagesContext{}, captured, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if captureCalls != 2 || closeCalls != 1 || newPageCalls != 0 || captured.graphToken != "synthetic" {
		t.Fatalf("capture=%d close=%d newPage=%d captured=%v", captureCalls, closeCalls, newPageCalls, captured.graphToken == "synthetic")
	}
}

type graphTestPage struct{ playwright.Page }

func TestGraphDiagnosticOutputIsCategorical(t *testing.T) {
	withBatchEvents(t)
	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = oldStderr; r.Close(); w.Close() })
	oldRunner, oldPersist, oldCapture, oldOutcome := runGraphLifecycleRunner, persistGraphCandidate, runBatchGraphCapture, runBatchGraphOutcome
	t.Cleanup(func() {
		runGraphLifecycleRunner, persistGraphCandidate, runBatchGraphCapture, runBatchGraphOutcome = oldRunner, oldPersist, oldCapture, oldOutcome
	})
	secret := "secret-token-fixture"
	identifier := "private-identifier-fixture"
	captured := &tokens{graphCandidate: &auth.GraphCandidate{Token: secret, PageURL: identifier}}
	persistGraphCandidate = func(string, auth.GraphCandidate) (*auth.CredentialSet, error) {
		return nil, errors.Join(auth.ErrIncompatibleCredential, errors.New("graph token lacks chat permission "+secret+identifier))
	}
	runGraphLifecycleRunner = func(_ time.Duration, _ func() (string, error), _ func() (string, error), persist func() error, _ func() error, _ func() bool) error {
		return persist()
	}
	_, _, _ = runBatchJobsState(nil, t.TempDir(), "graph", nil, nil, captured, t.TempDir())
	candidate := syntheticGraphCandidate(map[string]string{"oid": identifier})
	candidate.PageURL = "https://evil.invalid/" + identifier
	candidate.Token += secret
	captured.graphCandidate = &candidate
	persistGraphCandidate = func(_ string, c auth.GraphCandidate) (*auth.CredentialSet, error) {
		_, err := auth.ValidateGraphCandidate(c, nil)
		return nil, err
	}
	_, _, _ = runBatchJobsState(nil, t.TempDir(), "graph", nil, nil, captured, t.TempDir())
	persistGraphCandidate = func(string, auth.GraphCandidate) (*auth.CredentialSet, error) {
		return nil, auth.ErrIncompatibleCredential
	}
	runGraphLifecycleRunner = func(_ time.Duration, headless func() (string, error), _ func() (string, error), _ func() error, _ func() error, _ func() bool) error {
		_, _ = headless()
		return errGraphTimeout
	}
	runBatchGraphCapture = func(playwright.Page, *tokens, bool) error { return nil }
	runBatchGraphOutcome = func(playwright.Page, *tokens, time.Duration) string { return "timeout" }
	_, _, _ = runBatchJobsState(nil, t.TempDir(), "graph", nil, nil, &tokens{}, t.TempDir())
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out), "graph_diagnostic stage=persistence_error reason=other\ngraph_validation=unknown\ngraph_diagnostic stage=candidate_rejected reason=page_origin\ngraph_validation=page_origin\ngraph_diagnostic stage=timeout reason=waiting_for_candidate\n"; got != want {
		t.Fatalf("diagnostics = %q, want %q", got, want)
	}
	if strings.Contains(string(out), secret) || strings.Contains(string(out), identifier) {
		t.Fatal("diagnostic leaked sensitive input")
	}
}
