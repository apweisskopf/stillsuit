//go:build linux || darwin

package picker

import (
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/term"
)

func pipe(t *testing.T) (r, w *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return r, w
}

func TestDrainRepliesWaitsForTheDA1Reply(t *testing.T) {
	inR, inW := pipe(t)
	outR, outW := pipe(t)
	go func() {
		inW.WriteString("\x1b[?2026;2$y\x1b[?6")
		time.Sleep(50 * time.Millisecond)
		inW.WriteString("2;4c")
	}()
	if !drainReplies(inR, outW, 5*time.Second) {
		t.Fatal("no reply seen")
	}
	outW.Close()
	if got, _ := io.ReadAll(outR); string(got) != "\x1b[c" {
		t.Fatalf("written = %q", got)
	}
}

func TestDrainRepliesGivesUpAfterTheTimeout(t *testing.T) {
	inR, _ := pipe(t)
	_, outW := pipe(t)
	start := time.Now()
	if drainReplies(inR, outW, 100*time.Millisecond) {
		t.Fatal("reply reported")
	}
	if d := time.Since(start); d < 90*time.Millisecond || d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestDrainRepliesLeavesLaterBytesUnread(t *testing.T) {
	inR, inW := pipe(t)
	_, outW := pipe(t)
	inW.WriteString("x\x1b[?1;2cabc")
	if !drainReplies(inR, outW, time.Second) {
		t.Fatal("no reply seen")
	}
	buf := make([]byte, 3)
	if _, err := io.ReadFull(inR, buf); err != nil || string(buf) != "abc" {
		t.Fatalf("rest = %q, %v", buf, err)
	}
}

// A tty is what Run drains in real use. On macOS, poll(2) fails on one.
func TestDrainRepliesOnAPty(t *testing.T) {
	master, slave := openPty(t)
	old, err := term.MakeRaw(int(slave.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer term.Restore(int(slave.Fd()), old)
	go func() {
		time.Sleep(50 * time.Millisecond)
		master.WriteString("\x1b[?2026;2$y\x1b[?62;4cabc")
	}()
	if !drainReplies(slave, slave, 5*time.Second) {
		t.Fatal("no reply seen")
	}
	buf := make([]byte, 3)
	if _, err := io.ReadFull(slave, buf); err != nil || string(buf) != "abc" {
		t.Fatalf("rest = %q, %v", buf, err)
	}
	// The query went out to the master side.
	q := make([]byte, 3)
	if _, err := io.ReadFull(master, q); err != nil || string(q) != "\x1b[c" {
		t.Fatalf("query = %q, %v", q, err)
	}
}
