//go:build unix

package control

import (
	"io/fs"
	"syscall"
)

// ownerUID returns the uid that owns the file.
func ownerUID(info fs.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
