package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/agmonetti/lazyteams/internal/graph"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func TestFormatMessagesDMBlocks(t *testing.T) {
	long := "Buenas tardes profe, tengo una duda, para incorporar Redux Toolkit sin rehacer la lógica de TanStack, guardamos los resultados en slices.\nActualmente los datos están disponibles en el store.\n\n¿Esta bien manejarlo asi?"
	now := time.Now()
	out := ansiToken.ReplaceAllString(formatMessagesDM([]graph.Message{
		{ID: "2", FromName: "Me", Body: long, CreatedAt: now},
		{ID: "1", FromName: "Other", Body: long, CreatedAt: now},
	}, 104, "Me", "", 0, false, -1), "")

	var blocks [2][]string
	i := -1
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, now.Local().Format("02/01 15:04")) {
			i++
			continue
		}
		if strings.TrimSpace(line) != "" {
			blocks[i] = append(blocks[i], line)
		}
	}
	if len(blocks[0]) != len(blocks[1]) {
		t.Fatalf("messages wrap differently: %d and %d rows", len(blocks[0]), len(blocks[1]))
	}
	widest := 0
	for i := range blocks[0] {
		if strings.TrimSpace(blocks[0][i]) != strings.TrimSpace(blocks[1][i]) {
			t.Errorf("row %d differs: %q and %q", i, blocks[0][i], blocks[1][i])
		}
		indent := func(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }
		if indent(blocks[1][i]) != indent(blocks[1][0]) || indent(blocks[0][i]) != indent(blocks[0][0]) {
			t.Errorf("row %d is not left-aligned with its block", i)
		}
		widest = max(widest, lipgloss.Width(blocks[1][i]))
	}
	if widest != 100 {
		t.Errorf("own message ends at column %d, want 100", widest)
	}
}

func TestRenderDMBodyStylesDoNotLeak(t *testing.T) {
	profile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(profile)

	for _, body := range []string{"[Attached Image]\nHola\nmundo", "**negrita**\nHola\nmundo"} {
		lines := strings.Split(renderDMBody(graph.Message{Body: body}, 60), "\n")
		if len(lines) != 3 {
			t.Fatalf("%q rendered as %d rows: %q", body, len(lines), lines)
		}
		for i, line := range lines {
			if strings.Contains(line, "\x1b[") && !strings.HasSuffix(line, "\x1b[0m") {
				t.Errorf("%q: row %d leaves its style open: %q", body, i, line)
			}
		}
	}
}
