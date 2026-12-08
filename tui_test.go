package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func key(s string) tea.KeyPressMsg {
	switch s {
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

// press sends keys and returns the model and the last command.
func press(t *testing.T, m model, keys ...string) (model, tea.Cmd) {
	t.Helper()
	var cmd tea.Cmd
	for _, k := range keys {
		var tm tea.Model
		tm, cmd = m.Update(key(k))
		m = tm.(model)
	}
	return m, cmd
}

// finish runs the conversion command started by the last key press and
// feeds its result back into the model.
func finish(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if m.screen != screenRunning {
		t.Fatalf("screen = %d, want running", m.screen)
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatal("expected a batch command")
	}
	for _, c := range batch {
		if msg, ok := c().(convertDoneMsg); ok {
			tm, _ := m.Update(msg)
			return tm.(model)
		}
	}
	t.Fatal("no convertDoneMsg")
	return m
}

func screenText(m model) string { return ansi.Strip(m.View().Content) }

func newTestModel(t *testing.T, files map[string]string) (model, string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := newModel(dir, OverflowError)
	tm, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	return tm.(model), dir
}

func TestTUIFlow(t *testing.T) {
	big := strings.Repeat("x", maxCellChars+5)
	m, dir := newTestModel(t, map[string]string{
		"a.csv":     "id|name\n1|one\n",
		"b.CSV":     "id;\"na;me\";text\n1;x;\"" + big + "\"\n",
		"notes.txt": "ignored",
	})

	view := screenText(m)
	if !strings.Contains(view, "a.csv") || !strings.Contains(view, "b.CSV") || strings.Contains(view, "notes.txt") {
		t.Fatalf("file list:\n%s", view)
	}
	t.Log("\n" + view)

	// Choose b.CSV: delimiter is detected, the first line is previewed.
	m, _ = press(t, m, "down", "enter")
	if m.screen != screenSettings || m.detected != ';' {
		t.Fatalf("screen %d, detected %q", m.screen, m.detected)
	}
	view = screenText(m)
	for _, want := range []string{`id;"na;me";text`, "Detected: \";\"", "3 column(s)", "Auto (\";\")"} {
		if !strings.Contains(view, want) {
			t.Errorf("settings view lacks %q:\n%s", want, view)
		}
	}
	t.Log("\n" + view)

	// Default: too-long cell is an error.
	m, cmd := press(t, m, "enter")
	m = finish(t, m, cmd)
	view = screenText(m)
	if m.resErr == nil || !strings.Contains(view, "Cell C2") || fileExists(filepath.Join(dir, "b.xlsx")) {
		t.Fatalf("want oversized error:\n%s", view)
	}
	t.Log("\n" + view)

	// Back to settings, switch to truncate, convert.
	m, _ = press(t, m, "b", "down", "right")
	if m.overflow != OverflowTruncate {
		t.Fatal("overflow not toggled")
	}
	m, cmd = press(t, m, "enter")
	m = finish(t, m, cmd)
	if m.resErr != nil || len(m.res.Truncated) != 1 || !fileExists(filepath.Join(dir, "b.xlsx")) {
		t.Fatalf("truncate run: err %v, res %+v", m.resErr, m.res)
	}
	t.Log("\n" + screenText(m))

	// Converting again asks before overwriting; "n" goes back.
	m, _ = press(t, m, "b", "enter")
	if m.screen != screenConfirm {
		t.Fatalf("screen = %d, want confirm", m.screen)
	}
	m, _ = press(t, m, "n")
	if m.screen != screenSettings {
		t.Fatalf("screen = %d, want settings", m.screen)
	}
}

func TestTUIDelimiterChoice(t *testing.T) {
	m, _ := newTestModel(t, map[string]string{"x.csv": "a:b:c\n1:2:3\n"})
	m, _ = press(t, m, "enter")
	if m.detected != 0 {
		t.Fatalf("':' must not be detected, got %q", m.detected)
	}

	// Auto with nothing detected refuses to start.
	m, _ = press(t, m, "enter")
	if m.screen != screenSettings || m.notice == "" {
		t.Fatalf("want a notice, screen %d", m.screen)
	}

	// Left from Auto wraps to Custom; typing goes into the input.
	m, _ = press(t, m, "left", ":")
	if d, err := m.effectiveDelim(); err != nil || d != ':' {
		t.Fatalf("custom delimiter = %q, %v", d, err)
	}
	if view := screenText(m); !strings.Contains(view, "3 column(s)") {
		t.Errorf("columns preview missing:\n%s", view)
	}

	m, cmd := press(t, m, "enter")
	m = finish(t, m, cmd)
	if m.resErr != nil || m.res.Rows != 2 {
		t.Fatalf("err %v, rows %d", m.resErr, m.res.Rows)
	}

	// Picking ";" makes it a single column, then a bare quote is bad data.
	m, _ = newTestModel(t, map[string]string{"y.csv": "a,b\n1,x\"y\n"})
	m, _ = press(t, m, "enter", "right", "right") // Auto → ";" → ","
	if d, _ := m.effectiveDelim(); d != ',' {
		t.Fatalf("delimiter = %q", d)
	}
	m, cmd = press(t, m, "enter")
	m = finish(t, m, cmd)
	if view := screenText(m); m.resErr == nil || !strings.Contains(view, "Bad data on line 2") {
		t.Fatalf("want bad data report:\n%s", view)
	}
}

func TestTUINoFiles(t *testing.T) {
	m, _ := newTestModel(t, nil)
	if view := screenText(m); !strings.Contains(view, "No .csv files") {
		t.Fatalf("view:\n%s", view)
	}
	m, _ = press(t, m, "enter") // must not panic
	if _, cmd := press(t, m, "q"); cmd == nil {
		t.Fatal("q must quit")
	}
}
