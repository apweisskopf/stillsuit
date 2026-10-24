//go:build integration

package image

import (
	"bytes"
	"crypto/tls"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/container"
)

func podman(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("podman", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("podman %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestEnsureAndTrust(t *testing.T) {
	c, err := ca.LoadOrCreate(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	opts := Options{CACertPEM: c.CertPEM(), Out: &out}
	tag, err := Ensure(t.Context(), opts)
	if err != nil {
		t.Fatalf("first Ensure: %v\n%s", err, out.String())
	}
	t.Cleanup(func() { exec.Command("podman", "rmi", "-f", tag).Run() })

	// Second run reuses the image: no build output.
	out.Reset()
	tag2, err := Ensure(t.Context(), opts)
	if err != nil || tag2 != tag || out.Len() != 0 {
		t.Fatalf("second Ensure: tag=%q err=%v out=%q", tag2, err, out.String())
	}

	// A different CA gives a different tag.
	other, err := ca.LoadOrCreate(filepath.Join(t.TempDir(), "ca2"))
	if err != nil {
		t.Fatal(err)
	}
	if otherTag, _ := Tag(other.CertPEM(), nil); otherTag == tag {
		t.Fatal("tag does not depend on the CA cert")
	}

	// TLS server with a leaf from the CA, reachable from the container.
	const host = "host.containers.internal"
	leaf, err := c.IssueLeaf(host)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{*leaf}})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello"))
	}), ReadHeaderTimeout: time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)

	run := func(env []string, cmd ...string) (string, error) {
		args := []string{"run", "--rm", "--userns=keep-id", "--user", "1000:1000",
			"--cap-drop=ALL", "--security-opt=no-new-privileges"}
		args = append(args, container.NetworkArgs(container.HostPlatform())...)
		args = append(args, env...)
		args = append(args, tag)
		args = append(args, cmd...)
		b, err := exec.Command("podman", args...).CombinedOutput()
		return string(b), err
	}

	if o, err := run(nil, "curl", "-fsS", "https://"+host+":"+port+"/"); err != nil || o != "hello" {
		t.Errorf("curl: %v %q", err, o)
	}
	if o, err := run(nil, "git", "ls-remote", "https://"+host+":"+port+"/x.git"); strings.Contains(o, "certificate") {
		// Any protocol error is fine, a trust error is not.
		t.Errorf("git trust: %v %q", err, o)
	}
	for _, cmd := range [][]string{{"gh", "--version"}, {"aws", "--version"}, {"claude", "--version"}} {
		if o, err := run([]string{"-e", "STILLSUIT_GITHUB_PROXY=http://p:1"}, cmd...); err != nil {
			t.Errorf("%v: %v\n%s", cmd, err, o)
		}
	}

	// The gh wrapper refuses to run without the proxy env var.
	if o, err := run(nil, "gh", "auth", "status"); err == nil || !strings.Contains(o, "STILLSUIT_GITHUB_PROXY") {
		t.Errorf("gh without proxy: %v %q", err, o)
	}
	// With it set, the wrapper hands the proxy and a dummy token to gh.
	// Run a copy of it with env in place of the real gh, so env prints
	// what gh would get.
	o, err := run([]string{"-e", "STILLSUIT_GITHUB_PROXY=http://p:1", "-e", "GITHUB_TOKEN=real", "-e", "NO_PROXY=github.com"},
		"sh", "-c", "sed 's#/usr/bin/gh#/usr/bin/env#' /usr/local/bin/gh > /tmp/gh-test && sh /tmp/gh-test")
	if err != nil || !strings.Contains(o, "HTTPS_PROXY=http://p:1\n") || !strings.Contains(o, "GH_TOKEN=stillsuit-dummy-token\n") ||
		strings.Contains(o, "GITHUB_TOKEN=") || strings.Contains(o, "NO_PROXY=") || strings.Contains(o, "no_proxy=") {
		t.Errorf("wrapper: %v %q", err, o)
	}
	o, err = run(nil, "sh", "-c", "command -v gh; echo $DISABLE_AUTOUPDATER")
	if err != nil || !strings.HasPrefix(o, "/usr/local/bin/gh\n") || !strings.HasSuffix(strings.TrimSpace(o), "1") {
		t.Errorf("gh path: %v %q", err, o)
	}
}

// The proxy CA is in the system store next to the stillsuit CA. A leaf from
// the proxy CA, as an inspecting proxy would present, is trusted by curl.
func TestProxyCATrust(t *testing.T) {
	stillsuitCA, err := ca.LoadOrCreate(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	proxyCA, err := ca.LoadOrCreate(filepath.Join(t.TempDir(), "proxyca"))
	if err != nil {
		t.Fatal(err)
	}
	pemFile := filepath.Join(t.TempDir(), "proxy.pem")
	if err := os.WriteFile(pemFile, proxyCA.CertPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	proxyPEM, err := LoadProxyCA(pemFile)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	tag, err := Ensure(t.Context(), Options{CACertPEM: stillsuitCA.CertPEM(), ProxyCAPEM: proxyPEM, Out: &out})
	if err != nil {
		t.Fatalf("Ensure: %v\n%s", err, out.String())
	}
	t.Cleanup(func() { exec.Command("podman", "rmi", "-f", tag).Run() })
	if plain, _ := Tag(stillsuitCA.CertPEM(), nil); plain == tag {
		t.Fatal("tag does not depend on the proxy CA")
	}

	const host = "host.containers.internal"
	leaf, err := proxyCA.IssueLeaf(host)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{*leaf}})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello"))
	}), ReadHeaderTimeout: time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)

	run := func(cmd ...string) (string, error) {
		args := []string{"run", "--rm", "--userns=keep-id", "--user", "1000:1000",
			"--cap-drop=ALL", "--security-opt=no-new-privileges"}
		args = append(args, container.NetworkArgs(container.HostPlatform())...)
		args = append(args, tag)
		b, err := exec.Command("podman", append(args, cmd...)...).CombinedOutput()
		return string(b), err
	}
	if o, err := run("curl", "-fsS", "https://"+host+":"+port+"/"); err != nil || o != "hello" {
		t.Errorf("curl: %v %q", err, o)
	}
	// Both CAs are in the system store.
	bundle, err := run("cat", "/etc/ssl/certs/ca-certificates.crt")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]*ca.CA{"stillsuit CA": stillsuitCA, "proxy CA": proxyCA} {
		if !strings.Contains(bundle, strings.TrimSpace(string(c.CertPEM()))) {
			t.Errorf("%s missing from the system store", name)
		}
	}
}
