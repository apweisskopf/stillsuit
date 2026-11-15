//go:build !linux && !darwin

package picker

import (
	"os"
	"time"
)

// flushInput does nothing on systems stillsuit does not support.
func flushInput(fd int) error { return nil }

// drainReplies does nothing on systems stillsuit does not support.
func drainReplies(in, out *os.File, timeout time.Duration) bool { return true }
