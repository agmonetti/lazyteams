package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/agmonetti/lazyteams/internal/graph"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
)

func newFilesScrollModel(t *testing.T, n, height int) Model {
	t.Helper()
	t.Setenv("LAZYTEAMS_CONFIG_DIR", t.TempDir())
	files := make([]graph.DriveItem, n)
	for i := range files {
		files[i] = graph.DriveItem{ID: fmt.Sprintf("id-%d", i), Name: fmt.Sprintf("file-%02d.txt", i)}
	}
	m := Model{
		workspace:     WorkspaceTeams,
		viewMode:      ModeFiles,
		width:         140,
		height:        40,
		input:         textarea.New(),
		viewport:      viewport.New(80, height),
		files:         files,
		selectedFiles: make(map[int]bool),
	}
	m.viewport.SetContent(renderFilesContent(&m))
	return m
}

func pressKey(t *testing.T, m Model, key tea.KeyMsg) Model {
	t.Helper()
	updated, _ := m.handleKeyMsg(key)
	return updated.(Model)
}

func assertFileVisible(t *testing.T, m Model) {
	t.Helper()
	top := m.viewport.YOffset
	bottom := top + m.viewport.Height
	if m.selectedFile < top || m.selectedFile >= bottom {
		t.Fatalf("selected file %d is outside visible lines [%d,%d)", m.selectedFile, top, bottom)
	}
}

func TestFilesCursorScrollsViewport(t *testing.T) {
	m := newFilesScrollModel(t, 30, 10)
	down := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}}
	up := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}}

	for i := 0; i < 20; i++ {
		m = pressKey(t, m, down)
		assertFileVisible(t, m)
	}
	if m.selectedFile != 20 {
		t.Fatalf("selectedFile = %d, want 20", m.selectedFile)
	}
	for i := 0; i < 20; i++ {
		m = pressKey(t, m, up)
		assertFileVisible(t, m)
	}

	m = pressKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'G'}})
	if m.selectedFile != 29 {
		t.Fatalf("G: selectedFile = %d, want 29", m.selectedFile)
	}
	assertFileVisible(t, m)

	m = pressKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	if m.selectedFile != 0 {
		t.Fatalf("g: selectedFile = %d, want 0", m.selectedFile)
	}
	assertFileVisible(t, m)
}

func TestFilesRefreshKeepsPreservedSelectionVisible(t *testing.T) {
	m := newFilesScrollModel(t, 30, 10)
	m.selectedFile = 25
	updated, _ := m.handleFilesMsg(filesMsg{files: m.files, preserve: true})
	got := updated.(Model)
	if got.selectedFile != 25 {
		t.Fatalf("selectedFile = %d, want 25", got.selectedFile)
	}
	assertFileVisible(t, got)
}

func TestFilesNavigationRefreshResetsScroll(t *testing.T) {
	m := newFilesScrollModel(t, 30, 10)
	m.selectedFile = 25
	m.viewport.SetYOffset(20)
	updated, _ := m.handleFilesMsg(filesMsg{files: m.files})
	got := updated.(Model)
	if got.selectedFile != 0 || got.viewport.YOffset != 0 {
		t.Fatalf("selectedFile=%d YOffset=%d, want 0/0", got.selectedFile, got.viewport.YOffset)
	}
}

func TestFilesPreservedRefreshKeepsScrollWhenVisible(t *testing.T) {
	m := newFilesScrollModel(t, 30, 10)
	m.viewport.SetYOffset(12)
	m.selectedFile = 15
	updated, _ := m.handleFilesMsg(filesMsg{files: m.files, preserve: true})
	got := updated.(Model)
	if got.viewport.YOffset != 12 {
		t.Fatalf("YOffset = %d, want 12 (unchanged)", got.viewport.YOffset)
	}
}

func TestFilesPreservedRefreshClampsWhenListShrinks(t *testing.T) {
	m := newFilesScrollModel(t, 30, 10)
	m.viewport.SetYOffset(15)
	m.selectedFile = 20
	updated, _ := m.handleFilesMsg(filesMsg{files: m.files[:21], preserve: true})
	got := updated.(Model)
	assertFileVisible(t, got)
	// 21 files render as 22 lines (trailing newline), so the last full page starts at 12.
	if got.viewport.YOffset > 12 {
		t.Fatalf("YOffset = %d, want <= 12 after the list shrank", got.viewport.YOffset)
	}
}

