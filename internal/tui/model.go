// Package tui is the interactive session picker.
package tui

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/sahilm/fuzzy"

	"github.com/maxtacu/asession/internal/session"
)

// Item is one row of the picker.
type Item struct {
	Agent   *session.Agent
	Path    string
	Label   string
	Working bool   // drawn in orange
	Group   string // its asession group, "" for none
}

// Config sets up a picker.
type Config struct {
	Restore bool          // restore picker: Enter returns the chosen rows, no delete or rename
	Purge   bool          // d deletes permanently instead of trashing
	Load    func() []Item // (re)reads the rows after a delete or rename
	Groups  session.Groups
	Agents  []*session.Agent // n offers these for a new session; none: n does nothing
}

// Result is what the user chose when the picker closed.
type Result struct {
	Open    *Item       // browse: the session to open (nil if the user quit)
	Restore []Item      // restore: the rows to restore
	New     *NewSession // browse: a new session to start
}

type mode int

const (
	browsing   mode = iota
	searching       // typing into the filter
	confirming      // waiting for y/n on a delete
	renaming        // typing into the rename box; save says what it names
	grouping        // the group popup is open
	launching       // the new-session popup is open
	reading         // moving through the preview's prompts, opening replies
)

// Model is the Bubble Tea model. All UI state lives here.
type Model struct {
	cfg      Config
	items    []Item
	visible  []row // what the list shows, in display order
	cursor   int   // position in visible
	offset   int   // first visible row on screen
	selected map[string]bool
	folded   map[string]bool // collapsed groups

	mode   mode
	search textinput.Model
	rename textinput.Model
	footer string

	save           func(m *Model, text string) tea.Cmd // what Enter does with the rename box
	pop            popup
	launch         launcher
	askTitle       string // the rename popup's title
	confirmTargets []Item
	autoSelected   bool // d selected the highlighted row itself; undo that on cancel

	preview     viewport.Model
	previewPath string
	previewText string
	cache       map[string]string
	turns       []session.Turn // reading: the highlighted session's conversation
	turnsErr    error
	turnsStamp  string       // reading: the file's size and time when turns was read
	turnAt      int          // reading: the highlighted prompt
	opened      map[int]bool // reading: prompts whose reply is shown
	loadedAt    time.Time    // start of the read behind items

	width, height int
	result        Result
}

type previewMsg struct{ path, text string }
type turnsMsg struct {
	path  string
	stamp string
	turns []session.Turn
	err   error
}
type loadedMsg struct {
	items []Item
	poll  bool      // from the periodic refresh: schedule the next one
	start time.Time // when the read began: an older read than the shown one is stale
}

// pollEvery is how often the picker rereads the sessions, to pick up new ones.
const pollEvery = 5 * time.Second

