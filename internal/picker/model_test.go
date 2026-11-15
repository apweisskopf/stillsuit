package picker

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

var ansiRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

// view returns the drawn lines without color codes.
func view(m *model) []string {
	return strings.Split(ansiRe.ReplaceAllString(m.draw(), ""), "\n")
}

func key(code rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: code} }

func ctrl(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Mod: tea.ModCtrl} }

func size(w, h int) tea.WindowSizeMsg { return tea.WindowSizeMsg{Width: w, Height: h} }

// msgs turns strings into typed keys and passes other messages as they are.
func msgs(parts ...any) []tea.Msg {
	var out []tea.Msg
	for _, p := range parts {
		s, ok := p.(string)
		if !ok {
			out = append(out, p.(tea.Msg))
			continue
		}
		for _, r := range s {
			out = append(out, tea.KeyPressMsg{Code: r, Text: string(r)})
		}
	}
	return out
}

func repeat(n int, m tea.Msg) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = m
	}
	return out
}

func newItems(n int) []string {
	items := make([]string, n)
	for i := range items {
		items[i] = fmt.Sprintf("item%02d", i)
	}
	return items
}

func shownItems(m *model) []string {
	var out []string
	for _, i := range m.shown {
		out = append(out, m.items[i])
	}
	return out
}

