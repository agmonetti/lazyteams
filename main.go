package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/agmonetti/lazyteams/internal/auth"
	"github.com/agmonetti/lazyteams/internal/graph"
	"github.com/agmonetti/lazyteams/internal/helpers"
	"github.com/agmonetti/lazyteams/internal/ui"
	"github.com/agmonetti/lazyteams/internal/version"
	tea "github.com/charmbracelet/bubbletea"
)

// applyCLIAuthFlags validates CLI/env auth overrides and applies temporary
// CLI overrides to the current process environment without touching prefs.json.
func applyCLIAuthFlags(args []string) error {
	var cliEngine, cliBrowser, cliBrowserPath string
	var hasEngine, hasBrowser, hasBrowserPath bool

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--engine":
			if i+1 >= len(args) {
				return fmt.Errorf("missing value for --engine (expected %q or %q)", helpers.AuthEngineChromedp, helpers.AuthEnginePlaywright)
			}
			i++
			cliEngine = args[i]
			hasEngine = true
		case strings.HasPrefix(arg, "--engine="):
			cliEngine = strings.TrimPrefix(arg, "--engine=")
			hasEngine = true
		case arg == "--browser":
			if i+1 >= len(args) {
				return fmt.Errorf("missing value for --browser (expected auto, chrome, chromium, edge, brave, or firefox)")
			}
			i++
			cliBrowser = args[i]
			hasBrowser = true
		case strings.HasPrefix(arg, "--browser="):
			cliBrowser = strings.TrimPrefix(arg, "--browser=")
			hasBrowser = true
		case arg == "--browser-path":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return fmt.Errorf("missing value for --browser-path")
			}
			i++
			cliBrowserPath = strings.TrimSpace(args[i])
			hasBrowserPath = true
		case strings.HasPrefix(arg, "--browser-path="):
			cliBrowserPath = strings.TrimSpace(strings.TrimPrefix(arg, "--browser-path="))
			if cliBrowserPath == "" {
				return fmt.Errorf("missing value for --browser-path")
			}
			hasBrowserPath = true
		}
	}

	effectiveEngine := ""
	if hasEngine {
		eng, err := helpers.ValidateAuthEngine(cliEngine)
		if err != nil {
			return err
		}
		effectiveEngine = eng
	} else if envEng := strings.TrimSpace(os.Getenv("LAZYTEAMS_AUTH_ENGINE")); envEng != "" {
		eng, err := helpers.ValidateAuthEngine(envEng)
		if err != nil {
			return err
		}
		effectiveEngine = eng
	}

	effectiveBrowser := ""
	if hasBrowser {
		brw, err := helpers.ValidateAuthBrowser(cliBrowser)
		if err != nil {
			return err
		}
		effectiveBrowser = brw
	} else if envBrw := strings.TrimSpace(os.Getenv("LAZYTEAMS_AUTH_BROWSER")); envBrw != "" {
		brw, err := helpers.ValidateAuthBrowser(envBrw)
		if err != nil {
			return err
		}
		effectiveBrowser = brw
	}

	if effectiveEngine != "" && effectiveBrowser != "" {
		if err := helpers.ValidateEngineBrowser(effectiveEngine, effectiveBrowser); err != nil {
			return err
		}
	}

	if hasEngine {
		_ = os.Setenv("LAZYTEAMS_AUTH_ENGINE", effectiveEngine)
	}
	if hasBrowser {
		_ = os.Setenv("LAZYTEAMS_AUTH_BROWSER", effectiveBrowser)
	}
	if hasBrowserPath {
		_ = os.Setenv("LAZYTEAMS_BROWSER_PATH", cliBrowserPath)
	}
	return nil
}

var runRestart = version.Restart

func handleProgramExit(m tea.Model, err error) error {
	if err != nil {
		return err
	}
	if model, ok := m.(ui.Model); ok && model.ShouldRestart() {
		selfExe, err := version.ExecutablePath()
		if err != nil {
			return fmt.Errorf("cannot determine executable path for restart: %w", err)
		}
		args := make([]string, 0, len(os.Args))
		args = append(args, selfExe)
		args = append(args, os.Args[1:]...)
		return runRestart(selfExe, args)
	}
	return nil
}

