package ghproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"stillsuit/internal/ghproxy/rules"
)

// intercept terminates TLS for github.com, api.github.com or
// uploads.github.com and serves HTTP/1.1 on the inner connection.
func (p *Proxy) intercept(w http.ResponseWriter, host string) {
	leaf, err := p.cfg.CA.IssueLeaf(host)
	if err != nil {
		p.log.printf("ghproxy: error CONNECT %s:443 leaf: %v", host, err)
		http.Error(w, "stillsuit: GitHub proxy could not issue a certificate", http.StatusInternalServerError)
		return
	}
	if !p.begin() {
		http.Error(w, "stillsuit: GitHub proxy is shutting down", http.StatusServiceUnavailable)
		return
	}
	defer p.wg.Done()
	conn, err := hijack(w)
	if err != nil {
		return
	}
	defer conn.Close()

	tc := tls.Server(conn, &tls.Config{
		Certificates: []tls.Certificate{*leaf},
		// HTTP/1.1 only. No h2.
		NextProtos: []string{"http/1.1"},
		MinVersion: tls.VersionTLS12,
	})
	ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
	err = tc.HandshakeContext(ctx)
	cancel()
	if err != nil {
		p.log.printf("ghproxy: tls-error %s: %s", host, clean(err.Error()))
		return
	}
	if sni := tc.ConnectionState().ServerName; sni != "" && !strings.EqualFold(sni, host) {
		p.log.printf("ghproxy: deny CONNECT %s SNI %s rule=sni", host, clean(sni))
		return
	}

	ln := newOneConnListener(tc)
	srv := &http.Server{
		Handler:           p.recovered(host, func(w http.ResponseWriter, r *http.Request) { p.serveGitHub(w, r, host) }),
		ReadHeaderTimeout: headerTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		// A non-nil empty map turns off HTTP/2.
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){},
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateClosed || s == http.StateHijacked {
				ln.Close()
			}
		},
		ErrorLog: log.New(p.log, "ghproxy: ", 0),
	}
	srv.Serve(ln)
}

// serveGitHub handles one request inside an intercepted tunnel. host is the
// CONNECT host. Requests always go there, never to the inner Host header.
func (p *Proxy) serveGitHub(w http.ResponseWriter, r *http.Request, host string) {
	path := r.URL.EscapedPath()
	deny := func(rule, extra, reason string) {
		p.log.printf("ghproxy: deny %s %s %s rule=%s%s", clean(r.Method), host, clean(path), rule, extra)
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if host == hostGit {
			// Every request on github.com is git smart HTTP. git shows
			// a 403 body only when it is text/plain.
			h.Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintln(w, reason)
			return
		}
		writeJSONError(w, http.StatusForbidden, reason)
	}
	// denyProject answers a query denied for a project field. gh fails
	// the whole command on any other 403, but ignores a project error
	// whose text contains "Resource not accessible by". That text holds
	// the raw response body. The data stays denied.
	denyProject := func(rule, extra, reason string) {
		deny(rule, extra, reason+", Resource not accessible by proxy rules")
	}

	if r.URL.IsAbs() || r.URL.Host != "" || r.URL.Opaque != "" || !strings.HasPrefix(r.RequestURI, "/") {
		deny("request-target", "", "stillsuit: denied by GitHub proxy: the request target must be a path")
		return
	}
	if !sameHost(r.Host, host) {
		deny("host", "", "stillsuit: denied by GitHub proxy: Host header "+clean(r.Host)+" does not match CONNECT host "+host)
		return
	}
	if len(r.Header.Values("Upgrade")) > 0 {
		deny("upgrade", "", "stillsuit: denied by GitHub proxy: protocol upgrades are not allowed")
		return
	}
	// A server that honors these would run another method than the rules
	// checked. Names are compared in lower case with "_" as "-", because
	// some servers treat both the same.
	for k := range r.Header {
		if isMethodOverride(k) {
			deny("method-override", "", "stillsuit: denied by GitHub proxy: method override headers are not allowed")
			return
		}
	}

	req := rules.Request{Method: r.Method, Host: host, Path: path, Query: r.URL.RawQuery,
		ContentType: r.Header.Values("Content-Type"), ContentEncoding: r.Header.Values("Content-Encoding"),
		// A chunked body has ContentLength -1.
		HasBody: r.ContentLength != 0 || len(r.TransferEncoding) > 0}
	var body []byte
	if host == hostAPI && r.Method == http.MethodPost && path == "/graphql" {
		// Read one byte more than the limit, so rules.Decide sees a body
		// that is too large and denies it.
		b, err := io.ReadAll(io.LimitReader(r.Body, maxGraphQLBody+1))
		if err != nil {
			deny("graphql", "", "stillsuit: denied by GitHub proxy: could not read the GraphQL body")
			return
		}
		body = b
		req.Body = b
	}

	// One state of the rules for the whole request. A change during the
	// request does not touch it.
	d, pushPrefix := p.decide(r, &req, p.rules.load().cfg)
	if d.NoToken {
		p.log.printf("ghproxy: allow %s %s %s rule=%s%s", clean(r.Method), host, clean(path), d.Rule, decisionFields(d))
		p.noTokenForwarder(host, func(status int) {
			deny(d.Rule, decisionFields(d)+" status="+strconv.Itoa(status), d.Reason+", and GitHub refused it without a token")
		}).ServeHTTP(w, r)
		return
	}
	if !d.Allow {
		reason := d.Reason
		if reason == "" {
			reason = "stillsuit: denied by GitHub proxy: no rule allows " + clean(r.Method) + " " + clean(path)
		}
		if d.Project {
			denyProject(d.Rule, decisionFields(d), reason)
			return
		}
		deny(d.Rule, decisionFields(d), reason)
		return
	}
	if body != nil {
		// Forward exactly the bytes the rules saw.
		r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		r.Body, _ = r.GetBody()
		r.ContentLength = int64(len(body))
		r.TransferEncoding = nil
		r.Header.Del("Transfer-Encoding")
	}
	if pushPrefix != nil {
		// The checked commands, then the rest of the body as it comes.
		// The pack is streamed, never buffered. The length is unchanged.
		r.Body = &prefixBody{Reader: io.MultiReader(bytes.NewReader(pushPrefix), r.Body), Closer: r.Body}
	}
	p.log.printf("ghproxy: allow %s %s %s rule=%s%s", clean(r.Method), host, clean(path), d.Rule, decisionFields(d))
	p.forward[host].ServeHTTP(w, r)
}

