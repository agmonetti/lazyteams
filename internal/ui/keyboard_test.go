package ui

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestShiftEnterHintFollowsTerminal(t *testing.T) {
	m := composerModel(t)
	if !strings.Contains(m.input.Placeholder, "Ctrl+J") {
		t.Fatalf("placeholder = %q", m.input.Placeholder)
	}
	next, _ := m.Update(decodeKeyboardMsg(m, unknownCSISequenceMsg("\x1b[?1u")))
	if m = next.(Model); !strings.Contains(m.input.Placeholder, "Shift+Enter") {
		t.Fatalf("placeholder = %q", m.input.Placeholder)
	}
}

func TestKeyboardInputRewritesKonsoleShiftEnter(t *testing.T) {
	in := &keyboardInput{r: strings.NewReader("a\x1bOMb\x1bOA")}
	got, err := io.ReadAll(in)
	if err != nil || string(got) != "a\x1b\rb\x1bOA" {
		t.Fatalf("read %q, %v", got, err)
	}
}

func TestModifyOtherKeysIsPairedWithAltScreen(t *testing.T) {
	var out bytes.Buffer
	o := &keyboardOutput{w: &out, modifyKeys: true}
	_, _ = io.WriteString(o, enterAltScreenSeq)
	_, _ = io.WriteString(o, exitAltScreenSeq)
	want := enterAltScreenSeq + pushKeyboardSeq + queryKeyboardSeq + modifyKeysOnSeq + modifyKeysOffSeq + popKeyboardSeq + exitAltScreenSeq
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}
