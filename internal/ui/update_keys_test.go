package ui

import (
	"testing"

	"github.com/agmonetti/lazyteams/internal/graph"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
)

func TestGoToChannelKeySelectsCachedChannelByIDWithinSameTeam(t *testing.T) {
	m := Model{
		workspace:     WorkspaceActivity,
		focusLeft:     false,
		viewport:      viewport.New(80, 20),
		channelToTeam: map[string]string{"chanB": "team1"},
		teams:         []graph.Team{{ID: "team1"}},
		selectedTeam:  0,
		channels: []graph.Channel{
			{ID: "chanA"},
			{ID: "chanB"},
		},
		selectedChan: 0, // channel A currently selected
		notifications: []graph.NotificationItem{
			{ID: "n1", SourceThread: "chanB", SourceRootMsg: "root1"},
		},
	}

	updated, cmd := m.handleKeyMsg(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}})
	got := updated.(Model)

	if got.selectedChan != 1 {
		t.Fatalf("selectedChan = %d, want 1 (chanB)", got.selectedChan)
	}
	if got.loadedConvID != "chanB" {
		t.Fatalf("loadedConvID = %q, want %q", got.loadedConvID, "chanB")
	}
	if cmd == nil {
		t.Fatal("expected a command to load chanB's messages")
	}
}

func TestGoToChannelKeyLoadsChannelsWhenNotificationTeamDiffersFromSelected(t *testing.T) {
	m := Model{
		workspace:     WorkspaceActivity,
		focusLeft:     false,
		viewport:      viewport.New(80, 20),
		channelToTeam: map[string]string{"chanB": "team2"},
		teams: []graph.Team{
			{ID: "team1"},
			{ID: "team2"},
		},
		selectedTeam: 0,
		channels: []graph.Channel{ // channels currently loaded belong to team1
			{ID: "chanA"},
		},
		notifications: []graph.NotificationItem{
			{ID: "n1", SourceThread: "chanB", SourceRootMsg: "root1"},
		},
	}

	updated, cmd := m.handleKeyMsg(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}})
	got := updated.(Model)

	if got.selectedTeam != 1 {
		t.Fatalf("selectedTeam = %d, want 1 (team2)", got.selectedTeam)
	}
	if got.pendingChannelOpenID != "chanB" {
		t.Fatalf("pendingChannelOpenID = %q, want %q", got.pendingChannelOpenID, "chanB")
	}
	if cmd == nil {
		t.Fatal("expected a command to load team2's channels")
	}
}

func TestGoToChannelKeyCacheMissIncrementsNavRequestID(t *testing.T) {
	m := Model{
		workspace:     WorkspaceActivity,
		focusLeft:     false,
		viewport:      viewport.New(80, 20),
		channelToTeam: map[string]string{},
		navRequestID:  5,
		notifications: []graph.NotificationItem{
			{ID: "n1", SourceThread: "unknown-thread", SourceRootMsg: "root1"},
		},
	}

	updated, cmd := m.handleKeyMsg(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}})
	got := updated.(Model)

	if got.navRequestID != 6 {
		t.Fatalf("navRequestID = %d, want 6 (incremented for the new lookup)", got.navRequestID)
	}
	if cmd == nil {
		t.Fatal("expected a command for the cache-miss lookup")
	}
}

func TestHandleChannelsMsgResolvesPendingChannelOpen(t *testing.T) {
	m := Model{
		teams:                []graph.Team{{ID: "team2"}},
		selectedTeam:         0,
		channelToTeam:        map[string]string{},
		pendingChannelOpenID: "chanB",
		pendingThreadOpenID:  "root1",
		loading:              true,
	}

	updated, cmd := m.handleChannelsMsg(channelsMsg{teamID: "team2", channels: []graph.Channel{
		{ID: "chanA"}, {ID: "chanB"},
	}})
	got := updated.(Model)

	if got.selectedChan != 1 {
		t.Fatalf("selectedChan = %d, want 1 (chanB)", got.selectedChan)
	}
	if got.loadedConvID != "chanB" {
		t.Fatalf("loadedConvID = %q, want %q", got.loadedConvID, "chanB")
	}
	if got.pendingChannelOpenID != "" {
		t.Fatalf("pendingChannelOpenID = %q, want cleared", got.pendingChannelOpenID)
	}
	if got.pendingThreadOpenID != "root1" {
		t.Fatalf("pendingThreadOpenID should be preserved for the thread-open step, got %q", got.pendingThreadOpenID)
	}
	if cmd == nil {
		t.Fatal("expected a command to load chanB's messages")
	}
}

func TestNavigateToThreadMsgIgnoredWhenStale(t *testing.T) {
	m := Model{
		workspace:     WorkspaceDMs, // user already navigated elsewhere while the lookup was in flight
		navRequestID:  7,
		teams:         []graph.Team{{ID: "team1"}},
		channelToTeam: make(map[string]string),
	}

	updated, cmd := m.Update(navigateToThreadMsg{threadID: "chan1", teamID: "team1", rootMsgID: "root1", requestID: 3})
	got := updated.(Model)

	if got.workspace != WorkspaceDMs {
		t.Fatalf("workspace = %v, want unchanged WorkspaceDMs (stale lookup must be ignored)", got.workspace)
	}
	if got.pendingThreadOpenID != "" {
		t.Fatal("pendingThreadOpenID should not be set by a stale lookup")
	}
	if cmd != nil {
		t.Fatal("expected no command for a discarded stale lookup")
	}
}

