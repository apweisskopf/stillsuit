//go:build !unix

package control

import "io/fs"

// ownerUID cannot tell the owner here, so every path is refused.
func ownerUID(info fs.FileInfo) (int, bool) { return 0, false }
