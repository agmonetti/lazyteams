package ui

import (
	"io"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
)

// Terminals send the same byte for Enter and Shift+Enter unless the kitty
// keyboard protocol is enabled. bubbletea v1 neither enables nor decodes it, so
// ProgramOptions does both: keyboardOutput turns it on for as long as the alt
// screen is active and decodeKeyboardMsg translates the resulting sequences
// back to regular key messages. Terminals without support ignore the request;
// Alt+Enter and Ctrl+J insert a newline there.
const (
	enterAltScreenSeq  = "\x1b[?1049h"
	exitAltScreenSeq   = "\x1b[?1049l"
	pushKeyboardSeq    = "\x1b[>1u"
	popKeyboardSeq     = "\x1b[<u"
	unknownCSITypeName = "unknownCSISequenceMsg"
)

// ProgramOptions returns the bubbletea options needed to receive Shift+Enter.
func ProgramOptions() []tea.ProgramOption {
	// On Windows bubbletea reads console events rather than escape sequences.
	if runtime.GOOS == "windows" {
		return nil
	}
	return []tea.ProgramOption{
		tea.WithOutput(&keyboardOutput{File: os.Stdout, w: os.Stdout}),
		tea.WithFilter(decodeKeyboardMsg),
	}
}

// keyboardOutput pairs the keyboard protocol with the alt screen. Terminals
// keep separate protocol state per screen, so it has to be enabled after
// entering the alt screen and disabled before leaving it.
type keyboardOutput struct {
	*os.File
	w io.Writer
}

