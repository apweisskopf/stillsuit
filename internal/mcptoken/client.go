package mcptoken

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"stillsuit/internal/proxyenv"
)

const (
	dialTimeout      = 15 * time.Second
	handshakeTimeout = 15 * time.Second
)

// HTTPConfig is the input to NewTransport and NewClient.
type HTTPConfig struct {
	// ProxyCAFile is the proxy_ca_file of the config. Its CA certificates
	// are trusted on top of Roots. Empty means none.
	ProxyCAFile string
	// Roots replaces the host system store. Tests set it to trust their
	// fake servers. nil means the system store.
	Roots *x509.CertPool
	// Proxy replaces the HTTPS_PROXY and NO_PROXY lookup of the host.
	// Tests set it. nil means the host env.
	Proxy func(*url.URL) (*url.URL, error)
	// Dial replaces the dialer. Tests set it. nil means a dialer with its
	// own timeout.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewTransport returns the transport for the MCP server and its
// authorization server. It uses HTTPS_PROXY and NO_PROXY of the host
// through proxyenv.SafeProxyFor. TLS is verified against the system store
// plus ProxyCAFile.
func NewTransport(c HTTPConfig) (*http.Transport, error) {
	roots, err := roots(c)
	if err != nil {
		return nil, err
	}
	raw := c.Proxy
	if raw == nil {
		raw = func(u *url.URL) (*url.URL, error) {
			return http.ProxyFromEnvironment(&http.Request{URL: u})
		}
	}
	proxyFor := proxyenv.SafeProxyFor(raw)
	dial := c.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: dialTimeout}).DialContext
	}
	return &http.Transport{
		Proxy: func(r *http.Request) (*url.URL, error) {
			return proxyFor(r.URL)
		},
		DialContext:           dial,
		TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   handshakeTimeout,
		ExpectContinueTimeout: time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   4,
	}, nil
}

// NewClient returns a client on NewTransport. It does not follow
// redirects, so a token or a secret in a request never goes to another
// place. It has no overall timeout, callers set one through the context.
func NewClient(c HTTPConfig) (*http.Client, error) {
	t, err := NewTransport(c)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: t,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func roots(c HTTPConfig) (*x509.CertPool, error) {
	pool := c.Roots
	if pool == nil {
		var err error
		pool, err = x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("mcp: system cert pool: %w", err)
		}
	}
	if c.ProxyCAFile != "" {
		pem, err := os.ReadFile(c.ProxyCAFile)
		if err != nil {
			return nil, fmt.Errorf("mcp: read proxy_ca_file: %w", err)
		}
		pool = pool.Clone()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("mcp: no certificates in %s", c.ProxyCAFile)
		}
	}
	return pool, nil
}
