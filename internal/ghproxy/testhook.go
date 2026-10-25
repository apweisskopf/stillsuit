package ghproxy

import (
	"crypto/x509"
	"net/url"
)

// UseTestUpstream points c at a fake GitHub, for tests in other packages.
// Requests for github.com:443, api.github.com:443 and
// uploads.github.com:443 are dialed to addr.
// Upstream TLS trusts only roots. HTTPS_PROXY and NO_PROXY are ignored.
//
// Production code must not call it. It is a function and not a Config
// field on purpose, so no config file or env var can reach it.
func UseTestUpstream(c *Config, addr string, roots *x509.CertPool) {
	c.dialOverride = map[string]string{
		hostGit + ":443":     addr,
		hostAPI + ":443":     addr,
		hostUploads + ":443": addr,
	}
	c.roots = roots
	c.proxy = func(*url.URL) (*url.URL, error) { return nil, nil }
}
