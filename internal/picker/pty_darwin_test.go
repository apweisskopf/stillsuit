package picker

import (
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// termiosGet is the ioctl that reads the terminal settings.
const termiosGet = unix.TIOCGETA

// termiosFd is the fd to read the terminal settings from. It is the master.
// macOS revokes the slave when the child, its session leader, exits. Every
// ioctl on the slave fd fails then with ENOTTY. Master and slave share one
// set of terminal settings.
func termiosFd(master, slave *os.File) int { return int(master.Fd()) }

// openPty opens a pty pair.
func openPty(t *testing.T) (master, slave *os.File) {
	t.Helper()
	mfd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("no /dev/ptmx: %v", err)
	}
	master = os.NewFile(uintptr(mfd), "ptmx")
	if err := unix.IoctlSetInt(mfd, unix.TIOCPTYGRANT, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetInt(mfd, unix.TIOCPTYUNLK, 0); err != nil {
		t.Fatal(err)
	}
	var name [128]byte
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(mfd), uintptr(unix.TIOCPTYGNAME), uintptr(unsafe.Pointer(&name[0]))); e != 0 {
		t.Fatal(e)
	}
	sfd, err := unix.Open(unix.ByteSliceToString(name[:]), unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("cannot open the pty slave: %v", err)
	}
	slave = os.NewFile(uintptr(sfd), "pts")
	t.Cleanup(func() { slave.Close(); master.Close() })
	return master, slave
}
