//go:build integration

package container

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"stillsuit/internal/image"
	"stillsuit/internal/miseglobal"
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

	tag, _, err := image.TestImage(t.Context())
	if err != nil {
		t.Fatalf("image: %v", err)
	}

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
		Image:     tag,
		Workdir:   proj,
		DirMounts: []session.Mount{{Host: proj, Container: proj}},
		HomeDir:   home,
		Network:   OpenNetwork(HostPlatform(t.Context())),
		Name:      name,
		Command:   []string{"sh", "-c"},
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

	tag, _, err := image.TestImage(t.Context())
	if err != nil {
		t.Fatalf("image: %v", err)
	}

	// The start script needs the filter env. The relay dials it only for
	// a client, so a dead address is fine.
	spec := func(addDirs []string, cmd string) Spec {
		// A dir that contains the project dir replaces its mount.
		mounts := []session.Mount{{Host: proj, Container: proj}}
		for _, d := range addDirs {
			if strings.HasPrefix(proj, d+"/") {
				mounts = nil
			}
		}
		for _, d := range addDirs {
			mounts = append(mounts, session.Mount{Host: d, Container: d})
		}
		return Spec{
			Image:      tag,
			Workdir:    proj,
			DirMounts:  mounts,
			HomeDir:    home,
			Network:    OpenNetwork(HostPlatform(t.Context())),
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
		Image: "stillsuit:does-not-exist", Workdir: home, HomeDir: home, Network: OpenNetwork(HostPlatform(t.Context())),
		DirMounts: []session.Mount{{Host: home, Container: home}},
		Stdin:     strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
	})
	if err == nil || (code != 125 && code != 126 && code != 127) {
		t.Errorf("code=%d err=%v", code, err)
	}
}

