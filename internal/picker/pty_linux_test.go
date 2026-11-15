package picker

import (
	"os"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

// termiosGet is the ioctl that reads the terminal settings.
const termiosGet = unix.TCGETS

// termiosFd is the fd to read the terminal settings from. On Linux the master
// has settings of its own, so it is the slave.
func termiosFd(master, slave *os.File) int { return int(slave.Fd()) }

// openPty opens a pty pair.
func openPty(t *testing.T) (master, slave *os.File) {
	t.Helper()
	mfd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("no /dev/ptmx: %v", err)
	}
	master = os.NewFile(uintptr(mfd), "ptmx")
	if err := unix.IoctlSetPointerInt(mfd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(mfd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	sfd, err := unix.Open("/dev/pts/"+strconv.Itoa(n), unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("cannot open the pty slave: %v", err)
	}
	slave = os.NewFile(uintptr(sfd), "pts")
	t.Cleanup(func() { slave.Close(); master.Close() })
	return master, slave
}
