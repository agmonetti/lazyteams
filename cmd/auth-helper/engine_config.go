package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/agmonetti/lazyteams/internal/auth"
	"github.com/agmonetti/lazyteams/internal/helpers"
)

const (
	engineChromedp   = "chromedp"
	enginePlaywright = "playwright"

	minChromiumMajorVersion = 120
)

type authConfig struct {
	Engine       string
	Browser      string
	BrowserPath  string
	ListBrowsers bool
	EngineSource string
}

type authPrefsSubset struct {
	AuthEngine  string `json:"auth_engine"`
	AuthBrowser string `json:"auth_browser"`
	BrowserPath string `json:"browser_path"`
}

type browserCandidate struct {
	Kind    string // chrome, chromium, edge, brave, custom
	Name    string
	Path    string
	Version string
	Major   int
}

type profileMeta struct {
	Engine        string    `json:"engine"`
	BrowserKind   string    `json:"browser_kind"`
	CanonicalPath string    `json:"canonical_path"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// resolveAuthConfig applies precedence: CLI flags > env vars > prefs.json > default.
func resolveAuthConfig(args []string, configDir string) (authConfig, error) {
	cfg := authConfig{
		Engine:       engineChromedp,
		Browser:      "auto",
		EngineSource: "default",
	}

	// Lowest precedence: prefs.json (invalid values are ignored with a warning
	// rather than silently rewriting the user's file).
	if data, err := os.ReadFile(filepath.Join(configDir, "prefs.json")); err == nil {
		var p authPrefsSubset
		if json.Unmarshal(data, &p) == nil {
			if raw := strings.TrimSpace(p.AuthEngine); raw != "" {
				if v, ok := helpers.NormalizeAuthEngine(raw); ok {
					cfg.Engine = v
					cfg.EngineSource = "prefs"
				} else {
					fmt.Fprintf(os.Stderr, "warning: ignoring invalid auth_engine %q in prefs.json; using default %q\n", raw, engineChromedp)
				}
			}
			if raw := strings.TrimSpace(p.AuthBrowser); raw != "" {
				if v, ok := helpers.NormalizeAuthBrowser(raw); ok {
					cfg.Browser = v
				} else {
					fmt.Fprintf(os.Stderr, "warning: ignoring invalid auth_browser %q in prefs.json; using default \"auto\"\n", raw)
				}
			}
			if v := strings.TrimSpace(p.BrowserPath); v != "" {
				cfg.BrowserPath = v
			}
		}
	}

	// Middle precedence: environment variables
	if v := strings.TrimSpace(os.Getenv("LAZYTEAMS_AUTH_ENGINE")); v != "" {
		cfg.Engine = strings.ToLower(v)
		cfg.EngineSource = "env"
	}
	if v := strings.TrimSpace(os.Getenv("LAZYTEAMS_AUTH_BROWSER")); v != "" {
		cfg.Browser = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("LAZYTEAMS_BROWSER_PATH")); v != "" {
		cfg.BrowserPath = v
	}

	// Highest precedence: CLI flags (supports both --flag val and --flag=val)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--list-browsers":
			cfg.ListBrowsers = true
		case arg == "--engine":
			if i+1 >= len(args) {
				return cfg, fmt.Errorf("missing value for --engine (expected %q or %q)", engineChromedp, enginePlaywright)
			}
			i++
			cfg.Engine = strings.ToLower(strings.TrimSpace(args[i]))
			cfg.EngineSource = "cli"
		case strings.HasPrefix(arg, "--engine="):
			cfg.Engine = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(arg, "--engine=")))
			cfg.EngineSource = "cli"
		case arg == "--browser":
			if i+1 >= len(args) {
				return cfg, fmt.Errorf("missing value for --browser (expected auto, chrome, chromium, edge, brave, or firefox)")
			}
			i++
			cfg.Browser = strings.ToLower(strings.TrimSpace(args[i]))
		case strings.HasPrefix(arg, "--browser="):
			cfg.Browser = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(arg, "--browser=")))
		case arg == "--browser-path":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return cfg, fmt.Errorf("missing value for --browser-path")
			}
			i++
			cfg.BrowserPath = strings.TrimSpace(args[i])
		case strings.HasPrefix(arg, "--browser-path="):
			cfg.BrowserPath = strings.TrimSpace(strings.TrimPrefix(arg, "--browser-path="))
			if cfg.BrowserPath == "" {
				return cfg, fmt.Errorf("missing value for --browser-path")
			}
		}
	}

	if err := helpers.ValidateEngineBrowser(cfg.Engine, cfg.Browser); err != nil {
		return cfg, err
	}
	return cfg, nil
}

var discoverChromiumBrowsersFn = discoverChromiumBrowsers

func discoverChromiumBrowsers() []browserCandidate {
	type probeSpec struct {
		kind  string
		names []string
		paths []string
	}

	var specs []probeSpec
	switch runtime.GOOS {
	case "darwin":
		specs = []probeSpec{
			{kind: "chrome", names: []string{"google-chrome"}, paths: []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}},
			{kind: "edge", names: []string{"microsoft-edge"}, paths: []string{"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"}},
			{kind: "chromium", names: []string{"chromium"}, paths: []string{"/Applications/Chromium.app/Contents/MacOS/Chromium"}},
			{kind: "brave", names: []string{"brave-browser"}, paths: []string{"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser"}},
		}
	case "windows":
		var edgePaths, chromePaths, bravePaths, chromiumPaths []string
		for _, base := range []string{os.Getenv("PROGRAMFILES"), os.Getenv("PROGRAMFILES(X86)"), os.Getenv("LOCALAPPDATA")} {
			if base == "" {
				continue
			}
			edgePaths = append(edgePaths, filepath.Join(base, `Microsoft\Edge\Application\msedge.exe`))
			chromePaths = append(chromePaths, filepath.Join(base, `Google\Chrome\Application\chrome.exe`))
			bravePaths = append(bravePaths, filepath.Join(base, `BraveSoftware\Brave-Browser\Application\brave.exe`))
			chromiumPaths = append(chromiumPaths, filepath.Join(base, `Chromium\Application\chrome.exe`))
		}
		specs = []probeSpec{
			{kind: "edge", names: []string{"msedge.exe"}, paths: edgePaths},
			{kind: "chrome", names: []string{"chrome.exe"}, paths: chromePaths},
			{kind: "brave", names: []string{"brave.exe"}, paths: bravePaths},
			{kind: "chromium", names: []string{"chromium.exe"}, paths: chromiumPaths},
		}
	default: // linux and other unix: chrome -> chromium -> edge -> brave
		specs = []probeSpec{
			{kind: "chrome", names: []string{"google-chrome-stable", "google-chrome"}},
			{kind: "chromium", names: []string{"chromium", "chromium-browser"}},
			{kind: "edge", names: []string{"microsoft-edge-stable", "microsoft-edge"}},
			{kind: "brave", names: []string{"brave-browser", "brave"}},
		}
	}

	seen := map[string]bool{}
	var found []browserCandidate

	add := func(kind, label, binPath string) {
		resolved, err := filepath.EvalSymlinks(binPath)
		if err != nil {
			resolved = binPath
		}
		if seen[resolved] {
			return
		}
		info, err := os.Stat(resolved)
		if err != nil || info.IsDir() {
			return
		}
		seen[resolved] = true
		ver := probeBrowserVersion(binPath)
		found = append(found, browserCandidate{
			Kind:    kind,
			Name:    label,
			Path:    binPath,
			Version: ver,
			Major:   parseChromiumMajor(ver),
		})
	}

	for _, spec := range specs {
		for _, name := range spec.names {
			if p, err := exec.LookPath(name); err == nil {
				add(spec.kind, name, p)
			}
		}
		for _, p := range spec.paths {
			add(spec.kind, filepath.Base(p), p)
		}
	}
	return found
}

var majorVersionRe = regexp.MustCompile(`\b(\d{2,4})\.\d+\.\d+`)

func parseChromiumMajor(version string) int {
	m := majorVersionRe.FindStringSubmatch(version)
	if len(m) < 2 {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

func probeBrowserVersion(binPath string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, binPath, "--version").CombinedOutput()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

func classifyBrowserPath(binPath string) string {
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

// selectChromiumBrowser resolves a Chromium-family executable without ever
// downloading a browser silently.
func selectChromiumBrowser(cfg authConfig) (browserCandidate, error) {
	if cfg.BrowserPath != "" {
		info, err := os.Stat(cfg.BrowserPath)
		if err != nil || info.IsDir() {
			return browserCandidate{}, fmt.Errorf("browser binary not found at %q", cfg.BrowserPath)
		}
		ver := probeBrowserVersion(cfg.BrowserPath)
		major := parseChromiumMajor(ver)
		if major > 0 && major < minChromiumMajorVersion {
			return browserCandidate{}, fmt.Errorf("browser %q (%s) is older than Chromium %d", cfg.BrowserPath, ver, minChromiumMajorVersion)
		}
		kind := cfg.Browser
		if kind == "" || kind == "auto" {
			kind = classifyBrowserPath(cfg.BrowserPath)
		}
		return browserCandidate{
			Kind:    kind,
			Name:    filepath.Base(cfg.BrowserPath),
			Path:    cfg.BrowserPath,
			Version: ver,
			Major:   major,
		}, nil
	}

	candidates := discoverChromiumBrowsersFn()
	var incompatible []browserCandidate
	for _, c := range candidates {
		if cfg.Browser != "auto" && c.Kind != cfg.Browser {
			continue
		}
		if c.Major > 0 && c.Major < minChromiumMajorVersion {
			incompatible = append(incompatible, c)
			continue
		}
		return c, nil
	}
	if len(incompatible) > 0 {
		return browserCandidate{}, fmt.Errorf("found %s (%s) which is older than Chromium %d; upgrade browser or use --engine playwright",
			incompatible[0].Name, incompatible[0].Version, minChromiumMajorVersion)
	}
	if cfg.Browser != "auto" {
		return browserCandidate{}, fmt.Errorf("requested browser %q not found; install it, pass --browser-path, or use --engine playwright", cfg.Browser)
	}
	return browserCandidate{}, errors.New("no compatible Chromium-family browser (Chrome, Chromium, Edge, or Brave >= 120) found; install one, pass --browser-path, or run with --engine playwright")
}

func chromedpSessionPaths(configDir, browserKind string) (sessionDir, lockPath, metaPath string) {
	if browserKind == "" {
		browserKind = "chrome"
	}
	sessionsRoot := filepath.Join(configDir, "sessions")
	name := "chromedp-" + browserKind
	return filepath.Join(sessionsRoot, name),
		filepath.Join(sessionsRoot, name+".lock"),
		filepath.Join(sessionsRoot, name+".meta.json")
}

// verifyAndPinBrowserMeta pins the canonical browser executable path to the
// isolated session profile (0600) so mixed Chrome/Edge launches cannot corrupt
// OS-encrypted cookie stores (e.g. App-Bound Encryption on Windows).
func verifyAndPinBrowserMeta(metaPath, browserKind, execPath string) error {
	canonical, err := filepath.EvalSymlinks(execPath)
	if err != nil {
		canonical = filepath.Clean(execPath)
	}
	if data, err := os.ReadFile(metaPath); err == nil {
		var existing profileMeta
		if json.Unmarshal(data, &existing) == nil && existing.CanonicalPath != "" && existing.CanonicalPath != canonical {
			if runtime.GOOS == "windows" {
				return fmt.Errorf("session profile %s is pinned to %s (cannot reopen with %s due to App-Bound Encryption; clear session or use the original browser)",
					browserKind, existing.CanonicalPath, canonical)
			}
			debugPrintf("  · Updating pinned browser path for %s profile\n", browserKind)
		}
	}
	if err := os.MkdirAll(filepath.Dir(metaPath), 0o700); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(profileMeta{
		Engine:        engineChromedp,
		BrowserKind:   browserKind,
		CanonicalPath: canonical,
		UpdatedAt:     time.Now().UTC(),
	}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(metaPath, payload, 0o600)
}

func playwrightBrowserCacheDirs() []string {
	if custom := strings.TrimSpace(os.Getenv("PLAYWRIGHT_BROWSERS_PATH")); custom != "" && custom != "0" {
		return []string{filepath.Clean(custom)}
	}
	home := helpers.HomeDir()
	var dirs []string
	switch runtime.GOOS {
	case "windows":
		if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
			dirs = append(dirs, filepath.Join(local, "ms-playwright"))
		}
		dirs = append(dirs, filepath.Join(home, "AppData", "Local", "ms-playwright"))
	case "darwin":
		dirs = append(dirs, filepath.Join(home, "Library", "Caches", "ms-playwright"))
	default:
		if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
			dirs = append(dirs, filepath.Join(xdg, "ms-playwright"))
		}
		dirs = append(dirs, filepath.Join(home, ".cache", "ms-playwright"))
	}
	return dirs
}

func playwrightFirefoxInstalled() bool {
	for _, dir := range playwrightBrowserCacheDirs() {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() && strings.HasPrefix(strings.ToLower(entry.Name()), "firefox") {
				return true
			}
		}
	}
	return false
}

func printBrowserList(cfg authConfig, configDir string) {
	fmt.Printf("Config dir:      %s\n", configDir)
	fmt.Printf("Active engine:   %s (source: %s)\n", cfg.Engine, cfg.EngineSource)
	fmt.Printf("Browser choice:  %s\n", cfg.Browser)
	if cfg.BrowserPath != "" {
		fmt.Printf("Browser path:    %s\n", cfg.BrowserPath)
	}
	fmt.Println()
	fmt.Println("Discovered Chromium-family browsers (for chromedp):")
	browsers := discoverChromiumBrowsersFn()
	if len(browsers) == 0 {
		fmt.Println("  (none found)")
	} else {
		for _, b := range browsers {
			status := "ok"
			if b.Major > 0 && b.Major < minChromiumMajorVersion {
				status = fmt.Sprintf("unsupported (< %d)", minChromiumMajorVersion)
			}
			fmt.Printf("  - %-9s %-22s [%s] %s (%s)\n", b.Kind, b.Name, status, b.Path, b.Version)
		}
	}
	fmt.Println()
	fmt.Printf("Playwright Firefox cache present: %t\n", playwrightFirefoxInstalled())
}

// jwtIdentity holds non-secret claims decoded from a Teams/Graph JWT.
type jwtIdentity struct {
	OID         string
	TID         string
	AUD         string
	AppID       string
	Scopes      []string
	Exp         int64
	Nbf         int64
	AccountHint string
}

func parseJWTIdentity(raw string) (jwtIdentity, bool) {
	token := strings.TrimSpace(strings.TrimPrefix(raw, "Bearer "))
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return jwtIdentity{}, false
	}
	payload := parts[1]
	if pad := len(payload) % 4; pad != 0 {
		payload += strings.Repeat("=", 4-pad)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(payload, "="))
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(payload)
		if err != nil {
			return jwtIdentity{}, false
		}
	}
	var rawMap map[string]any
	if json.Unmarshal(decoded, &rawMap) != nil {
		return jwtIdentity{}, false
	}
	str := func(k string) string {
		if v, ok := rawMap[k].(string); ok {
			return v
		}
		return ""
	}
	num := func(k string) int64 {
		if v, ok := rawMap[k].(float64); ok {
			return int64(v)
		}
		return 0
	}
	aud := str("aud")
	if aud == "" {
		if arr, ok := rawMap["aud"].([]any); ok && len(arr) > 0 {
			if s, ok := arr[0].(string); ok {
				aud = s
			}
		}
	}
	var accountHint string
	for _, k := range []string{"upn", "preferred_username", "unique_name", "email"} {
		if h := normalizeAccountHint(str(k)); h != "" {
			accountHint = h
			break
		}
	}
	return jwtIdentity{
		OID:         str("oid"),
		TID:         str("tid"),
		AUD:         aud,
		AppID:       str("appid"),
		Scopes:      strings.Fields(str("scp")),
		Exp:         num("exp"),
		Nbf:         num("nbf"),
		AccountHint: accountHint,
	}, true
}

func normalizeAccountHint(value string) string {
	value = strings.TrimSpace(value)
	if len(value) < 3 || len(value) > 255 || !strings.Contains(value, "@") {
		return ""
	}
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(`<>"'`, r) {
			return ""
		}
	}
	return value
}

