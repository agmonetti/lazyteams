package ui

import (
	"strings"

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

	rows := wrappedRows(m.input.Value(), m.input.Width())
	height := min(rows, maxRows)
	if rows == m.inputRows && height == m.input.Height() {
		return height
	}
	m.inputRows = rows
	m.input.SetHeight(height)
	m.resetInputScroll()
	return m.input.Height()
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

// resetInputScroll shows as much text as fits above the cursor. The textarea
// scrolls while it still has its previous height and never scrolls back on its
// own, which would leave the first rows hidden after it grows. The offset is
// private, so walk the cursor to the top and back.
func (m *Model) resetInputScroll() {
	if !m.input.Focused() {
		return
	}
	row, info := m.input.Line(), m.input.LineInfo()
	col := info.StartColumn + info.ColumnOffset

	m.input.CursorStart()
	for i := 0; i < row; i++ {
		m.input.CursorUp()
		m.input.CursorStart()
	}
	m.input, _ = m.input.Update(nil)

	for i := 0; i < row; i++ {
		m.input.CursorEnd()
		m.input.CursorDown()
	}
	m.input.SetCursor(col)
	_ = m.input.View() // refreshes the content that bounds scrolling
	m.input, _ = m.input.Update(nil)
}
