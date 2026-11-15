package picker

import (
	"io"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// TestProgramDecodesRawKeys feeds raw terminal bytes to a real program, so the
// key decoding of bubbletea is checked together with the model.
func TestProgramDecodesRawKeys(t *testing.T) {
	items := append([]string{"apple", "banana", "blueberry", "cherry"}, newItems(26)...)
	for _, tc := range []struct {
		name   string
		raw    string
		result outcome
		index  int
		filter string
	}{
		{"type and enter", "b\r", picked, 1, "b"},
		{"backspace", "bx\x7f\r", picked, 1, "b"},
		{"down arrow", "\x1b[B\r", picked, 1, ""},
		{"page down", "\x1b[6~\r", picked, 12, ""},
		{"page down and up", "\x1b[6~\x1b[5~\r", picked, 0, ""},
		{"page up at top", "\x1b[5~\r", picked, 0, ""},
		{"ctrl-a", "ab\x01c\x03", interrupted, -1, "cab"},
		{"ctrl-w", "ab cd\x17\x03", interrupted, -1, "ab "},
		{"ctrl-u", "abc\x15\x03", interrupted, -1, ""},
		{"ctrl-k", "abc\x1b[D\x1b[D\x0b\x03", interrupted, -1, "a"},
		{"ctrl-d on empty filter", "\x04", aborted, -1, ""},
		{"ctrl-d on filter", "ab\x01\x04\x03", interrupted, -1, "b"},
		{"paste", "\x1b[200~x\ny\x1b[201~\x03", interrupted, -1, "x y"},
		{"esc", "\x1b", aborted, -1, ""},
		{"ctrl-c", "\x03", interrupted, -1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel(Config{Items: items})
			p := tea.NewProgram(m,
				tea.WithInput(strings.NewReader(tc.raw)),
				tea.WithOutput(io.Discard),
				tea.WithoutSignals(),
				tea.WithoutSignalHandler(),
				tea.WithWindowSize(80, 24))
			errc := make(chan error, 1)
			go func() { _, err := p.Run(); errc <- err }()
			select {
			case err := <-errc:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				p.Kill()
				t.Fatal("program did not end")
			}
			if m.result != tc.result || m.index != tc.index || m.in.Value() != tc.filter {
				t.Fatalf("result %v index %d filter %q, want %v %d %q",
					m.result, m.index, m.in.Value(), tc.result, tc.index, tc.filter)
			}
		})
	}
}
