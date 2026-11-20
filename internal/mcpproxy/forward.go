package mcpproxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"

	"stillsuit/internal/mcptoken"
)

// forward sends one request to the server with the access token and
// streams the answer back. It does not use httputil.ReverseProxy, which
// passes 1xx answers with their headers and adds headers back after
// the rewrite.
func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, s *upstream) {
	method := r.Method
	tok, err := s.Source.Token(r.Context())
	if err != nil {
		p.tokenFail(w, method, s.Name, err)
		return
	}

	body := r.Body
	if r.ContentLength == 0 && len(r.TransferEncoding) == 0 {
		body = http.NoBody
	}
	out, err := http.NewRequestWithContext(r.Context(), method, s.target.String(), body)
	if err != nil {
		p.log.printf("mcp: deny %s %s bad-request", method, s.Name)
		fail(w, http.StatusBadGateway, "could not build the request to "+s.Name)
		return
	}
	out.ContentLength = r.ContentLength
	if body == http.NoBody {
		out.ContentLength = 0
	}
	out.Header = requestHeader(r.Header)
	out.Header.Set("Authorization", "Bearer "+tok)
	out.Host = s.target.Host

	// The request body may still stream while the answer comes.
	http.NewResponseController(w).EnableFullDuplex()

	res, err := p.transport.RoundTrip(out)
	if err != nil {
		reason, text := classify(r.Context(), err, s.Name)
		p.log.printf("mcp: deny %s %s %s", method, s.Name, reason)
		fail(w, http.StatusBadGateway, text)
		return
	}
	defer res.Body.Close()

	switch {
	case res.StatusCode == http.StatusUnauthorized:
		// Never pass a 401 on. Claude Code would start its own OAuth flow.
		s.Source.Reject(tok)
		p.log.printf("mcp: deny %s %s upstream-401", method, s.Name)
		fail(w, http.StatusBadGateway, "the MCP server "+s.Name+" rejected the access token. The next request reads the token file again and refreshes the token")
		return
	case res.StatusCode >= 300 && res.StatusCode < 400:
		// Never follow and never pass on a redirect. The token and the key
		// go nowhere but the configured server.
		s.Source.Accept(tok)
		p.log.printf("mcp: deny %s %s upstream-%d", method, s.Name, res.StatusCode)
		fail(w, http.StatusBadGateway, "the MCP server "+s.Name+" answered with a redirect ("+strconv.Itoa(res.StatusCode)+"), the proxy does not follow it")
		return
	case res.StatusCode < 200:
		// Only a 101 gets here. The proxy never asks for an upgrade.
		s.Source.Accept(tok)
		p.log.printf("mcp: deny %s %s upstream-%d", method, s.Name, res.StatusCode)
		fail(w, http.StatusBadGateway, "the MCP server "+s.Name+" switched protocols")
		return
	}
	s.Source.Accept(tok)
	p.log.printf("mcp: allow %s %s %d", method, s.Name, res.StatusCode)

	copyResponseHeader(w.Header(), res.Header)
	w.WriteHeader(res.StatusCode)
	// Send the headers now. A stream may wait long for its first event.
	http.NewResponseController(w).Flush()
	if err := copyFlush(w, res.Body); err != nil {
		// The status is out. Abort the connection so the client sees a
		// broken stream, not a short one.
		panic(http.ErrAbortHandler)
	}
}

// tokenFail answers a request that got no access token.
func (p *Proxy) tokenFail(w http.ResponseWriter, method, name string, err error) {
	var reason, text string
	var re *mcptoken.RefreshError
	switch {
	case errors.Is(err, mcptoken.ErrLoggedOut):
		reason = "logged-out"
		text = "the MCP server " + name + " is logged out in this session. Run `stillsuit login mcp " + name + "` on the host"
	case errors.As(err, &re):
		reason = "refresh-" + re.Reason
		text = "refreshing the access token of " + name + " failed (" + re.Reason + "). The next request tries again"
	case errors.Is(err, mcptoken.ErrLockTimeout):
		reason = "lock-timeout"
		text = "timed out waiting for the token file lock of " + name
	case errors.Is(err, context.Canceled):
		reason = "canceled"
		text = "the request was canceled"
	default:
		// The error text names files. Keep it out of the answer.
		reason = "token-error"
		text = "could not get the access token of " + name
	}
	p.log.printf("mcp: deny %s %s %s", method, name, reason)
	fail(w, http.StatusBadGateway, text)
}

