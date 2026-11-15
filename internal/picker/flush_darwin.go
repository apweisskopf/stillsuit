package picker

import "golang.org/x/sys/unix"

// fread is the FREAD flag of TIOCFLUSH, which selects the input queue.
const fread = 1

// flushInput drops the input that is pending on the terminal fd.
func flushInput(fd int) error {
	return unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, fread)
}