// New builds the picker over items.
func New(cfg Config, items []Item) Model {
	m := Model{
		cfg:      cfg,
		items:    items,
		selected: map[string]bool{},
		folded:   map[string]bool{},
		search:   newInput("> "),
		rename:   newInput("> "),
		pop:      popup{in: newInput("> ")},
		launch:   launcher{dir: newInput(""), name: newInput("")},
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

func (m Model) Init() tea.Cmd { return tea.Batch(m.syncPreview(), m.poll()) }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layout()
		m.sizeLauncher()
	case previewMsg:
		m.cache[msg.path] = msg.text
		if msg.path == m.previewPath && m.mode != reading {
			m.setPreview(msg.text)
		}
	case turnsMsg:
		if msg.path == m.previewPath && m.mode == reading {
			refresh, y := m.turns != nil, m.preview.YOffset
			m.turns, m.turnsErr, m.turnsStamp = msg.turns, msg.err, msg.stamp
			m.turnAt = max(min(m.turnAt, len(m.turns)-1), 0)
			m.renderTurns()
			if refresh {
				m.preview.SetYOffset(y) // a live update must not move what you're reading
			}
		}
	case loadedMsg:
		if msg.start.Before(m.loadedAt) {
			// a poll that began before a rename's reload: drop it, keep polling
			if msg.poll {
				cmd = m.poll()
			}
			break
		}
		m.loadedAt = msg.start
		// keep the previews of rows that didn't change (same label: same
		// modification time, size and name)
		old := make(map[string]string, len(m.items))
		for _, it := range m.items {
			old[it.Path] = it.Label
		}
		cache := map[string]string{}
		for _, it := range msg.items {
			if text, ok := m.cache[it.Path]; ok && old[it.Path] == it.Label {
				cache[it.Path] = text
			}
		}
		m.cache = cache
		m.replaceItems(msg.items)
		if it, ok := m.current(); ok && it.Path == m.previewPath {
			if _, ok := m.cache[it.Path]; !ok {
				cmd = loadPreview(it) // reread in place, without blanking the pane
			}
			// labels round size and time, so reading compares the file itself
			if m.mode == reading && m.turnsStamp != "" && stamp(it.Path) != m.turnsStamp {
				m.turnsStamp = "" // one reread at a time
				delete(m.cache, it.Path)
				cmd = tea.Batch(loadPreview(it), loadTurns(it))
			}
		}
		if msg.poll {
			cmd = tea.Batch(cmd, m.poll())
		}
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
			m.rename.Blur()
			return m, m.save(&m, strings.Join(strings.Fields(m.rename.Value()), " ")), false
		}
		var cmd tea.Cmd
		m.rename, cmd = m.rename.Update(k)
		return m, cmd, false

	case grouping:
		return m.popupKey(key, k)

	case launching:
		return m.launchKey(key, k)

	case reading:
		m.readKey(key)
		return m, nil, false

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
		if g, ok := m.currentGroup(); ok {
			m.fold(g, !m.folded[g])
			return m, nil, false
		}
		return m.choose()
	case "left":
		m.foldUp()
	case "right":
		if g, ok := m.currentGroup(); ok {
			m.fold(g, false)
		} else if it, ok := m.current(); ok && !m.cfg.Restore {
			return m, m.startReading(it), false
		}
	case " ":
		if g, ok := m.currentGroup(); ok {
			m.fold(g, !m.folded[g])
		} else {
			m.toggle()
		}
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
		if g, ok := m.currentGroup(); ok {
			m.ask(fmt.Sprintf("Rename group %q (a/b nests it)", g), g,
				func(m *Model, name string) tea.Cmd { return m.renameGroup(g, name) })
		} else if it, ok := m.current(); ok {
			m.ask(fmt.Sprintf("Rename %s session %s", it.Agent.Name, it.Agent.ShortID(it.Path)),
				it.Agent.CustomName(it.Path), func(m *Model, name string) tea.Cmd { return m.saveName(it, name) })
		}
	case "n":
		if !m.cfg.Restore {
			m.openLauncher()
		}
	case "g":
		if ts := m.chosen(); len(ts) > 0 && !m.cfg.Restore {
			m.openPopup(ts)
		}
	}
	return m, nil, false
}

