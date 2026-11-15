package picker

import (
	"fmt"
	"strings"
	"unicode"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

// maxRows is the most item rows the picker draws. PgUp and PgDn also move by it.
const maxRows = 12

// Hint stands in the filter field while the filter is empty.
const Hint = "type words to filter, arrows to move, Enter to pick, Esc to abort"

// Config describes one picker.
type Config struct {
	// Title is drawn in front of the filter.
	Title string
	// Header lines are drawn above the items. They are never filtered.
	Header []string
	// Items are the choices. Run returns the index of the chosen one.
	Items []string
	// Collapsed returns the line that replaces the picker after a pick. A nil
	// func gives the title and the chosen item. An empty line leaves nothing.
	// The line is written as is, so the func sanitizes what it returns.
	Collapsed func(index int) string
}

// outcome tells how the picker ended.
type outcome int

const (
	open outcome = iota
	picked
	aborted     // Esc or Ctrl-D on an empty filter
	interrupted // Ctrl-C, a cancel of the context or a signal
)

// interruptMsg ends the picker like Ctrl-C. Run sends it when ctx ends or a
// signal comes.
type interruptMsg struct{}

// model is the bubbletea model of the picker. Tests feed it messages
// directly.
type model struct {
	cfg    Config
	header []string // the header lines as drawn, control characters replaced
	items  []string // the items as drawn, control characters replaced
	lower  []string
	in     textinput.Model
	shown  []int // indexes of the matching items
	cur    int   // position in shown
	top    int   // position in shown of the first drawn row
	width  int   // 0 until the size is known
	height int   // 0 until the size is known
	result outcome
	index  int // the picked item, valid when result is picked
}

func newModel(cfg Config) *model {
	in := textinput.New()
	in.Prompt = ""
	in.Focus()
	m := &model{cfg: cfg, in: in, index: -1}
	for _, h := range cfg.Header {
		m.header = append(m.header, Sanitize(h))
	}
	for _, it := range cfg.Items {
		it = Sanitize(it)
		m.items = append(m.items, it)
		m.lower = append(m.lower, strings.ToLower(it))
	}
	m.shown = m.match("")
	return m
}

// Sanitize replaces control characters with spaces, so an item cannot move
// the cursor or start an escape sequence. Callers use it for a line that they
// write as is.
func Sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// match returns the indexes of the items that contain every word of q,
// ignoring case and order.
func (m *model) match(q string) []int {
	words := strings.Fields(strings.ToLower(q))
	idx := make([]int, 0, len(m.items))
next:
	for i, it := range m.lower {
		for _, w := range words {
			if !strings.Contains(it, w) {
				continue next
			}
		}
		idx = append(idx, i)
	}
	return idx
}

// rows is the number of item rows drawn. It does not change with the filter.
func (m *model) rows() int {
	n := min(len(m.items), maxRows)
	if m.height > 0 {
		// The title and the counter take two lines.
		n = min(n, m.height-2-len(m.header))
	}
	return max(n, 1)
}

func (m *model) Init() tea.Cmd { return nil }

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.result != open {
		return m, nil
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.scroll()
	case interruptMsg:
		return m.finish(interrupted)
	case tea.PasteMsg:
		m.edit(msg)
		m.scroll()
	case tea.KeyPressMsg:
		return m.key(msg)
	}
	return m, nil
}

func (m *model) finish(r outcome) (tea.Model, tea.Cmd) {
	m.result = r
	return m, tea.Quit
}

