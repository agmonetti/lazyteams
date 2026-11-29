package main

import (
	"fmt"
	"os"
	"strings"
	"sync"

	playwright "github.com/mxschmitt/playwright-go"
)

// Diagnostic state is scoped to one Graph navigation; it never stores credentials.
type graphSequence struct {
	mu                          sync.Mutex
	login, query, helperAttempt bool
}

func (s *graphSequence) event(label string) {
	if !eventMode && !graphSequenceMode {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintln(os.Stderr, "graph_seq="+label)
}

func (s *graphSequence) markLogin(page playwright.Page) {
	if page.IsClosed() || !strings.HasPrefix(page.URL(), "https://developer.microsoft.com/en-us/graph/graph-explorer") {
		return
	}
	// A selected Microsoft account is not a Graph Explorer session.
	control := page.Locator(`button[aria-label="Sign out"], button[aria-label="Sign out of Graph Explorer"]`)
	if graphUniqueVisible(control) {
		s.mu.Lock()
		if !s.login {
			s.login = true
			if eventMode || graphSequenceMode {
				fmt.Fprintln(os.Stderr, "graph_seq=login_completed")
			}
		}
		s.mu.Unlock()
	}
}

func (s *graphSequence) markQuery(label string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.query = true
	if eventMode || graphSequenceMode {
		fmt.Fprintln(os.Stderr, "graph_seq="+label)
	}
}

func (s *graphSequence) candidate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !eventMode && !graphSequenceMode {
		return
	}
	if !s.helperAttempt && !s.query {
		fmt.Fprintln(os.Stderr, "graph_seq=page_graph_request")
	}
	login, query := "unknown", "unknown"
	if s.login {
		login = "post_login"
	}
	if s.query {
		query = "post_query"
	}
	fmt.Fprintf(os.Stderr, "graph_candidate=login_%s,query_%s\n", login, query)
}