// navigate handles the keys that work the same in every mode except confirming.
func (m *Model) navigate(key string) bool {
	if m.mode == confirming || m.mode == renaming || m.mode == grouping || m.mode == launching || m.mode == reading {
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
	if m.cursor < 0 || m.cursor >= len(m.visible) || m.visible[m.cursor].item < 0 {
		return Item{}, false
	}
	return m.items[m.visible[m.cursor].item], true
}

// currentGroup is the group whose header row is highlighted.
func (m Model) currentGroup() (string, bool) {
	if m.cursor < 0 || m.cursor >= len(m.visible) || m.visible[m.cursor].item >= 0 {
		return "", false
	}
	return m.visible[m.cursor].group, true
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

// ask opens the rename box with prompt and value; Enter calls save.
func (m *Model) ask(prompt, value string, save func(m *Model, text string) tea.Cmd) {
	m.mode = renaming
	m.save = save
	m.askTitle = prompt
	m.rename.SetValue(value)
	m.rename.CursorEnd()
	m.rename.Focus()
}

func (m *Model) setGroup(ts []Item, name string) tea.Cmd {
	keys := make([]string, len(ts))
	for i, t := range ts {
		keys[i] = session.GroupKey(t.Agent, t.Path)
	}
	if err := m.cfg.Groups.Set(keys, name); err != nil {
		m.footer = "Grouping failed: " + err.Error()
		return nil
	}
	if name == "" {
		m.footer = fmt.Sprintf("Ungrouped %d session(s)", len(ts))
	} else {
		m.footer = fmt.Sprintf("Grouped %d session(s) as: %s", len(ts), name)
	}
	m.selected = map[string]bool{}
	return m.reload()
}

func (m *Model) renameGroup(from, to string) tea.Cmd {
	if to = cleanGroup(to); to == "" {
		m.footer = "Group name unchanged: it can't be empty."
		return nil
	}
	if err := m.cfg.Groups.Rename(from, to); err != nil {
		m.footer = "Group rename failed: " + err.Error()
		return nil
	}
	for g := range m.folded { // the group and its subgroups keep their folds
		if inGroup(g, from) {
			delete(m.folded, g)
			m.folded[to+g[len(from):]] = true
		}
	}
	m.footer = "Group renamed to: " + to
	return m.reload()
}

func (m *Model) saveName(t Item, name string) tea.Cmd {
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
	return func() tea.Msg { start := time.Now(); return loadedMsg{items: load(), start: start} }
}

// poll rereads the sessions after pollEvery. The next poll is scheduled only
// when this one's result arrives, so slow reads never pile up.
func (m Model) poll() tea.Cmd {
	load := m.cfg.Load
	if load == nil {
		return nil
	}
	return tea.Tick(pollEvery, func(time.Time) tea.Msg {
		start := time.Now()
		return loadedMsg{items: load(), poll: true, start: start}
	})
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
	m.visible = m.rows()
	m.cursor, m.offset = 0, 0
}

// replaceItems swaps in reloaded rows, keeping the cursor on the same
// session or group row, or at the same position if that one is gone.
func (m *Model) replaceItems(items []Item) {
	key := m.cursorKey() // before the swap: rows index the old items
	m.items = items
	m.relistAt(key)
}

func (m Model) cursorKey() string {
	if m.cursor >= 0 && m.cursor < len(m.visible) {
		return m.rowKey(m.visible[m.cursor])
	}
	return ""
}

// relist rebuilds the rows after a fold, keeping the cursor on its row.
func (m *Model) relist() { m.relistAt(m.cursorKey()) }

// relistAt rebuilds the rows with the cursor on the row with this key, or
// at the same position if that row is gone.
func (m *Model) relistAt(key string) {
	m.visible = m.rows()
	for i, r := range m.visible {
		if m.rowKey(r) == key {
			m.cursor = i
			break
		}
	}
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
		labels[i] = it.Group + " " + it.Label // the group is searchable too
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
	if m.mode == reading {
		if ok && it.Path == m.previewPath {
			return nil
		}
		m.mode = browsing // the session went away under us
	}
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
	return loadPreview(it)
}

func loadPreview(it Item) tea.Cmd {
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

// startReading moves into the preview, one row per prompt, all collapsed.
func (m *Model) startReading(it Item) tea.Cmd {
	m.mode = reading
	m.footer = ""
	m.turns, m.turnsErr, m.turnsStamp, m.turnAt, m.opened = nil, nil, "", 0, map[int]bool{}
	m.previewPath = it.Path
	m.renderTurns()
	return loadTurns(it)
}

func loadTurns(it Item) tea.Cmd {
	return func() tea.Msg {
		st := stamp(it.Path) // before reading: a write during the read is caught next time
		turns, err := it.Agent.Turns(it.Path)
		return turnsMsg{it.Path, st, turns, err}
	}
}

// stamp is the file's size and modification time, "?" if it can't be read.
func stamp(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "?"
	}
	return fmt.Sprint(st.Size(), st.ModTime().UnixNano())
}

// readKey handles keys while moving through the prompts.
func (m *Model) readKey(key string) {
	switch key {
	case "left", "esc", "q":
		m.mode = browsing
		if text, ok := m.cache[m.previewPath]; ok {
			m.previewText = text // updated while reading
		}
		m.setPreview(m.previewText)
		return
	case "up", "k", "ctrl+p":
		m.turnAt = max(m.turnAt-1, 0)
	case "down", "j", "ctrl+n":
		m.turnAt = max(min(m.turnAt+1, len(m.turns)-1), 0)
	case "home":
		m.turnAt = 0
	case "end":
		m.turnAt = max(len(m.turns)-1, 0)
	case " ", "enter":
		m.opened[m.turnAt] = !m.opened[m.turnAt]
	case "shift+up":
		m.preview.ScrollUp(1)
		return
	case "shift+down":
		m.preview.ScrollDown(1)
		return
	case "pgup":
		m.preview.PageUp()
		return
	case "pgdown":
		m.preview.PageDown()
		return
	default:
		return
	}
	m.renderTurns()
}
