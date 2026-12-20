package tui

import (
	"fmt"
	"strings"

	"github.com/maxtacu/asession/internal/session"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

const (
	browseHelp  = "Enter = open   Space = select   d = delete   r = rename   g = group   n = new   → = replies/unfold   ← = fold   / = search   Esc = quit   (* = in use)"
	restoreHelp = "Space = select   Enter = restore   Esc = cancel"
)

var (
	accent     = lipgloss.AdaptiveColor{Light: "#0b6bcb", Dark: "#5fafff"}
	dim        = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#6b6b6b", Dark: "#8a8a8a"})
	cursorRow  = lipgloss.NewStyle().Bold(true).Background(lipgloss.AdaptiveColor{Light: "#e4ecf7", Dark: "#2a2f3a"})
	marker     = lipgloss.NewStyle().Foreground(accent).Bold(true)
	groupRow   = lipgloss.NewStyle().Foreground(accent).Bold(true)
	orange     = lipgloss.AdaptiveColor{Light: "#b35900", Dark: "#ffaf5f"}
	warn       = lipgloss.NewStyle().Foreground(orange).Bold(true)
	frame      = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.AdaptiveColor{Light: "#bbbbbb", Dark: "#555555"})
	previewBox = lipgloss.NewStyle().BorderStyle(lipgloss.NormalBorder()).BorderLeft(true).
			BorderForeground(lipgloss.AdaptiveColor{Light: "#bbbbbb", Dark: "#555555"}).PaddingLeft(1)
)

// inputShown: the search line is visible while searching (always in the restore picker)
// and the rename line while renaming.
func (m Model) inputShown() bool { return m.mode == searching }

// dims returns the list width, preview width and the height of both panes.
func (m Model) dims() (listW, previewW, height int) {
	innerW, innerH := m.width-2, m.height-2 // inside the frame
	height = innerH - 2                     // header + footer
	if m.inputShown() {
		height--
	}
	listW = innerW * 45 / 100
	previewW = innerW - listW - 2 // preview border + padding
	return max(listW, 1), max(previewW, 1), max(height, 1)
}

func (m Model) listHeight() int { _, _, h := m.dims(); return max(h-1, 1) }

// layout fits the preview pane to the window.
func (m *Model) layout() {
	_, pw, h := m.dims()
	m.preview.Width, m.preview.Height = pw, h
	if m.mode == reading {
		m.renderTurns()
		return
	}
	m.preview.SetContent(lipgloss.NewStyle().Width(pw).Render(m.previewText))
}

func (m *Model) setPreview(text string) {
	m.previewText = text
	m.layout()
	m.preview.GotoTop()
}

func (m Model) View() string {
	if m.width < 10 || m.height < 6 {
		return ""
	}
	listW, previewW, h := m.dims()
	innerW := m.width - 2

	var lines []string
	help := browseHelp
	if m.cfg.Restore {
		help = restoreHelp
	}
	lines = append(lines, dim.Render(ansi.Truncate(help, innerW, "…")))
	if m.inputShown() {
		in := m.search
		in.Width = max(innerW-lipgloss.Width(in.Prompt)-1, 1)
		lines = append(lines, in.View())
	}

	m.preview.Width, m.preview.Height = previewW, h
	list := m.renderList(listW, m.listHeight())
	if h > 1 {
		header := session.RowHeader
		if m.cfg.Restore {
			header = session.TrashRowHeader
		}
		list = dim.Render(ansi.Truncate("   "+header, listW, "…")) + "\n" + list
	}
	body := lipgloss.JoinHorizontal(lipgloss.Top,
		lipgloss.NewStyle().Width(listW).Height(h).Render(list),
		previewBox.Height(h).Render(m.preview.View()),
	)
	lines = append(lines, body, m.renderFooter(innerW))
	out := frame.Render(strings.Join(lines, "\n"))
	switch m.mode {
	case grouping:
		out = overlay(out, m.renderPopup(min(56, m.width-4)), m.width, m.height)
	case launching:
		out = overlay(out, m.renderLauncher(m.launcherWidth()), m.width, m.height)
	case renaming:
		out = overlay(out, m.renderAsk(min(56, m.width-4)), m.width, m.height)
	}
	return out
}

// overlay draws box centred over base, cell by cell (styles included).
func overlay(base, box string, width, height int) string {
	lines := strings.Split(base, "\n")
	boxLines := strings.Split(box, "\n")
	bw := lipgloss.Width(box)
	x, y := max((width-bw)/2, 0), max((height-len(boxLines))/2, 0)
	for i, bl := range boxLines {
		if y+i >= len(lines) {
			break
		}
		l := lines[y+i]
		left := ansi.Truncate(l, x, "")
		left += strings.Repeat(" ", x-ansi.StringWidth(left))
		lines[y+i] = left + "\x1b[0m" + bl + ansi.TruncateLeft(l, x+bw, "")
	}
	return strings.Join(lines, "\n")
}

