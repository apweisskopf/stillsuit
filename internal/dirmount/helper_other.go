//go:build !linux

package dirmount

// serve fails outside Linux. On macOS the helper runs as a Linux build in
// the podman machine.
func serve(req Request) Result {
	return Result{Err: "the dir mount helper runs only on Linux"}
}