// writeJSONError answers with an error on api.github.com or
// uploads.github.com.
func writeJSONError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	// The GitHub error format, which gh and other clients parse.
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(map[string]string{"message": msg})
}

// decide runs rules.Decide with rc and gets what it asks for: the repo behind a
// node for a GraphQL mutation, the repos behind the node ids of a query,
// or the commands of a git push. It returns the final decision and, for
// a push, the bytes it read from the body. Anything still pending after
// that is denied.
func (p *Proxy) decide(r *http.Request, req *rules.Request, rc rules.Config) (rules.Decision, []byte) {
	var pushPrefix []byte
	for {
		d := rules.Decide(*req, rc)
		switch {
		case d.Pending == rules.Done:
			return d, pushPrefix
		case d.Pending == rules.NeedLookup && req.Nodes == nil && d.Lookup != nil && len(d.Lookup.IDs) > 0:
			req.Nodes = p.lookupNodes(r.Context(), d.Lookup.IDs)
		case d.Pending == rules.NeedLookup && req.Node == nil && d.Lookup != nil && len(d.Lookup.IDs) == 0 && len(d.Lookup.Types) > 0:
			req.Node = p.lookupNode(r.Context(), d.Lookup)
		case d.Pending == rules.NeedPush && req.Push == nil:
			pushPrefix, req.Push = rules.ReadPush(r.Body)
		default:
			// Decide asked for something it already has. Deny.
			d.Allow, d.Pending = false, rules.Done
			return d, nil
		}
	}
}

// decisionFields are the cfg=, need= and token= fields of a log line. cfg is
// set for a request tied to a repo: the rule number or "none". A GraphQL
// query gets one value per root,
// joined by commas. need is set for a deny on a missing permission.
// token=none marks a request sent without the token.
func decisionFields(d rules.Decision) string {
	var s string
	if !d.Allow && d.Need != "" {
		s += " need=" + clean(string(d.Need))
	}
	if d.Repo != "" {
		switch {
		case len(d.Cfgs) > 0:
			nums := make([]string, len(d.Cfgs))
			for i, n := range d.Cfgs {
				nums[i] = strconv.Itoa(n)
			}
			s += " cfg=" + strings.Join(nums, ",")
		case d.Cfg > 0:
			s += " cfg=" + strconv.Itoa(d.Cfg)
		default:
			s += " cfg=none"
		}
	}
	if d.NoToken {
		s += " token=none"
	}
	return s
}

// prefixBody is a request body made of checked bytes and the rest of
// the original body. Close closes the original body.
type prefixBody struct {
	io.Reader
	io.Closer
}