type accountIdentity struct {
	AccountHint string
	OID         string
	TID         string
	Source      string
	Consistent  bool
}

// discoverAccountIdentity derives a non-secret account hint + (oid, tid) from:
// 1. In-memory captured Teams JWTs (web + spaces, cross-checked for oid/tid consistency)
// 2. Existing saved credentials in configDir (even if expired, payload identity is still valid)
// 3. Explicit private graph-account file in configDir (fallback)
func discoverAccountIdentity(captured *tokens, configDir string) accountIdentity {
	if captured != nil {
		captured.mu.Lock()
		webTok, spacesTok := captured.webToken, captured.spacesToken
		captured.mu.Unlock()
		if id := identityFromPair(webTok, spacesTok, "teams_live"); id.Consistent || id.Source == "mismatch_oid" || id.Source == "mismatch_tid" {
			return id
		}
	}

	if configDir != "" {
		if set, err := loadCredentialsFromConfigDir(configDir); err == nil && set != nil {
			if id := identityFromPair(set.Web.Token, set.Spaces.Token, "tokens_env"); id.Consistent {
				return id
			}
			if claims, ok := parseJWTIdentity(set.Graph.Token); ok && claims.AccountHint != "" {
				return accountIdentity{
					AccountHint: claims.AccountHint,
					OID:         claims.OID,
					TID:         claims.TID,
					Source:      "tokens_env_graph",
					Consistent:  true,
				}
			}
		}
	}

	if acc := graphAccount(); acc != "" {
		return accountIdentity{
			AccountHint: acc,
			Source:      "graph_account_file",
			Consistent:  true,
		}
	}
	return accountIdentity{Consistent: false, Source: "none"}
}

