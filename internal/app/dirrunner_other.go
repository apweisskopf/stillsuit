//go:build !linux && !darwin

package app

// setDirRunner sets nothing. This host has no dir mount helper, so add dir
// and remove dir fail and say that the helper is not built in.
func setDirRunner(*dirPlatform) {}