func (m Model) renderList(width, height int) string {
	// keep the cursor on screen
	offset := m.offset
	if m.cursor < offset {
		offset = m.cursor
	}
	if m.cursor >= offset+height {
		offset = m.cursor - height + 1
	}
	if len(m.visible) == 0 {
		return dim.Render(ansi.Truncate("  no matches", width, "…"))
	}
	var rows []string
	for i := offset; i < len(m.visible) && i < offset+height; i++ {
		r := m.visible[i]
		cur, sel := " ", " "
		if i == m.cursor {
			cur = marker.Render("▌")
		}
		indent := strings.Repeat("  ", r.depth)
		if r.item < 0 {
			arrow := "▾"
			if m.folded[r.group] {
				arrow = "▸"
			}
			name := r.group[len(parentOf(r.group)):]
			label := ansi.Truncate(fmt.Sprintf("%s%s %s (%d)", indent, arrow, strings.TrimPrefix(name, "/"), r.count), width-3, "…")
			style := groupRow
			if i == m.cursor {
				style = cursorRow.Width(width - 3).Foreground(accent)
			}
			rows = append(rows, cur+sel+" "+style.Render(label))
			continue
		}
		it := m.items[r.item]
		if m.selected[it.Path] {
			sel = marker.Render("●")
		}
		label := ansi.Truncate(indent+it.Label, width-3, "…")
		style := lipgloss.NewStyle()
		if i == m.cursor {
			style = cursorRow.Width(width - 3)
		}
		if it.Working {
			style = style.Foreground(orange)
		}
		label = style.Render(label)
		rows = append(rows, cur+sel+" "+label)
	}
	return strings.Join(rows, "\n")
}

func (m Model) renderFooter(width int) string {
	shown := 0
	for _, r := range m.visible {
		if r.item >= 0 { // group rows aren't sessions
			shown++
		}
	}
	count := fmt.Sprintf("%d/%d", shown, len(m.items))
	if n := len(m.selected); n > 0 {
		count = fmt.Sprintf("%d selected  %s", n, count)
	}
	msg := m.footer
	style := lipgloss.NewStyle()
	switch m.mode {
	case renaming:
		msg = "Enter = save   Esc = cancel"
	case grouping:
		msg = "↑/↓ = pick   Enter = apply   Esc = cancel"
	case reading:
		msg = "↑/↓ = prompt   Space = show/hide reply   PgUp/PgDn = scroll   ←/Esc = back"
	case launching:
		msg = "Tab/↑/↓ = field   ←/→ = agent   Enter = start   Esc = cancel"
	case confirming:
		style = warn
	}
	room := max(width-lipgloss.Width(count)-2, 0)
	msg = ansi.Truncate(msg, room, "…")
	gap := strings.Repeat(" ", max(width-lipgloss.Width(msg)-lipgloss.Width(count), 1))
	return style.Render(msg) + gap + dim.Render(count)
}

// renderTurns fills the preview with the prompts, the opened ones followed by
// the model's thinking (dimmed) and reply, and scrolls the highlighted prompt
// into view.
func (m *Model) renderTurns() {
	pw := m.preview.Width
	wrap := lipgloss.NewStyle().Width(pw)
	switch {
	case m.turnsErr != nil:
		m.preview.SetContent(wrap.Render("cannot read: " + m.turnsErr.Error()))
		return
	case m.turns == nil:
		m.preview.SetContent(dim.Render("loading…"))
		return
	case len(m.turns) == 0:
		m.preview.SetContent(dim.Render("no prompts"))
		return
	}
	var blocks []string
	line, top := 0, 0
	for i, t := range m.turns {
		arrow, prompt := "▸ ", t.Prompt
		if m.opened[i] {
			arrow = "▾ "
		} else if r := []rune(prompt); len(r) > 300 {
			prompt = string(r[:300]) + "…"
		}
		head := wrap.Render(arrow + prompt)
		if i == m.turnAt {
			head = cursorRow.Width(pw).Render(arrow + prompt)
			top = line
		}
		block := head
		if m.opened[i] {
			if t.Thinking != "" {
				block += "\n\n" + dim.Width(pw).Italic(true).Render(t.Thinking)
			}
			reply := wrap.Render(t.Reply)
			if t.Reply == "" {
				reply = dim.Render("(no reply)")
			}
			block += "\n\n" + reply
		}
		blocks = append(blocks, block)
		line += lipgloss.Height(block) + 1 // the blank line between turns
	}
	m.preview.SetContent(strings.Join(blocks, "\n\n"))
	if top < m.preview.YOffset || top >= m.preview.YOffset+m.preview.Height {
		m.preview.SetYOffset(top)
	}
}
