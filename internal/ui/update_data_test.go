package ui

import (
	"testing"

	"github.com/agmonetti/lazyteams/internal/graph"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
)

func TestHandleMessagesMsgOpensPendingThread(t *testing.T) {
	root := graph.Message{ID: "root1", RootMessageID: "root1", Body: "post original"}
	reply := graph.Message{ID: "reply1", RootMessageID: "root1", Body: "resposta"}

	m := Model{
		workspace:           WorkspaceTeams,
		viewMode:            ModeChat,
		viewport:            viewport.New(80, 20),
		threadViewport:      viewport.New(80, 20),
		pendingThreadOpenID: "root1",
	}

	updated, _ := m.handleMessagesMsg(messagesMsg{messages: []graph.Message{reply, root}})
	got := updated.(Model)

	if !got.showThread {
		t.Fatal("handleMessagesMsg did not open the thread for a pending navigation target")
	}
	if got.threadParentID != "root1" {
		t.Fatalf("threadParentID = %q, want %q", got.threadParentID, "root1")
	}
	if got.pendingThreadOpenID != "" {
		t.Fatalf("pendingThreadOpenID = %q, want cleared after being consumed", got.pendingThreadOpenID)
	}
}

func TestHandleMessagesMsgPositionsCursorOnPendingMessageInDM(t *testing.T) {
	older := graph.Message{ID: "m1", Body: "oi"}
	target := graph.Message{ID: "m2", Body: "mensagem exata"}
	newer := graph.Message{ID: "m3", Body: "depois"}

	m := Model{
		workspace:           WorkspaceDMs,
		viewMode:            ModeChat,
		viewport:            viewport.New(80, 20),
		pendingThreadOpenID: "m2",
	}

	// messages come newest-first, matching the API/ordering convention used elsewhere
	updated, _ := m.handleMessagesMsg(messagesMsg{messages: []graph.Message{newer, target, older}})
	got := updated.(Model)

	if !got.cursorMode {
		t.Fatal("handleMessagesMsg did not enable cursor mode for the pending DM target")
	}
	if got.messageCursor != 1 {
		t.Fatalf("messageCursor = %d, want 1 (index of the target message in validDMMessages)", got.messageCursor)
	}
	if got.pendingThreadOpenID != "" {
		t.Fatalf("pendingThreadOpenID = %q, want cleared after being consumed", got.pendingThreadOpenID)
	}
	if got.showThread {
		t.Fatal("handleMessagesMsg should not open a thread view for a DM/chat conversation")
	}
}

func TestGoToChannelKeyNavigatesToDMWhenSourceIsAChat(t *testing.T) {
	m := Model{
		workspace:     WorkspaceActivity,
		focusLeft:     false,
		viewport:      viewport.New(80, 20),
		channelToTeam: make(map[string]string),
		chats: []graph.Chat{
			{ID: "other-chat"},
			{ID: "19:self_other@unq.gbl.spaces"},
		},
		notifications: []graph.NotificationItem{
			{ID: "n1", SourceThread: "19:self_other@unq.gbl.spaces"},
		},
	}

	updated, cmd := m.handleKeyMsg(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}})
	got := updated.(Model)

	if got.workspace != WorkspaceDMs {
		t.Fatalf("workspace = %v, want WorkspaceDMs", got.workspace)
	}
	if got.selectedChat != 1 {
		t.Fatalf("selectedChat = %d, want 1", got.selectedChat)
	}
	if got.loadedConvID != "19:self_other@unq.gbl.spaces" {
		t.Fatalf("loadedConvID = %q, want the chat ID", got.loadedConvID)
	}
	if cmd == nil {
		t.Fatal("expected a command to load the chat's messages")
	}
}

func TestHandleMessagesMsgIgnoresPendingThreadWhenTargetNotLoaded(t *testing.T) {
	m := Model{
		workspace:           WorkspaceTeams,
		viewMode:            ModeChat,
		viewport:            viewport.New(80, 20),
		threadViewport:      viewport.New(80, 20),
		pendingThreadOpenID: "missing-root",
	}

	updated, _ := m.handleMessagesMsg(messagesMsg{messages: []graph.Message{{ID: "other", RootMessageID: "other"}}})
	got := updated.(Model)

	if got.showThread {
		t.Fatal("handleMessagesMsg opened a thread for a target that was not in the loaded messages")
	}
	if got.pendingThreadOpenID != "" {
		t.Fatalf("pendingThreadOpenID = %q, want cleared even when the target was not found", got.pendingThreadOpenID)
	}
}
