//go:build linux || darwin

package picker

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// These tests run the real picker in a child process on a pseudo terminal.
// The child is this test binary, started in helper mode. It has the pty as
// its controlling terminal.

const (
	helperEnv = "STILLSUIT_PICKER_PTY_HELPER"
	// ptyTimeout bounds every wait, so a test never hangs.
	ptyTimeout = 10 * time.Second
	// doneMarker is the last output of the helper.
	doneMarker = "<pty-done>"
)

// TestPtyHelperProcess is the child of the pty tests. Without the env var it
// does nothing. The result goes to fd 3, as the terminal is busy.
func TestPtyHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) == "" {
		t.Skip("helper of the pty tests")
	}
	res := os.NewFile(3, "result")
	items := []string{"alpha", "beta", "gamma"}
	for i := range 17 {
		items = append(items, fmt.Sprintf("item-%d", i))
	}
	n, err := Run(t.Context(), os.Stdin, os.Stderr, Config{Title: "Pick one.", Items: items})
	switch err {
	case nil:
		fmt.Fprintf(res, "picked %d\n", n)
	case ErrAborted:
		fmt.Fprintln(res, "aborted")
	case ErrInterrupted:
		fmt.Fprintln(res, "interrupted")
	default:
		fmt.Fprintf(res, "error %v\n", err)
	}
	res.Close()
	// The last act, so the parent knows the terminal output is complete.
	fmt.Fprint(os.Stderr, doneMarker)
	os.Exit(0)
}

// ptyRun is a helper child on a pty.
type ptyRun struct {
	t      *testing.T
	master *os.File
	slave  *os.File
	cmd    *exec.Cmd
	res    *os.File
	before *unix.Termios

	mu  sync.Mutex
	out bytes.Buffer
}

// startPty opens a pty of 24x80, writes pre to it, then starts the helper.
func startPty(t *testing.T, pre string) *ptyRun {
	t.Helper()
	master, slave := openPty(t)
	p := &ptyRun{t: t, master: master, slave: slave}
	if err := unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: 80}); err != nil {
		t.Fatal(err)
	}
	before, err := unix.IoctlGetTermios(termiosFd(master, slave), termiosGet)
	if err != nil {
		t.Fatal(err)
	}
	p.before = before
	go p.pump()
	if pre != "" {
		p.send(pre)
	}
	rr, rw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	p.res = rr
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p.cmd = exec.Command(exe, "-test.run=^TestPtyHelperProcess$")
	p.cmd.Env = append(os.Environ(), helperEnv+"=1")
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = slave, slave, slave
	p.cmd.ExtraFiles = []*os.File{rw}
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	rw.Close()
	t.Cleanup(func() {
		p.cmd.Process.Kill()
		p.cmd.Wait()
		rr.Close()
	})
	return p
}

// pump copies the output of the child and answers its DA1 queries, so the
// picker does not wait for a reply when it closes.
func (p *ptyRun) pump() {
	buf := make([]byte, 4096)
	answered := 0
	for {
		n, err := p.master.Read(buf)
		if n > 0 {
			p.mu.Lock()
			p.out.Write(buf[:n])
			queries := strings.Count(p.out.String(), "\x1b[c")
			p.mu.Unlock()
			for ; answered < queries; answered++ {
				p.master.WriteString("\x1b[?62;c")
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *ptyRun) send(s string) {
	p.t.Helper()
	if _, err := p.master.WriteString(s); err != nil {
		p.t.Fatal(err)
	}
}

func (p *ptyRun) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out.String()
}

// waitFor waits until the output has s.
func (p *ptyRun) waitFor(s string) {
	p.t.Helper()
	deadline := time.Now().Add(ptyTimeout)
	for time.Now().Before(deadline) {
		if strings.Contains(p.output(), s) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.t.Fatalf("timeout waiting for %q, output %q", s, p.output())
}

// finish waits for the child to end and returns what it reported. It checks
// that the terminal is back as before and the cursor is visible.
func (p *ptyRun) finish() string {
	p.t.Helper()
	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			p.t.Fatalf("child: %v, output %q", err, p.output())
		}
	case <-time.After(ptyTimeout):
		p.cmd.Process.Kill()
		p.t.Fatalf("child did not end, output %q", p.output())
	}
	var lines []string
	sc := bufio.NewScanner(p.res)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	// The marker shows that the pump has taken in all the output.
	p.waitFor(doneMarker)
	after, err := unix.IoctlGetTermios(termiosFd(p.master, p.slave), termiosGet)
	if err != nil {
		p.t.Fatal(err)
	}
	if *after != *p.before {
		p.t.Errorf("terminal not put back:\nbefore %+v\nafter  %+v", *p.before, *after)
	}
	out := p.output()
	if strings.LastIndex(out, "\x1b[?25h") < strings.LastIndex(out, "\x1b[?25l") {
		p.t.Errorf("cursor left hidden: %q", out)
	}
	return strings.Join(lines, "|")
}

func TestPtyPick(t *testing.T) {
	p := startPty(t, "")
	p.waitFor("of 20")
	p.send("\x1b[B\r")
	if got := p.finish(); got != "picked 1" {
		t.Errorf("child reported %q", got)
	}
	// The picker is replaced by the collapsed line.
	if !strings.Contains(p.output(), "Pick one. beta") {
		t.Errorf("no collapsed line: %q", p.output())
	}
}

// ansiCSI also matches the private forms, such as the keyboard mode resets.
var ansiCSI = regexp.MustCompile("\x1b\\[[0-9;?$<>=]*[a-zA-Z]")

func TestPtyEsc(t *testing.T) {
	p := startPty(t, "")
	p.waitFor("of 20")
	p.send("\x1b")
	if got := p.finish(); got != "aborted" {
		t.Errorf("child reported %q", got)
	}
	// After the last counter come a cursor move up, an erase down and
	// nothing of the picker.
	out := p.output()
	rest := out[strings.LastIndex(out, "of 20")+len("of 20"):]
	if !strings.Contains(rest, "A\x1b[J") {
		t.Errorf("no cursor up and erase after the picker: %q", rest)
	}
	rest = strings.ReplaceAll(ansiCSI.ReplaceAllString(rest, ""), doneMarker, "")
	for _, s := range []string{"alpha", "Pick one", "> "} {
		if strings.Contains(rest, s) {
			t.Errorf("picker not cleared, %q left in %q", s, rest)
		}
	}
}

func TestPtyInputBeforeThePickerIsDropped(t *testing.T) {
	// A typed filter and an Enter before the picker opens must not pick.
	p := startPty(t, "beta\r")
	p.waitFor("of 20")
	p.send("\x1b[B\x1b[B\r")
	if got := p.finish(); got != "picked 2" {
		t.Errorf("child reported %q", got)
	}
}

func TestPtySigterm(t *testing.T) {
	p := startPty(t, "")
	p.waitFor("of 20")
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if got := p.finish(); got != "interrupted" {
		t.Errorf("child reported %q", got)
	}
	// Nothing of the picker and no line end after the last draw.
	out := p.output()
	rest := out[strings.LastIndex(out, "of 20")+len("of 20"):]
	if !strings.Contains(rest, "A\x1b[J") {
		t.Errorf("no cursor up and erase after the picker: %q", rest)
	}
	rest = strings.ReplaceAll(ansiCSI.ReplaceAllString(rest, ""), doneMarker, "")
	if strings.Trim(rest, "\r") != "" || strings.Contains(rest, "\n") {
		t.Errorf("text left after the picker: %q", rest)
	}
}
