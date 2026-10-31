//go:build linux

package nfs

import (
	"fmt"
	"syscall"
)

// superMagic is NFS_SUPER_MAGIC from linux/magic.h. NFSv3 and v4 report it.
const superMagic = 0x6969

func is(path string) (bool, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return false, fmt.Errorf("statfs %s: %w", path, err)
	}
	return st.Type == superMagic, nil
}
