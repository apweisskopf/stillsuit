package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"stillsuit/internal/control"
)

// psTimeout is how long ps waits for each session.
const psTimeout = 2 * time.Second

// psRow is one running session with what it answered.
type psRow struct {
	Info control.Info
	// State is the text in place of the counts. Empty means the counts
	// are valid.
	State  string
	Counts map[string]*int
	// Defaults is the number of default grants per kind.
	Defaults map[string]int
}

// sessionRows asks all sessions for their counts in parallel. A session
// that is gone by now is left out. The order of infos is kept.
func (e *cmdEnv) sessionRows(ctx context.Context, infos []control.Info) []psRow {
	timeout := e.PSTimeout
	if timeout == 0 {
		timeout = psTimeout
	}
	client := *e.Client
	client.Timeout = timeout
	rows := make([]psRow, len(infos))
	gone := make([]bool, len(infos))
	var wg sync.WaitGroup
	for i, info := range infos {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows[i].Info = info
			res, err := client.CountsAll(ctx, info.Dir)
			rows[i].Counts = res.Counts
			rows[i].Defaults = res.Defaults
			switch {
			case err == nil:
			case errors.Is(err, control.ErrNotRunning):
				gone[i] = true
			case errors.Is(err, control.ErrOtherVersion):
				rows[i].State = "other version"
			case errors.Is(err, control.ErrStarting):
				rows[i].State = "starting"
			case errors.Is(err, control.ErrEnding):
				rows[i].State = "ending"
			case errors.Is(err, control.ErrNoControl):
				rows[i].State = "no control"
			default:
				// No answer in time, or an answer that cannot be used.
				rows[i].State = "no answer"
			}
		}()
	}
	wg.Wait()
	var out []psRow
	for i, r := range rows {
		if !gone[i] {
			out = append(out, r)
		}
	}
	return out
}

// psLines formats the rows of ps. The header is separate, a menu needs it
// apart from the numbered lines.
func (e *cmdEnv) psLines(rows []psRow) (string, []string) {
	table := [][]string{{"ID", "STARTED", "PROJECT", "AWS", "GITHUB", "GITLAB", "SSH", "DIRS"}}
	for _, r := range rows {
		cells := []string{
			r.Info.Record.ID,
			r.Info.Record.Started.Local().Format("2006-01-02 15:04"),
			e.tilde(r.Info.Record.Project),
		}
		if r.State != "" {
			cells = append(cells, r.State)
		} else {
			for _, k := range listKinds {
				cells = append(cells, countWithDefaults(r.Counts[k], r.Defaults[k]))
			}
		}
		table = append(table, cells)
	}
	// A state stands in place of the five counts. It must not widen the
	// AWS column, so the widths are made by hand.
	var widths [8]int
	for i, cells := range table {
		for j, c := range cells {
			if i > 0 && j >= 3 && len(cells) == 4 {
				continue
			}
			widths[j] = max(widths[j], utf8.RuneCountInString(c))
		}
	}
	var lines []string
	for _, cells := range table {
		var b strings.Builder
		for j, c := range cells {
			b.WriteString(c)
			if j < len(cells)-1 {
				b.WriteString(strings.Repeat(" ", widths[j]-utf8.RuneCountInString(c)+2))
			}
		}
		lines = append(lines, b.String())
	}
	return lines[0], lines[1:]
}

// countWithDefaults shows N+D when the kind has D default grants, so 0+1
// is a session with a default grant and no rule.
func countWithDefaults(n *int, d int) string {
	if d == 0 {
		return count(n)
	}
	rules := 0
	if n != nil {
		rules = *n
	}
	return strconv.Itoa(rules) + "+" + strconv.Itoa(d)
}

func count(n *int) string {
	if n == nil {
		return "-"
	}
	return strconv.Itoa(*n)
}

func (e *cmdEnv) runPS(ctx context.Context) error {
	infos, err := control.Sessions(e.Home)
	if err != nil {
		return err
	}
	var running []control.Info
	for _, i := range infos {
		if i.Running {
			running = append(running, i)
		}
	}
	rows := e.sessionRows(ctx, running)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(rows) == 0 {
		fmt.Fprintln(e.Stderr, "no running sessions")
		return nil
	}
	header, lines := e.psLines(rows)
	fmt.Fprintln(e.Stdout, header)
	for _, l := range lines {
		fmt.Fprintln(e.Stdout, l)
	}
	return nil
}
