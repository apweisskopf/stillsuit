package app

import "stillsuit/internal/dirmount"

// setDirRunner sets the runner of the dir mount helper. On Linux the helper
// is this binary under `podman unshare`.
func setDirRunner(p *dirPlatform) { p.runner = dirmount.Unshare{} }
