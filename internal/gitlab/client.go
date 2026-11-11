package gitlab

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"stillsuit/internal/proxyenv"
)

const (
	// apiPrefix is the path of the REST API under the context root.
	apiPrefix = "/api/v4"
	// maxBody is the largest answer body the client reads.
	maxBody = 10 << 20
	// dialTimeout limits the TCP connect, inside callTimeout.
	dialTimeout = 15 * time.Second
)

// callTimeout limits one API call, from the dial to the end of the body.
// Tests replace it.
var callTimeout = 30 * time.Second

// client calls the REST API of one GitLab host with the host token. Every
// call goes to https://<host>:443/<root>/api/v4, or to
// https://<host>:443/api/v4 without a context root. The dial, TLS and the
// proxy lookup use the host name only. Redirects are not followed.
type client struct {
	host string
	// base is the GitLab URL, https://<host>/<root> or https://<host>.
	base string
	// prefix is the path of the REST API, /<root>/api/v4 or /api/v4.
	prefix string
	http   *http.Client

	mu    sync.Mutex
	token string
}

// clientOptions are the inputs of newClient.
type clientOptions struct {
	host string
	// root is the context root without a leading or trailing "/", empty
	// without one. It goes into URL paths only.
	root  string
	token string
	// extraCAFile is the proxy_ca_file. It adds to the system roots.
	extraCAFile string

	// Test hooks, see Config.
	dialOverride map[string]string
	proxy        func(*url.URL) (*url.URL, error)
	roots        *x509.CertPool
}

func newClient(o clientOptions) (*client, error) {
	if !validToken(o.token) {
		// Never put the token itself in the error.
		return nil, errors.New("gitlab: host token has invalid characters")
	}
	roots, err := hostRoots(o.roots, o.extraCAFile)
	if err != nil {
		return nil, err
	}
	rawProxy := o.proxy
	if rawProxy == nil {
		// HTTPS_PROXY and NO_PROXY. HTTP_PROXY applies to http URLs only,
		// and every URL here is https.
		rawProxy = func(u *url.URL) (*url.URL, error) {
			return http.ProxyFromEnvironment(&http.Request{URL: u})
		}
	}
	proxyFor := proxyenv.SafeProxyFor(rawProxy)
	// Resolve once, so a bad setting fails here and not on the first call.
	if _, err := proxyFor(&url.URL{Scheme: "https", Host: o.host + ":443"}); err != nil {
		return nil, fmt.Errorf("gitlab: %w", err)
	}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if a, ok := o.dialOverride[addr]; ok {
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
	root := ""
	if o.root != "" {
		root = "/" + o.root
	}
	return &client{
		host:   o.host,
		base:   "https://" + o.host + root,
		prefix: root + apiPrefix,
		token:  o.token,
		http: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// setToken replaces the host token, after a new read from glab.
func (c *client) setToken(tok string) {
	c.mu.Lock()
	c.token = tok
	c.mu.Unlock()
}

func (c *client) currentToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

// api returns the path of the API endpoint p, for example
// /<root>/api/v4/projects for /projects.
func (c *client) api(p string) string {
	return c.prefix + p
}

// reread is the one new read of the host token from glab that a call may
// do after a 401. One reread is shared by all calls of one change during
// the session, or of the revoke at exit, so glab runs at most once for
// each. The start has none: a 401 there fails the start with a hint.
type reread struct {
	// fn reads the host token again.
	fn func(ctx context.Context) (string, error)

	mu   sync.Mutex
	used bool
}

type rereadKey struct{}

// withReread returns ctx with r. Calls with this ctx read the host token
// again after a 401, at most once for all of them.
func withReread(ctx context.Context, r *reread) context.Context {
	return context.WithValue(ctx, rereadKey{}, r)
}

// take reports whether the reread is still unused and marks it used.
func (r *reread) take() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.used {
		return false
	}
	r.used = true
	return true
}

// call sends one request to path with the query q and returns the status
// and the body. path comes from api, so it holds the context root. A body
// in is sent as JSON. An answer whose status is not in want is a
// *statusError.
//
// When ctx carries an unused reread, a 401 reads the host token from glab
// again, keeps it for later calls and sends the request once more.
func (c *client) call(ctx context.Context, method, path string, q url.Values, in any, want ...int) ([]byte, error) {
	var body []byte
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("gitlab: %s %s: %w", method, path, err)
		}
		body = b
	}
	b, err := c.callOnce(ctx, method, path, q, body, want)
	r, _ := ctx.Value(rereadKey{}).(*reread)
	if !hasStatus(err, http.StatusUnauthorized) || r == nil || !r.take() {
		return b, err
	}
	// The host token may have expired during the session, for example an
	// OAuth token of glab. glab config get does not refresh it, but other
	// glab commands may have done so.
	tok, gerr := r.fn(ctx)
	if gerr != nil {
		return nil, fmt.Errorf("%w, and reading the host token again failed: %w", err, gerr)
	}
	c.setToken(tok)
	return c.callOnce(ctx, method, path, q, body, want)
}

// callOnce sends one request. body is JSON, nil for none.
func (c *client) callOnce(ctx context.Context, method, path string, q url.Values, in []byte, want []int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	u := url.URL{Scheme: "https", Host: c.host, Path: path, RawQuery: q.Encode()}
	var body io.Reader
	if in != nil {
		body = bytes.NewReader(in)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("gitlab: %s %s: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.currentToken())
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The url.Error holds the full URL with the query. Keep only the
		// cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("gitlab: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("gitlab: %s %s: read body: %w", method, path, err)
	}
	if len(b) > maxBody {
		return nil, fmt.Errorf("gitlab: %s %s: answer body larger than %d bytes", method, path, maxBody)
	}
	for _, w := range want {
		if resp.StatusCode == w {
			return b, nil
		}
	}
	return nil, &statusError{Method: method, Path: path, Status: resp.StatusCode, Message: gitlabMessage(b)}
}

// statusError is an answer with an unexpected status.
type statusError struct {
	Method  string
	Path    string
	Status  int
	Message string
}

func (e *statusError) Error() string {
	s := fmt.Sprintf("gitlab: %s %s: %d %s", e.Method, e.Path, e.Status, http.StatusText(e.Status))
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// hasStatus reports whether err is a statusError with this status.
func hasStatus(err error, status int) bool {
	var se *statusError
	return errors.As(err, &se) && se.Status == status
}

// isRedirect reports whether err is a statusError with a 3xx status.
func isRedirect(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.Status >= 300 && se.Status < 400
}

// gitlabMessage returns the message or error field of a GitLab error body,
// cut to one line of 200 bytes. A message that is not a string, for
// example a map of field errors, is shown as JSON.
func gitlabMessage(b []byte) string {
	var v struct {
		Message json.RawMessage `json:"message"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(b, &v) != nil {
		return ""
	}
	for _, raw := range []json.RawMessage{v.Message, v.Error} {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return clean(strings.TrimSpace(s))
		}
		return clean(string(raw))
	}
	return ""
}

// hostRoots returns the system roots, or base if set, plus the
// certificates in extraCAFile.
func hostRoots(base *x509.CertPool, extraCAFile string) (*x509.CertPool, error) {
	pool := base
	if pool == nil {
		var err error
		pool, err = x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("gitlab: system cert pool: %w", err)
		}
	}
	if extraCAFile != "" {
		pem, err := os.ReadFile(extraCAFile)
		if err != nil {
			return nil, fmt.Errorf("gitlab: read extra CA file: %w", err)
		}
		pool = pool.Clone()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("gitlab: no certificates in %s", extraCAFile)
		}
	}
	return pool, nil
}
