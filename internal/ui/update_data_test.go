package ui

import (
	"testing"

	"github.com/agmonetti/lazyteams/internal/graph"
	"github.com/charmbracelet/bubbles/viewport"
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
