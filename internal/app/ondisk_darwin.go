//go:build darwin

package app

import (
	"bytes"
	"strings"
	"syscall"
	"unsafe"
)

// maxPathLen is MAXPATHLEN on macOS, the buffer size F_GETPATH needs.
const maxPathLen = 1024

// onDiskPath asks the kernel for the on-disk spelling of p with fcntl
// F_GETPATH, in one call and without listing the parent dirs. O_EVTONLY
// opens p without asking for read access. O_DIRECTORY and O_NONBLOCK keep
// a FIFO or device from blocking the open. ok is false if that fails or
// if the result is not p in another case. Then the caller lists the dirs.
func onDiskPath(p string) (string, bool) {
	fd, err := syscall.Open(p, syscall.O_EVTONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", false
	}
	defer syscall.Close(fd)
	buf := make([]byte, maxPathLen)
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETPATH, uintptr(unsafe.Pointer(&buf[0])))
	if errno != 0 {
		return "", false
	}
	if i := bytes.IndexByte(buf, 0); i >= 0 {
		buf = buf[:i]
	}
	got := string(buf)
	if !strings.EqualFold(got, p) {
		return "", false
	}
	return got, true
}
