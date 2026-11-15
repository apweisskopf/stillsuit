//go:build linux || darwin

package picker

import (
	"os"
	"regexp"
	"time"

	"golang.org/x/sys/unix"
)

// da1Reply matches the reply to a primary device attributes query.
var da1Reply = regexp.MustCompile(`\x1b\[\?[0-9;]*c`)

// drainReplies reads the late replies to the queries of bubbletea. It writes a
// DA1 query to out and reads from in until a DA1 reply is in or the timeout
// has passed. Terminals reply in order, so the replies to the earlier queries
// are in by then. The caller has put in into raw mode. It reports whether the
// DA1 reply came.
//
// It reads one byte at a time, so input after the reply stays unread.
func drainReplies(in, out *os.File, timeout time.Duration) bool {
	if _, err := out.WriteString("\x1b[c"); err != nil {
		return false
	}
	fd := int(in.Fd())
	if fd >= unix.FD_SETSIZE {
		return false
	}
	deadline := time.Now().Add(timeout)
	var got []byte
	buf := make([]byte, 1)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false
		}
		// select, not poll, as poll(2) on macOS does not support devices.
		var rset unix.FdSet
		rset.Set(fd)
		tv := unix.NsecToTimeval(remaining.Nanoseconds())
		n, err := unix.Select(fd+1, &rset, nil, nil, &tv)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return false
		}
		if n == 0 {
			continue
		}
		n, err = unix.Read(fd, buf)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return false
		}
		got = append(got, buf[0])
		if buf[0] == 'c' && da1Reply.Match(got) {
			return true
		}
	}
}
