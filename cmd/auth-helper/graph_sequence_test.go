package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestGraphSequenceUnknownUntilConfirmed(t *testing.T) {
	oldMode, oldErr := eventMode, os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	eventMode, os.Stderr = true, w
	t.Cleanup(func() { eventMode, os.Stderr = oldMode, oldErr; r.Close(); w.Close() })
	s := &graphSequence{}
	s.event("signin_clicked")
	s.event("account_selected") // selection alone cannot complete login
	s.candidate()
	s.mu.Lock()
	s.login = true
	s.mu.Unlock()
	s.event("login_completed")
	s.mu.Lock()
	s.helperAttempt = true
	s.mu.Unlock()
	s.candidate() // request during Playwright click is not proven post-click
	s.markQuery("run_query_helper")
	s.candidate()
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	want := "graph_seq=signin_clicked\ngraph_seq=account_selected\ngraph_seq=page_graph_request\ngraph_candidate=login_unknown,query_unknown\ngraph_seq=login_completed\ngraph_candidate=login_post_login,query_unknown\ngraph_seq=run_query_helper\ngraph_candidate=login_post_login,query_post_query\n"
	if string(out) != want {
		t.Fatalf("sequence labels differ: %q", out)
	}
	if strings.Contains(string(out), "Bearer") {
		t.Fatal("sensitive output")
	}
}
