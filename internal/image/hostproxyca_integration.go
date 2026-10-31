//go:build integration

package image

import "stillsuit/internal/config"

// HostProxyCA reads proxy_ca_file from the default config file, the same
// setting a real run uses. It returns the path and the certificates, or
// empty values if the setting is not there. Integration tests in several
// packages use it, so their image builds work behind a TLS-inspecting
// upstream proxy.
func HostProxyCA() (string, []byte, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", nil, err
	}
	c, err := config.Load(config.Path(dir), false)
	if err != nil {
		return "", nil, err
	}
	if c.ProxyCAFile == "" {
		return "", nil, nil
	}
	pem, err := LoadProxyCA(c.ProxyCAFile)
	if err != nil {
		return "", nil, err
	}
	return c.ProxyCAFile, pem, nil
}
