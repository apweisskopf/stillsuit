//go:build integration

package image

import (
	"fmt"
	"os"
	"path/filepath"
)

// HostProxyCA reads the path of the proxy CA file from
// STILLSUIT_TEST_PROXY_CA_FILE, not from the config file, so the tests do
// not depend on the config of the developer. It returns the path and the
// certificates, or empty values if the var is unset or empty. The path
// must be absolute, because go test runs each package in its own dir.
// Integration tests in several packages use it, so their image builds
// work behind a TLS-inspecting upstream proxy.
func HostProxyCA() (string, []byte, error) {
	path := os.Getenv("STILLSUIT_TEST_PROXY_CA_FILE")
	if path == "" {
		return "", nil, nil
	}
	if !filepath.IsAbs(path) {
		return "", nil, fmt.Errorf("STILLSUIT_TEST_PROXY_CA_FILE %q must be an absolute path", path)
	}
	pem, err := LoadProxyCA(path)
	if err != nil {
		return "", nil, err
	}
	return path, pem, nil
}
