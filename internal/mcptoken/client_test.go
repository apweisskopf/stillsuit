package mcptoken

import (
	"bufio"
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"stillsuit/internal/mcptoken/fakeoauth"
)

// fakeHost is a name in the certificate of every httptest TLS server.
const fakeHost = "example.com"

func get(t *testing.T, c HTTPConfig, u string) (*http.Response, error) {
	t.Helper()
	client, err := NewClient(c)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get(u)
	if err == nil {
		resp.Body.Close()
	}
	return resp, err
}

func TestClientRoots(t *testing.T) {
	f := fakeoauth.New(t)
	meta := f.URL() + fakeoauth.MetadataPath
	if resp, err := get(t, HTTPConfig{Roots: f.Roots()}, meta); err != nil || resp.StatusCode != 200 {
		t.Errorf("trusted: %v", err)
	}
	var ue x509.UnknownAuthorityError
	if _, err := get(t, HTTPConfig{Roots: x509.NewCertPool()}, meta); !errors.As(err, &ue) {
		t.Errorf("untrusted: %v", err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, f.CAPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	if resp, err := get(t, HTTPConfig{Roots: x509.NewCertPool(), ProxyCAFile: ca}, meta); err != nil || resp.StatusCode != 200 {
		t.Errorf("proxy_ca_file: %v", err)
	}
}

func TestClientBadCAFile(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.pem")
	os.WriteFile(empty, []byte("no pem here"), 0o600)
	for path, msg := range map[string]string{
		filepath.Join(dir, "missing.pem"): "mcp: read proxy_ca_file: ",
		empty:                             "mcp: no certificates in " + empty,
	} {
		if _, err := NewClient(HTTPConfig{Roots: x509.NewCertPool(), ProxyCAFile: path}); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%s: %v", path, err)
		}
	}
}

// The client never follows a redirect.
func TestClientNoRedirect(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	resp, err := get(t, HTTPConfig{Roots: pool}, srv.URL+"/token")
	if err != nil || resp.StatusCode != http.StatusTemporaryRedirect || hits.Load() != 1 {
		t.Errorf("got %v, %v, %d hits", resp, err, hits.Load())
	}
}

// connectProxy is an upstream proxy that tunnels every CONNECT to target.
// It returns its address and the host of the last CONNECT.
func connectProxy(t *testing.T, target string) (string, func() string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var connects atomic.Value
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				br := bufio.NewReader(conn)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				connects.Store(req.Host)
				up, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer up.Close()
				io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
				go io.Copy(up, br)
				io.Copy(conn, up)
			}()
		}
	}()
	return ln.Addr().String(), func() string {
		h, _ := connects.Load().(string)
		return h
	}
}

// fakeDial sends a dial to example.com:443 to the fake server.
func fakeDial(f *fakeoauth.Server) func(ctx context.Context, network, addr string) (net.Conn, error) {
	target := strings.TrimPrefix(f.URL(), "https://")
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == fakeHost+":443" {
			addr = target
		}
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
}

// envProxyCase tells a child test process which case of
// TestClientProxyFromEnv to run.
const envProxyCase = "STILLSUIT_TEST_MCP_PROXY_CASE"

// Without the test hook, the client reads HTTPS_PROXY and NO_PROXY from
// the env. The standard library reads the env once per process, so each
// case runs in a child process of the test binary.
func TestClientProxyFromEnv(t *testing.T) {
	cases := map[string]struct {
		https, http, no string
		tunnel          bool
	}{
		"https_proxy": {https: "proxy", tunnel: true},
		"no_proxy":    {https: "proxy", no: fakeHost},
		"http_proxy":  {http: "proxy"},
	}
	name := os.Getenv(envProxyCase)
	if name == "" {
		for name := range cases {
			t.Run(name, func(t *testing.T) {
				t.Setenv(envProxyCase, name)
				cmd := exec.Command(os.Args[0], "-test.run=^TestClientProxyFromEnv$", "-test.count=1")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("%v\n%s", err, out)
				}
			})
		}
		return
	}
	tc, ok := cases[name]
	if !ok {
		t.Fatalf("unknown case %q", name)
	}
	f := fakeoauth.New(t)
	addr, connected := connectProxy(t, strings.TrimPrefix(f.URL(), "https://"))
	proxyURL := map[string]string{"": "", "proxy": "http://" + addr}
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy", "REQUEST_METHOD"} {
		t.Setenv(k, "")
	}
	t.Setenv("HTTPS_PROXY", proxyURL[tc.https])
	t.Setenv("HTTP_PROXY", proxyURL[tc.http])
	t.Setenv("NO_PROXY", tc.no)
	c := HTTPConfig{Roots: f.Roots(), dial: fakeDial(f)}
	if resp, err := get(t, c, "https://"+fakeHost+fakeoauth.MetadataPath); err != nil || resp.StatusCode != 200 {
		t.Fatalf("got %v", err)
	}
	h := connected()
	if tc.tunnel && h != fakeHost+":443" {
		t.Errorf("CONNECT %q", h)
	}
	if !tc.tunnel && h != "" {
		t.Errorf("CONNECT %q, want a direct call", h)
	}
}
