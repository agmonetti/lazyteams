package ui

import (
	"fmt"
	"testing"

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
	msgs := make([]graph.Message, n)
	for i := range msgs {
		msgs[i] = graph.Message{
			ID:          fmt.Sprintf("m-%d", i),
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