func main() {
	handled, updateResult := version.ConsumeUpdateResult(os.Args[1:])
	if handled && updateResult != nil {
		fmt.Fprintf(os.Stderr, "Update failed: %v\n", updateResult)
		os.Exit(1)
	}

	// Handle --help, --version, --update, --debug, and auth engine override flags
	debugMode := false
	doUpdate := false
	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--version" || arg == "-v" {
			fmt.Println(version.Version)
			os.Exit(0)
		}
		if arg == "--update" {
			doUpdate = true
		}
		if arg == "--engine" || arg == "--browser" || arg == "--browser-path" {
			i++
			continue
		}
		if strings.HasPrefix(arg, "--engine=") || strings.HasPrefix(arg, "--browser=") || strings.HasPrefix(arg, "--browser-path=") {
			continue
		}
		if arg == "--help" || arg == "-h" {
			fmt.Print(`lazyteams — Microsoft Teams Terminal UI

USAGE:
  ./lazyteams                         Start the TUI
  ./lazyteams --engine playwright     Start with Playwright auth engine (default: chromedp)
  ./lazyteams --browser <name>        Override browser (auto|chrome|chromium|edge|brave|firefox)
  ./lazyteams --browser-path <path>   Override browser executable path
  ./lazyteams --help                  Show this help
  ./lazyteams --version               Show the build version
  ./lazyteams --debug                 Enable detailed auth-helper logging
  ./lazyteams --update                Check for and install the latest release

AUTH (press Ctrl+L inside the TUI, or run ./lazyteams-auth):
  ./lazyteams-auth                    Full token capture (chromedp default)
  ./lazyteams-auth --engine playwright Use opt-in Playwright Firefox engine
  ./lazyteams-auth --list-browsers    List detected browsers and active engine
  ./lazyteams-auth --renew graph      Renew MS Graph token (headless first)
  ./lazyteams-auth --renew fabric     Renew Fabric token (Stage 7B closed)
  ./lazyteams-auth --renew web        Renew Teams Web token (headless)
  ./lazyteams-auth --renew edu        Renew EDU/Assignments token (headless)
  ./lazyteams-auth --renew notif      Renew Notifications token (headless)
  ./lazyteams-auth --show             Force browser visible
  ./lazyteams-auth --headless         Force headless mode
  ./lazyteams-auth --debug            Enable detailed diagnostic output
  ./lazyteams-auth --clear-session    Delete browser session (forces re-login)
  ./lazyteams-auth --clear-tokens     Delete saved tokens

CONFIG FILES (override base dir with LAZYTEAMS_CONFIG_DIR):
  Tokens:   ~/.config/lazyteams/tokens.env        (Linux/macOS)
            %APPDATA%\lazyteams\tokens.env         (Windows)
  Prefs:    ~/.config/lazyteams/prefs.json
  Sessions: ~/.config/lazyteams/sessions/         (chromedp)
            ~/.config/lazyteams/browser-session/  (playwright)

UPDATE:
  ./lazyteams --update              Download the latest release (TUI and
                                    auth-helper) from GitHub, verify its
                                    SHA-256 checksums and replace the running
                                    binaries. It will ask for confirmation
                                    before replacing anything.

NOTES:
  - Press Ctrl+L inside the TUI to sign in, renew tokens, or switch auth engine.
  - Tokens expire periodically and are renewed automatically.
  - TEAMS_FABRIC_TOKEN remains disabled (Stage 7B).
  - On Windows, use Windows Terminal for full emoji and Unicode support.
  - New accounts may need to consent to Chat.ReadBasic in Graph Explorer.
    See: https://developer.microsoft.com/en-us/graph/graph-explorer

`)
			os.Exit(0)
		}
		if arg == "--debug" {
			debugMode = true
		}
	}

	if doUpdate {
		os.Exit(runUpdate())
	}

	if err := applyCLIAuthFlags(args); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	credentials, err := auth.LoadCredentialSet()
	if err != nil {
		fmt.Println("Authentication error:\n", err)
		os.Exit(1)
	}
	graphClient := graph.NewClient(credentials)

	userName := auth.ParseUserNameFromToken(credentials.Graph.Token)

	model := ui.New(graphClient, userName, debugMode)
	if handled {
		model = model.WithUpdateResult(nil)
	}
	defer model.Close()
	options := append([]tea.ProgramOption{
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
	}, ui.ProgramOptions()...)
	p := tea.NewProgram(model, options...)
	finalModel, err := p.Run()
	if err := handleProgramExit(finalModel, err); err != nil {
		model.Close()
		fmt.Printf("Fatal TUI error: %v\n", err)
		os.Exit(1)
	}
}

// runUpdate performs the self-update flow and returns a process exit code.
func runUpdate() int {
	info, err := version.LatestReleaseInfo(version.GithubReleasesURL)
	if err != nil {
		fmt.Printf("Update check failed: %v\n", err)
		return 1
	}
	if version.Compare(version.Version, info.TagName) >= 0 {
		fmt.Printf("Already up to date (v%s).\n", strings.TrimPrefix(version.Version, "v"))
		return 0
	}

	fmt.Printf("A new release (%s) is available; you are running %s.\n", info.TagName, version.Version)

	selfExe, err := version.ExecutablePath()
	if err != nil {
		fmt.Printf("Cannot determine current binary path: %v\n", err)
		return 1
	}
	authExe, err := version.ResolveAuthHelperPath(selfExe)
	if err != nil {
		fmt.Printf("Cannot locate verified auth-helper: %v\n", err)
		return 1
	}

	confirm := func(prompt string) bool {
		fmt.Printf("%s [y/N] ", prompt)
		reader := bufio.NewReader(os.Stdin)
		line, _ := reader.ReadString('\n')
		line = strings.TrimSpace(strings.ToLower(line))
		return line == "y" || line == "yes"
	}
	progress := func(msg string) {
		fmt.Print(msg)
	}

	updated, err := info.UpdateCmd(version.Version, selfExe, authExe, confirm, progress)
	if errors.Is(err, version.ErrUpdatePending) {
		// A temporary Windows updater reports the result after this process
		// exits and restarts the application with that result.
		return 0
	}
	if err != nil {
		fmt.Printf("Update failed: %v\n", err)
		return 1
	}
	if !updated {
		return 0
	}

	// Restart with the new binary, preserving original arguments minus any
	// --update/--help flags and this process's argv[0].
	args := make([]string, 0, len(os.Args))
	args = append(args, selfExe)
	for _, a := range os.Args[1:] {
		if a == "--update" {
			continue
		}
		args = append(args, a)
	}
	if err := version.Restart(selfExe, args); err != nil {
		fmt.Printf("Updated but could not restart: %v\n", err)
		return 1
	}
	return 0
}
