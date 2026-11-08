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
	// Not under ~/.cache: podman creates the parent dirs of a mount in HOME
	// root-owned.
	proj, err := os.MkdirTemp(home, ".stillsuit-test-proj-")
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

func podmanOut(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("podman", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("podman %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// HOME is a volume owned by the developer with mode 0700, removed with the
// container. The start script runs the real mise with the project trusted
// and the parent dirs cut off.
func TestHomeVolumeAndMise(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// podman machine shares the home dir, not /tmp.
	// Not under ~/.cache: podman creates the parent dirs of a mount in HOME
	// root-owned, and mise writes to ~/.cache, ~/.config and ~/.local.
	top, err := os.MkdirTemp(home, ".stillsuit-test-mise-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(top) })
	if top, err = filepath.EvalSymlinks(top); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(top, "parent")
	proj := filepath.Join(parent, "proj")
	other := filepath.Join(parent, "other")
	for _, d := range []string{filepath.Join(proj, "sub"), other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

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

	// The start script needs the filter env. The relay dials it only for
	// a client, so a dead address is fine.
	spec := func(addDirs []string, cmd string) Spec {
		return Spec{
			Image:      tag,
			Workdir:    proj,
			AddDirs:    addDirs,
			HomeDir:    home,
			Name:       NewName(),
			SSH:        SSHOptional,
			Command:    []string{"sh", "-c"},
			ClaudeArgs: []string{cmd},
			Contribution: session.Contribution{Env: map[string]string{
				session.EnvSSHAgent:         "host.containers.internal:9",
				session.EnvSSHAgentPassword: strings.Repeat("0", 64),
			}},
			Stdin: strings.NewReader(""),
		}
	}
	run := func(addDirs []string, cmd string) (int, string, string) {
		t.Helper()
		s := spec(addDirs, cmd)
		t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-v", "--ignore", s.Name).Run() })
		var stdout, stderr bytes.Buffer
		s.Stdout, s.Stderr = &stdout, &stderr
		code, err := Run(t.Context(), s)
		if err != nil {
			t.Fatalf("Run: %v\n%s", err, stderr.String())
		}
		return code, stdout.String(), stderr.String()
	}
	write := func(p, content string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// A project mise.toml with only an [env] entry and no tools needs
	// trust and no network.
	write(filepath.Join(proj, "mise.toml"), "[env]\nSTILLSUIT_TEST_MISE = \"1\"\n")
	// mise install trusts every config it loads and records that in HOME.
	// It loads no config below the project dir, so only
	// MISE_TRUSTED_CONFIG_PATHS can trust the one in sub. Without a
	// terminal, mise env fails on an untrusted config with "not trusted".
	// The added dir is outside the project dir and stays untrusted. It sits
	// next to the project dir so a trust var for the parent would catch it.
	write(filepath.Join(proj, "sub", "mise.toml"), "[env]\nSTILLSUIT_TEST_MISE_SUB = \"1\"\n")
	write(filepath.Join(other, "mise.toml"), "[env]\nSTILLSUIT_TEST_MISE_OTHER = \"1\"\n")
	volsBefore := podmanOut(t, "volume", "ls", "-q")
	code, out, errOut := run([]string{other}, `stat -c "home=%a %u" "$HOME"; stat -f -c "fs=%T" "$HOME"; `+
		`mkdir -p "$HOME/writable/x" && touch "$HOME/writable/x/f" && echo home-writable; `+
		`(cd sub && mise env) | grep -qx "export STILLSUIT_TEST_MISE_SUB=1" && echo sub-trusted; `+
		`(cd '`+other+`' && mise env) >"$HOME/writable/other.out" 2>&1; echo "other-rc=$?"; `+
		`grep -q "not trusted" "$HOME/writable/other.out" && echo other-not-trusted; `+
		`grep -q STILLSUIT_TEST_MISE_OTHER "$HOME/writable/other.out" && echo other-var-set; `+
		`echo claude ran; exit 7`)
	if code != 7 {
		t.Errorf("exit code = %d, want 7\n%s%s", code, out, errOut)
	}
	for _, want := range []string{"home=700 " + strconv.Itoa(os.Getuid()) + "\n", "home-writable\n",
		"sub-trusted\n", "other-not-trusted\n", "claude ran\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s%s", want, out, errOut)
		}
	}
	for _, bad := range []string{"other-rc=0\n", "other-var-set\n"} {
		if strings.Contains(out, bad) {
			t.Errorf("added dir config is trusted, output has %q:\n%s%s", bad, out, errOut)
		}
	}
	if !strings.Contains(out, "fs=") || strings.Contains(out, "fs=tmpfs") {
		t.Errorf("HOME is not a volume:\n%s", out)
	}
	// --rm removed the HOME volume with the container.
	if after := podmanOut(t, "volume", "ls", "-q"); after != volsBefore {
		t.Errorf("volumes before:\n%s\nafter:\n%s", volsBefore, after)
	}

	// A broken parent mise.toml, visible through an added dir that
	// contains the project dir, is cut off by the ceiling.
	write(filepath.Join(parent, "mise.toml"), "[tools\n")
	code, out, errOut = run([]string{parent}, "echo claude ran; exit 7")
	if code != 7 || !strings.Contains(out, "claude ran") {
		t.Errorf("parent config: exit %d\n%s%s", code, out, errOut)
	}

	// A broken project mise.toml exits 123 before the command.
	write(filepath.Join(proj, "mise.toml"), "[tools\n")
	code, out, errOut = run(nil, "echo claude ran; exit 7")
	if code != ExitMise || strings.Contains(out, "claude ran") || !strings.Contains(errOut, "mise install failed") {
		t.Errorf("broken config: exit %d\n%s%s", code, out, errOut)
	}

	// podman rm -f -v removes the HOME volume of a container that did not
	// remove itself.
	s := spec(nil, "sleep 300")
	built, err := BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	built.Args[0] = "create"
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-v", "--ignore", s.Name).Run() })
	podmanOut(t, built.Args...)
	vol := strings.TrimSpace(podmanOut(t, "container", "inspect", "--format",
		`{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}}{{end}}{{end}}`, s.Name))
	if vol == "" {
		t.Fatal("no HOME volume")
	}
	t.Cleanup(func() { exec.Command("podman", "volume", "rm", "-f", vol).Run() })
	podmanOut(t, "volume", "exists", vol)
	podmanOut(t, "rm", "-f", "-v", s.Name)
	if err := exec.Command("podman", "volume", "exists", vol).Run(); err == nil {
		t.Errorf("volume %s still exists after rm -f -v", vol)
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
