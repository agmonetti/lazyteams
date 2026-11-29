package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/agmonetti/lazyteams/internal/helpers"
)

const (
	SilentRenewalAvailable           = "Available"
	SilentRenewalSetupRequired       = "Setup required"
	SilentRenewalInteractionRequired = "Interaction required"
	SilentRenewalUnknown             = "Unknown"
)

type sessionProfileMeta struct {
	Engine        string `json:"engine"`
	BrowserKind   string `json:"browser_kind"`
	CanonicalPath string `json:"canonical_path"`
}

func effectiveAuthBrowser(p Preferences) string {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("LAZYTEAMS_AUTH_BROWSER"))); v != "" {
		return v
	}
	if v := strings.ToLower(strings.TrimSpace(p.AuthBrowser)); v != "" {
		return v
	}
	return "auto"
}

func effectiveBrowserPath(p Preferences) string {
	if v := strings.TrimSpace(os.Getenv("LAZYTEAMS_BROWSER_PATH")); v != "" {
		return v
	}
	return strings.TrimSpace(p.BrowserPath)
}

func classifyBrowserKindFromPath(binPath string) string {
	lower := strings.ToLower(binPath)
	switch {
	case strings.Contains(lower, "msedge") || strings.Contains(lower, "edge"):
		return "edge"
	case strings.Contains(lower, "brave"):
		return "brave"
	case strings.Contains(lower, "chromium"):
		return "chromium"
	case strings.Contains(lower, "chrome"):
		return "chrome"
	default:
		return "custom"
	}
}

func platformChromiumKindOrder() []string {
	switch runtime.GOOS {
	case "windows":
		return []string{"edge", "chrome", "brave", "chromium", "custom"}
	case "darwin":
		return []string{"chrome", "edge", "chromium", "brave", "custom"}
	default:
		return []string{"chrome", "chromium", "edge", "brave", "custom"}
	}
}

func regularNonEmptyFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}

