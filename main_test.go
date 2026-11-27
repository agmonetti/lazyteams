package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agmonetti/lazyteams/internal/ui"
)

func TestHandleProgramExitRestartsWhenRequested(t *testing.T) {
	origRestart := runRestart
	t.Cleanup(func() { runRestart = origRestart })

	var restartedExe string
	var restartedArgs []string
	runRestart = func(exe string, args []string) error {
		restartedExe = exe
		restartedArgs = args
		return nil
	}

	model := ui.Model{}.WithRestart(true)
	if err := handleProgramExit(model, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if restartedExe == "" || len(restartedArgs) == 0 {
		t.Fatal("restart was not triggered")
	}
	if restartedArgs[0] != restartedExe {
		t.Fatalf("argv[0] = %q, want binary path %q", restartedArgs[0], restartedExe)
	}
}

func TestHandleProgramExitDoesNotRestartWhenNotRequested(t *testing.T) {
	origRestart := runRestart
	t.Cleanup(func() { runRestart = origRestart })

	called := false
	runRestart = func(string, []string) error {
		called = true
		return nil
	}

	model := ui.Model{}.WithRestart(false)
	if err := handleProgramExit(model, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if called {
		t.Fatal("restart was triggered when not requested")
	}
}

func TestHandleProgramExitPropagatesRunError(t *testing.T) {
	expected := errors.New("terminal error")
	err := handleProgramExit(nil, expected)
	if !errors.Is(err, expected) {
		t.Fatalf("handleProgramExit = %v, want %v", err, expected)
	}
}

func TestApplyCLIAuthFlagsValidationAndTemporaryOverride(t *testing.T) {
	t.Run("cli_overrides_env_without_touching_prefs_json", func(t *testing.T) {
		cfgDir := t.TempDir()
		t.Setenv("LAZYTEAMS_CONFIG_DIR", cfgDir)
		t.Setenv("LAZYTEAMS_AUTH_ENGINE", "chromedp")
		t.Setenv("LAZYTEAMS_AUTH_BROWSER", "")
		t.Setenv("LAZYTEAMS_BROWSER_PATH", "")

		prefsFile := filepath.Join(cfgDir, "prefs.json")
		origPrefs := "{\n  \"auth_engine\": \"chromedp\"\n}\n"
		if err := os.WriteFile(prefsFile, []byte(origPrefs), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := applyCLIAuthFlags([]string{"--engine", "playwright", "--browser=firefox"}); err != nil {
			t.Fatalf("applyCLIAuthFlags: %v", err)
		}
		if got := os.Getenv("LAZYTEAMS_AUTH_ENGINE"); got != "playwright" {
			t.Fatalf("LAZYTEAMS_AUTH_ENGINE = %q, want playwright", got)
		}
		if got := os.Getenv("LAZYTEAMS_AUTH_BROWSER"); got != "firefox" {
			t.Fatalf("LAZYTEAMS_AUTH_BROWSER = %q, want firefox", got)
		}
		after, err := os.ReadFile(prefsFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != origPrefs {
			t.Fatalf("temporary CLI override modified prefs.json:\n%s", string(after))
		}
	})

	t.Run("rejects_invalid_empty_missing_and_incompatible_flags", func(t *testing.T) {
		cases := []struct {
			name    string
			envEng  string
			envBrw  string
			args    []string
			wantSub string
		}{
			{"invalid_cli_engine", "", "", []string{"--engine", "bogus"}, "unsupported auth engine"},
			{"empty_cli_engine_eq", "playwright", "", []string{"--engine="}, "unsupported auth engine"},
			{"missing_cli_engine_val", "", "", []string{"--engine"}, "missing value for --engine"},
			{"invalid_env_engine", "bogus", "", nil, "unsupported auth engine"},
			{"chromedp_with_firefox", "", "", []string{"--engine", "chromedp", "--browser", "firefox"}, "--engine playwright"},
			{"playwright_with_chrome", "", "", []string{"--engine", "playwright", "--browser", "chrome"}, "--engine chromedp"},
			{"env_playwright_cli_chrome", "playwright", "", []string{"--browser", "chrome"}, "--engine chromedp"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("LAZYTEAMS_AUTH_ENGINE", tc.envEng)
				t.Setenv("LAZYTEAMS_AUTH_BROWSER", tc.envBrw)
				t.Setenv("LAZYTEAMS_BROWSER_PATH", "")
				err := applyCLIAuthFlags(tc.args)
				if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("applyCLIAuthFlags(%v) = %v, want error containing %q", tc.args, err, tc.wantSub)
				}
				if got := os.Getenv("LAZYTEAMS_AUTH_ENGINE"); got != tc.envEng {
					t.Fatalf("env mutated on error: got %q, want %q", got, tc.envEng)
				}
			})
		}
	})
}