func TestNavigateToChatMsgIgnoredWhenStale(t *testing.T) {
	m := Model{
		workspace:    WorkspaceTeams, // user already navigated elsewhere while the lookup was in flight
		navRequestID: 9,
	}

	updated, cmd := m.Update(navigateToChatMsg{chatID: "chat1", rootMsgID: "root1", requestID: 2})
	got := updated.(Model)

	if got.workspace != WorkspaceTeams {
		t.Fatalf("workspace = %v, want unchanged WorkspaceTeams (stale lookup must be ignored)", got.workspace)
	}
	if got.pendingThreadOpenID != "" {
		t.Fatal("pendingThreadOpenID should not be set by a stale lookup")
	}
	if cmd != nil {
		t.Fatal("expected no command for a discarded stale lookup")
	}
}

func TestNavigateToThreadMsgAppliedWhenCurrent(t *testing.T) {
	m := Model{
		workspace:     WorkspaceDMs,
		navRequestID:  7,
		teams:         []graph.Team{{ID: "team1"}},
		channelToTeam: make(map[string]string),
	}

	updated, cmd := m.Update(navigateToThreadMsg{
		threadID:  "chan1",
		teamID:    "team1",
		rootMsgID: "root1",
		requestID: 7,
		channels:  []graph.Channel{{ID: "chan1"}},
	})
	got := updated.(Model)

	if got.workspace != WorkspaceTeams {
		t.Fatalf("workspace = %v, want WorkspaceTeams", got.workspace)
	}
	if got.pendingThreadOpenID != "root1" {
		t.Fatalf("pendingThreadOpenID = %q, want %q", got.pendingThreadOpenID, "root1")
	}
	if cmd == nil {
		t.Fatal("expected a command to load the thread's messages")
	}
}

func TestEnterOpeningDMClearsSearchFilter(t *testing.T) {
	m := Model{
		focusLeft:        true,
		workspace:        WorkspaceDMs,
		viewport:         viewport.New(80, 20),
		chats:            []graph.Chat{{ID: "chat1"}},
		selectedChat:     0,
		searchQuery:      "old filter",
		searchMatchCount: 3,
		searchCursor:     2,
	}

	updated, _ := m.handleKeyMsg(tea.KeyMsg{Type: tea.KeyEnter})
	got := updated.(Model)

	if got.searchQuery != "" {
		t.Fatalf("searchQuery = %q, want cleared when switching DM chats", got.searchQuery)
	}
	if got.searchMatchCount != 0 {
		t.Fatalf("searchMatchCount = %d, want 0", got.searchMatchCount)
	}
	if got.searchCursor != 0 {
		t.Fatalf("searchCursor = %d, want 0", got.searchCursor)
	}
}

func TestEnterOpeningChannelClearsSearchFilter(t *testing.T) {
	m := Model{
		focusLeft:        true,
		focusList:        1,
		workspace:        WorkspaceTeams,
		viewport:         viewport.New(80, 20),
		teams:            []graph.Team{{ID: "team1"}},
		selectedTeam:     0,
		channels:         []graph.Channel{{ID: "chan1"}},
		selectedChan:     0,
		searchQuery:      "old filter",
		searchMatchCount: 3,
		searchCursor:     2,
	}

	updated, _ := m.handleKeyMsg(tea.KeyMsg{Type: tea.KeyEnter})
	got := updated.(Model)

	if got.searchQuery != "" {
		t.Fatalf("searchQuery = %q, want cleared when switching channels", got.searchQuery)
	}
	if got.searchMatchCount != 0 {
		t.Fatalf("searchMatchCount = %d, want 0", got.searchMatchCount)
	}
	if got.searchCursor != 0 {
		t.Fatalf("searchCursor = %d, want 0", got.searchCursor)
	}
}

func TestSupersedingNavigationDropsPendingChannelOpen(t *testing.T) {
	// Pressing "o" on a cached-team notification may defer to a channelsMsg;
	// if the user navigates elsewhere first, that late channelsMsg must not
	// still open the target channel.
	m := Model{
		teams:                []graph.Team{{ID: "team2"}},
		channelToTeam:        map[string]string{},
		pendingChannelOpenID: "chanB",
		pendingThreadOpenID:  "root1",
	}
	m.supersedeNavigation()

	updated, cmd := m.handleChannelsMsg(channelsMsg{teamID: "team2", channels: []graph.Channel{
		{ID: "chanA"}, {ID: "chanB"},
	}})
	got := updated.(Model)

	if got.loadedConvID == "chanB" {
		t.Fatal("stale pending channel open was applied after navigation was superseded")
	}
	if got.pendingThreadOpenID != "" {
		t.Fatalf("pendingThreadOpenID = %q, want cleared", got.pendingThreadOpenID)
	}
	if cmd != nil {
		t.Fatal("expected no message load for a superseded jump")
	}
}
