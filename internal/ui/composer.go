package ui

import (
	"strings"

	"github.com/agmonetti/lazyteams/internal/graph"
	"github.com/charmbracelet/bubbles/textarea"
)

// syncInputHeight grows or shrinks the composer to fit its text, including
// soft-wrapped lines, up to a third of the panel. It returns the new height.
func (m *Model) syncInputHeight() int {
	if !m.ready || m.height == 0 {
		return m.input.Height()
	}
	panelOuterHeight := m.height - 6
	if m.mobileMode {
		panelOuterHeight = m.height - 2
	}
	maxRows := max(1, (panelOuterHeight-2)/3)

	fitTextarea(&m.input, &m.inputRows, maxRows)
	return m.input.Height()
}

// syncEditHeight fits the edit popup to its text, leaving room for the popup's
// own title, hints and borders.
func (m *Model) syncEditHeight() {
	if m.height > 0 {
		fitTextarea(&m.editInput, &m.editRows, max(1, m.height-22))
	}
}

// openEditPopup starts editing a message.
func (m *Model) openEditPopup(msg graph.Message) {
	m.editMessageID = msg.ID
	m.editOriginalBody = msg.RawBody
	m.editNewImage, m.editErr, m.editSaving = nil, "", false
	body, err := graph.ParseEditable(msg.RawBody)
	m.editBody = body
	m.editBlocked = err != nil
	if err != nil {
		m.editErr = err.Error()
	}
	m.editInput.SetValue(body.Text)
	m.editInput.Focus()
	m.editRows = 0
	m.syncEditHeight()
	m.showEditPopup = true
}

// fitTextarea sets the height of ta to its wrapped text, up to maxRows. rows
// keeps the last row count so scrolling is only reset when the text reflows.
func fitTextarea(ta *textarea.Model, rows *int, maxRows int) {
	n := wrappedRows(ta.Value(), ta.Width())
	height := min(n, maxRows)
	if n == *rows && height == ta.Height() {
		return
	}
	*rows = n
	ta.SetHeight(height)
	resetTextareaScroll(ta)
}

// wrappedRows counts the rows text takes in a textarea of the given width. It
// asks a textarea so the result always matches the widget's own wrapping.
func wrappedRows(text string, width int) int {
	probe := textarea.New()
	probe.Prompt = ""
	probe.ShowLineNumbers = false
	probe.CharLimit = 0
	probe.SetWidth(width)
	rows := 0
	for _, line := range strings.Split(text, "\n") {
		probe.SetValue(line)
		rows += probe.LineInfo().Height
	}
	return max(1, rows)
}

// resetTextareaScroll shows as much text as fits above the cursor. The textarea
// scrolls while it still has its previous height and never scrolls back on its
// own, which would leave the first rows hidden after it grows. The offset is
// private, so walk the cursor to the top and back.
func resetTextareaScroll(ta *textarea.Model) {
	if !ta.Focused() {
		return
	}
	row, info := ta.Line(), ta.LineInfo()
	col := info.StartColumn + info.ColumnOffset

	ta.CursorStart()
	for i := 0; i < row; i++ {
		ta.CursorUp()
		ta.CursorStart()
	}
	*ta, _ = ta.Update(nil)

	for i := 0; i < row; i++ {
		ta.CursorEnd()
		ta.CursorDown()
	}
	ta.SetCursor(col)
	_ = ta.View() // refreshes the content that bounds scrolling
	*ta, _ = ta.Update(nil)
}
