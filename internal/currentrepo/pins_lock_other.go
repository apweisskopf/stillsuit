//go:build !unix

package currentrepo

import "os"

// No file locks here. The write runs without the lock, as on a file system
// without working locks.
func lockPins(path string) (*os.File, error) { return nil, nil }
