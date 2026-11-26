// Package tui is the interactive session picker.
package tui

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/sahilm/fuzzy"

	"github.com/maxtacu/asession/internal/session"
)

// Item is one row of the picker.
type Item struct {
	Agent *session.Agent
	Path  string
	Label string
}

// Config sets up a picker.
type Config struct {
	Restore bool          // restore picker: Enter returns the chosen rows, no delete or rename
	Purge   bool          // d deletes permanently instead of trashing
	Load    func() []Item // (re)reads the rows after a delete or rename
}

// Result is what the user chose when the picker closed.
type Result struct {
	Open    *Item  // browse: the session to open (nil if the user quit)
	Restore []Item // restore: the rows to restore
}

type mode int

const (
	browsing   mode = iota
	searching       // typing into the filter
	confirming      // waiting for y/n on a delete
	renaming        // typing a new name
)

// Model is the Bubble Tea model. All UI state lives here.
type Model struct {
	cfg      Config
	items    []Item
	visible  []int // indices into items that pass the filter, in display order
	cursor   int   // position in visible
	offset   int   // first visible row on screen
	selected map[string]bool

	mode   mode
	search textinput.Model
	rename textinput.Model
	footer string

	renameTarget   Item
	confirmTargets []Item
	autoSelected   bool // d selected the highlighted row itself; undo that on cancel

	preview     viewport.Model
	previewPath string
	previewText string
	cache       map[string]string

	width, height int
	result        Result
}

type previewMsg struct{ path, text string }
type loadedMsg struct{ items []Item }

// New builds the picker over items.
func New(cfg Config, items []Item) Model {
	m := Model{
		cfg:      cfg,
		items:    items,
		selected: map[string]bool{},
		search:   newInput("> "),
		rename:   newInput("Rename to: "),
		preview:  viewport.New(0, 0),
		cache:    map[string]string{},
	}
	if cfg.Restore {
		m.mode = searching // the restore picker filters as you type
		m.search.Focus()
	}
	m.refilter()
	return m
}

func newInput(prompt string) textinput.Model {
	ti := textinput.New()
	ti.Prompt = prompt
	ti.Cursor.SetMode(cursor.CursorStatic)
	return ti
}

// Run shows the picker until the user opens, restores or quits.
func Run(cfg Config, items []Item) (Result, error) {
	final, err := tea.NewProgram(New(cfg, items), tea.WithAltScreen()).Run()
	if err != nil {
		return Result{}, err
	}
	return final.(Model).result, nil
}

func (m Model) Init() tea.Cmd { return m.syncPreview() }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layout()
	case previewMsg:
		m.cache[msg.path] = msg.text
		if msg.path == m.previewPath {
			m.setPreview(msg.text)
		}
	case loadedMsg:
		m.items = msg.items
		m.cache = map[string]string{}
		m.previewPath = ""
		m.refilterKeepCursor()
	case tea.KeyMsg:
		var quit bool
		m, cmd, quit = m.onKey(msg)
		if quit {
			return m, tea.Quit
		}
	}
	previewCmd := m.syncPreview()
	return m, tea.Batch(cmd, previewCmd)
}

