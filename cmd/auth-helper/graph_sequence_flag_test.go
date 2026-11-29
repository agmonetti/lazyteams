package main

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	playwright "github.com/mxschmitt/playwright-go"
)

func TestGraphSequenceFlagAllowsFullCaptureWithoutBatchProtocol(t *testing.T) {
	oldArgs, oldMode, oldSequence, oldInstall := os.Args, eventMode, graphSequenceMode, runPlaywrightInstall
	t.Cleanup(func() {
		os.Args, eventMode, graphSequenceMode, runPlaywrightInstall = oldArgs, oldMode, oldSequence, oldInstall
	})
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	os.Args = []string{"lazyteams-auth", "--engine", "playwright", "--graph-sequence", "--show"}
	eventMode, graphSequenceMode = false, false
	called := false
	runPlaywrightInstall = func(...*playwright.RunOptions) error {
		called = true
		return errors.New("stop before launching browser")
	}
	if code := run(); code != 1 || !called || eventMode || !graphSequenceMode {
		t.Fatalf("exit=%d reached-install=%v batch-protocol=%v sequence=%v", code, called, eventMode, graphSequenceMode)
	}
}

func TestGraphSequenceFlagPrintsLabelsWithoutEvents(t *testing.T) {
	oldMode, oldSequence, oldErr := eventMode, graphSequenceMode, os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	eventMode, graphSequenceMode, os.Stderr = false, true, w
	t.Cleanup(func() { eventMode, graphSequenceMode, os.Stderr = oldMode, oldSequence, oldErr; r.Close(); w.Close() })
	s := &graphSequence{}
	s.event("signin_clicked")
	s.candidate()
	graphDiagnostic("candidate_rejected", "bootstrap_scopes")
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out), "graph_seq=signin_clicked\ngraph_seq=page_graph_request\ngraph_candidate=login_unknown,query_unknown\ngraph_diagnostic stage=candidate_rejected reason=bootstrap_scopes\n"; got != want {
		t.Fatalf("diagnostics = %q", got)
	}
	if strings.Contains(string(out), `"version"`) {
		t.Fatal("batch JSONL leaked into diagnostic mode")
	}
}
