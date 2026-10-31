//go:build !linux

package nfs

// is is always false outside Linux. On macOS podman machine reaches the
// home dir through the VM share, not as a subuid.
func is(path string) (bool, error) {
	return false, nil
}
