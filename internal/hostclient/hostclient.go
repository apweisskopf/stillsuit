// Package hostclient holds the HTTP client rules of the API calls that
// stillsuit makes on the host, for GitLab and TFC: the upstream
// proxy, the CA roots, no redirects, a timeout per call and a body cap.
package hostclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"stillsuit/internal/proxyenv"
)

const (
	// MaxBody is the largest answer body Do reads.
	MaxBody = 10 << 20
	// dialTimeout limits the TCP connect, inside the call timeout.
	dialTimeout = 15 * time.Second
)

// Options are the inputs of New.
type Options struct {
	// Host is the API host name. New resolves its proxy once.
	Host string
	// ExtraCAFile is the proxy_ca_file. It adds to the system roots.
	ExtraCAFile string

	// Test hooks.
	//
	// DialOverride maps "<host>:443" to the address that is dialed
	// instead. The URL, SNI and the certificate check keep the host.
	DialOverride map[string]string
	// Proxy replaces the HTTPS_PROXY and NO_PROXY lookup.
	Proxy func(*url.URL) (*url.URL, error)
	// Roots replaces the system roots.
	Roots *x509.CertPool
}

// New returns a client that verifies TLS against the roots, honors the
// upstream proxy of the host and follows no redirect.
func New(o Options) (*http.Client, error) {
	roots, err := Roots(o.Roots, o.ExtraCAFile)
	if err != nil {
		return nil, err
	}
	rawProxy := o.Proxy
	if rawProxy == nil {
		// HTTPS_PROXY and NO_PROXY. HTTP_PROXY applies to http URLs only,
		// and every URL here is https.
		rawProxy = func(u *url.URL) (*url.URL, error) {
			return http.ProxyFromEnvironment(&http.Request{URL: u})
		}
	}
	proxyFor := proxyenv.SafeProxyFor(rawProxy)
	// Resolve once, so a bad setting fails here and not on the first call.
	if _, err := proxyFor(&url.URL{Scheme: "https", Host: o.Host + ":443"}); err != nil {
		return nil, err
	}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if a, ok := o.DialOverride[addr]; ok {
			addr = a
		}
		d := net.Dialer{Timeout: dialTimeout}
		return d.DialContext(ctx, network, addr)
	}
	tr := &http.Transport{
		Proxy: func(r *http.Request) (*url.URL, error) {
			return proxyFor(r.URL)
		},
		DialContext:       dial,
		TLSClientConfig:   &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: true,
		IdleConnTimeout:   90 * time.Second,
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// Do sends req and reads the whole answer within timeout, from the dial
// to the end of the body. A body larger than MaxBody is an error. A 3xx
// answer comes back as it is. Errors hold neither the URL nor the query.
func Do(c *http.Client, req *http.Request, timeout time.Duration) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(req.Context(), timeout)
	defer cancel()
	resp, err := c.Do(req.WithContext(ctx))
	if err != nil {
		// The url.Error holds the full URL with the query. Keep only the
		// cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return 0, nil, fmt.Errorf("read body: %w", err)
	}
	if len(b) > MaxBody {
		return 0, nil, fmt.Errorf("answer body larger than %d bytes", MaxBody)
	}
	return resp.StatusCode, b, nil
}

// Roots returns the system roots, or base if set, plus the certificates
// in extraCAFile.
func Roots(base *x509.CertPool, extraCAFile string) (*x509.CertPool, error) {
	pool := base
	if pool == nil {
		var err error
		pool, err = x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("system cert pool: %w", err)
		}
	}
	if extraCAFile != "" {
		pem, err := os.ReadFile(extraCAFile)
		if err != nil {
			return nil, fmt.Errorf("read extra CA file: %w", err)
		}
		pool = pool.Clone()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates in %s", extraCAFile)
		}
	}
	return pool, nil
}