// onKey handles a key press according to the current mode.
func (m Model) onKey(k tea.KeyMsg) (Model, tea.Cmd, bool) {
	key := k.String()
	if key == "ctrl+c" {
		return m, nil, true
	}
	if m.navigate(key) {
		return m, nil, false
	}

	switch m.mode {
	case confirming:
		switch key {
		case "y":
			report, err := session.Remove(targets(m.confirmTargets), m.cfg.Purge)
			if err != nil {
				report += "   Error: " + err.Error()
			}
			m.footer = report
			m.selected = map[string]bool{}
			m.mode = browsing
			return m, m.reload(), false
		case "n", "esc":
			if m.autoSelected {
				delete(m.selected, m.confirmTargets[0].Path)
			}
			m.footer = ""
			m.mode = browsing
		}
		return m, nil, false

	case renaming:
		switch key {
		case "esc":
			m.mode = browsing
			return m, nil, false
		case "enter":
			m.mode = browsing
			return m, m.saveName(), false
		}
		var cmd tea.Cmd
		m.rename, cmd = m.rename.Update(k)
		return m, cmd, false

	case searching:
		switch {
		case key == "esc" && m.cfg.Restore:
			return m, nil, true
		case key == "esc":
			m.mode = browsing
			m.search.Blur()
			if q := m.search.Value(); q != "" {
				m.footer = fmt.Sprintf("Filter: %s   (/ = edit, Esc = clear)", q)
			}
			return m, nil, false
		case key == "enter":
			return m.choose()
		case key == " " && m.cfg.Restore:
			m.toggle()
			return m, nil, false
		}
		before := m.search.Value()
		var cmd tea.Cmd
		m.search, cmd = m.search.Update(k)
		if m.search.Value() != before {
			m.refilter()
		}
		return m, cmd, false
	}

	// browsing
	switch key {
	case "enter":
		return m.choose()
	case " ":
		m.toggle()
	case "/":
		m.mode = searching
		m.footer = ""
		m.search.Focus()
	case "esc":
		if m.search.Value() == "" {
			return m, nil, true
		}
		m.search.SetValue("")
		m.footer = ""
		m.refilter()
	case "d":
		m.startDelete()
	case "r":
		if it, ok := m.current(); ok {
			m.mode = renaming
			m.renameTarget = it
			m.rename.Prompt = fmt.Sprintf("Rename %s %s to: ", it.Agent.Name, it.Agent.ShortID(it.Path))
			m.rename.SetValue(it.Agent.CustomName(it.Path))
			m.rename.CursorEnd()
			m.rename.Focus()
		}
	}
	return m, nil, false
}

// navigate handles the keys that work the same in every mode except confirming.
func (m *Model) navigate(key string) bool {
	if m.mode == confirming || m.mode == renaming {
		return false
	}
	page := max(m.listHeight()-1, 1)
	switch key {
	case "up", "ctrl+p":
		m.move(-1)
	case "down", "ctrl+n":
		m.move(1)
	case "pgup":
		m.move(-page)
	case "pgdown":
		m.move(page)
	case "tab", "shift+tab":
		m.toggle()
	case "shift+up":
		m.preview.ScrollUp(1)
	case "shift+down":
		m.preview.ScrollDown(1)
	default:
		return false
	}
	return true
}

func (m *Model) move(delta int) {
	m.cursor = max(0, min(m.cursor+delta, len(m.visible)-1))
	// scroll just enough to keep the cursor on screen
	h := m.listHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
}

func (m Model) current() (Item, bool) {
	if m.cursor < 0 || m.cursor >= len(m.visible) {
		return Item{}, false
	}
	return m.items[m.visible[m.cursor]], true
}

// toggle selects or deselects the highlighted row; the highlight stays put.
func (m *Model) toggle() {
	if it, ok := m.current(); ok {
		if m.selected[it.Path] {
			delete(m.selected, it.Path)
		} else {
			m.selected[it.Path] = true
		}
	}
}

// chosen is the selected rows, or the highlighted one if none are selected.
func (m Model) chosen() []Item {
	var out []Item
	for _, it := range m.items {
		if m.selected[it.Path] {
			out = append(out, it)
		}
	}
	if len(out) == 0 {
		if it, ok := m.current(); ok {
			out = append(out, it)
		}
	}
	return out
}

// choose is Enter: open the highlighted session, or restore the chosen ones.
func (m Model) choose() (Model, tea.Cmd, bool) {
	if m.cfg.Restore {
		m.result.Restore = m.chosen()
		return m, nil, len(m.result.Restore) > 0
	}
	if it, ok := m.current(); ok {
		m.result.Open = &it
		return m, nil, true
	}
	return m, nil, false
}

func (m *Model) startDelete() {
	if m.cfg.Restore {
		return
	}
	var ts []Item
	var size int64
	for _, it := range m.chosen() {
		if st, err := os.Stat(it.Path); err == nil && st.Mode().IsRegular() {
			ts = append(ts, it)
			size += st.Size()
		}
	}
	if len(ts) == 0 {
		return
	}
	// with nothing selected the highlighted row is the target: pin it so it's
	// visible what will go, and unpin it on cancel
	m.autoSelected = len(m.selected) == 0
	if m.autoSelected {
		m.selected[ts[0].Path] = true
	}
	m.confirmTargets = ts
	m.mode = confirming
	verb := "Move to trash"
	if m.cfg.Purge {
		verb = "Permanently delete"
	}
	m.footer = fmt.Sprintf("%s %d session(s), %.1f MB?   y = yes   n / Esc = no", verb, len(ts), float64(size)/1048576)
}

