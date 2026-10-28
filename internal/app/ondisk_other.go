//go:build !darwin

package app

// onDiskPath has no single call outside macOS. ok is always false, so the
// caller lists the dirs.
func onDiskPath(p string) (string, bool) {
	return "", false
}
