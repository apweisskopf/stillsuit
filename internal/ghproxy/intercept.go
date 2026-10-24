package ghproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"stillsuit/internal/ghproxy/rules"
)

// intercept terminates TLS for github.com or api.github.com and serves
// HTTP/1.1 on the inner connection.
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
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.serveGitHub(w, r, host) }),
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
	deny := func(rule, reason string) {
		p.log.printf("ghproxy: deny %s %s %s rule=%s", clean(r.Method), host, clean(path), rule)
		h := w.Header()
		h.Set("Content-Type", "text/plain; charset=utf-8")
		h.Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, reason+"\n")
	}

	if r.URL.IsAbs() || r.URL.Host != "" || r.URL.Opaque != "" || !strings.HasPrefix(r.RequestURI, "/") {
		deny("request-target", "stillsuit: denied by GitHub proxy: the request target must be a path")
		return
	}
	if !sameHost(r.Host, host) {
		deny("host", "stillsuit: denied by GitHub proxy: Host header "+clean(r.Host)+" does not match CONNECT host "+host)
		return
	}
	if len(r.Header.Values("Upgrade")) > 0 {
		deny("upgrade", "stillsuit: denied by GitHub proxy: protocol upgrades are not allowed")
		return
	}
	// A server that honors these would run another method than the rules
	// checked. Names are compared in lower case with "_" as "-", because
	// some servers treat both the same.
	for k := range r.Header {
		if isMethodOverride(k) {
			deny("method-override", "stillsuit: denied by GitHub proxy: method override headers are not allowed")
			return
		}
	}

	req := rules.Request{Method: r.Method, Host: host, Path: path, Query: r.URL.RawQuery,
		ContentType: r.Header.Values("Content-Type")}
	var body []byte
	if host == hostAPI && r.Method == http.MethodPost && path == "/graphql" {
		if len(r.Header.Values("Content-Encoding")) > 0 {
			deny("graphql-query", "stillsuit: denied by GitHub proxy: GraphQL bodies must not use Content-Encoding")
			return
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, maxGraphQLBody+1))
		if err != nil {
			deny("graphql-query", "stillsuit: denied by GitHub proxy: could not read the GraphQL body")
			return
		}
		if len(b) > maxGraphQLBody {
			deny("graphql-query", "stillsuit: denied by GitHub proxy: GraphQL body is too large")
			return
		}
		body = b
		req.Body = b
	}

	d := rules.Check(req)
	if !d.Allow {
		deny(d.Rule, d.Reason)
		return
	}
	if body != nil {
		// Forward exactly the bytes the rules saw.
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.TransferEncoding = nil
		r.Header.Del("Transfer-Encoding")
	}
	p.log.printf("ghproxy: allow %s %s %s rule=%s", clean(r.Method), host, clean(path), d.Rule)
	p.forward[host].ServeHTTP(w, r)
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

func (p *Proxy) newForwarder(host string) *httputil.ReverseProxy {
	auth := p.authHdr[host]
	return &httputil.ReverseProxy{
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
			if auth != "" {
				pr.Out.Header.Set("Authorization", auth)
			}
		},
		Transport: p.transport,
		// Flush at once, so git progress and streams are not held back.
		FlushInterval: -1,
		ErrorLog:      log.New(p.log, "ghproxy: ", 0),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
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