func TestModel(t *testing.T) {
	three := Config{Items: newItems(3)}
	thirty := Config{Items: newItems(30)}
	for _, tc := range []struct {
		name   string
		cfg    Config
		in     []tea.Msg
		result outcome
		index  int // checked when result is picked
		filter string
		cur    int
		shown  []string // nil skips the check
		view   []string // nil skips the check
		height int      // 0 skips the check
	}{
		// Filter
		{name: "words in any case and order",
			cfg: Config{Items: []string{"aws-Prod/Admin", "aws-devt/Admin", "eng-prod/ReadOnly", "other"}},
			in:  msgs("ADMIN prod"), filter: "ADMIN prod", shown: []string{"aws-Prod/Admin"}},
		{name: "several spaces count as one",
			cfg: Config{Items: []string{"aws-Prod/Admin", "eng-prod/ReadOnly"}},
			in:  msgs("  prod    only"), filter: "  prod    only", shown: []string{"eng-prod/ReadOnly"}},
		{name: "spaces only match all in order", cfg: Config{Items: []string{"b2", "a1", "b1"}},
			in: msgs("   "), filter: "   ", shown: []string{"b2", "a1", "b1"}},
		{name: "matches keep their order", cfg: Config{Items: []string{"b2", "a1", "b1"}},
			in: msgs("b"), filter: "b", shown: []string{"b2", "b1"}},
		{name: "digits filter", cfg: Config{Items: []string{"one 1", "two 2"}},
			in: msgs("2"), filter: "2", shown: []string{"two 2"}},
		{name: "full text matches when cut", cfg: Config{Items: []string{"aaaaaaaaaaaaaaaa tail"}},
			in: msgs(size(10, 20), "tail"), filter: "tail", shown: []string{"aaaaaaaaaaaaaaaa tail"}},

		// Moves
		{name: "up stops at the top", cfg: three, in: msgs(key(tea.KeyUp)), cur: 0},
		{name: "down stops at the end", cfg: three, in: msgs(key(tea.KeyDown), ctrl('n'), key(tea.KeyDown)), cur: 2},
		{name: "ctrl-p moves up", cfg: three, in: msgs(key(tea.KeyDown), key(tea.KeyDown), ctrl('p')), cur: 1,
			view: []string{"type words to filter, arrows to move, Enter to pick, Esc to abort",
				"  item00", "> item01", "  item02", "  3 of 3"}},
		{name: "pgdn moves by twelve", cfg: thirty, in: msgs(key(tea.KeyPgDown)), cur: 12},
		{name: "pgdn stops at the end", cfg: thirty, in: msgs(repeat(3, key(tea.KeyPgDown))...), cur: 29},
		{name: "pgup moves by twelve", cfg: thirty, in: msgs(append(repeat(3, key(tea.KeyPgDown)), key(tea.KeyPgUp))...), cur: 17},
		{name: "pgup stops at the top", cfg: thirty, in: msgs(key(tea.KeyPgDown), key(tea.KeyPgUp), key(tea.KeyPgUp)), cur: 0},
		{name: "pgup scrolls back up", cfg: thirty, in: msgs(append(repeat(12, key(tea.KeyDown)), key(tea.KeyPgUp))...), cur: 0,
			view: append(append([]string{Hint, "> item00"}, "  item01", "  item02", "  item03", "  item04", "  item05", "  item06", "  item07", "  item08", "  item09", "  item10", "  item11"), "  30 of 30")},
		{name: "a filter change resets cursor and scroll", cfg: thirty,
			in: msgs(key(tea.KeyPgDown), key(tea.KeyPgDown), "item"), filter: "item", cur: 0,
			view: append(append([]string{"item ", "> item00"}, "  item01", "  item02", "  item03", "  item04", "  item05", "  item06", "  item07", "  item08", "  item09", "  item10", "  item11"), "  30 of 30")},
		{name: "a key that keeps the filter keeps the cursor", cfg: thirty,
			in: msgs("item", key(tea.KeyDown), key(tea.KeyLeft)), filter: "item", cur: 1},

		// Scroll
		{name: "scroll keeps the current item visible", cfg: thirty, in: msgs(repeat(12, key(tea.KeyDown))...), cur: 12,
			height: 14, view: append(append([]string{Hint}, "  item01", "  item02", "  item03", "  item04", "  item05",
				"  item06", "  item07", "  item08", "  item09", "  item10", "  item11", "> item12"), "  30 of 30")},
		{name: "short terminal shows fewer rows", cfg: Config{Header: []string{"HEAD"}, Items: newItems(30)},
			in: msgs(append([]any{size(80, 6)}, repeat(5, key(tea.KeyDown))...)...), cur: 5,
			view: []string{Hint, "  HEAD", "  item03", "  item04", "> item05", "  30 of 30"}},
		{name: "terminal grows", cfg: Config{Header: []string{"HEAD"}, Items: newItems(30)},
			in: msgs(size(80, 6), size(80, 40)), height: 15},
		{name: "very short terminal keeps one row", cfg: Config{Items: newItems(5)}, in: msgs(size(80, 1)), height: 3},
		{name: "long menu is twelve rows high", cfg: Config{Items: newItems(40)}, in: msgs("item1"), filter: "item1", height: 14},

		// Ends
		{name: "enter picks by original index", cfg: Config{Items: []string{"a", "b", "bb", "c"}},
			in: msgs("b", key(tea.KeyDown), key(tea.KeyEnter)), result: picked, index: 2, filter: "b", cur: 1},
		{name: "enter on an empty list does nothing", cfg: three, in: msgs("zzz", key(tea.KeyEnter)), filter: "zzz",
			view: []string{"zzz ", "", "", "", "  0 of 3"}},
		{name: "esc aborts", cfg: three, in: msgs("it", key(tea.KeyEscape)), result: aborted, filter: "it", view: []string{""}},
		{name: "ctrl-d on an empty filter aborts", cfg: three, in: msgs(ctrl('d')), result: aborted},
		{name: "ctrl-d on a filter deletes", cfg: three,
			in: msgs("abc", key(tea.KeyLeft), key(tea.KeyLeft), ctrl('d'), key(tea.KeyEnd), ctrl('d')), filter: "ac"},
		{name: "ctrl-c interrupts", cfg: three, in: msgs(ctrl('c')), result: interrupted, view: []string{""}},
		{name: "an interrupt from outside", cfg: three, in: msgs(interruptMsg{}), result: interrupted, view: []string{""}},
		{name: "an ended picker ignores keys", cfg: three, in: msgs(key(tea.KeyEscape), "x", key(tea.KeyEnter)), result: aborted},

		// Filter editing
		{name: "paste with line ends", cfg: Config{Items: []string{"alpha beta", "alpha", "beta"}},
			in: msgs(tea.PasteMsg{Content: "alpha\nbeta\n"}), filter: "alpha beta ", shown: []string{"alpha beta"}},
		{name: "other keys do nothing", cfg: three,
			in: msgs("it", key(tea.KeyTab), ctrl('v'), ctrl('b'), ctrl('f'), key(tea.KeyF1),
				tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift}, ctrl('z'), tea.KeyPressMsg{Code: 'b', Text: "b", Mod: tea.ModAlt}),
			filter: "it"},
		{name: "backspace", cfg: three, in: msgs("foo bar", key(tea.KeyBackspace)), filter: "foo ba"},
		{name: "ctrl-w", cfg: three, in: msgs("foo bar", ctrl('w')), filter: "foo "},
		{name: "home and delete", cfg: three, in: msgs("foo", key(tea.KeyHome), key(tea.KeyDelete)), filter: "oo"},
		{name: "ctrl-k", cfg: three, in: msgs("foo", key(tea.KeyHome), key(tea.KeyRight), ctrl('k')), filter: "f"},
		{name: "ctrl-a and ctrl-e", cfg: three, in: msgs("o", ctrl('a'), "z", ctrl('e'), "q"), filter: "zoq"},
		{name: "ctrl-u", cfg: three, in: msgs("foo", ctrl('u')), filter: ""},

		// Drawing
		{name: "title, header and columns",
			cfg:  Config{Title: "Pick one?", Header: []string{"ID   PROJECT"}, Items: []string{"a1   one", "b2   two"}},
			view: []string{"Pick one? " + Hint, "  ID   PROJECT", "> a1   one", "  b2   two", "  2 of 2"}},
		{name: "header stays when nothing matches",
			cfg: Config{Title: "Pick one?", Header: []string{"ID   PROJECT"}, Items: []string{"a1   one", "b2   two"}},
			in:  msgs("zzz"), filter: "zzz", view: []string{"Pick one? zzz ", "  ID   PROJECT", "", "", "  0 of 2"}},
		{name: "counter", cfg: Config{Items: []string{"a", "ab", "b"}}, in: msgs("a"), filter: "a",
			view: []string{"a ", "> a", "  ab", "", "  2 of 3"}},
		{name: "lines are cut at the width",
			cfg: Config{Title: "T?", Header: []string{"HEADERHEADERHEADER"}, Items: []string{"0123456789abcdef"}},
			in:  msgs(size(10, 20)), view: []string{"T? type wo", "  HEADERHE", "> 01234567", "  1 of 1"}},
		{name: "a resize redraws at the new width", cfg: Config{Items: []string{"0123456789abcdef"}},
			in: msgs(size(10, 20), size(14, 20)), view: []string{Hint[:14], "> 0123456789ab", "  1 of 1"}},
		{name: "a long filter is cut", cfg: Config{Title: "T?", Items: newItems(2)},
			in: msgs(size(10, 20), strings.Repeat("x", 30)), filter: strings.Repeat("x", 30), height: 4},
		{name: "wide runes count two cells", cfg: Config{Items: []string{"日本語の名前"}},
			in: msgs(size(8, 20)), view: []string{Hint[:8], "> 日本語", "  1 of 1"}},
		{name: "control characters are replaced",
			cfg:  Config{Header: []string{"a\x1b[2Jb"}, Items: []string{"a\x1b[31mb\nc"}},
			view: []string{Hint, "  a [2Jb", "> a [31mb c", "  1 of 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel(tc.cfg)
			for _, msg := range tc.in {
				m.Update(msg)
			}
			if m.result != tc.result {
				t.Errorf("result %v, want %v", m.result, tc.result)
			}
			if tc.result == picked && m.index != tc.index {
				t.Errorf("index %d, want %d", m.index, tc.index)
			}
			if m.in.Value() != tc.filter {
				t.Errorf("filter %q, want %q", m.in.Value(), tc.filter)
			}
			if m.result == open && m.cur != tc.cur {
				t.Errorf("cur %d, want %d", m.cur, tc.cur)
			}
			if tc.shown != nil && !reflect.DeepEqual(shownItems(m), tc.shown) {
				t.Errorf("shown %q, want %q", shownItems(m), tc.shown)
			}
			got := view(m)
			if tc.view != nil && !reflect.DeepEqual(got, tc.view) {
				t.Errorf("view:\n%q\nwant:\n%q", got, tc.view)
			}
			if tc.height != 0 && len(got) != tc.height {
				t.Errorf("height %d, want %d", len(got), tc.height)
			}
			for _, l := range got {
				if m.width > 0 && width(l) > m.width {
					t.Errorf("line %q is wider than %d", l, m.width)
				}
			}
		})
	}
}