func canonicalPathOrClean(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

func (m Model) hasInteractionBlockFor(engine string) bool {
	hasBlock := false
	for _, st := range m.capabilities {
		if st == CapabilityInteractionNeeded {
			hasBlock = true
			break
		}
	}
	if !hasBlock {
		return false
	}
	return m.interactionEngine == "" || m.interactionEngine == engine
}

// evaluateSilentRenewalStatus inspects only local non-secret profile structure
// and metadata for the selected engine/browser. It never reads cookie/token
// contents, never launches a browser, and never contacts Microsoft.
func evaluateSilentRenewalStatus(configDir string, prefs Preferences, interactionBlocked bool) string {
	engine, _ := effectiveAuthEngine(prefs)
	browser := effectiveAuthBrowser(prefs)
	browserPath := effectiveBrowserPath(prefs)

	if err := helpers.ValidateEngineBrowser(engine, browser); err != nil {
		return SilentRenewalUnknown
	}
	if engine == helpers.AuthEnginePlaywright {
		return evaluatePlaywrightSilentRenewal(configDir, browser, interactionBlocked)
	}
	if engine != helpers.AuthEngineChromedp {
		return SilentRenewalUnknown
	}
	return evaluateChromedpSilentRenewal(configDir, browser, browserPath, interactionBlocked)
}

func evaluatePlaywrightSilentRenewal(configDir, browser string, interactionBlocked bool) string {
	if browser != "" && browser != "auto" && browser != "firefox" {
		return SilentRenewalUnknown
	}
	sessionDir := filepath.Join(configDir, "browser-session")
	info, err := os.Stat(sessionDir)
	if err != nil || !info.IsDir() {
		if interactionBlocked {
			return SilentRenewalInteractionRequired
		}
		return SilentRenewalSetupRequired
	}
	entries, err := os.ReadDir(sessionDir)
	if err != nil || len(entries) == 0 {
		if interactionBlocked {
			return SilentRenewalInteractionRequired
		}
		return SilentRenewalSetupRequired
	}
	if interactionBlocked {
		return SilentRenewalInteractionRequired
	}
	// Require Firefox's initialized cookie store (not just empty dirs or lock files).
	if regularNonEmptyFile(filepath.Join(sessionDir, "cookies.sqlite")) {
		return SilentRenewalAvailable
	}
	return SilentRenewalUnknown
}

func evaluateChromedpSilentRenewal(configDir, browser, browserPath string, interactionBlocked bool) string {
	if browser == "firefox" {
		return SilentRenewalUnknown
	}

	sessionsRoot := filepath.Join(configDir, "sessions")
	var candidateKinds []string
	if browser != "" && browser != "auto" {
		candidateKinds = []string{browser}
	} else if browserPath != "" {
		candidateKinds = []string{classifyBrowserKindFromPath(browserPath)}
	} else {
		candidateKinds = platformChromiumKindOrder()
	}

	// Find the first existing profile directory for the target browser(s).
	// Ignore standalone .lock or .meta.json files: locks are never proof of a session.
	var foundKind, foundDir, foundMeta string
	for _, kind := range candidateKinds {
		dir := filepath.Join(sessionsRoot, "chromedp-"+kind)
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			if entries, readErr := os.ReadDir(dir); readErr == nil && len(entries) > 0 {
				foundKind = kind
				foundDir = dir
				foundMeta = filepath.Join(sessionsRoot, "chromedp-"+kind+".meta.json")
				break
			}
		}
	}

	if foundDir == "" {
		if interactionBlocked {
			return SilentRenewalInteractionRequired
		}
		return SilentRenewalSetupRequired
	}

	if interactionBlocked {
		return SilentRenewalInteractionRequired
	}

	// Require valid, compatible metadata pinning the profile to chromedp and an
	// existing compatible browser executable.
	rawMeta, err := os.ReadFile(foundMeta)
	if err != nil {
		return SilentRenewalUnknown
	}
	var meta sessionProfileMeta
	if json.Unmarshal(rawMeta, &meta) != nil {
		return SilentRenewalUnknown
	}
	if meta.Engine != "chromedp" || meta.BrowserKind != foundKind || strings.TrimSpace(meta.CanonicalPath) == "" {
		return SilentRenewalUnknown
	}
	binInfo, err := os.Stat(meta.CanonicalPath)
	if err != nil || binInfo.IsDir() {
		return SilentRenewalUnknown
	}
	if browserPath != "" {
		if canonicalPathOrClean(browserPath) != canonicalPathOrClean(meta.CanonicalPath) {
			return SilentRenewalUnknown
		}
	}

	// Verify Chromium actually initialized its cookie store (Linux/macOS use
	// Default/Cookies; Windows/newer Chromium may use Default/Network/Cookies).
	hasCookies := regularNonEmptyFile(filepath.Join(foundDir, "Default", "Cookies")) ||
		regularNonEmptyFile(filepath.Join(foundDir, "Default", "Network", "Cookies"))
	if !hasCookies {
		return SilentRenewalUnknown
	}
	return SilentRenewalAvailable
}

func (m *Model) refreshSilentRenewalStatus() {
	engine, _ := effectiveAuthEngine(m.prefs)
	m.silentRenewalStatus = evaluateSilentRenewalStatus(
		helpers.ConfigDir(),
		m.prefs,
		m.hasInteractionBlockFor(engine),
	)
}

// credentialsSummary returns a concise human-readable summary of current
// credential availability, independent of browser session reusability.
func (m Model) credentialsSummary() string {
	order := []string{CapabilityGraph, CapabilityWeb, CapabilityNotif, CapabilityEDU}
	ready := 0
	missing := 0
	interaction := false
	var issues []string
	for _, capName := range order {
		st := m.capabilities[capName]
		switch st {
		case CapabilityReady:
			ready++
		case CapabilityMissing, "":
			missing++
			issues = append(issues, capName)
		case CapabilityInteractionNeeded:
			interaction = true
			issues = append(issues, capName)
		default:
			issues = append(issues, capName)
		}
	}
	switch {
	case ready == len(order):
		return "Ready"
	case interaction:
		return "Interaction required (" + strings.Join(issues, ", ") + ")"
	case missing == len(order):
		return "Missing"
	default:
		return "Partial (" + strings.Join(issues, ", ") + " unavailable)"
	}
}