func (m *model) key(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if k.Mod.Contains(tea.ModAlt) {
		return m, nil
	}
	switch k.String() {
	case "ctrl+c":
		return m.finish(interrupted)
	case "esc":
		return m.finish(aborted)
	case "enter":
		if len(m.shown) == 0 {
			return m, nil
		}
		m.index = m.shown[m.cur]
		return m.finish(picked)
	case "up", "ctrl+p":
		m.cur = max(m.cur-1, 0)
	case "down", "ctrl+n":
		m.cur = max(min(m.cur+1, len(m.shown)-1), 0)
	case "pgup":
		m.cur = max(m.cur-maxRows, 0)
	case "pgdown":
		m.cur = max(min(m.cur+maxRows, len(m.shown)-1), 0)
	case "ctrl+d":
		if m.in.Value() == "" {
			return m.finish(aborted)
		}
		m.edit(tea.KeyPressMsg{Code: tea.KeyDelete})
	case "backspace", "ctrl+h", "left", "right", "home", "end", "delete",
		"ctrl+a", "ctrl+e", "ctrl+w", "ctrl+u", "ctrl+k":
		m.edit(k)
	default:
		// Typed text. Keys with a modifier or without text do nothing.
		if k.Text != "" && !k.Mod.Contains(tea.ModCtrl) {
			m.edit(k)
		}
	}
	m.scroll()
	return m, nil
}

// edit passes a key to the filter field. A change of the filter puts the
// cursor on the first match.
func (m *model) edit(k tea.Msg) {
	old := m.in.Value()
	m.in, _ = m.in.Update(k)
	if m.in.Value() != old {
		m.shown = m.match(m.in.Value())
		m.cur, m.top = 0, 0
	}
}

// scroll keeps the current item in the drawn rows.
func (m *model) scroll() {
	rows := m.rows()
	if m.cur < m.top {
		m.top = m.cur
	}
	if m.cur >= m.top+rows {
		m.top = m.cur - rows + 1
	}
	m.top = max(min(m.top, len(m.shown)-rows), 0)
}

const (
	grey    = "\x1b[90m"
	reverse = "\x1b[7m"
	reset   = "\x1b[0m"
)

// View draws the picker. It is empty once the picker has ended, so the
// terminal shows nothing of it.
func (m *model) View() tea.View {
	return tea.NewView(m.draw())
}

// draw is the content of the view.
func (m *model) draw() string {
	if m.result != open {
		return ""
	}
	var b strings.Builder
	b.WriteString(m.filterLine())
	for _, h := range m.header {
		b.WriteString("\n  " + m.cut(h, 2))
	}
	rows := m.rows()
	end := min(m.top+rows, len(m.shown))
	for i := m.top; i < end; i++ {
		mark := "  "
		if i == m.cur {
			mark = "> "
		}
		b.WriteString("\n" + mark + m.cut(m.items[m.shown[i]], 2))
	}
	b.WriteString(strings.Repeat("\n", rows-(end-m.top)))
	b.WriteString("\n" + cutWidth(fmt.Sprintf("  %d of %d", len(m.shown), len(m.items)), m.room(0)))
	return b.String()
}

// filterLine draws the title, then the filter with its cursor or the hint.
func (m *model) filterLine() string {
	title := Sanitize(m.cfg.Title)
	if title != "" {
		title += " "
	}
	room := m.room(width(title))
	if m.in.Value() == "" {
		hint := cutWidth(Hint, room)
		first, rest := splitFirst(hint)
		return m.cutTitle(title) + reverse + first + reset + grey + rest + reset
	}
	val := []rune(m.in.Value())
	pos := min(m.in.Position(), len(val))
	text := string(val)
	if pos == len(val) {
		// A space after the value gives the cursor a cell at the end.
		text += " "
	}
	cells := []rune(cutWidth(text, room))
	if pos >= len(cells) {
		return m.cutTitle(title) + string(cells)
	}
	return m.cutTitle(title) + string(cells[:pos]) + reverse + string(cells[pos]) + reset + string(cells[pos+1:])
}

// room is the width left for text after a prefix of the given width.
func (m *model) room(prefix int) int {
	if m.width <= 0 {
		return 1 << 30
	}
	return max(m.width-prefix, 0)
}

func (m *model) cutTitle(t string) string { return cutWidth(t, m.room(0)) }

// cut cuts s at the terminal width, after a prefix of the given width.
func (m *model) cut(s string, prefix int) string {
	return cutWidth(s, m.room(prefix))
}

func splitFirst(s string) (string, string) {
	for i := range s {
		if i > 0 {
			return s[:i], s[i:]
		}
	}
	return s, ""
}
