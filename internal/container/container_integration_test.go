//go:build integration

package container

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/image"
	"stillsuit/internal/session"
)

func TestRunIntegration(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// podman machine shares the home dir, not /tmp.
	base := filepath.Join(home, ".cache", "stillsuit-test")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	proj, err := os.MkdirTemp(base, "proj-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(proj) })

	c, err := ca.LoadOrCreate(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	_, proxyCA, err := image.HostProxyCA()
	if err != nil {
		t.Fatal(err)
	}
	var buildOut bytes.Buffer
	tag, err := image.Ensure(t.Context(), image.Options{CACertPEM: c.CertPEM(), ProxyCAPEM: proxyCA, Out: &buildOut})
	if err != nil {
		t.Fatalf("image: %v\n%s", err, buildOut.String())
	}
	t.Cleanup(func() { exec.Command("podman", "rmi", "-f", tag).Run() })

	// Listener on host loopback.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello-from-host"))
	}), ReadHeaderTimeout: time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)

	name := NewName()
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", name).Run() })
	var stdout, stderr bytes.Buffer
	code, err := Run(t.Context(), Spec{
		Image:   tag,
		Workdir: proj,
		HomeDir: home,
		Name:    name,
		Command: []string{"sh", "-c"},
		ClaudeArgs: []string{
			`echo "uid=$(id -u)"; touch "$HOME/in-home" && echo home-writable; curl -fsS --noproxy '*' http://host.containers.internal:` + port + `/; echo; ` +
				`touch "$PWD/created"; echo "home=$HOME"; echo "gh=$STILLSUIT_GITHUB_PROXY"; ` +
				`echo "git=$GIT_CONFIG_VALUE_0"; exit 7`,
		},
		Contribution: session.Contribution{
			Env: map[string]string{session.EnvGitHubProxy: "http://127.0.0.1:9"},
		},
		Stdin:  strings.NewReader(""),
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, stderr.String())
	}
	if code != 7 {
		t.Errorf("exit code = %d, want 7\n%s%s", code, stdout.String(), stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"hello-from-host", "home-writable", "uid=" + strconv.Itoa(os.Getuid()), "home=" + home,
		"gh=http://host.containers.internal:9", "git=http://host.containers.internal:9",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	st, err := os.Stat(filepath.Join(proj, "created"))
	if err != nil {
		t.Fatalf("file not created: %v", err)
	}
	if uid := st.Sys().(*syscall.Stat_t).Uid; int(uid) != os.Getuid() {
		t.Errorf("file owner uid = %d, want %d", uid, os.Getuid())
	}

	// --rm removed the container.
	if err := exec.Command("podman", "container", "exists", name).Run(); err == nil {
		t.Error("container still exists")
	}
}

func TestRunPodmanFailure(t *testing.T) {
	home, _ := os.UserHomeDir()
	code, err := Run(t.Context(), Spec{
		Image: "stillsuit:does-not-exist", Workdir: home, HomeDir: home,
		Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
	})
	if err == nil || (code != 125 && code != 126 && code != 127) {
		t.Errorf("code=%d err=%v", code, err)
	}
}
