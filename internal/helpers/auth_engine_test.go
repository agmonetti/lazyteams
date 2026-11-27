package helpers

import (
	"strings"
	"testing"
)

func TestValidateAuthEngineAndBrowserCoherence(t *testing.T) {
	for _, valid := range []string{"chromedp", "Chromedp", " playwright "} {
		got, err := ValidateAuthEngine(valid)
		if err != nil {
			t.Fatalf("ValidateAuthEngine(%q) unexpected error: %v", valid, err)
		}
		if got != strings.ToLower(strings.TrimSpace(valid)) {
			t.Fatalf("ValidateAuthEngine(%q) = %q", valid, got)
		}
	}

	for _, invalid := range []string{"", "   ", "firefox", "chrome", "bogus"} {
		if _, err := ValidateAuthEngine(invalid); err == nil {
			t.Fatalf("ValidateAuthEngine(%q) expected error, got nil", invalid)
		}
	}

	validPairs := [][2]string{
		{"chromedp", ""},
		{"chromedp", "auto"},
		{"chromedp", "chrome"},
		{"chromedp", "chromium"},
		{"chromedp", "edge"},
		{"chromedp", "brave"},
		{"playwright", ""},
		{"playwright", "auto"},
		{"playwright", "firefox"},
	}
	for _, pair := range validPairs {
		if err := ValidateEngineBrowser(pair[0], pair[1]); err != nil {
			t.Fatalf("ValidateEngineBrowser(%q, %q) unexpected error: %v", pair[0], pair[1], err)
		}
	}

	invalidPairs := []struct {
		engine  string
		browser string
		wantSub string
	}{
		{"chromedp", "firefox", "--engine playwright"},
		{"playwright", "chrome", "--engine chromedp"},
		{"playwright", "chromium", "--engine chromedp"},
		{"playwright", "edge", "--engine chromedp"},
		{"playwright", "brave", "--engine chromedp"},
		{"bogus", "auto", "unsupported auth engine"},
		{"chromedp", "safari", "unsupported browser"},
	}
	for _, tc := range invalidPairs {
		err := ValidateEngineBrowser(tc.engine, tc.browser)
		if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("ValidateEngineBrowser(%q, %q) = %v, want error containing %q", tc.engine, tc.browser, err, tc.wantSub)
		}
	}
}
