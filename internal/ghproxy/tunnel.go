package ghproxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"stillsuit/internal/ghproxy/rules"
)

// policyError marks a tunnel target or a download host the proxy refuses.
type policyError struct{ msg string }

func (e *policyError) Error() string { return e.msg }

// tunnel connects the client to host:port without TLS termination and
// without a token. Only the tunnel hosts of rules on port 443 are served.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request, host, port string) {
	addr := net.JoinHostPort(host, port)
	if port != "443" || !rules.IsTunnelHost(strings.ToLower(host)) {
		p.log.printf("ghproxy: deny tunnel %s rule=tunnel-target", clean(addr))
		http.Error(w, "stillsuit: denied by GitHub proxy: tunnels go only to "+
			rules.HostCodeload+":443 and "+rules.HostReleaseAssets+":443", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), handshakeTimeout)
	up, err := p.dialTunnel(ctx, addr)
	cancel()
	if err != nil {
		var pe *policyError
		if errors.As(err, &pe) {
			p.log.printf("ghproxy: deny tunnel %s rule=tunnel-target", clean(addr))
			http.Error(w, "stillsuit: denied by GitHub proxy: "+pe.msg, http.StatusForbidden)
			return
		}
		p.log.printf("ghproxy: tunnel-error %s: %s", clean(addr), clean(err.Error()))
		http.Error(w, "stillsuit: GitHub proxy could not connect to "+clean(addr), http.StatusBadGateway)
		return
	}
	defer up.Close()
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
	p.log.printf("ghproxy: tunnel %s", clean(addr))
	pipe(conn, up, p.cfg.tunnelIdle)
}

// dialTunnel dials addr directly or through the host's HTTPS proxy. It is
// used for tunnels and for Actions downloads.
func (p *Proxy) dialTunnel(ctx context.Context, addr string) (net.Conn, error) {
	pu, err := p.proxyFor(&url.URL{Scheme: "https", Host: addr})
	if err != nil {
		// proxyFor never returns the raw error, which may hold the proxy
		// URL with its password.
		return nil, err
	}
	if pu == nil {
		return p.dialTarget(ctx, addr)
	}
	return p.dialViaProxy(ctx, pu, addr)
}

// dialTarget dials a tunnel target or a download host directly. It refuses
// loopback, link-local and unspecified addresses, so the container cannot
// reach services on host loopback or cloud metadata endpoints through the
// proxy. The check runs on the address actually dialed, after DNS.
func (p *Proxy) dialTarget(ctx context.Context, addr string) (net.Conn, error) {
	if a, ok := p.cfg.dialOverride[addr]; ok {
		return p.dialPlain(ctx, "tcp", a)
	}
	d := net.Dialer{Timeout: handshakeTimeout, Control: checkDialAddr}
	return d.DialContext(ctx, "tcp", addr)
}

// checkDialAddr is the dial control of dialTarget. It sees the address
// after DNS.
func checkDialAddr(_, address string, _ syscall.RawConn) error {
	h, _, err := net.SplitHostPort(address)
	if err != nil {
		return &policyError{"bad address"}
	}
	ip, err := netip.ParseAddr(h)
	if err != nil {
		return &policyError{"bad address"}
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() ||
		ip.IsMulticast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return &policyError{"connections to loopback, link-local and multicast addresses are not allowed"}
	}
	return nil
}

// dialViaProxy opens a tunnel to target through an upstream HTTP proxy.
func (p *Proxy) dialViaProxy(ctx context.Context, pu *url.URL, target string) (net.Conn, error) {
	if pu.Scheme != "http" && pu.Scheme != "https" {
		return nil, fmt.Errorf("upstream proxy scheme %q is not supported", pu.Scheme)
	}
	paddr := net.JoinHostPort(pu.Hostname(), portString(pu))
	c, err := p.dialPlain(ctx, "tcp", paddr)
	if err != nil {
		return nil, fmt.Errorf("upstream proxy %s: %w", paddr, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		c.SetDeadline(dl)
	}
	if pu.Scheme == "https" {
		tc := tls.Client(c, &tls.Config{ServerName: pu.Hostname(), RootCAs: p.roots, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(ctx); err != nil {
			c.Close()
			return nil, fmt.Errorf("upstream proxy %s TLS: %w", paddr, err)
		}
		c = tc
	}
	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: target},
		Host:   target,
		Header: http.Header{},
	}
	if u := pu.User; u != nil {
		pw, _ := u.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(u.Username()+":"+pw)))
	}
	if err := req.Write(c); err != nil {
		c.Close()
		return nil, fmt.Errorf("upstream proxy %s: %w", paddr, err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("upstream proxy %s: %w", paddr, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		c.Close()
		return nil, fmt.Errorf("upstream proxy %s answered %s", paddr, clean(resp.Status))
	}
	c.SetDeadline(time.Time{})
	if n := br.Buffered(); n > 0 {
		b, _ := br.Peek(n)
		return &prefixConn{Conn: c, pre: append([]byte(nil), b...)}, nil
	}
	return c, nil
}

// pipe copies both ways until one side ends or both are idle for idle.
func pipe(a, b net.Conn, idle time.Duration) {
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	var once sync.Once
	stop := make(chan struct{})
	closeBoth := func() {
		once.Do(func() {
			close(stop)
			a.Close()
			b.Close()
		})
	}
	cp := func(dst, src net.Conn) {
		defer closeBoth()
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				last.Store(time.Now().UnixNano())
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		tick := time.NewTicker(idle / 4)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if time.Since(time.Unix(0, last.Load())) > idle {
					closeBoth()
					return
				}
			}
		}
	}()
	done := make(chan struct{})
	go func() { cp(b, a); close(done) }()
	cp(a, b)
	<-done
}