// classify gives the log reason and the answer text of a failed upstream
// request. Neither holds the error text, which may quote the url.
func classify(ctx context.Context, err error, name string) (string, string) {
	var cv *tls.CertificateVerificationError
	var ua x509.UnknownAuthorityError
	var hn x509.HostnameError
	var ci x509.CertificateInvalidError
	var ra tls.RecordHeaderError
	var ae tls.AlertError
	switch {
	case ctx.Err() != nil:
		return "canceled", "the request was canceled"
	case errors.As(err, &cv), errors.As(err, &ua), errors.As(err, &hn), errors.As(err, &ci),
		errors.As(err, &ra), errors.As(err, &ae):
		return "upstream-tls", "TLS to the MCP server " + name + " failed"
	}
	var ne interface{ Timeout() bool }
	if errors.As(err, &ne) && ne.Timeout() {
		return "upstream-timeout", "the MCP server " + name + " did not answer in time"
	}
	return "upstream-network", "could not reach the MCP server " + name
}

// hopByHop are the hop-by-hop headers of RFC 9110 and the old ones that
// some clients still send.
var hopByHop = []string{
	"Connection", "Keep-Alive", "Proxy-Connection", "Te", "Trailer",
	"Transfer-Encoding", "Upgrade",
}

// dropRequestHeader reports whether a client header must not reach the
// server. k is in canonical form.
func dropRequestHeader(k string) bool {
	switch k {
	case "Authorization", "Cookie", "Forwarded", textproto.CanonicalMIMEHeaderKey(KeyHeader):
		return true
	}
	return strings.HasPrefix(k, "X-Forwarded-") || strings.HasPrefix(k, "Proxy-")
}

// dropResponseHeader reports whether a server header must not reach the
// container. Claude Code starts its own OAuth flow on an auth challenge.
func dropResponseHeader(k string) bool {
	return k == "Www-Authenticate" || k == "Set-Cookie" || strings.HasPrefix(k, "Proxy-")
}

// connectionTokens are the header names listed in Connection. They are
// hop-by-hop too.
func connectionTokens(h http.Header) map[string]bool {
	m := map[string]bool{}
	for _, v := range h.Values("Connection") {
		for _, f := range strings.Split(v, ",") {
			if f = strings.TrimSpace(f); f != "" {
				m[textproto.CanonicalMIMEHeaderKey(f)] = true
			}
		}
	}
	for _, k := range hopByHop {
		m[k] = true
	}
	return m
}

// requestHeader returns the client headers that pass to the server.
func requestHeader(in http.Header) http.Header {
	hop := connectionTokens(in)
	out := http.Header{}
	for k, v := range in {
		if hop[k] || dropRequestHeader(k) {
			continue
		}
		out[k] = append([]string(nil), v...)
	}
	if _, ok := out["User-Agent"]; !ok {
		// Do not send the Go default.
		out["User-Agent"] = []string{""}
	}
	return out
}

// copyResponseHeader copies the server headers that pass to the
// container.
func copyResponseHeader(dst, src http.Header) {
	hop := connectionTokens(src)
	for k, v := range src {
		if hop[k] || dropResponseHeader(k) {
			continue
		}
		dst[k] = append([]string(nil), v...)
	}
}

// copyFlush copies the body and flushes each write at once, so server
// sent events arrive as they come.
func copyFlush(w http.ResponseWriter, body io.Reader) error {
	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if ferr := rc.Flush(); ferr != nil {
				return fmt.Errorf("flush: %w", ferr)
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
