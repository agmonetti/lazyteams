package ui

import (
	"bytes"
	"io"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/term"
)

// Terminals send the same byte for Enter and Shift+Enter unless asked to tell
// them apart, which bubbletea v1 neither does nor decodes. ProgramOptions covers
// the ways to do it:
//
//   - The kitty keyboard protocol (kitty, Ghostty, foot, Alacritty, ...), enabled
//     by keyboardOutput for as long as the alt screen is active.
//   - xterm's modifyOtherKeys, requested only from xterm, mintty and tmux, since
//     other terminals may misread the request. tmux also needs extended-keys on.
//   - Konsole's own Shift+Enter sequence, rewritten by keyboardInput.
//   - The Shift key state on Windows, where there are no escape sequences.
//
// decodeKeyboardMsg turns the results back into regular key messages. Elsewhere
// Shift+Enter is a plain Enter. Ctrl+J inserts a newline everywhere; Alt+Enter
// does too unless the terminal uses it for itself, as xterm does.
const (
	enterAltScreenSeq  = "\x1b[?1049h"
	exitAltScreenSeq   = "\x1b[?1049l"
	pushKeyboardSeq    = "\x1b[>1u"
	popKeyboardSeq     = "\x1b[<u"
	queryKeyboardSeq   = "\x1b[?u"
	modifyKeysOnSeq    = "\x1b[>4;1m"
	modifyKeysOffSeq   = "\x1b[>4;0m"
	konsoleShiftEnter  = "\x1bOM"
	legacyAltEnter     = "\x1b\r"
	unknownCSITypeName = "unknownCSISequenceMsg"
)

// ProgramOptions returns the bubbletea options needed to receive Shift+Enter.
func ProgramOptions() []tea.ProgramOption {
	// On Windows bubbletea reads console events rather than escape sequences.
	if runtime.GOOS == "windows" {
		return []tea.ProgramOption{tea.WithFilter(decodeKeyboardMsg)}
	}
	options := []tea.ProgramOption{
		tea.WithOutput(&keyboardOutput{File: os.Stdout, w: os.Stdout, modifyKeys: wantsModifyKeys(os.Getenv)}),
		tea.WithFilter(decodeKeyboardMsg),
	}
	// Leave redirected input to bubbletea, which opens the terminal instead.
	if term.IsTerminal(os.Stdin.Fd()) {
		options = append(options, tea.WithInput(&keyboardInput{File: os.Stdin, r: os.Stdin}))
	}
	return options
}

func wantsModifyKeys(env func(string) string) bool {
	return env("TMUX") != "" || env("XTERM_VERSION") != "" || env("TERM_PROGRAM") == "mintty"
}

// keyboardInput rewrites Konsole's Shift+Enter, which bubbletea would read as
// typed text, into Alt+Enter.
type keyboardInput struct {
	*os.File
	r io.Reader
}

func (i *keyboardInput) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if n > 0 && bytes.Contains(p[:n], []byte(konsoleShiftEnter)) {
		n = copy(p, bytes.ReplaceAll(p[:n], []byte(konsoleShiftEnter), []byte(legacyAltEnter)))
	}
	return n, err
}

// shiftEnterSupportedMsg reports that the terminal confirmed it can tell
// Shift+Enter apart.
type shiftEnterSupportedMsg struct{}

func composerPlaceholder(newlineKey string) string {
	return "Type a message... (Enter to send, " + newlineKey + " for new line, Esc to cancel, Ctrl+P to paste image)"
}

// keyboardOutput pairs the keyboard protocol with the alt screen. Terminals
// keep separate protocol state per screen, so it has to be enabled after
// entering the alt screen and disabled before leaving it.
type keyboardOutput struct {
	*os.File
	w          io.Writer
	modifyKeys bool
}

func (o *keyboardOutput) Write(p []byte) (int, error) {
	seq := string(p)
	switch seq {
	case enterAltScreenSeq:
		seq += pushKeyboardSeq + queryKeyboardSeq
		if o.modifyKeys {
			seq += modifyKeysOnSeq
		}
	case exitAltScreenSeq:
		seq = popKeyboardSeq + seq
		if o.modifyKeys {
			seq = modifyKeysOffSeq + seq
		}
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
	if key, ok := msg.(tea.KeyMsg); ok && key.Type == tea.KeyEnter && !key.Alt && !key.Paste && shiftHeld() {
		key.Alt = true
		return newlineOrEnter(model, key)
	}
	v := reflect.ValueOf(msg)
	if !v.IsValid() || v.Kind() != reflect.Slice || v.Type().Name() != unknownCSITypeName ||
		v.Type().Elem().Kind() != reflect.Uint8 {
		return msg
	}
	seq := string(v.Bytes())
	if keyboardReplyRe.MatchString(seq) {
		return shiftEnterSupportedMsg{}
	}
	key, ok := decodeKeyboardSequence(seq)
	if !ok {
		return msg
	}
	return newlineOrEnter(model, key)
}

// newlineOrEnter keeps a modified Enter only while writing a message, the only
// place where it means "new line".
func newlineOrEnter(model tea.Model, key tea.KeyMsg) tea.KeyMsg {
	if m, isModel := model.(Model); isModel && key.String() == "alt+enter" && !m.composing() {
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

var (
	keyboardReplyRe = regexp.MustCompile(`^\x1b\[\?[1-9]\d*u$`)
	// modifyOtherKeys sends CSI 27 ; modifiers ; code ~
	modifyKeysRe = regexp.MustCompile(`^\x1b\[27;(\d+);(\d+)~$`)
)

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
	seq = modifyKeysRe.ReplaceAllString(seq, "\x1b[$2;${1}u")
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