func identityFromPair(webTok, spacesTok, prefix string) accountIdentity {
	var webClaims, spacesClaims jwtIdentity
	hasWeb, hasSpaces := false, false
	if webTok != "" {
		webClaims, hasWeb = parseJWTIdentity(webTok)
	}
	if spacesTok != "" {
		spacesClaims, hasSpaces = parseJWTIdentity(spacesTok)
	}
	if hasWeb && hasSpaces {
		if webClaims.OID != "" && spacesClaims.OID != "" && webClaims.OID != spacesClaims.OID {
			return accountIdentity{Consistent: false, Source: "mismatch_oid"}
		}
		if webClaims.TID != "" && spacesClaims.TID != "" && webClaims.TID != spacesClaims.TID {
			return accountIdentity{Consistent: false, Source: "mismatch_tid"}
		}
	}
	if hasWeb && webClaims.AccountHint != "" {
		return accountIdentity{
			AccountHint: webClaims.AccountHint,
			OID:         webClaims.OID,
			TID:         webClaims.TID,
			Source:      prefix + "_web_jwt",
			Consistent:  true,
		}
	}
	if hasSpaces && spacesClaims.AccountHint != "" {
		return accountIdentity{
			AccountHint: spacesClaims.AccountHint,
			OID:         spacesClaims.OID,
			TID:         spacesClaims.TID,
			Source:      prefix + "_spaces_jwt",
			Consistent:  true,
		}
	}
	return accountIdentity{Consistent: false, Source: "none"}
}