// methodOverrideHeaders change the method on some servers.
var methodOverrideHeaders = []string{"x-http-method-override", "x-http-method", "x-method-override"}

// isMethodOverride reports whether a header name is one of
// methodOverrideHeaders, ignoring case and "_" versus "-".
func isMethodOverride(name string) bool {
	n := strings.ReplaceAll(strings.ToLower(name), "_", "-")
	for _, k := range methodOverrideHeaders {
		if n == k {
			return true
		}
	}
	return false
}

// dropHeader reports whether a client header must not reach GitHub.
func dropHeader(k string) bool {
	k = strings.ToLower(k)
	return k == "authorization" || k == "cookie" || k == "forwarded" || strings.HasPrefix(k, "proxy-")
}

// refusedError is an answer of GitHub to a request without the token that
// the client gets as a deny.
type refusedError struct{ status int }

func (e *refusedError) Error() string { return "GitHub answered " + strconv.Itoa(e.status) }

// noTokenForwarder forwards one request without the token. refused
// answers the client when GitHub refuses the request. Nothing of GitHub's
// answer passes then.
func (p *Proxy) noTokenForwarder(host string, refused func(status int)) *httputil.ReverseProxy {
	rp := p.newForwarder(host, p.transport)
	rp.ModifyResponse = func(res *http.Response) error {
		switch res.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests:
			return &refusedError{res.StatusCode}
		}
		return nil
	}
	failed := rp.ErrorHandler
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		var re *refusedError
		if errors.As(err, &re) {
			refused(re.status)
			return
		}
		failed(w, r, err)
	}
	return rp
}

// newForwarder forwards requests to host through rt. p.github adds the
// token, p.transport sends none.
func (p *Proxy) newForwarder(host string, rt http.RoundTripper) *httputil.ReverseProxy {
	rp := &httputil.ReverseProxy{
		// Rewrite runs after hop-by-hop headers are removed. It also drops
		// X-Forwarded-* and does not add them back.
		Rewrite: func(pr *httputil.ProxyRequest) {
			in := pr.In.URL
			pr.Out.URL = &url.URL{Scheme: "https", Host: host, Path: in.Path, RawPath: in.RawPath, RawQuery: in.RawQuery}
			pr.Out.Host = host
			// Trailers could carry headers past the checks below.
			pr.Out.Trailer = nil
			for k := range pr.Out.Header {
				if dropHeader(k) {
					delete(pr.Out.Header, k)
				}
			}
		},
		Transport: rt,
		// Flush at once, so git progress and streams are not held back.
		FlushInterval: -1,
		ErrorLog:      log.New(p.log, "ghproxy: ", 0),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if p.failDownload(w, err) {
				return
			}
			// url.Error includes the URL with its query. Log only the cause.
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			p.log.printf("ghproxy: upstream-error %s %s %s: %s",
				clean(r.Method), host, clean(r.URL.EscapedPath()), clean(err.Error()))
			http.Error(w, "stillsuit: GitHub proxy could not reach "+host, http.StatusBadGateway)
		},
	}
	if host == hostAPI {
		rp.ModifyResponse = p.followDownload
	}
	return rp
}

func (p *Proxy) newTransport() *http.Transport {
	return &http.Transport{
		Proxy: func(r *http.Request) (*url.URL, error) {
			return p.proxyFor(r.URL)
		},
		DialContext:           p.dialPlain,
		TLSClientConfig:       &tls.Config{RootCAs: p.roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   handshakeTimeout,
		ResponseHeaderTimeout: upstreamHeaderTTL,
		ExpectContinueTimeout: time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   4,
		// Pass bodies through as they are.
		DisableCompression: true,
	}
}

// dialPlain dials addr, or its test override. It is used for GitHub and for
// upstream proxies, which may run on localhost.
func (p *Proxy) dialPlain(ctx context.Context, network, addr string) (net.Conn, error) {
	if a, ok := p.cfg.dialOverride[addr]; ok {
		addr = a
	}
	d := net.Dialer{Timeout: handshakeTimeout}
	return d.DialContext(ctx, network, addr)
}

// oneConnListener hands out one connection, then blocks until closed.
type oneConnListener struct {
	ch   chan net.Conn
	addr net.Addr
	done chan struct{}
	once sync.Once
}

func newOneConnListener(c net.Conn) *oneConnListener {
	l := &oneConnListener{ch: make(chan net.Conn, 1), addr: c.LocalAddr(), done: make(chan struct{})}
	l.ch <- c
	return l
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *oneConnListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *oneConnListener) Addr() net.Addr { return l.addr }
