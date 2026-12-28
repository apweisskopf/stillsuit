package ghproxy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"stillsuit/internal/ghproxy/rules"
)

// downloadHeaders are the only answer headers of a download host that
// reach the client.
var downloadHeaders = []string{"Content-Type", "Content-Length", "Content-Encoding", "Content-Disposition"}

// downloadError is a failed Actions download. Its text goes to the client
// and to the log. The signature in the redirect target is a credential, so
// host and msg must not hold more of the target than its host. cause can
// hold part of the URL when the download host echoes the request in a
// malformed answer.
type downloadError struct {
	host string
	msg  string
	// cause goes only to the log.
	cause string
}

func (e *downloadError) Error() string {
	return "stillsuit: GitHub proxy could not download from " + clean(e.host) + ": " + e.msg
}

// newDownloadTransport is for the download hosts. It dials like a tunnel:
// through the upstream proxy, or directly with the address check. A
// download host gets one connection per download.
func (p *Proxy) newDownloadTransport() *http.Transport {
	t := p.newTransport()
	t.Proxy = nil
	t.DisableKeepAlives = true
	t.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
		defer cancel()
		return p.dialTunnel(ctx, addr)
	}
	return t
}

// followDownload replaces the redirect of an Actions download with the
// answer of its target. The container cannot reach the target itself. Any
// other answer stays as it is. An error leaves res to the caller.
func (p *Proxy) followDownload(res *http.Response) error {
	in := res.Request
	if res.StatusCode != http.StatusFound || !rules.IsActionsDownload(in.Method, in.URL.EscapedPath()) {
		return nil
	}
	loc := res.Header.Get("Location")
	if loc == "" {
		return &downloadError{host: hostAPI, msg: "the redirect has no Location"}
	}
	u, err := url.Parse(loc)
	if err != nil {
		// The parse error holds the URL.
		return &downloadError{host: "unknown host", msg: "the redirect target is not a valid URL"}
	}
	if u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") || !isDNSName(u.Hostname()) {
		return &downloadError{host: u.Hostname(), msg: "the redirect target is not an https URL with a host name on port 443"}
	}

	// A fresh request, so no token and no client header can go along.
	req := (&http.Request{Method: http.MethodGet, URL: u, Header: http.Header{}}).WithContext(in.Context())
	// RoundTrip follows no redirect and adds no URL to its errors. But the
	// error for a malformed answer may quote bytes of it. If the host
	// echoes the request there, a part of the URL reaches the logged cause.
	down, err := p.download.RoundTrip(req)
	if err != nil {
		return &downloadError{host: u.Hostname(), msg: "the request failed", cause: err.Error()}
	}
	// A 101 is no download either.
	if down.StatusCode < 200 || (down.StatusCode >= 300 && down.StatusCode < 400) {
		down.Body.Close()
		return &downloadError{host: u.Hostname(), msg: "it answered with a second redirect or a status below 200"}
	}
	p.log.printf("ghproxy: download %s:443", clean(u.Hostname()))

	res.Body.Close()
	res.StatusCode, res.Body, res.Trailer = down.StatusCode, down.Body, nil
	res.Header = http.Header{}
	for _, k := range downloadHeaders {
		if v := down.Header.Values(k); len(v) > 0 {
			res.Header[k] = v
		}
	}
	return nil
}

// failDownload answers a failed download. It reports false for any other
// error.
func (p *Proxy) failDownload(w http.ResponseWriter, err error) bool {
	var de *downloadError
	if !errors.As(err, &de) {
		return false
	}
	cause := de.cause
	if cause == "" {
		cause = de.msg
	}
	p.log.printf("ghproxy: download-error %s: %s", clean(de.host), clean(cause))
	writeJSONError(w, http.StatusBadGateway, de.Error())
	return true
}

// isDNSName reports whether host is a name with a dot that is no IP
// address in any notation and not localhost. An upstream proxy resolves the
// host itself, so the check at the dial does not see such a target.
func isDNSName(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	i := strings.LastIndexByte(host, '.')
	if i < 1 || strings.Contains(host, ":") {
		return false
	}
	// The last label of an IPv4 address starts with a digit.
	last := host[i+1:]
	return last != "" && last[0] >= 'a' && last[0] <= 'z' && last != "localhost"
}