func TestFilesEscFromPreviewShowsSelection(t *testing.T) {
	m := newFilesScrollModel(t, 30, 10)
	m.selectedFile = 25
	m.previewing = true
	m.viewport.SetContent("preview line")
	m.viewport.GotoTop()
	m = pressKey(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.previewing {
		t.Fatal("esc should close the preview")
	}
	assertFileVisible(t, m)
}

func TestDMFilesGrowthDoesNotJumpToBottom(t *testing.T) {
	m := newFilesScrollModel(t, 0, 10)
	m.workspace = WorkspaceDMs
	m.files = nil
	m.viewport.SetContent(renderFilesContent(&m))
	updated, _ := m.handleMessagesMsg(messagesMsg{messages: dmMessagesWithAttachments(20)})
	got := updated.(Model)
	if len(got.files) == 0 {
		t.Fatal("expected attachments to be aggregated into files")
	}
	if got.viewport.YOffset != 0 {
		t.Fatalf("YOffset = %d, want 0 (selection is the first file)", got.viewport.YOffset)
	}
	assertFileVisible(t, got)
}

func dmMessagesWithAttachments(n int) []graph.Message {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	msgs := make([]graph.Message, n)
	for i := range msgs {
		msgs[i] = graph.Message{
			ID:          fmt.Sprintf("m-%d", i),
			CreatedAt:   base.Add(-time.Duration(i) * time.Minute),
			Attachments: []graph.Attachment{{Name: fmt.Sprintf("a-%02d.pdf", i), URL: fmt.Sprintf("https://example.invalid/a-%d", i)}},
		}
	}
	return msgs
}

func TestFilesResizeWithoutMessagesKeepsSelectionVisible(t *testing.T) {
	m := newFilesScrollModel(t, 30, 30)
	m.ready = true
	m.selectedFile = 25
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 140, Height: 20})
	got := updated.(Model)
	if got.viewport.Height >= 26 {
		t.Fatalf("viewport height %d did not shrink; test precondition failed", got.viewport.Height)
	}
	assertFileVisible(t, got)
}

func TestDMFilesPollKeepsSelection(t *testing.T) {
	m := newFilesScrollModel(t, 0, 10)
	m.workspace = WorkspaceDMs
	msgs := dmMessagesWithAttachments(30)
	updated, _ := m.handleMessagesMsg(messagesMsg{messages: msgs})
	m = updated.(Model)
	for i := 0; i < 15; i++ {
		m = pressKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	}
	want := m.files[m.selectedFile].WebUrl
	offset := m.viewport.YOffset

	// The 3s poll delivers the same messages again.
	updated, _ = m.handleMessagesMsg(messagesMsg{messages: msgs})
	got := updated.(Model)
	if got.files[got.selectedFile].WebUrl != want {
		t.Fatalf("selection moved to %q, want %q", got.files[got.selectedFile].WebUrl, want)
	}
	if got.viewport.YOffset != offset {
		t.Fatalf("YOffset = %d, want %d (unchanged)", got.viewport.YOffset, offset)
	}

	// A new message with an attachment arrives: the selection follows the file.
	newer := append([]graph.Message{{
		ID:          "m-new",
		CreatedAt:   msgs[0].CreatedAt.Add(time.Hour),
		Attachments: []graph.Attachment{{Name: "new.pdf", URL: "https://example.invalid/new"}},
	}}, msgs...)
	updated, _ = got.handleMessagesMsg(messagesMsg{messages: newer})
	got = updated.(Model)
	if got.files[got.selectedFile].WebUrl != want {
		t.Fatalf("after new message, selection on %q, want %q", got.files[got.selectedFile].WebUrl, want)
	}
	assertFileVisible(t, got)
}

func newDMFilesModel(t *testing.T, msgs []graph.Message) Model {
	t.Helper()
	m := newFilesScrollModel(t, 0, 10)
	m.workspace = WorkspaceDMs
	m.loadedConvID = "chat-a"
	updated, _ := m.handleMessagesMsg(messagesMsg{messages: msgs, conversationID: "chat-a"})
	return updated.(Model)
}

