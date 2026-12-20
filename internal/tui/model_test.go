package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	case "left":
		return tea.KeyMsg{Type: tea.KeyLeft}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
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
	case loadedMsg, turnsMsg, previewMsg:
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
// a test does reaches the real ~/.claude.
func testClaude(t *testing.T) *session.Agent {
	t.Helper()
	return session.NewAgents(session.Dirs{Claude: filepath.Join(t.TempDir(), "claude")}).Lookup("claude")
}

func fixture(t *testing.T) (Model, []string) {
	t.Helper()
	dir := t.TempDir()
	claude := testClaude(t)
	var paths []string
	if err := os.MkdirAll(filepath.Join(claude.Root, "-proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"alpha webapp", "beta homelab", "gamma webapp"} {
		// real session ids in Claude's projects folder, so a delete erases them
		p := filepath.Join(claude.Root, "-proj", fmt.Sprintf("0000000%d-0000-4000-8000-000000000000.jsonl", i))
		if err := os.WriteFile(p, []byte(`{"type":"user","message":{"content":"`+name+`"}}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	groups := session.Groups{File: filepath.Join(dir, "groups.json")}
	load := func() []Item {
		names, _ := groups.Load()
		var items []Item
		for _, p := range paths {
			if _, err := os.Stat(p); err == nil {
				items = append(items, Item{Agent: claude, Path: p, Label: claude.Describe(p), Group: names[session.GroupKey(claude, p)]})
			}
		}
		return items
	}
	m := New(Config{Load: load, Groups: groups}, load())
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	return next.(Model), paths
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestDeleteConfirm(t *testing.T) {
	t.Parallel()
	m, paths := fixture(t)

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

	claude := m.items[0].Agent
	if err := m.cfg.Groups.Set([]string{session.GroupKey(claude, paths[1]), "claude:kept"}, "web"); err != nil {
		t.Fatal(err)
	}
	m, _ = press(t, m, " ", "down", " ", "d", "y") // two selected
	if exists(paths[1]) || exists(paths[2]) || len(m.items) != 0 {
		t.Fatal("selected sessions not deleted")
	}
	if g, _ := m.cfg.Groups.Load(); len(g) != 1 || g["claude:kept"] != "web" {
		t.Fatalf("deleted sessions must leave their groups, others stay: %v", g)
	}
}

func TestRename(t *testing.T) {
	t.Parallel()
	m, paths := fixture(t)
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

func TestGroups(t *testing.T) {
	t.Parallel()
	m, paths := fixture(t)
	name := map[string]string{paths[0]: "alpha.jsonl", paths[1]: "beta.jsonl", paths[2]: "gamma.jsonl"}
	rowsOf := func(m Model) string {
		var out []string
		for _, r := range m.visible {
			if r.item < 0 {
				out = append(out, fmt.Sprintf("[%s %d]", r.group, r.count))
			} else {
				out = append(out, name[m.items[r.item].Path])
			}
		}
		return strings.Join(out, " ")
	}
	// alpha and gamma into a new group "web" via the popup: they sit together under its row
	m, _ = press(t, m, " ", "down", "down", " ", "g", "w", "e", "b", "enter")
	if got := rowsOf(m); got != "[web 2] alpha.jsonl gamma.jsonl beta.jsonl" {
		t.Fatalf("rows = %s", got)
	}
	// beta into a nested group: the popup lists "web", a new name nests under it
	m, _ = press(t, m, "down", "down", "down", "g", "w", "e", "b", "/", "a", "p", "i", "enter")
	if got := rowsOf(m); got != "[web 3] [web/api 1] beta.jsonl alpha.jsonl gamma.jsonl" {
		t.Fatalf("nested rows = %s", got)
	}
	// Tab completes the highlighted group, then typing nests under it
	m, _ = press(t, m, "g", "a", "p", "tab")
	if m.pop.in.Value() != "web/api" {
		t.Fatalf("tab: %q", m.pop.in.Value())
	}
	m, _ = press(t, m, "esc")
	// picking an existing group from the list
	m, _ = press(t, m, "down", "g", "a", "p", "down", "enter")
	if m.footer != "Grouped 1 session(s) as: web/api" {
		t.Fatalf("pick existing: %q, rows = %s", m.footer, rowsOf(m))
	}
	// fold and unfold with Enter on the header
	m.cursor = 0
	m, _ = press(t, m, "enter")
	if got := rowsOf(m); got != "[web 3]" {
		t.Fatalf("folded rows = %s", got)
	}
	m, _ = press(t, m, " ") // Space unfolds too, and folds again
	if len(m.visible) != 5 || len(m.selected) != 0 {
		t.Fatalf("space on header: rows = %s, selected = %v", rowsOf(m), m.selected)
	}
	m, _ = press(t, m, " ", "right")
	if len(m.visible) != 5 {
		t.Fatalf("unfold: rows = %s", rowsOf(m))
	}
	if !strings.HasSuffix(m.renderFooter(80), "3/3") {
		t.Fatalf("footer counts group rows: %q", m.renderFooter(80))
	}
	// r on a header renames the group and its subgroups; a folded subgroup stays folded
	m.folded["web/api"] = true
	m, _ = press(t, m, "r", "ctrl+u", "s", "i", "t", "e", "enter")
	if got := rowsOf(m); got != "[site 3] [site/api 2] gamma.jsonl" {
		t.Fatalf("renamed rows = %s", got)
	}
	m.fold("site/api", false)
	// remove from group
	m, _ = press(t, m, "down", "down", "g", "down", "down", "enter") // site, site/api, remove
	if !strings.HasPrefix(m.footer, "Ungrouped") {
		t.Fatalf("ungroup: %q, rows = %s", m.footer, rowsOf(m))
	}
}

func TestPollPicksUpNewSessions(t *testing.T) {
	t.Parallel()
	m, paths := fixture(t)
	m, _ = press(t, m, "down")
	fresh := Item{Agent: m.items[0].Agent, Path: filepath.Join(t.TempDir(), "new.jsonl"), Label: "delta new"}
	next, cmd := m.Update(loadedMsg{items: append([]Item{fresh}, m.items...), poll: true})
	m = next.(Model)
	if len(m.visible) != 4 || m.items[0].Path != fresh.Path {
		t.Fatalf("new session not listed: %v", m.items)
	}
	if it, _ := m.current(); it.Path != paths[1] {
		t.Fatalf("cursor moved to %s", it.Path)
	}
	if cmd == nil {
		t.Fatal("next poll not scheduled")
	}
}

func TestStaleLoadDropped(t *testing.T) {
	t.Parallel()
	m, _ := fixture(t)
	now := time.Now()
	next, _ := m.Update(loadedMsg{items: m.items[:1], start: now})
	next, cmd := next.(Model).Update(loadedMsg{items: m.items, poll: true, start: now.Add(-time.Second)})
	if got := len(next.(Model).items); got != 1 {
		t.Fatalf("stale load applied: %d items", got)
	}
	if cmd == nil {
		t.Fatal("polling stopped after a stale load")
	}
}

func TestSearchAndEsc(t *testing.T) {
	t.Parallel()
	m, paths := fixture(t)
	m, _ = press(t, m, "/", "w", "e", "b", " ", "g", "a", "m")
	if len(m.visible) != 1 || m.items[m.visible[0].item].Path != paths[2] {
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
	m, paths := fixture(t)
	m, quit := press(t, m, "down", "enter")
	if !quit || m.result.Open == nil || m.result.Open.Path != paths[1] {
		t.Fatal("enter must open the highlighted session")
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

func TestNewSession(t *testing.T) {
	t.Parallel()
	m, paths := fixture(t)
	cwd, _ := filepath.EvalSymlinks(t.TempDir())
	line := `{"type":"user","cwd":"` + cwd + `","message":{"content":"alpha"}}` + "\n"
	if err := os.WriteFile(paths[0], []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	pi := session.NewAgents(session.Dirs{Pi: t.TempDir()}).Lookup("pi")
	m.cfg.Agents = []*session.Agent{m.items[0].Agent, pi}

	m, _ = press(t, m, "n")
	if m.mode != launching || m.launch.dir.Value() != cwd || m.launch.agent != 0 {
		t.Fatalf("n must open the popup on the highlighted session's dir and agent, got %q", m.launch.dir.Value())
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRight}) // agent field: next agent
	m = next.(Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = next.(Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = next.(Model)
	m, quit := press(t, m, "f", "i", "x", "enter")
	n := m.result.New
	if !quit || n == nil || n.Agent != pi || n.Dir != cwd || n.Name != "fix" {
		t.Fatalf("enter must start the chosen session, got %+v", n)
	}
	if cmd, _ := n.Agent.NewCommand(n.Dir, n.Name); strings.Join(cmd, " ") != "pi --name fix" {
		t.Fatalf("command = %q", cmd)
	}

	// a symlinked path resolves to the physical one
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(cwd, link); err != nil {
		t.Fatal(err)
	}
	m.launch.dir.SetValue(link)
	if m, _ = press(t, m, "enter"); m.result.New == nil || m.result.New.Dir != cwd {
		t.Fatalf("symlink must resolve to %s, got %+v", cwd, m.result.New)
	}

	m.launch.dir.SetValue(filepath.Join(cwd, "missing"))
	m.result.New = nil
	if m, quit = press(t, m, "enter"); quit || m.result.New != nil || m.launch.err == "" {
		t.Fatal("a missing directory must be refused")
	}
}

func TestReadReplies(t *testing.T) {
	claude := testClaude(t)
	p := filepath.Join(t.TempDir(), "s.jsonl")
	lines := []string{
		`{"type":"user","message":{"content":"first question"}}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"pondering it"},{"type":"text","text":"first answer"}]}}`,
		`{"type":"user","message":{"content":"second question"}}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"","signature":"x"},{"type":"text","text":"second answer"}]}}`,
	}
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(Config{}, []Item{{Agent: claude, Path: p, Label: "s"}})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = next.(Model)

	m, _ = press(t, m, "right")
	view := m.preview.View()
	if m.mode != reading || !strings.Contains(view, "▸ first question") || strings.Contains(view, "first answer") {
		t.Fatalf("→ should list the prompts collapsed:\n%s", view)
	}
	m, _ = press(t, m, " ")
	if view = m.preview.View(); !strings.Contains(view, "pondering it") || !strings.Contains(view, "first answer") {
		t.Fatalf("Space should open the first reply:\n%s", view)
	}
	m, _ = press(t, m, "down", " ")
	view = m.preview.View()
	if !strings.Contains(view, "second answer") || strings.Count(view, "▾") != 2 {
		t.Fatalf("the second reply should open too, empty thinking hidden:\n%s", view)
	}
	// the session goes on: a reload with a changed label rereads it in place
	more := append(lines, `{"type":"user","message":{"content":"third question"}}`)
	if err := os.WriteFile(p, []byte(strings.Join(more, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	next, cmd := m.Update(loadedMsg{items: []Item{{Agent: claude, Path: p, Label: "s"}}, start: time.Now()})
	m, _ = run(next.(Model), cmd)
	if view = m.preview.View(); !strings.Contains(view, "third question") || strings.Count(view, "▾") != 2 {
		t.Fatalf("a new prompt should appear live, opened replies kept:\n%s", view)
	}

	m, _ = press(t, m, "left")
	if view = m.preview.View(); m.mode != browsing || strings.Contains(view, "first answer") || !strings.Contains(view, "third question") {
		t.Fatalf("← should go back to the up-to-date prompt-only preview:\n%s", view)
	}
}