// toolTarGz returns a tar.gz with bin/<name>, a script that prints out,
// and a README. Two top entries keep mise from stripping a top dir.
func toolTarGz(t *testing.T, name, out string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct {
		name, body string
		mode       int64
	}{
		{"bin/" + name, "#!/bin/sh\necho " + out + "\n", 0o755},
		{"README", "test tool\n", 0o644},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// testMiseVolume creates a test volume for proj and removes it after the
// test. It never touches a real mise volume.
func testMiseVolume(t *testing.T, proj string) string {
	t.Helper()
	name := "stillsuit-test-mise-" + strings.TrimPrefix(NewName(), "stillsuit-")
	t.Cleanup(func() { exec.Command("podman", "volume", "rm", "-f", name).Run() })
	podmanOut(t, "volume", "create", "--label", "stillsuit-test.mise.project="+proj, name)
	return name
}

// The mise install step fills a test volume without network beyond a host
// listener. It installs from a complete mise.lock in the read-only project
// dir and fails without one. The session sees the volume through the
// overlay and its writes do not reach the volume.
func TestMiseInstallStep(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// podman machine shares the home dir, not /tmp.
	top, err := os.MkdirTemp(home, ".stillsuit-test-mise-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(top) })
	if top, err = filepath.EvalSymlinks(top); err != nil {
		t.Fatal(err)
	}

	tag, _, err := image.TestImage(t.Context())
	if err != nil {
		t.Fatalf("image: %v", err)
	}
	id := strings.TrimSpace(podmanOut(t, "image", "inspect", "--format", "{{.Id}}", tag))

	// The tool comes from a host listener, reached as in a session.
	tool := toolTarGz(t, "stillsuit-hello", "hello-from-tool")
	var requests atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Write(tool)
	}), ReadHeaderTimeout: time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	url := "http://" + hostName + ":" + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port) + "/stillsuit-hello.tar.gz"
	config := "[settings]\nexperimental = true\n\n[tools]\n" +
		`"http:stillsuit-hello" = { version = "1.0.0", url = "` + url + `", bin_path = "bin" }` + "\n"
	// The lockfile covers both container platforms, as `mise lock` writes
	// it.
	sum := sha256.Sum256(tool)
	lockfile := "[[tools.\"http:stillsuit-hello\"]]\nversion = \"1.0.0\"\nbackend = \"http:stillsuit-hello\"\n"
	for _, p := range []string{"linux-arm64", "linux-x64"} {
		lockfile += "\n[tools.\"http:stillsuit-hello\".\"platforms." + p + "\"]\n" +
			"checksum = \"sha256:" + hex.EncodeToString(sum[:]) + "\"\nurl = \"" + url + "\"\n"
	}
	newProj := func(name string, lock bool) string {
		t.Helper()
		p := filepath.Join(top, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "mise.toml"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
		if lock {
			if err := os.WriteFile(filepath.Join(p, "mise.lock"), []byte(lockfile), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	install := func(proj, vol string) (int, string, error) {
		t.Helper()
		name := NewName()
		t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-v", "--ignore", name).Run() })
		var out bytes.Buffer
		code, err := RunInstall(t.Context(), InstallSpec{
			Image: id, Workdir: proj, HomeDir: home, Volume: vol, Name: name, Output: &out,
			Network: OpenNetwork(HostPlatform(t.Context())),
		})
		return code, out.String(), err
	}
	// inspect runs cmd with the volume read-only at /opt/mise.
	inspect := func(vol, cmd string) string {
		t.Helper()
		return podmanOut(t, "run", "--rm", "-v", vol+":"+MiseDir+":ro", id, "sh", "-c", cmd)
	}

	// Without a mise.lock the install step fails before any download and
	// writes the lockfile hint after the mise output.
	noLock := newProj("nolock", false)
	code, out, err := install(noLock, testMiseVolume(t, noLock))
	if code != ExitMise || err == nil || !strings.Contains(err.Error(), "mise install step failed") ||
		!strings.Contains(out, "not in the lockfile") || !strings.HasSuffix(out, "\n"+MiseLockHint+"\n") {
		t.Errorf("no lockfile: code %d err %v\n%s", code, err, out)
	}
	if _, err := os.Stat(filepath.Join(noLock, "mise.lock")); err == nil {
		t.Error("mise.lock written in the read-only project dir")
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("no lockfile: %d downloads", n)
	}

	proj := newProj("proj", true)
	vol := testMiseVolume(t, proj)

	// Cold install. Without U=true the run user can write the volume
	// root, which got the mode of the image dir.
	code, out, err = install(proj, vol)
	if code != 0 || err != nil {
		t.Fatalf("cold install: code %d err %v\n%s", code, err, out)
	}
	if requests.Load() == 0 {
		t.Errorf("cold install fetched nothing:\n%s", out)
	}
	if got := inspect(vol, `stat -c %a /opt/mise; ls /opt/mise/shims`); !strings.Contains(got, "777\n") || !strings.Contains(got, "stillsuit-hello") {
		t.Errorf("volume after the cold install:\n%s", got)
	}

	// Warm install: nothing to fetch.
	before := requests.Load()
	code, out, err = install(proj, vol)
	if code != 0 || err != nil {
		t.Fatalf("warm install: code %d err %v\n%s", code, err, out)
	}
	if n := requests.Load(); n != before {
		t.Errorf("warm install fetched %d more times:\n%s", n-before, out)
	}
	// mise left the lockfile as it was.
	if got, err := os.ReadFile(filepath.Join(proj, "mise.lock")); err != nil || string(got) != lockfile {
		t.Errorf("mise.lock after the installs: %v\n%s", err, got)
	}

	// The session reads the tool from the volume. Its writes and
	// deletes there end with the container.
	name := NewName()
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-v", "--ignore", name).Run() })
	var stdout, stderr bytes.Buffer
	code, err = Run(t.Context(), Spec{
		Image: id, Workdir: proj, DirMounts: []session.Mount{{Host: proj, Container: proj}}, HomeDir: home, Name: name, MiseVolume: vol,
		Network: OpenNetwork(HostPlatform(t.Context())),
		Command: []string{"sh", "-c"},
		ClaudeArgs: []string{`stillsuit-hello; touch /opt/mise/session-file && echo wrote; ` +
			`rm -rf /opt/mise/installs && echo removed; mise install >/dev/null 2>&1 && echo reinstalled; exit 7`},
		Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr,
	})
	if err != nil || code != 7 {
		t.Fatalf("session: code %d err %v\n%s%s", code, err, stdout.String(), stderr.String())
	}
	for _, want := range []string{"hello-from-tool\n", "wrote\n", "removed\n", "reinstalled\n"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("session output lacks %q:\n%s%s", want, stdout.String(), stderr.String())
		}
	}
	if got := inspect(vol, `ls -A /opt/mise`); strings.Contains(got, "session-file") || !strings.Contains(got, "installs") {
		t.Errorf("session writes reached the volume:\n%s", got)
	}
}

// The global mise tools reach the install step and the session through the
// generated dir. The tool comes from a host listener, with a lockfile
// entry. Without the entry, and without a lockfile, the install step
// fails with the `mise lock -g` hint. The project dir has no mise config.
func TestMiseGlobalTools(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// podman machine shares the home dir, not /tmp.
	top, err := os.MkdirTemp(home, ".stillsuit-test-mise-global-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(top) })
	if top, err = filepath.EvalSymlinks(top); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(top, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}

	tag, _, err := image.TestImage(t.Context())
	if err != nil {
		t.Fatalf("image: %v", err)
	}
	id := strings.TrimSpace(podmanOut(t, "image", "inspect", "--format", "{{.Id}}", tag))

	tool := toolTarGz(t, "stillsuit-hello", "hello-from-global")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(tool)
	}), ReadHeaderTimeout: time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	url := "http://" + hostName + ":" + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port) + "/stillsuit-hello.tar.gz"
	// A quoted key and a table entry with options. The settings table
	// stays on the host.
	config := "[settings]\nexperimental = true\n\n[tools]\n" +
		`"http:stillsuit-hello" = { version = "1.0.0", url = "` + url + `", bin_path = "bin" }` + "\n"
	sum := sha256.Sum256(tool)
	lockfile := "[[tools.\"http:stillsuit-hello\"]]\nversion = \"1.0.0\"\nbackend = \"http:stillsuit-hello\"\n"
	for _, p := range []string{"linux-arm64", "linux-x64"} {
		lockfile += "\n[tools.\"http:stillsuit-hello\".\"platforms." + p + "\"]\n" +
			"checksum = \"sha256:" + hex.EncodeToString(sum[:]) + "\"\nurl = \"" + url + "\"\n"
	}
	otherLock := "[[tools.\"http:other\"]]\nversion = \"1.0.0\"\nbackend = \"http:other\"\n"

	// generate runs the real host file lookup and the writer, as the start
	// does, and returns the session dir.
	generate := func(name, lock string) string {
		t.Helper()
		hostDir := filepath.Join(top, name+"-host")
		sess := filepath.Join(top, name+"-sess")
		for _, d := range []string{hostDir, sess} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(hostDir, "config.toml"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
		if lock != "" {
			if err := os.WriteFile(filepath.Join(hostDir, "mise.lock"), []byte(lock), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		files, err := miseglobal.Find(func(k string) string {
			if k == "MISE_CONFIG_DIR" {
				return hostDir
			}
			return ""
		}, top)
		if err != nil {
			t.Fatal(err)
		}
		g, warning, err := miseglobal.Read(files)
		if err != nil || warning != "" {
			t.Fatalf("read: %v %q", err, warning)
		}
		if err := miseglobal.Write(sess, g); err != nil {
			t.Fatal(err)
		}
		return sess
	}
	install := func(sess, vol string) (int, string, error) {
		t.Helper()
		name := NewName()
		t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-v", "--ignore", name).Run() })
		var out bytes.Buffer
		code, err := RunInstall(t.Context(), InstallSpec{
			Image: id, Workdir: proj, HomeDir: home, Volume: vol, Name: name, Output: &out,
			Network:   OpenNetwork(HostPlatform(t.Context())),
			GlobalDir: filepath.Join(sess, "mise-install"), NoProjectConfig: true,
		})
		return code, out.String(), err
	}

	// Without a lockfile, and without an entry for the tool, the install
	// step fails with the hint for global tools.
	for name, lock := range map[string]string{"nolock": "", "noentry": otherLock} {
		code, out, err := install(generate(name, lock), testMiseVolume(t, proj))
		if code != ExitMise || err == nil || !strings.Contains(out, "not in the lockfile") ||
			!strings.HasSuffix(out, "\n"+LockHint(false, true)+"\n") {
			t.Errorf("%s: code %d err %v\n%s", name, code, err, out)
		}
	}

	sess := generate("ok", lockfile)
	vol := testMiseVolume(t, proj)
	code, out, err := install(sess, vol)
	if code != 0 || err != nil {
		t.Fatalf("install: code %d err %v\n%s", code, err, out)
	}
	if got := podmanOut(t, "run", "--rm", "-v", vol+":"+MiseDir+":ro", id, "ls", MiseDir+"/shims"); !strings.Contains(got, "stillsuit-hello") {
		t.Errorf("volume after the install:\n%s", got)
	}

	// The session sees the tool, but not the settings. The global config
	// is read-only, and ~/.config belongs to the developer.
	name := NewName()
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-v", "--ignore", name).Run() })
	var stdout, stderr bytes.Buffer
	code, err = Run(t.Context(), Spec{
		Image: id, Workdir: proj, DirMounts: []session.Mount{{Host: proj, Container: proj}}, HomeDir: home, Name: name, MiseVolume: vol,
		Network:       OpenNetwork(HostPlatform(t.Context())),
		MiseGlobalDir: filepath.Join(sess, "mise"),
		Command:       []string{"sh", "-c"},
		ClaudeArgs: []string{`mise ls | grep -c stillsuit-hello; stillsuit-hello; ` +
			`mise use -g stillsuit-hello@1.0.0 >/dev/null 2>&1 || echo use-g-failed; ` +
			`grep -q experimental /etc/stillsuit/mise/config.toml || echo no-settings; ` +
			`ls /etc/stillsuit/mise; mkdir -p "$HOME/.config/probe" && [ "$(stat -c %u "$HOME/.config")" = "$(id -u)" ] && echo config-owned; exit 7`},
		Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr,
	})
	if err != nil || code != 7 {
		t.Fatalf("session: code %d err %v\n%s%s", code, err, stdout.String(), stderr.String())
	}
	for _, want := range []string{"1\nhello-from-global\n", "use-g-failed\n", "no-settings\n", "config.toml\n", "config-owned\n"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("session output lacks %q:\n%s%s", want, stdout.String(), stderr.String())
		}
	}
	// The session dir has no lockfile.
	if strings.Contains(stdout.String(), "mise.lock") {
		t.Errorf("the session sees a lockfile:\n%s", stdout.String())
	}
}
