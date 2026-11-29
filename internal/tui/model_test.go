package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/maxtacu/asession/internal/session"
)

func key(s string) tea.KeyMsg {
	switch s {
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case " ":
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

// press sends the keys in order, running any reload the model asks for,
// and reports whether the last key quit.
func press(t *testing.T, m Model, keys ...string) (Model, bool) {
	t.Helper()
	quit := false
	for _, k := range keys {
		next, cmd := m.Update(key(k))
		m = next.(Model)
		m, quit = run(m, cmd)
	}
	return m, quit
}

// run executes a command, feeding reloads back into the model.
func run(m Model, cmd tea.Cmd) (Model, bool) {
	if cmd == nil {
		return m, false
	}
	quit := false
	switch msg := cmd().(type) {
	case tea.QuitMsg:
		quit = true
	case loadedMsg:
		next, _ := m.Update(msg)
		m = next.(Model)
	case tea.BatchMsg:
		for _, c := range msg {
			var q bool
			m, q = run(m, c)
			quit = quit || q
		}
	}
	return m, quit
}

// testClaude is a claude agent whose folders are in a temp dir, so nothing
// a test does (a delete without purge, say) reaches the real ~/.claude.
func testClaude(t *testing.T) *session.Agent {
	t.Helper()
	return session.NewAgents(session.Dirs{Claude: filepath.Join(t.TempDir(), "claude")}).Lookup("claude")
}

func fixture(t *testing.T, purge bool) (Model, []string) {
	t.Helper()
	dir := t.TempDir()
	claude := testClaude(t)
	var paths []string
	for _, name := range []string{"alpha webapp", "beta homelab", "gamma webapp"} {
		p := filepath.Join(dir, strings.Fields(name)[0]+".jsonl")
		if err := os.WriteFile(p, []byte(`{"type":"user","message":{"content":"`+name+`"}}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	load := func() []Item {
		var items []Item
		for _, p := range paths {
			if _, err := os.Stat(p); err == nil {
				items = append(items, Item{Agent: claude, Path: p, Label: claude.Describe(p)})
			}
		}
		return items
	}
	m := New(Config{Purge: purge, Load: load}, load())
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	return next.(Model), paths
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestDeleteConfirm(t *testing.T) {
	t.Parallel()
	m, paths := fixture(t, true)

	m, _ = press(t, m, "d", "n")
	if !exists(paths[0]) || len(m.selected) != 0 || m.mode != browsing {
		t.Fatal("n must cancel and unpin the highlighted row")
	}

	m, _ = press(t, m, "d", "down", "enter", "r", "/") // ignored while confirming
	if m.mode != confirming || m.cursor != 0 {
		t.Fatalf("mode = %v cursor = %d", m.mode, m.cursor)
	}
	m, _ = press(t, m, "y")
	if exists(paths[0]) || !exists(paths[1]) || len(m.items) != 2 {
		t.Fatal("y must delete only the highlighted session and reload")
	}
	if !strings.HasPrefix(m.footer, "Deleted 1 session(s)") {
		t.Fatalf("footer = %q", m.footer)
	}

	m, _ = press(t, m, " ", "down", " ", "d", "y") // two selected
	if exists(paths[1]) || exists(paths[2]) || len(m.items) != 0 {
		t.Fatal("selected sessions not deleted")
	}
}

func TestRename(t *testing.T) {
	t.Parallel()
	m, paths := fixture(t, false)
	m, _ = press(t, m, "down", "r", "d", "a", "r", "k", " ", " ", "m", "o", "d", "e", "enter")
	claude := testClaude(t)
	if got := claude.CustomName(paths[1]); got != "dark mode" {
		t.Fatalf("name = %q", got)
	}
	if m.footer != "Renamed to: dark mode" || !exists(paths[1]) {
		t.Fatalf("footer = %q", m.footer)
	}
	if m.items[1].Label != "★ dark mode" || m.cursor != 1 {
		t.Fatal("list not reloaded in place")
	}

	m, _ = press(t, m, "r", "esc")
	if m.mode != browsing || claude.CustomName(paths[1]) != "dark mode" {
		t.Fatal("esc must cancel the rename")
	}
	m, _ = press(t, m, "r")
	if m.rename.Value() != "dark mode" {
		t.Fatalf("rename not pre-filled: %q", m.rename.Value())
	}
}

func TestSearchAndEsc(t *testing.T) {
	t.Parallel()
	m, paths := fixture(t, false)
	m, _ = press(t, m, "/", "w", "e", "b", " ", "g", "a", "m")
	if len(m.visible) != 1 || m.items[m.visible[0]].Path != paths[2] {
		t.Fatalf("visible = %v", m.visible)
	}
	m, quit := press(t, m, "esc")
	if quit || m.mode != browsing || len(m.visible) != 1 || !strings.HasPrefix(m.footer, "Filter: web gam") {
		t.Fatal("first esc leaves search and keeps the filter")
	}
	m, quit = press(t, m, "esc")
	if quit || len(m.visible) != 3 || m.footer != "" {
		t.Fatal("second esc clears the filter")
	}
	_, quit = press(t, m, "/", "z", "z", "z", "esc", "esc", "esc")
	if !quit {
		t.Fatal("esc after a search with no matches must still back out and quit")
	}
}

func TestOpen(t *testing.T) {
	t.Parallel()
	m, paths := fixture(t, false)
	m, quit := press(t, m, "down", "enter")
	if !quit || m.result.Open == nil || m.result.Open.Path != paths[1] {
		t.Fatal("enter must open the highlighted session")
	}
}

func TestRestorePicker(t *testing.T) {
	t.Parallel()
	m, paths := fixture(t, false)
	m.cfg.Restore = true
	m.mode = searching
	m.search.Focus()
	m, quit := press(t, m, "b", "e", "t", "enter")
	if !quit || len(m.result.Restore) != 1 || m.result.Restore[0].Path != paths[1] {
		t.Fatalf("restore = %v", m.result.Restore)
	}
}

func TestFilterRanksAndKeepsOrder(t *testing.T) {
	t.Parallel()
	items := []Item{{Label: "claude webapp fix"}, {Label: "pi homelab"}, {Label: "claude webapp new"}}
	if got := filter("claude web", items); len(got) != 2 || got[0] != 0 || got[1] != 2 {
		t.Fatalf("filter = %v", got)
	}
	if got := filter("", items); len(got) != 3 {
		t.Fatalf("empty filter = %v", got)
	}
}
