package ui

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/agmonetti/lazyteams/internal/graph"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func composerModel(t *testing.T) Model {
	t.Helper()
	m := New(graph.NewClient(nil), "Me", false)
	m.workspace = WorkspaceDMs
	m.chats = []graph.Chat{{ID: "chat"}}
	m.focusLeft = false
	next, _ := m.Update(tea.WindowSizeMsg{Width: 150, Height: 50})
	m = next.(Model)
	m.isTyping = true
	m.input.Focus()
	return m
}

func press(m Model, keys ...tea.KeyMsg) Model {
	for _, k := range keys {
		next, _ := m.Update(k)
		m = next.(Model)
		_ = m.View()
	}
	return m
}

func typeText(m Model, text string) Model {
	for _, r := range text {
		m = press(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	return m
}

func composerText(m Model) string {
	return ansiToken.ReplaceAllString(m.input.View(), "")
}

func TestComposerGrowsWithSoftWrap(t *testing.T) {
	for _, text := range []string{
		"START" + strings.Repeat("a", 200) + "END",
		"START " + strings.Repeat("palabra ", 25) + "END",
	} {
		m := composerModel(t)
		before := m.viewport.Height
		m = typeText(m, text)
		if got := m.input.Height(); got < 3 {
			t.Fatalf("height = %d, want at least 3", got)
		}
		if view := composerText(m); !strings.Contains(view, "START") || !strings.Contains(view, "END") {
			t.Fatalf("composer hides text:\n%s", view)
		}
		if want := before - m.input.Height() + 1; m.viewport.Height != want {
			t.Errorf("viewport height = %d, want %d", m.viewport.Height, want)
		}
		if got := lipgloss.Height(m.View()); got > 50 {
			t.Errorf("view is %d rows tall, terminal has 50", got)
		}
		for range text {
			m = press(m, tea.KeyMsg{Type: tea.KeyBackspace})
		}
		if m.input.Height() != 1 || m.viewport.Height != before {
			t.Errorf("after deleting: input %d, viewport %d; want 1, %d", m.input.Height(), m.viewport.Height, before)
		}
	}
}

func TestComposerNewline(t *testing.T) {
	for _, k := range []tea.KeyMsg{{Type: tea.KeyEnter, Alt: true}, {Type: tea.KeyCtrlJ}} {
		m := typeText(press(typeText(composerModel(t), "uno"), k), "dos")
		if got := m.input.Value(); got != "uno\ndos" {
			t.Fatalf("%s: value = %q", k, got)
		}
		if view := composerText(m); m.input.Height() != 2 || !strings.Contains(view, "uno") || !strings.Contains(view, "dos") {
			t.Fatalf("%s: height %d, view:\n%s", k, m.input.Height(), view)
		}
		m = press(m, tea.KeyMsg{Type: tea.KeyEnter})
		if m.isTyping || m.failedDraft == nil || m.failedDraft.text != "uno\ndos" || m.input.Height() != 1 {
			t.Fatalf("%s: message was not sent with its line break", k)
		}
	}
}

func TestEnterOnEmptyComposerDoesNothing(t *testing.T) {
	m := press(composerModel(t), tea.KeyMsg{Type: tea.KeyEnter})
	if m.input.Value() != "" || m.input.Height() != 1 || !m.isTyping {
		t.Fatalf("value = %q, height = %d, typing = %v", m.input.Value(), m.input.Height(), m.isTyping)
	}
}

func TestComposerHeightIsCappedAndFollowsCursor(t *testing.T) {
	m := composerModel(t)
	enter := tea.KeyMsg{Type: tea.KeyEnter, Alt: true}
	m = typeText(m, "FIRST")
	for i := 0; i < 30; i++ {
		m = press(m, enter)
	}
	m = typeText(m, "LAST")
	if got, want := m.input.Height(), (50-6-2)/3; got != want {
		t.Fatalf("height = %d, want %d", got, want)
	}
	if view := composerText(m); !strings.Contains(view, "LAST") {
		t.Fatalf("cursor row is hidden:\n%s", view)
	}
	for i := 0; i < 30; i++ {
		m = press(m, tea.KeyMsg{Type: tea.KeyUp})
	}
	if view := composerText(m); !strings.Contains(view, "FIRST") {
		t.Fatalf("cannot scroll back to the first row:\n%s", view)
	}
}

func TestComposerKeepsCursorWhenGrowing(t *testing.T) {
	m := typeText(composerModel(t), "abcd")
	m = press(m, tea.KeyMsg{Type: tea.KeyLeft}, tea.KeyMsg{Type: tea.KeyLeft}, tea.KeyMsg{Type: tea.KeyEnter, Alt: true})
	if m = typeText(m, "X"); m.input.Value() != "ab\nXcd" {
		t.Fatalf("value = %q", m.input.Value())
	}
}

func TestDecodeKeyboardSequence(t *testing.T) {
	tests := map[string]string{
		"\x1b[13;2u":      "alt+enter",
		"\x1b[13;130u":    "alt+enter", // with num lock
		"\x1b[27;2;13~":   "alt+enter", // modifyOtherKeys
		"\x1b[13;5u":      "enter",
		"\x1b[27u":        "esc",
		"\x1b[27;129u":    "esc",
		"\x1b[99;5u":      "ctrl+c",
		"\x1b[112;5u":     "ctrl+p",
		"\x1b[106;5u":     "ctrl+j",
		"\x1b[9;2u":       "shift+tab",
		"\x1b[32;2u":      " ",
		"\x1b[98;3u":      "alt+b",
		"\x1b[1;129A":     "up",
		"\x1b[1;133D":     "ctrl+left",
		"\x1b[3;129~":     "delete",
		"\x1b[57414u":     "enter",
		"\x1b[57404;129u": "5",
		"\x1b[57419u":     "up",
	}
	for seq, want := range tests {
		got, ok := decodeKeyboardSequence(seq)
		if !ok || got.String() != want {
			t.Errorf("%q = %q (%v), want %q", seq, got.String(), ok, want)
		}
	}
	for _, seq := range []string{"\x1b[97;9u", "\x1b[5;10R", "\x1b[57358u", "\x1b[----X"} {
		if got, ok := decodeKeyboardSequence(seq); ok {
			t.Errorf("%q decoded as %q, want it ignored", seq, got.String())
		}
	}
}

type keyRecorder struct{ keys *[]string }

func (keyRecorder) Init() tea.Cmd { return nil }
func (keyRecorder) View() string  { return "" }
func (r keyRecorder) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok {
		*r.keys = append(*r.keys, k.String())
		if k.String() == "ctrl+c" {
			return r, tea.Quit
		}
	}
	return r, nil
}

// Guards the reliance on bubbletea's unexported message type.
func TestKeyboardFilterThroughBubbletea(t *testing.T) {
	var keys []string
	var out bytes.Buffer
	in, w := io.Pipe()
	go func() { _, _ = w.Write([]byte("a\x1b[13;2u\r\x1b[27u\x1b[99;5u")) }()
	p := tea.NewProgram(keyRecorder{&keys}, tea.WithInput(in), tea.WithAltScreen(),
		tea.WithOutput(&keyboardOutput{w: &out}), tea.WithFilter(decodeKeyboardMsg))
	timer := time.AfterFunc(5*time.Second, p.Kill)
	defer timer.Stop()
	if _, err := p.Run(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(keys, ","); got != "a,alt+enter,enter,esc,ctrl+c" {
		t.Errorf("keys = %s", got)
	}
	if s := out.String(); !strings.Contains(s, enterAltScreenSeq+pushKeyboardSeq+queryKeyboardSeq) || !strings.Contains(s, popKeyboardSeq+exitAltScreenSeq) {
		t.Errorf("keyboard protocol is not paired with the alt screen: %q", s)
	}
}

// unknownCSISequenceMsg mirrors bubbletea's type, which is matched by name.
type unknownCSISequenceMsg []byte

func TestShiftEnterOutsideComposerIsEnter(t *testing.T) {
	m := composerModel(t)
	for typing, want := range map[bool]string{true: "alt+enter", false: "enter"} {
		m.isTyping = typing
		got, ok := decodeKeyboardMsg(m, unknownCSISequenceMsg("\x1b[13;2u")).(tea.KeyMsg)
		if !ok || got.String() != want {
			t.Errorf("typing=%v: got %v, want %s", typing, got, want)
		}
	}
}

func TestEditPopupShowsWholeMessage(t *testing.T) {
	m := composerModel(t)
	m.isTyping = false
	// Teams stores raw newlines around the breaks it receives.
	m.openEditPopup(graph.Message{ID: "1", RawBody: "<p>Hola, prueba desde un canal.<br>\n\nPrimer salto de linea.<br>\n\nSegundo.<br>\n\nImagen pegada.</p>"})

	want := "Hola, prueba desde un canal.\nPrimer salto de linea.\nSegundo.\nImagen pegada."
	if got := m.editInput.Value(); got != want {
		t.Fatalf("value = %q, want %q", got, want)
	}
	check := func(rows int) {
		t.Helper()
		view := ansiToken.ReplaceAllString(m.View(), "")
		if m.editInput.Height() != rows {
			t.Errorf("height = %d, want %d", m.editInput.Height(), rows)
		}
		for _, line := range strings.Split(want, "\n") {
			if !strings.Contains(view, line) {
				t.Errorf("popup hides %q:\n%s", line, view)
			}
		}
	}
	check(4)
	m = press(m, tea.KeyMsg{Type: tea.KeyEnter, Alt: true})
	m = typeText(m, "Extra")
	want += "\nExtra"
	if got := m.editInput.Value(); got != want {
		t.Fatalf("value = %q, want %q", got, want)
	}
	check(5)
}

func TestEditPopupPastesImage(t *testing.T) {
	m := composerModel(t)
	m.isTyping = false
	kept := `<img src="https://us-api.asm.skype.com/v1/objects/old/views/imgo" itemtype="http://schema.skype.com/AMSImage">`
	m.openEditPopup(graph.Message{ID: "1", RawBody: "<p>" + kept + `</p><p>hola <img itemtype="http://schema.skype.com/Emoji" alt="🙂"></p>`})
	if m.editInput.Value() != "hola 🙂" || len(m.editBody.Images) != 1 || !strings.Contains(m.editBody.Images[0], "/objects/old/") || m.editBody.ImagesLast {
		t.Fatalf("value %q, images %q, last %v", m.editInput.Value(), m.editBody.Images, m.editBody.ImagesLast)
	}

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlP})
	m = next.(Model)
	if cmd == nil || !strings.Contains(m.View(), "Loading image") {
		t.Fatal("Ctrl+P did not start reading the clipboard")
	}
	if m = press(m, tea.KeyMsg{Type: tea.KeyEnter}); m.editSaving {
		t.Fatal("saved before the image was loaded")
	}
	next, _ = m.Update(editImageMsg{messageID: "other", data: []byte("x")})
	if m = next.(Model); len(m.editNewImage.Data) != 0 {
		t.Fatal("accepted an image requested for another message")
	}
	next, _ = m.Update(editImageMsg{messageID: "1", data: []byte("png")})
	m = next.(Model)
	if view := m.View(); !strings.Contains(view, "New image ready") || !strings.Contains(view, "1 image attached") {
		t.Fatalf("popup does not show its images:\n%s", view)
	}

	m = press(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !m.editSaving {
		t.Fatal("Enter did not save")
	}
	next, _ = m.Update(editMessageMsg{io.ErrUnexpectedEOF})
	m = next.(Model)
	if !m.showEditPopup || m.editSaving || m.editInput.Value() != "hola 🙂" || m.editNewImage == nil {
		t.Fatal("a failed save lost the edit")
	}
	next, _ = m.Update(editMessageMsg{})
	if m = next.(Model); m.showEditPopup || m.editNewImage != nil {
		t.Fatal("popup stayed open after saving")
	}
}

func TestEditPopupRefusesWhatItCannotKeep(t *testing.T) {
	m := composerModel(t)
	m.isTyping = false
	m.openEditPopup(graph.Message{ID: "1", RawBody: "<table><tr><td>x</td></tr></table>"})
	if view := m.View(); !strings.Contains(view, "only be edited in Teams") {
		t.Fatalf("no explanation:\n%s", view)
	}
	if m = press(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}}, tea.KeyMsg{Type: tea.KeyEnter}); m.editSaving {
		t.Fatal("saved a message that cannot be edited")
	}
	if m = press(m, tea.KeyMsg{Type: tea.KeyEsc}); m.showEditPopup {
		t.Fatal("Esc did not close the popup")
	}
}
