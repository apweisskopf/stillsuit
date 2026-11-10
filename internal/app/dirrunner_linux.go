package app

import "stillsuit/internal/dirmount"

// newDirRunner returns the runner of the dir mount helper. On Linux the
// helper is this binary under `podman unshare`.
func newDirRunner() dirmount.Runner { return dirmount.Unshare{} }
