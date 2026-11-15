// Package picker is an inline menu with a live filter. It draws under the
// cursor on the given output, reads keys from the given input and returns the
// index of the chosen item. It imports no other stillsuit package.
//
// Terminal queries: importing bubbletea v2 sends no query, so stillsuit
// commands that show no picker never touch the terminal. While a picker runs,
// bubbletea writes a few queries at start (modes 2026 and 2027, keyboard
// enhancements). It does not wait for a reply to any of them, so a terminal
// that stays silent does not stall the picker. Late replies would leak into
// the shell after the picker closes. So when it closes, the picker sends one
// DA1 query and waits up to 1 s for its reply. Terminals reply in order, so
// the earlier replies are in by then. Keys typed in that window are dropped.
// The picker sets no color of its own through lipgloss and draws its few
// colors with plain escape codes.
package picker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/term"
)

var (
	// ErrAborted is returned after Esc, or Ctrl-D on an empty filter. The
	// command exits with 1.
	ErrAborted = errors.New("aborted")
	// ErrInterrupted is returned after Ctrl-C, a cancel of ctx while the
	// picker is open, SIGTERM or SIGHUP. The command exits with 130.
	ErrInterrupted = errors.New("interrupted")
)

// Run shows the picker on out, reads keys from in and returns the index of the
// chosen item. Both are normally os.Stdin and os.Stderr. The caller has
// checked that they are terminals.
//
// Run drops input that is pending on in before it opens. On every return,
// also on a cancel of ctx or a signal, the terminal is back in its state
// from before the call.
//
// After a pick, Run writes the collapsed line of cfg to out. After an abort or
// an interrupt the picker is cleared and nothing stays. The error is
// ErrAborted or ErrInterrupted. When ctx has ended before the picker opens,
// it is the error of ctx.
func Run(ctx context.Context, in, out *os.File, cfg Config) (int, error) {
	if len(cfg.Items) == 0 {
		return -1, errors.New("no items to pick from")
	}
	if err := ctx.Err(); err != nil {
		return -1, err
	}
	m := newModel(cfg)
	if err := run(ctx, in, out, m); err != nil {
		return -1, err
	}
	switch m.result {
	case picked:
		// The terminal is in line mode again, so the line end is a full one.
		if line := CollapsedLine(cfg, m.index); line != "" {
			fmt.Fprintln(out, line)
		}
		return m.index, nil
	case aborted:
		return -1, ErrAborted
	}
	return -1, ErrInterrupted
}

// run runs the program until the model ends and puts the terminal back.
func run(ctx context.Context, in, out *os.File, m *model) error {
	// The signal handler of bubbletea would skip the final clear. SIGINT
	// cancels ctx in the commands. They do not catch SIGTERM and SIGHUP, so
	// the picker does, or the terminal would stay in raw mode. Notify comes
	// before raw mode and Stop after the restore, so no signal finds the
	// terminal raw and uncaught. One that comes early waits in sigs.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)

	fd := int(in.Fd())
	tty := term.IsTerminal(fd)
	restore := func() {}
	if tty {
		// Raw mode first, so that no half typed line is left in the queue.
		// bubbletea sets raw mode again and restores to this state.
		old, err := term.MakeRaw(fd)
		if err != nil {
			return err
		}
		restore = func() { _ = term.Restore(fd, old) }
		defer restore()
		if err := flushInput(fd); err != nil {
			return err
		}
	}

	p := tea.NewProgram(m, tea.WithInput(in), tea.WithOutput(out), tea.WithoutSignalHandler())

	var hit atomic.Bool
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-sigs:
		case <-ctx.Done():
		case <-done:
			return
		}
		hit.Store(true)
		// Send waits until the program reads or ends, also for a signal
		// that came before the program started.
		p.Send(interruptMsg{})
	}()

	_, err := p.Run()
	if tty {
		// Still raw. Take in the late replies to the queries of bubbletea,
		// then drop what is left, so nothing reaches the shell.
		drainReplies(in, out, drainTimeout)
		if ferr := flushInput(fd); err == nil {
			err = ferr
		}
	}
	// The terminal goes back while the signals are still caught.
	restore()
	// Stop catching signals now. A later one takes the default action, with
	// the terminal already put back. A signal that came before Stop is
	// either seen by the goroutine or waits in sigs.
	signal.Stop(sigs)
	// An interrupt that came after the program ended, also during the
	// drain, still wins over a pick. After the end of the goroutine it is
	// either seen by the goroutine or waits in sigs. A cancel of ctx is
	// seen directly.
	close(done)
	<-stopped
	if err == nil && (hit.Load() || len(sigs) > 0 || ctx.Err() != nil) {
		err = ErrInterrupted
	}
	return err
}

// drainTimeout is how long Run waits for the DA1 reply when it closes.
const drainTimeout = time.Second

// CollapsedLine is the line that replaces the picker after the pick of item i.
// Fakes of Run use it to write the same line.
func CollapsedLine(cfg Config, i int) string {
	if cfg.Collapsed != nil {
		return cfg.Collapsed(i)
	}
	return Sanitize(cfg.Title) + " " + Sanitize(cfg.Items[i])
}
