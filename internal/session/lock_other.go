//go:build !unix

package session

import "os"

// No file locks here, so Sweep does nothing.
const locksSupported = false

func lockDir(dir string) (*os.File, error) { return nil, nil }

func lockDirIfExists(dir string) (*os.File, error) { return nil, nil }
