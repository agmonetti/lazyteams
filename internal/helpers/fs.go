package helpers

import (
	"os"
	"path/filepath"
	"strings"
)

// HomeDir returns the current user's home directory, falling back to
// legacy HOME/USERPROFILE environment variables if needed.
func HomeDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	if home := os.Getenv("HOME"); home != "" {
		return home
	}
	if home := os.Getenv("USERPROFILE"); home != "" {
		return home
	}
	return ""
}

// ConfigDir returns the lazyteams config directory. When LAZYTEAMS_CONFIG_DIR
// is set, it overrides the default (~/.config/lazyteams) to allow isolated
// experimental or testing profiles.
func ConfigDir() string {
	if override := strings.TrimSpace(os.Getenv("LAZYTEAMS_CONFIG_DIR")); override != "" {
		return filepath.Clean(override)
	}
	return filepath.Join(HomeDir(), ".config", "lazyteams")
}
