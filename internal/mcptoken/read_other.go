//go:build !unix

package mcptoken

import "os"

// readFile reads the token file at path. A symlink gives errSymlink. The
// check and the read are two steps, as this system has no O_NOFOLLOW.
func readFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, errSymlink
	}
	return os.ReadFile(path)
}
