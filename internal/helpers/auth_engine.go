package helpers

import (
	"fmt"
	"strings"
)

const (
	AuthEngineChromedp   = "chromedp"
	AuthEnginePlaywright = "playwright"
)

// NormalizeAuthEngine returns the canonical lowercase engine name when valid.
func NormalizeAuthEngine(raw string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == AuthEngineChromedp || v == AuthEnginePlaywright {
		return v, true
	}
	return "", false
}

// ValidateAuthEngine enforces explicit valid engine names (chromedp or playwright).
func ValidateAuthEngine(raw string) (string, error) {
	if v, ok := NormalizeAuthEngine(raw); ok {
		return v, nil
	}
	return "", fmt.Errorf("unsupported auth engine %q (expected %q or %q)", strings.TrimSpace(raw), AuthEngineChromedp, AuthEnginePlaywright)
}

// NormalizeAuthBrowser returns the canonical lowercase browser choice when valid.
func NormalizeAuthBrowser(raw string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "auto", "chrome", "chromium", "edge", "brave", "firefox":
		return v, true
	default:
		return "", false
	}
}

// ValidateAuthBrowser enforces supported browser selection values.
func ValidateAuthBrowser(raw string) (string, error) {
	if v, ok := NormalizeAuthBrowser(raw); ok {
		return v, nil
	}
	return "", fmt.Errorf("unsupported browser %q (expected auto, chrome, chromium, edge, brave, or firefox)", strings.TrimSpace(raw))
}

// ValidateEngineBrowser enforces coherent engine/browser pairings across both
// the TUI and auth-helper without implicit fallbacks or engine switching.
func ValidateEngineBrowser(engine, browser string) error {
	eng, err := ValidateAuthEngine(engine)
	if err != nil {
		return err
	}
	if strings.TrimSpace(browser) == "" {
		return nil
	}
	brw, err := ValidateAuthBrowser(browser)
	if err != nil {
		return err
	}
	if eng == AuthEngineChromedp && brw == "firefox" {
		return fmt.Errorf("browser %q requires --engine playwright", brw)
	}
	if eng == AuthEnginePlaywright && brw != "auto" && brw != "firefox" {
		return fmt.Errorf("browser %q requires --engine chromedp", brw)
	}
	return nil
}
