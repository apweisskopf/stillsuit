// Package nfs tells whether a path is on NFS. Nested mounts on NFS need
// go+x on the dirs on their way, see docs/spec/container.md.
package nfs

// Is reports whether path is on NFS. It follows symlinks. It is false on
// every OS but Linux, where the check applies.
func Is(path string) (bool, error) {
	return is(path)
}