func TestCursorIsDrawnInTheFilter(t *testing.T) {
	m := newModel(Config{Title: "T?", Items: newItems(2)})
	for _, msg := range msgs("ab", key(tea.KeyLeft)) {
		m.Update(msg)
	}
	if got := strings.Split(m.draw(), "\n")[0]; got != "T? a"+reverse+"b"+reset {
		t.Fatalf("line = %q", got)
	}
	m.Update(key(tea.KeyEnd))
	if got := strings.Split(m.draw(), "\n")[0]; got != "T? ab"+reverse+" "+reset {
		t.Fatalf("line = %q", got)
	}
}

func TestCollapsedLine(t *testing.T) {
	cfg := Config{Title: "Pick one?", Items: []string{"a", "b"}}
	if got := CollapsedLine(cfg, 1); got != "Pick one? b" {
		t.Fatalf("default line = %q", got)
	}
	cfg.Collapsed = func(i int) string { return fmt.Sprintf("Using %d", i) }
	if got := CollapsedLine(cfg, 1); got != "Using 1" {
		t.Fatalf("custom line = %q", got)
	}
	cfg.Collapsed = func(int) string { return "" }
	if got := CollapsedLine(cfg, 1); got != "" {
		t.Fatalf("suppressed line = %q", got)
	}
	cfg = Config{Title: "a\x1bb", Items: []string{"it\x1bem"}}
	if got := CollapsedLine(cfg, 0); got != "a b it em" {
		t.Fatalf("sanitized line = %q", got)
	}
}