func (m *Model) saveName() tea.Cmd {
	name := strings.Join(strings.Fields(m.rename.Value()), " ")
	m.rename.Blur()
	t := m.renameTarget
	switch {
	case name == "":
		m.footer = "Name unchanged: it can't be empty."
		return nil
	case !isFile(t.Path):
		m.footer = "Couldn't find that session any more; nothing renamed."
		return nil
	}
	if err := t.Agent.SetName(t.Path, name); err != nil {
		m.footer = "Rename failed: " + err.Error()
		return nil
	}
	m.footer = "Renamed to: " + name
	return m.reload()
}

func (m Model) reload() tea.Cmd {
	load := m.cfg.Load
	if load == nil {
		return nil
	}
	return func() tea.Msg { return loadedMsg{load()} }
}

func targets(items []Item) []session.Target {
	out := make([]session.Target, len(items))
	for i, it := range items {
		out[i] = session.Target{Agent: it.Agent, Path: it.Path}
	}
	return out
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// refilter recomputes the visible rows from the query and moves to the top.
func (m *Model) refilter() {
	m.visible = filter(m.search.Value(), m.items)
	m.cursor, m.offset = 0, 0
}

// refilterKeepCursor recomputes the rows after a reload, keeping the cursor
// position as far as the new list allows.
func (m *Model) refilterKeepCursor() {
	cur, off := m.cursor, m.offset
	m.visible = filter(m.search.Value(), m.items)
	m.cursor, m.offset = cur, off
	m.move(0)
}

// filter returns the indices of the items matching every space-separated
// term of the query (fuzzily), best match first; all items for an empty query.
func filter(query string, items []Item) []int {
	terms := strings.Fields(query)
	if len(terms) == 0 {
		out := make([]int, len(items))
		for i := range items {
			out[i] = i
		}
		return out
	}
	labels := make([]string, len(items))
	for i, it := range items {
		labels[i] = it.Label
	}
	score := map[int]int{}
	for n, term := range terms {
		hits := map[int]int{}
		for _, match := range fuzzy.FindNoSort(term, labels) {
			if s, ok := score[match.Index]; ok || n == 0 {
				hits[match.Index] = s + match.Score
			}
		}
		score = hits
	}
	out := make([]int, 0, len(score))
	for i := range score {
		out = append(out, i)
	}
	sort.Slice(out, func(a, b int) bool {
		if score[out[a]] != score[out[b]] {
			return score[out[a]] > score[out[b]]
		}
		return out[a] < out[b] // ties keep the list order (newest first)
	})
	return out
}

// syncPreview loads the preview for the highlighted row if it changed.
func (m *Model) syncPreview() tea.Cmd {
	it, ok := m.current()
	if !ok {
		m.previewPath = ""
		m.setPreview("")
		return nil
	}
	if it.Path == m.previewPath {
		return nil
	}
	m.previewPath = it.Path
	if text, ok := m.cache[it.Path]; ok {
		m.setPreview(text)
		return nil
	}
	m.setPreview("")
	return func() tea.Msg { return previewMsg{it.Path, previewText(it)} }
}

// previewText is the user's side of the conversation; replies are left out.
func previewText(it Item) string {
	var b strings.Builder
	if kind, text, ok := it.Agent.SessionName(it.Path); ok {
		label := "AI"
		if kind == "custom" {
			label = "Custom"
		}
		fmt.Fprintf(&b, "%s name: %s\n", label, text)
	}
	b.WriteString(it.Path + "\n\n")
	shown := 0
	err := it.Agent.UserPrompts(it.Path, func(p string) bool {
		if shown >= 60 {
			b.WriteString("...\n")
			return false
		}
		if r := []rune(p); len(r) > 300 {
			p = string(r[:300])
		}
		b.WriteString("> " + p + "\n\n")
		shown++
		return true
	})
	if err != nil {
		fmt.Fprintf(&b, "cannot read: %v\n", err)
	}
	return b.String()
}
