//go:build !linux

package app

import "stillsuit/internal/dirmount"

// newDirRunner returns no runner. On macOS the helper runs in the podman
// machine, from a Linux build embedded in the binary. Until that runner
// exists, add dir and remove dir fail and say that the helper is not built
// in.
func newDirRunner() dirmount.Runner { return nil }
