package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/agmonetti/lazyteams/internal/version"
)

func TestUpdateBannerActive(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name     string
		m        Model
		expected bool
	}{
		{
			name:     "no version known",
			m:        Model{},
			expected: false,
		},
		{
			name:     "future deadline with version",
			m:        Model{latestVersion: "v9.9.9", updateBannerUntil: now.Add(time.Minute)},
			expected: true,
		},
		{
			name:     "expired deadline with version",
			m:        Model{latestVersion: "v9.9.9", updateBannerUntil: now.Add(-time.Second)},
			expected: false,
		},
		{
			name:     "zero deadline with version",
			m:        Model{latestVersion: "v9.9.9"},
			expected: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.m.updateBannerActive(); got != tt.expected {
				t.Errorf("updateBannerActive() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestFooterTextBannerWhileActive(t *testing.T) {
	m := Model{latestVersion: "v9.9.9", updateBannerUntil: time.Now().Add(time.Minute)}
	got := m.footerText()
	if !strings.Contains(got, "[u] Update v9.9.9") {
		t.Errorf("footerText() = %q, want actionable update hint", got)
	}
	if strings.Contains(got, "Help") {
		t.Errorf("footerText() = %q, contextual hints must be hidden while the banner is active", got)
	}
}

func TestFooterTextNormalAfterExpiry(t *testing.T) {
	m := Model{latestVersion: "v9.9.9", updateBannerUntil: time.Now().Add(-time.Second)}
	got := m.footerText()
	if !strings.Contains(got, "[u] Update v9.9.9") || !strings.Contains(got, "Help") {
		t.Errorf("footerText() = %q, want both update hint and contextual hints", got)
	}
}
func TestUpdateHintDoesNotClaimUploadShortcut(t *testing.T) {
	m := Model{latestVersion: "v9.9.9", workspace: WorkspaceDMs, focusLeft: false}
	got := m.footerText()
	if strings.Contains(got, "[u] Update") || !strings.Contains(got, "switch panel, then u") {
		t.Errorf("footerText() = %q, must not advertise an occupied upload key", got)
	}
}

func TestUpdateCheckMsgArmsBanner(t *testing.T) {
	m := Model{}
	updated, cmd := m.Update(updateCheckMsg{latest: "v9.9.9"})
	got := updated.(Model)
	if got.latestVersion != "v9.9.9" {
		t.Errorf("latestVersion = %q, want v9.9.9", got.latestVersion)
	}
	deadline := got.updateBannerUntil
	if deadline.IsZero() {
		t.Fatal("updateBannerUntil not set after updateCheckMsg")
	}
	delta := deadline.Sub(time.Now())
	if delta > updateBannerDuration+time.Second || delta < updateBannerDuration-time.Second {
		t.Errorf("updateBannerUntil delta = %v, want ~%v", delta, updateBannerDuration)
	}
	if cmd == nil {
		t.Error("expected a cmd to expire the banner, got nil")
	}
}

func TestUpdateCheckMsgIgnoresStaleVersion(t *testing.T) {
	orig := version.Version
	version.Version = "v9.9.9"
	defer func() { version.Version = orig }()

	m := Model{}
	updated, _ := m.Update(updateCheckMsg{latest: "v1.0.0"})
	got := updated.(Model)
	if got.latestVersion != "" {
		t.Errorf("latestVersion = %q, want empty for stale update", got.latestVersion)
	}
	if !got.updateBannerUntil.IsZero() {
		t.Error("updateBannerUntil must stay zero for stale update")
	}
}

func TestUpdateCheckMsgIgnoresOlderStableForDevPrerelease(t *testing.T) {
	orig := version.Version
	version.Version = "v0.2.0-dev"
	defer func() { version.Version = orig }()

	m := Model{}
	updated, cmd := m.Update(updateCheckMsg{latest: "v0.1.6"})
	got := updated.(Model)
	if got.latestVersion != "" || !got.updateBannerUntil.IsZero() || cmd != nil {
		t.Fatalf("v0.2.0-dev must not advertise older stable v0.1.6 (latest=%q deadline=%v cmd=%v)",
			got.latestVersion, got.updateBannerUntil, cmd != nil)
	}
}

func TestUpdateBannerExpiredMsgClears(t *testing.T) {
	m := Model{latestVersion: "v9.9.9", updateBannerUntil: time.Now().Add(time.Minute)}
	updated, _ := m.Update(updateBannerExpiredMsg{})
	got := updated.(Model)
	if !got.updateBannerUntil.IsZero() {
		t.Error("updateBannerUntil must be cleared after expiry message")
	}
	if !strings.Contains(got.footerText(), "[u] Update v9.9.9") {
		t.Error("footerText() must retain the update hint after expiry")
	}
}

func TestUpdateCheckRateLimitNoticeIsQuietAndExpires(t *testing.T) {
	m := Model{}
	updated, cmd := m.Update(updateCheckMsg{notice: "Update check unavailable: GitHub rate limit"})
	got := updated.(Model)
	if !got.updateNoticeActive() {
		t.Fatal("rate-limit notice was not armed")
	}
	if cmd == nil {
		t.Error("expected a command to expire the rate-limit notice")
	}
	if got.updateStage != "" || got.latestVersion != "" {
		t.Errorf("rate-limit notice must not open a modal or claim an update: stage=%q latest=%q", got.updateStage, got.latestVersion)
	}
	if !strings.Contains(got.footerText(), "GitHub rate limit") {
		t.Errorf("footerText() = %q, want the quiet rate-limit notice", got.footerText())
	}

	updated, _ = got.Update(updateNoticeExpiredMsg{})
	got = updated.(Model)
	if got.updateNoticeActive() {
		t.Error("rate-limit notice did not expire")
	}
	if strings.Contains(got.footerText(), "rate limit") {
		t.Errorf("footerText() = %q after expiry, want notice removed", got.footerText())
	}
}
