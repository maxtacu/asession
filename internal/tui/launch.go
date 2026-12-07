package tui

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/maxtacu/asession/internal/session"
)

// NewSession is a session the user asked to start from the picker.
type NewSession struct {
	Agent *session.Agent
	Dir   string
	Name  string // "" for none
}

// launcher is the "new session" popup: pick the agent, the directory and a name.
type launcher struct {
	agent int // index into cfg.Agents
	field int // 0 agent, 1 dir, 2 name
	dir   textinput.Model
	name  textinput.Model
	err   string
}

const launchFields = 3

// openLauncher starts the popup with the highlighted session's directory.
func (m *Model) openLauncher() {
	if len(m.cfg.Agents) == 0 {
		return
	}
	dir := ""
	if it, ok := m.current(); ok { // its directory and agent are the defaults
		dir = session.Cwd(it.Path)
		for i, a := range m.cfg.Agents {
			if a == it.Agent {
				m.launch.agent = i
			}
		}
	}
	if dir == "" {
		dir, _ = os.Getwd()
	}
	m.mode = launching
	m.launch.err = ""
	m.launch.field = 0
	m.launch.dir.SetValue(dir)
	m.sizeLauncher()
	m.launch.dir.CursorEnd()
	m.launch.name.SetValue("")
	m.launch.focus()
}

func (l *launcher) focus() {
	l.dir.Blur()
	l.name.Blur()
	switch l.field {
	case 1:
		l.dir.Focus()
	case 2:
		l.name.Focus()
	}
}

func (m Model) launchKey(key string, k tea.KeyMsg) (Model, tea.Cmd, bool) {
	l := &m.launch
	agents := m.cfg.Agents
	switch key {
	case "esc":
		m.mode = browsing
		l.dir.Blur()
		l.name.Blur()
		return m, nil, false
	case "tab", "down":
		l.field = (l.field + 1) % launchFields
		l.focus()
		return m, nil, false
	case "shift+tab", "up":
		l.field = (l.field + launchFields - 1) % launchFields
		l.focus()
		return m, nil, false
	case "enter":
		dir, err := filepath.Abs(expandHome(strings.TrimSpace(l.dir.Value())))
		if err == nil { // the agents record the physical path
			dir, err = filepath.EvalSymlinks(dir)
		}
		if st, serr := os.Stat(dir); err != nil || serr != nil || !st.IsDir() {
			l.err = "not a directory: " + l.dir.Value()
			return m, nil, false
		}
		name := strings.Join(strings.Fields(l.name.Value()), " ")
		m.result.New = &NewSession{Agent: agents[l.agent], Dir: dir, Name: name}
		return m, nil, true
	}
	if l.field == 0 {
		switch key {
		case "left":
			l.agent = (l.agent + len(agents) - 1) % len(agents)
		case "right":
			l.agent = (l.agent + 1) % len(agents)
		}
		return m, nil, false
	}
	var cmd tea.Cmd
	if l.field == 1 {
		l.dir, cmd = l.dir.Update(k)
	} else {
		l.name, cmd = l.name.Update(k)
	}
	l.err = ""
	m.sizeLauncher()
	return m, cmd, false
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[1:])
		}
	}
	return p
}

// launcherWidth fits the directory, between 64 columns and the screen width.
func (m Model) launcherWidth() int {
	return max(min(max(64, len(m.launch.dir.Value())+8), m.width-4), 10)
}

// sizeLauncher sets the boxes' widths on the stored inputs: they scroll to
// keep the cursor in view only when they know their width.
func (m *Model) sizeLauncher() {
	w := m.launcherWidth() - 6
	m.launch.dir.Width, m.launch.name.Width = w, w
	// re-placing the cursor recomputes the scroll for the new width
	m.launch.dir.SetCursor(m.launch.dir.Position())
	m.launch.name.SetCursor(m.launch.name.Position())
}

func (m Model) renderLauncher(width int) string {
	l := m.launch
	label := func(i int, s string) string {
		if i == l.field {
			return marker.Render("▸ " + s)
		}
		return "  " + s
	}
	var agents []string
	for i, a := range m.cfg.Agents {
		if i == l.agent {
			agents = append(agents, cursorRow.Render(" "+a.Name+" "))
		} else {
			agents = append(agents, dim.Render(" "+a.Name+" "))
		}
	}
	dir, name := l.dir, l.name
	lines := []string{
		marker.Render("New session"),
		label(0, "Agent  ") + strings.Join(agents, " "),
		label(1, "Directory"),
		"  " + dir.View(),
		label(2, "Name (optional)"),
		"  " + name.View(),
	}
	if l.err != "" {
		lines = append(lines, warn.Render(l.err))
	}
	return frame.Width(width).Render(strings.Join(lines, "\n"))
}