func TestDMFilesPollKeepsMarksOnSameFiles(t *testing.T) {
	msgs := dmMessagesWithAttachments(10)
	m := newDMFilesModel(t, msgs)
	m.selectedFiles[2] = true
	m.selectedFiles[5] = true
	want := map[string]bool{m.files[2].WebUrl: true, m.files[5].WebUrl: true}

	newer := append([]graph.Message{{
		ID:          "m-new",
		CreatedAt:   msgs[0].CreatedAt.Add(time.Hour),
		Attachments: []graph.Attachment{{Name: "new.pdf", URL: "https://example.invalid/new"}},
	}}, msgs...)
	updated, _ := m.handleMessagesMsg(messagesMsg{messages: newer, conversationID: "chat-a"})
	got := updated.(Model)
	gotMarked := map[string]bool{}
	for i, on := range got.selectedFiles {
		if on {
			gotMarked[got.files[i].WebUrl] = true
		}
	}
	if len(gotMarked) != len(want) {
		t.Fatalf("marked %v, want %v", gotMarked, want)
	}
	for u := range want {
		if !gotMarked[u] {
			t.Fatalf("marked %v, want %v", gotMarked, want)
		}
	}

	// Files that disappear from the list lose their marks.
	updated, _ = got.handleMessagesMsg(messagesMsg{messages: newer[:2], conversationID: "chat-a"})
	got = updated.(Model)
	for i := range got.selectedFiles {
		if i >= len(got.files) {
			t.Fatalf("mark on index %d beyond %d files", i, len(got.files))
		}
	}
}

func TestDMFilesSwitchingChatStartsAtTop(t *testing.T) {
	msgs := dmMessagesWithAttachments(30)
	m := newDMFilesModel(t, msgs)
	m.selectedFile = 20
	ensureSelectedFileVisible(&m)
	m.selectedFiles[20] = true

	m.loadedConvID = "chat-b" // same attachments shared in another chat
	updated, _ := m.handleMessagesMsg(messagesMsg{messages: msgs, conversationID: "chat-b"})
	got := updated.(Model)
	if got.selectedFile != 0 || got.viewport.YOffset != 0 || len(got.selectedFiles) != 0 {
		t.Fatalf("selectedFile=%d YOffset=%d marks=%v, want a fresh list", got.selectedFile, got.viewport.YOffset, got.selectedFiles)
	}
}

func TestDMFilesPollDoesNotOverwritePreview(t *testing.T) {
	msgs := dmMessagesWithAttachments(5)
	m := newDMFilesModel(t, msgs)
	m.previewing = true
	m.viewport.SetContent("PREVIEW")
	updated, _ := m.handleMessagesMsg(messagesMsg{messages: msgs, conversationID: "chat-a"})
	got := updated.(Model)
	if v := got.viewport.View(); !strings.Contains(v, "PREVIEW") {
		t.Fatalf("poll replaced the open preview: %q", v)
	}
}

func TestTeamsFilesIgnoreMessagePoll(t *testing.T) {
	m := newFilesScrollModel(t, 5, 10)
	before := m.files[0].Name
	updated, _ := m.handleMessagesMsg(messagesMsg{messages: dmMessagesWithAttachments(3)})
	got := updated.(Model)
	if len(got.files) != 5 || got.files[0].Name != before {
		t.Fatalf("channel drive files were replaced by message attachments: %+v", got.files)
	}
}

func TestDMFilesEnteredWithFKeepSelectionOnPoll(t *testing.T) {
	msgs := dmMessagesWithAttachments(30)
	m := newFilesScrollModel(t, 0, 10)
	m.workspace = WorkspaceDMs
	m.viewMode = ModeChat
	m.chats = []graph.Chat{{ID: "chat-a", ChatType: "oneOnOne"}}
	m.selectedChat = 0
	m.loadedConvID = m.activeConversationID()
	if m.loadedConvID == "" {
		t.Fatal("precondition: active conversation ID is empty")
	}
	m.messages = msgs

	m = pressKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	if m.viewMode != ModeFiles || len(m.files) == 0 {
		t.Fatalf("'f' did not open DM files (mode=%v, files=%d)", m.viewMode, len(m.files))
	}
	for i := 0; i < 15; i++ {
		m = pressKey(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	}
	m.selectedFiles[3] = true
	want := m.files[m.selectedFile].WebUrl
	offset := m.viewport.YOffset

	updated, _ := m.handleMessagesMsg(messagesMsg{messages: msgs, conversationID: m.loadedConvID})
	got := updated.(Model)
	if got.files[got.selectedFile].WebUrl != want || got.viewport.YOffset != offset || !got.selectedFiles[3] {
		t.Fatalf("first poll after 'f' reset state: file=%q (want %q) YOffset=%d (want %d) marks=%v",
			got.files[got.selectedFile].WebUrl, want, got.viewport.YOffset, offset, got.selectedFiles)
	}
}
