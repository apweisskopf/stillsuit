package picker

import "golang.org/x/sys/unix"

// flushInput drops the input that is pending on the terminal fd.
func flushInput(fd int) error {
	return unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH)
}
