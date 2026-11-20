//go:build unix

package mcptoken

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// readFile reads the token file at path. It opens the file with
// O_NOFOLLOW, so a symlink fails the open and gives errSymlink.
func readFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, errSymlink
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}