func loadCredentialsFromConfigDir(configDir string) (*auth.CredentialSet, error) {
	if filepath.Clean(configDir) == filepath.Clean(helpers.ConfigDir()) {
		return auth.LoadCredentialSet()
	}
	// Read tokens.env directly when tests pass a non-ConfigDir path.
	data, err := os.ReadFile(filepath.Join(configDir, "tokens.env"))
	if err != nil {
		return nil, err
	}
	vals := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		parts := strings.SplitN(line, "=", 2)
		if len(parts) == 2 {
			vals[strings.TrimSpace(parts[0])] = auth.UnquoteValue(parts[1])
		}
	}
	return &auth.CredentialSet{
		Graph:  auth.Credential{Token: vals["MS_GRAPH_TOKEN"]},
		Web:    auth.Credential{Token: vals["TEAMS_WEB_TOKEN"]},
		Spaces: auth.Credential{Token: vals["TEAMS_SPACES_TOKEN"]},
	}, nil
}

// validateGraphIdentityBinding enforces (oid, tid) agreement between the Teams
// session and the captured Graph candidate before persistence.
func validateGraphIdentityBinding(candidate auth.GraphCandidate, teamsID accountIdentity) error {
	if !teamsID.Consistent || (teamsID.OID == "" && teamsID.TID == "") {
		return nil
	}
	claims, ok := parseJWTIdentity(candidate.Token)
	if !ok {
		return fmt.Errorf("%w: invalid graph JWT payload", auth.ErrIncompatibleCredential)
	}
	if teamsID.OID != "" && claims.OID != "" && teamsID.OID != claims.OID {
		return fmt.Errorf("%w: graph token account (oid) disagrees with Teams session", auth.ErrIncompatibleCredential)
	}
	if teamsID.TID != "" && claims.TID != "" && teamsID.TID != claims.TID {
		return fmt.Errorf("%w: graph token tenant (tid) disagrees with Teams session", auth.ErrIncompatibleCredential)
	}
	return nil
}