func (o *keyboardOutput) Write(p []byte) (int, error) {
	seq := string(p)
	switch seq {
	case enterAltScreenSeq:
		seq += pushKeyboardSeq
	case exitAltScreenSeq:
		seq = popKeyboardSeq + seq
	default:
		return o.w.Write(p)
	}
	if _, err := io.WriteString(o.w, seq); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (o *keyboardOutput) WriteString(s string) (int, error) {
	return o.Write([]byte(s))
}

func decodeKeyboardMsg(model tea.Model, msg tea.Msg) tea.Msg {
	v := reflect.ValueOf(msg)
	if !v.IsValid() || v.Kind() != reflect.Slice || v.Type().Name() != unknownCSITypeName ||
		v.Type().Elem().Kind() != reflect.Uint8 {
		return msg
	}
	key, ok := decodeKeyboardSequence(string(v.Bytes()))
	if !ok {
		return msg
	}
	if m, isModel := model.(Model); isModel && key.String() == "alt+enter" && !m.composing() {
		// A modified Enter only means "new line" while writing a message.
		key.Alt = false
	}
	return key
}

func (m Model) composing() bool {
	return m.isTyping || m.isReplyTyping || m.showEditPopup
}

// isNewlineKey reports whether msg asks for a line break in the composer.
// Shift+Enter is decoded as alt+enter, since bubbletea v1 cannot represent it.
func isNewlineKey(msg tea.KeyMsg) bool {
	s := msg.String()
	return s == "alt+enter" || s == "ctrl+j"
}

var keyboardSeqRe = regexp.MustCompile(`^\x1b\[(\d+)(?::[\d:]*)?(?:;(\d*)(?::\d*)?)?(?:;[\d:]*)?([u~ABCDFH])$`)

const (
	modShift = 1 << iota
	modAlt
	modCtrl
	modSuper
	modHyper
	modMeta
	modCapsLock
	modNumLock
)

// functionalKeys lists, per key, its plain, shift, ctrl and ctrl+shift types.
var functionalKeys = map[string][4]tea.KeyType{
	"A":  {tea.KeyUp, tea.KeyShiftUp, tea.KeyCtrlUp, tea.KeyCtrlShiftUp},
	"B":  {tea.KeyDown, tea.KeyShiftDown, tea.KeyCtrlDown, tea.KeyCtrlShiftDown},
	"C":  {tea.KeyRight, tea.KeyShiftRight, tea.KeyCtrlRight, tea.KeyCtrlShiftRight},
	"D":  {tea.KeyLeft, tea.KeyShiftLeft, tea.KeyCtrlLeft, tea.KeyCtrlShiftLeft},
	"H":  {tea.KeyHome, tea.KeyShiftHome, tea.KeyCtrlHome, tea.KeyCtrlShiftHome},
	"F":  {tea.KeyEnd, tea.KeyShiftEnd, tea.KeyCtrlEnd, tea.KeyCtrlShiftEnd},
	"2~": {tea.KeyInsert, tea.KeyInsert, tea.KeyInsert, tea.KeyInsert},
	"3~": {tea.KeyDelete, tea.KeyDelete, tea.KeyDelete, tea.KeyDelete},
	"5~": {tea.KeyPgUp, tea.KeyPgUp, tea.KeyCtrlPgUp, tea.KeyCtrlPgUp},
	"6~": {tea.KeyPgDown, tea.KeyPgDown, tea.KeyCtrlPgDown, tea.KeyCtrlPgDown},
}

// keypadFunctional maps the keypad's navigation codes to functionalKeys.
var keypadFunctional = map[int]string{
	57417: "D", 57418: "C", 57419: "A", 57420: "B", 57421: "5~",
	57422: "6~", 57423: "H", 57424: "F", 57425: "2~", 57426: "3~",
}

const (
	keypadFirst = 57399
	keypadText  = "0123456789./*-+\r=,"
)

func decodeKeyboardSequence(seq string) (tea.KeyMsg, bool) {
	match := keyboardSeqRe.FindStringSubmatch(seq)
	if match == nil {
		return tea.KeyMsg{}, false
	}
	code, err := strconv.Atoi(match[1])
	if err != nil {
		return tea.KeyMsg{}, false
	}
	mods := 0
	if n, err := strconv.Atoi(match[2]); err == nil && n > 0 {
		mods = (n - 1) &^ (modCapsLock | modNumLock)
	}
	if mods&(modSuper|modHyper|modMeta) != 0 {
		return tea.KeyMsg{}, false
	}
	shift, alt, ctrl := mods&modShift != 0, mods&modAlt != 0, mods&modCtrl != 0

	name := match[3]
	if name == "~" {
		name = match[1] + "~"
	} else if name == "u" {
		name = keypadFunctional[code]
	}
	if types, ok := functionalKeys[name]; ok {
		i := 0
		if shift {
			i |= 1
		}
		if ctrl {
			i |= 2
		}
		return tea.KeyMsg{Type: types[i], Alt: alt}, true
	}
	if match[3] != "u" {
		return tea.KeyMsg{}, false
	}

	if i := code - keypadFirst; i >= 0 && i < len(keypadText) {
		code = int(keypadText[i])
	}
	switch code {
	case 27:
		return tea.KeyMsg{Type: tea.KeyEsc, Alt: alt}, true
	case 13:
		return tea.KeyMsg{Type: tea.KeyEnter, Alt: alt || shift}, true
	case 9:
		if shift {
			return tea.KeyMsg{Type: tea.KeyShiftTab, Alt: alt}, true
		}
		return tea.KeyMsg{Type: tea.KeyTab, Alt: alt}, true
	case 127:
		return tea.KeyMsg{Type: tea.KeyBackspace, Alt: alt}, true
	case ' ':
		if ctrl {
			return tea.KeyMsg{Type: tea.KeyCtrlAt, Alt: alt}, true
		}
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}, Alt: alt}, true
	}
	if ctrl {
		// Legacy control bytes: ctrl+a is 0x01, ctrl+[ is 0x1b, and so on.
		if (code >= 'a' && code <= 'z') || strings.ContainsRune(`@[\]^_`, rune(code)) {
			return tea.KeyMsg{Type: tea.KeyType(code & 0x1f), Alt: alt}, true
		}
		return tea.KeyMsg{}, false
	}
	r := rune(code)
	// Private-use codes are keys without text, such as media keys.
	if !unicode.IsPrint(r) {
		return tea.KeyMsg{}, false
	}
	if shift {
		r = unicode.ToUpper(r)
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}, Alt: alt}, true
}
