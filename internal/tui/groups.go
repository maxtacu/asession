package tui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

// A row of the list: a session (item >= 0) or a group header (item < 0).
// Groups nest by "/": "work/api" is inside "work".
type row struct {
	item  int
	group string // header: the group's full path
	depth int    // nesting level, for the indent
	count int    // header: sessions in the group, subgroups included
}

func (m Model) rowKey(r row) string {
	if r.item < 0 {
		return "\x00" + r.group // can't clash with a path
	}
	return m.items[r.item].Path
}

// rows is the list as shown: with a search, the flat matches; without, the
// group tree (groups first, then that level's own sessions, newest first).
func (m Model) rows() []row {
	if q := m.search.Value(); strings.TrimSpace(q) != "" {
		var out []row
		for _, i := range filter(q, m.items) {
			out = append(out, row{item: i})
		}
		return out
	}
	var out []row
	var walk func(parent string, depth int)
	walk = func(parent string, depth int) {
		for _, g := range groupPaths(m.items) {
			if parentOf(g) != parent {
				continue
			}
			out = append(out, row{item: -1, group: g, depth: depth, count: countIn(m.items, g)})
			if !m.folded[g] {
				walk(g, depth+1)
			}
		}
		for i, it := range m.items {
			if it.Group == parent {
				out = append(out, row{item: i, depth: depth})
			}
		}
	}
	walk("", 0)
	return out
}

// groupPaths is every group the items are in, parents included, sorted.
func groupPaths(items []Item) []string {
	seen := map[string]bool{}
	for _, it := range items {
		for g := it.Group; g != ""; g = parentOf(g) {
			seen[g] = true
		}
	}
	out := make([]string, 0, len(seen))
	for g := range seen {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

func parentOf(g string) string {
	if i := strings.LastIndex(g, "/"); i >= 0 {
		return g[:i]
	}
	return ""
}

func inGroup(group, g string) bool { return group == g || strings.HasPrefix(group, g+"/") }

func countIn(items []Item, g string) int {
	n := 0
	for _, it := range items {
		if inGroup(it.Group, g) {
			n++
		}
	}
	return n
}

// cleanGroup trims spaces and empty levels: " a / /b " is "a/b".
func cleanGroup(s string) string {
	var parts []string
	for _, p := range strings.Split(s, "/") {
		if p = strings.Join(strings.Fields(p), " "); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "/")
}

func (m *Model) fold(g string, folded bool) {
	if folded {
		m.folded[g] = true
	} else {
		delete(m.folded, g)
	}
	m.relist()
}

// foldUp is ←: on an open group, close it; otherwise go to the parent group's row.
func (m *Model) foldUp() {
	if g, ok := m.currentGroup(); ok && !m.folded[g] {
		m.fold(g, true)
		return
	}
	parent := ""
	if g, ok := m.currentGroup(); ok {
		parent = parentOf(g)
	} else if it, ok := m.current(); ok {
		parent = it.Group
	}
	for i, r := range m.visible {
		if r.item < 0 && r.group == parent && parent != "" {
			m.cursor = i
			m.move(0)
			return
		}
	}
}

// popup is the small "add to group" window: type to filter the existing
// groups or to name a new one, pick with ↑/↓, Enter applies.
type popup struct {
	in      textinput.Model
	pick    int
	targets []Item
}

type option struct {
	label, group string
	existing     bool // a group that exists (not "new" or "remove")
}

func (m *Model) openPopup(ts []Item) {
	m.mode = grouping
	m.pop.targets = ts
	m.pop.pick = 0
	m.pop.in.SetValue("")
	m.pop.in.Focus()
}

func (m Model) popupOptions() []option {
	typed := cleanGroup(m.pop.in.Value())
	var out []option
	exists := false
	for _, g := range groupPaths(m.items) {
		if g == typed {
			exists = true
		}
		if strings.Contains(strings.ToLower(g), strings.ToLower(typed)) {
			out = append(out, option{g, g, true})
		}
	}
	if typed != "" && !exists {
		out = append([]option{{"+ new group: " + typed, typed, false}}, out...)
	}
	for _, t := range m.pop.targets {
		if t.Group != "" {
			out = append(out, option{"− remove from group", "", false})
			break
		}
	}
	return out
}

func (m Model) popupKey(key string, k tea.KeyMsg) (Model, tea.Cmd, bool) {
	opts := m.popupOptions()
	switch key {
	case "esc":
		m.mode = browsing
		m.pop.in.Blur()
		return m, nil, false
	case "up", "ctrl+p":
		m.pop.pick = max(m.pop.pick-1, 0)
		return m, nil, false
	case "down", "ctrl+n":
		m.pop.pick = min(m.pop.pick+1, max(len(opts)-1, 0))
		return m, nil, false
	case "tab": // complete to the highlighted group, to type on from there ("/" nests)
		// the highlighted group, else the first match (the "new" entry comes first)
		for i := range opts {
			o := opts[(m.pop.pick+i)%len(opts)]
			if o.existing {
				m.pop.in.SetValue(o.group)
				m.pop.in.CursorEnd()
				m.pop.pick = 0
				break
			}
		}
		return m, nil, false
	case "enter":
		if m.pop.pick >= len(opts) {
			return m, nil, false
		}
		m.mode = browsing
		m.pop.in.Blur()
		return m, m.setGroup(m.pop.targets, opts[m.pop.pick].group), false
	}
	var cmd tea.Cmd
	m.pop.in, cmd = m.pop.in.Update(k)
	m.pop.pick = 0
	return m, cmd, false
}

// renderAsk is the rename popup: a title and the text box.
func (m Model) renderAsk(width int) string {
	in := m.rename
	in.Width = max(width-4, 1)
	return frame.Width(width).Render(marker.Render(m.askTitle) + "\n" + in.View())
}

func (m Model) renderPopup(width int) string {
	opts := m.popupOptions()
	lines := []string{
		marker.Render(fmt.Sprintf("Add %d session(s) to group", len(m.pop.targets))),
		dim.Render("type to filter or add, Tab completes, a/b nests"),
	}
	in := m.pop.in
	in.Width = max(width-4, 1)
	lines = append(lines, in.View())
	const shown = 8
	start := max(0, m.pop.pick-shown+1)
	for i := start; i < len(opts) && i < start+shown; i++ {
		line := "  " + opts[i].label
		if i == m.pop.pick {
			line = cursorRow.Width(width - 2).Render("▸ " + opts[i].label)
		}
		lines = append(lines, line)
	}
	if len(opts) == 0 {
		lines = append(lines, dim.Render("  (type a name)"))
	}
	return frame.Width(width).Render(strings.Join(lines, "\n"))
}
