//go:build integration

package image

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"stillsuit/internal/ca"
	"stillsuit/internal/config"
	"stillsuit/internal/container"
	"stillsuit/internal/gitlab"
	"stillsuit/internal/session"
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
	// The shared test image. It is built here or by an earlier package or
	// run.
	tag, c, err := TestImage(t.Context())
	if err != nil {
		t.Fatalf("first Ensure: %v", err)
	}

	_, proxyCA, err := HostProxyCA()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	opts := Options{CACertPEM: c.CertPEM(), ProxyCAPEM: proxyCA, Out: &out}

	// Second run reuses the image: no build output.
	tag2, err := Ensure(t.Context(), opts)
	if err != nil || tag2 != tag || out.Len() != 0 {
		t.Fatalf("second Ensure: tag=%q err=%v out=%q", tag2, err, out.String())
	}

	// A different CA gives a different tag.
	other, err := ca.LoadOrCreate(filepath.Join(t.TempDir(), "ca2"))
	if err != nil {
		t.Fatal(err)
	}
	if otherTag, _ := Tag(other.CertPEM(), proxyCA); otherTag == tag {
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

	// Run as the host user, as a session does. Mounted host dirs are then readable.
	ids := strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
	// HOME is a writable volume, as in a session. glab needs a writable
	// config dir under it.
	const home = "/home/stillsuit"
	run := func(env []string, cmd ...string) (string, error) {
		args := []string{"run", "--rm", "--userns=keep-id", "--user", ids,
			"--cap-drop=ALL", "--security-opt=no-new-privileges",
			"--mount", "type=volume,destination=" + home + ",U=true", "-e", "HOME=" + home}
		args = append(args, container.NetworkArgs(container.HostPlatform(t.Context()))...)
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
	for _, cmd := range [][]string{{"gh", "--version"}, {"aws", "--version"}, {"claude", "--version"}, {"/usr/bin/glab", "--version"}} {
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
	o, err := run([]string{"-e", "STILLSUIT_GITHUB_PROXY=http://p:1", "-e", "GITHUB_TOKEN=real", "-e", "NO_PROXY=github.com", "-e", "GH_TELEMETRY=enabled"},
		"sh", "-c", "sed 's#/usr/bin/gh#/usr/bin/env#' /usr/local/lib/stillsuit/bin/gh > /tmp/gh-test && sh /tmp/gh-test")
	if err != nil || !strings.Contains(o, "HTTPS_PROXY=http://p:1\n") || !strings.Contains(o, "GH_TOKEN=stillsuit-dummy-token\n") || !strings.Contains(o, "GH_TELEMETRY=false\n") ||
		strings.Contains(o, "GITHUB_TOKEN=") || strings.Contains(o, "NO_PROXY=") || strings.Contains(o, "no_proxy=") {
		t.Errorf("wrapper: %v %q", err, o)
	}
	// The glab wrapper exits 1 without the token file.
	if o, err := run([]string{"-e", "STILLSUIT_GITLAB_HOST=gitlab.example.com"}, "glab", "--version"); err == nil || !strings.Contains(o, "session has no GitLab token") {
		t.Errorf("glab without token file: %v %q", err, o)
	}
	// With the token file and the var, the wrapper hands the token and the
	// GLAB_* settings to glab and removes the outer token vars. Run a copy
	// with env in place of the real glab.
	o, err = run([]string{"-e", "STILLSUIT_GITLAB_HOST=gitlab.example.com", "-e", "GITLAB_TOKEN=outer", "-e", "GITLAB_ACCESS_TOKEN=outer", "-e", "OAUTH_TOKEN=outer", "-e", "GITLAB_SUBFOLDER=outer"},
		"sh", "-c", "mkdir -p /tmp/gl && echo session-token > /tmp/gl/token && "+
			"sed 's#/usr/bin/glab#/usr/bin/env#; s#/etc/stillsuit/gitlab/token#/tmp/gl/token#' /usr/local/lib/stillsuit/bin/glab > /tmp/glab-test && sh /tmp/glab-test")
	if err != nil || !strings.Contains(o, "GITLAB_TOKEN=session-token\n") || !strings.Contains(o, "GITLAB_HOST=gitlab.example.com\n") ||
		!strings.Contains(o, "GLAB_API_PROTOCOL=https\n") || !strings.Contains(o, "GLAB_GIT_PROTOCOL=https\n") ||
		!strings.Contains(o, "GLAB_NO_PROMPT=1\n") || !strings.Contains(o, "GLAB_CHECK_UPDATE=false\n") ||
		!strings.Contains(o, "GLAB_SEND_TELEMETRY=false\n") || strings.Contains(o, "GITLAB_ACCESS_TOKEN=") ||
		strings.Contains(o, "OAUTH_TOKEN=") || strings.Contains(o, "GITLAB_SUBFOLDER=") || strings.Contains(o, "outer") {
		t.Errorf("glab wrapper: %v %q", err, o)
	}
	// With a context root, GITLAB_SUBFOLDER is set and outer host settings are gone.
	o, err = run([]string{"-e", "STILLSUIT_GITLAB_HOST=gitlab.example.com", "-e", "STILLSUIT_GITLAB_ROOT=git/Sub",
		"-e", "GITLAB_API_HOST=other.example.com", "-e", "GITLAB_URI=https://other.example.com", "-e", "GL_HOST=other.example.com", "-e", "GITLAB_SUBFOLDER=outer"},
		"sh", "-c", "mkdir -p /tmp/gl && echo session-token > /tmp/gl/token && "+
			"sed 's#/usr/bin/glab#/usr/bin/env#; s#/etc/stillsuit/gitlab/token#/tmp/gl/token#' /usr/local/lib/stillsuit/bin/glab > /tmp/glab-test && sh /tmp/glab-test")
	if err != nil || !strings.Contains(o, "GITLAB_SUBFOLDER=git/Sub\n") || !strings.Contains(o, "GITLAB_HOST=gitlab.example.com\n") ||
		strings.Contains(o, "GITLAB_API_HOST=") || strings.Contains(o, "GITLAB_URI=") || strings.Contains(o, "GL_HOST=") || strings.Contains(o, "outer") {
		t.Errorf("glab wrapper with root: %v %q", err, o)
	}
	// A mise shim of the same name does not replace a wrapper, in sh and bash,
	// and for a command started without a shell.
	shims := "mkdir -p /opt/mise/shims && for t in gh glab; do printf '#!/bin/sh\\necho MISE-SHIM\\n' > /opt/mise/shims/$t && chmod 0755 /opt/mise/shims/$t; done && "
	for _, sh := range []string{"sh", "bash"} {
		for _, tool := range []string{"gh", "glab"} {
			o, err = run(nil, sh, "-c", shims+"command -v "+tool)
			if err != nil || o != "/usr/local/lib/stillsuit/bin/"+tool+"\n" {
				t.Errorf("%s: %s with a mise shim: %v %q", sh, tool, err, o)
			}
		}
	}
	for _, tool := range []string{"gh", "glab"} {
		o, err = run(nil, "sh", "-c", shims+"exec env "+tool+" --version")
		if err == nil || !strings.Contains(o, tool+": STILLSUIT_") || strings.Contains(o, "MISE-SHIM") {
			t.Errorf("%s with a mise shim did not refuse: %v %q", tool, err, o)
		}
	}
	o, err = run(nil, "sh", "-c", "echo $DISABLE_AUTOUPDATER")
	if err != nil || strings.TrimSpace(o) != "1" {
		t.Errorf("DISABLE_AUTOUPDATER: %v %q", err, o)
	}
	// A project that installs gh and glab with mise. mise puts the tool bin
	// dir at the shims position in PATH, so the wrapper must still win.
	proj := "set -e; mkdir -p /tmp/tools/bin /tmp/proj; " +
		"for t in gh glab; do printf '#!/bin/sh\\necho MISE-TOOL\\n' > /tmp/tools/bin/$t; chmod 0755 /tmp/tools/bin/$t; done; " +
		"cd /tmp/proj; printf '[tools]\\nnode = \"path:/tmp/tools\"\\n' > mise.toml; "
	o, err = run([]string{"-e", "MISE_TRUSTED_CONFIG_PATHS=/tmp/proj"}, "sh", "-c", proj+"mise x -- sh -c 'command -v gh; command -v glab'")
	if err != nil || o != "/usr/local/lib/stillsuit/bin/gh\n/usr/local/lib/stillsuit/bin/glab\n" {
		t.Errorf("mise x with a mise gh and glab: %v %q", err, o)
	}
}

// With a missing or an empty token file, the glab wrapper exits 1 and the
// git credential helper of the session gives no credential. With a token
// both work. The mount is the read-only gitlab/ dir of the session.
func TestGitLabNoToken(t *testing.T) {
	tag, _, err := TestImage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const host = "gitlab.example.com"
	s, err := session.New(t.TempDir(), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	contrib, err := gitlab.Setup(s, config.GitLab{Host: host})
	if err != nil {
		t.Fatal(err)
	}
	dir := contrib.Mounts[0].Host
	gitEnv := []string{"-e", "GIT_TERMINAL_PROMPT=0", "-e", "GIT_CONFIG_NOSYSTEM=1", "-e", "GIT_CONFIG_COUNT=" + strconv.Itoa(len(contrib.GitConfig))}
	for i, e := range contrib.GitConfig {
		gitEnv = append(gitEnv, "-e", "GIT_CONFIG_KEY_"+strconv.Itoa(i)+"="+e.Key, "-e", "GIT_CONFIG_VALUE_"+strconv.Itoa(i)+"="+e.Value)
	}
	run := func(cmd ...string) (string, error) {
		args := []string{"run", "--rm", "--userns=keep-id", "--user", strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()),
			"--cap-drop=ALL", "--security-opt=no-new-privileges",
			"--mount", "type=volume,destination=/home/stillsuit,U=true", "-e", "HOME=/home/stillsuit",
			"--mount", "type=bind,src=" + dir + ",dst=" + gitlab.ContainerDir + ",ro",
			"-e", "STILLSUIT_GITLAB_HOST=" + host}
		args = append(args, gitEnv...)
		args = append(args, tag)
		args = append(args, cmd...)
		b, err := exec.Command("podman", args...).CombinedOutput()
		return string(b), err
	}
	fill := func() (string, error) {
		return run("sh", "-c", "printf 'protocol=https\nhost="+host+"\n\n' | git credential fill")
	}
	for _, name := range []string{"missing", "empty"} {
		token := filepath.Join(dir, "token")
		if name == "missing" {
			if err := os.Remove(token); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(token, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if o, err := run("glab", "--version"); err == nil || !strings.Contains(o, "session has no GitLab token") {
			t.Errorf("%s token file, glab: %v %q", name, err, o)
		}
		if o, err := fill(); err == nil || strings.Contains(o, "password=") {
			t.Errorf("%s token file, credential fill: %v %q", name, err, o)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("session-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if o, err := fill(); err != nil || !strings.Contains(o, "username=oauth2\n") || !strings.Contains(o, "password=session-token\n") {
		t.Errorf("token file, credential fill: %v %q", err, o)
	}
	if o, err := run("glab", "--version"); err != nil {
		t.Errorf("token file, glab: %v %q", err, o)
	}
}

// The proxy CA is in the system store next to the stillsuit CA. A leaf from
// the proxy CA, as an inspecting proxy would present, is trusted by curl.
// The image has its own tag, with the fixed test proxy CA. It stays after
// the run like the shared test image, so the next run reuses it.
func TestProxyCATrust(t *testing.T) {
	stillsuitCA, err := TestCA()
	if err != nil {
		t.Fatal(err)
	}
	proxyCA, err := TestProxyCA()
	if err != nil {
		t.Fatal(err)
	}
	// The host proxy CA, if set, keeps the build working behind a
	// TLS-inspecting upstream proxy.
	_, hostPEM, err := HostProxyCA()
	if err != nil {
		t.Fatal(err)
	}
	pemFile := filepath.Join(t.TempDir(), "proxy.pem")
	if err := os.WriteFile(pemFile, slices.Concat(hostPEM, []byte{'\n'}, proxyCA.CertPEM()), 0o600); err != nil {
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

	// Run as the host user, as a session does.
	ids := strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
	run := func(cmd ...string) (string, error) {
		args := []string{"run", "--rm", "--userns=keep-id", "--user", ids,
			"--cap-drop=ALL", "--security-opt=no-new-privileges"}
		args = append(args, container.NetworkArgs(container.HostPlatform(t.Context()))...)
		args = append(args, tag)
		b, err := exec.Command("podman", append(args, cmd...)...).CombinedOutput()
		return string(b), err
	}
	if o, err := run("curl", "-fsS", "https://"+host+":"+port+"/"); err != nil || o != "hello" {
		t.Errorf("curl: %v %q", err, o)
	}
	// Tools that ignore the system store read the system bundle through
	// these vars.
	for _, name := range []string{"AWS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE"} {
		if o, err := run("printenv", name); err != nil || strings.TrimSpace(o) != "/etc/ssl/certs/ca-certificates.crt" {
			t.Errorf("%s: %v %q", name, err, o)
		}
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

// The SSH relay against a TCP stub of the agent filter. The stub checks
// the password line and then serves an agent with one key.
func TestSSHRelay(t *testing.T) {
	tag, _, err := TestImage(t.Context())
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kr := agent.NewKeyring()
	if err := kr.Add(agent.AddedKey{PrivateKey: priv, Comment: "stub key"}); err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	const password = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var authFails atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetReadDeadline(time.Now().Add(10 * time.Second))
				line := make([]byte, len(password)+1)
				if _, err := io.ReadFull(conn, line); err != nil || string(line) != password+"\n" {
					authFails.Add(1)
					return
				}
				conn.SetReadDeadline(time.Time{})
				agent.ServeAgent(kr, conn)
			}()
		}
	}()
	addr := "host.containers.internal:" + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)

	// Run as the host user, as a session does. Mounted host dirs are then readable.
	ids := strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
	// HOME is a volume, as in a session, so the start script can set its
	// mode.
	const home = "/home/stillsuit"
	podmanArgs := func(env []string) []string {
		args := []string{"run", "--rm", "--init", "--userns=keep-id", "--user", ids,
			"--cap-drop=ALL", "--security-opt=no-new-privileges",
			"--mount", "type=volume,destination=" + home + ",U=true", "-e", "HOME=" + home}
		args = append(args, container.NetworkArgs(container.HostPlatform(t.Context()))...)
		for _, e := range env {
			args = append(args, "-e", e)
		}
		return append(args, "-e", "SSH_AUTH_SOCK="+container.SSHAuthSock, tag)
	}
	exitCode := func(err error, out string) int {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		} else if err != nil {
			t.Fatalf("podman: %v\n%s", err, out)
		}
		return 0
	}
	run := func(env []string, mode container.SSHMode, cmd ...string) (string, int) {
		args := append(podmanArgs(env), container.SSHStartScript, string(mode))
		b, err := exec.Command("podman", append(args, cmd...)...).CombinedOutput()
		return string(b), exitCode(err, string(b))
	}
	good := []string{session.EnvSSHAgent + "=" + addr, session.EnvSSHAgentPassword + "=" + password}

	o, code := run(good, container.SSHRequired, "sh", "-c", "stat -c '%a %u' /tmp/stillsuit-ssh "+container.SSHAuthSock+" && ssh-add -l && ssh-add -l")
	fp := ssh.FingerprintSHA256(signer.PublicKey())
	if code != 0 || !strings.Contains(o, "700 "+strconv.Itoa(os.Getuid())+"\n600 "+strconv.Itoa(os.Getuid())+"\n") || strings.Count(o, fp+" stub key (ED25519)") != 2 {
		t.Errorf("relay: exit %d\n%s", code, o)
	}
	if n := authFails.Load(); n != 0 {
		t.Errorf("%d auth failures with the right password", n)
	}

	// The command and its args run in place of the script.
	for _, mode := range []container.SSHMode{container.SSHRequired, container.SSHOptional} {
		if o, code := run(good, mode, "sh", "-c", "exit 7"); code != 7 || strings.Contains(o, "warning") {
			t.Errorf("%s: exit code %d, want 7\n%s", mode, code, o)
		}
	}
	// With optional the relay works the same.
	if o, code := run(good, container.SSHOptional, "ssh-add", "-l"); code != 0 || !strings.Contains(o, fp+" stub key (ED25519)") {
		t.Errorf("optional relay: exit %d\n%s", code, o)
	}

	// A wrong password gets no agent. ssh-add fails, the relay stays.
	bad := []string{session.EnvSSHAgent + "=" + addr, session.EnvSSHAgentPassword + "=" + strings.Repeat("0", 64)}
	o, code = run(bad, container.SSHRequired, "sh", "-c", "ssh-add -l; echo rc=$?")
	if code != 0 || strings.Contains(o, fp) || strings.Contains(o, "rc=0") || !strings.Contains(o, "rc=") {
		t.Errorf("wrong password: exit %d\n%s", code, o)
	}
	if n := authFails.Load(); n != 1 {
		t.Errorf("%d auth failures, want 1", n)
	}

	// No filter address: the relay exits, so the socket never shows up.
	o, code = run(nil, container.SSHRequired, "sh", "-c", "echo claude ran")
	if code != container.ExitSSHRelay || strings.Contains(o, "claude ran") || !strings.Contains(o, "SSH relay did not start") {
		t.Errorf("no relay: exit %d\n%s", code, o)
	}
	// With optional the script warns and runs the command.
	o, code = run(nil, container.SSHOptional, "sh", "-c", "echo claude ran; exit 7")
	if code != 7 || !strings.Contains(o, "claude ran") || !strings.Contains(o, "warning: the SSH relay did not start") {
		t.Errorf("no relay, optional: exit %d\n%s", code, o)
	}

	// The mise install of the start script, with a stub mise first in
	// PATH. The stub prints a line on stdout, notes whether the relay
	// socket is there and leaves a marker for the command. The setup
	// makes the files and dirs, sets HOME to 0755 and runs the start
	// script in the project dir /tmp/w/parent/proj.
	const stubMise = `#!/bin/sh
echo "mise-out args=$* pwd=$PWD ceiling=$MISE_CEILING_PATHS"
[ -S ` + container.SSHAuthSock + ` ] && echo mise-sock=yes
touch /tmp/mise-ran
exit "${STUB_MISE_EXIT:-0}"
`
	// The command prints the HOME mode, whether mise ran before it and
	// whether the ceiling is in its env.
	const command = `stat -c "home=%a" "$HOME"; [ -e /tmp/mise-ran ] && echo cmd-after-mise; ` +
		`env | grep -q '^MISE_CEILING_PATHS=' && echo ceiling-in-env; echo claude ran; exit 7`
	// globalDir, if set, is mounted read-only at the global config dir, as
	// in a session with global tools.
	var globalDir string
	runMise := func(files []string, miseExit string) (stdout, stderr string, code int) {
		setup := `set -e
mkdir -p /tmp/bin /tmp/w/parent/proj /tmp/w/added
chmod 755 "$HOME"
printf '%s' "$STUB_MISE" > /tmp/bin/mise
chmod 755 /tmp/bin/mise
cd /tmp/w
for f in "$@"; do mkdir -p "$(dirname "$f")"; : > "$f"; done
cd /tmp/w/parent/proj
PATH=/tmp/bin:$PATH exec ` + container.SSHStartScript + ` ` + string(container.SSHRequired) + ` sh -c "$STUB_CMD"`
		env := append(append([]string(nil), good...), "STUB_MISE="+stubMise, "STUB_MISE_EXIT="+miseExit, "STUB_CMD="+command)
		args := podmanArgs(env)
		if globalDir != "" {
			args = slices.Insert(args, len(args)-1, "-v", globalDir+":"+container.MiseConfigDir+":ro")
		}
		args = append(args, append([]string{"sh", "-c", setup, "setup"}, files...)...)
		var so, se bytes.Buffer
		cmd := exec.Command("podman", args...)
		cmd.Stdout, cmd.Stderr = &so, &se
		err := cmd.Run()
		return so.String(), se.String(), exitCode(err, so.String()+se.String())
	}
	const wantRan = "mise-out args=install pwd=/tmp/w/parent/proj ceiling=/tmp/w/parent\nmise-sock=yes\n"
	for _, f := range container.MiseConfigFiles {
		so, se, code := runMise([]string{"parent/proj/" + f}, "0")
		if code != 7 || so != "home=700\ncmd-after-mise\nclaude ran\n" || !strings.Contains(se, wantRan) {
			t.Errorf("mise with %s: exit %d\nstdout:\n%s\nstderr:\n%s", f, code, so, se)
		}
	}
	for name, files := range map[string][]string{
		"no config":            nil,
		"config in the parent": {"parent/mise.toml"},
		"config in added dir":  {"added/mise.toml"},
	} {
		so, se, code := runMise(files, "0")
		if code != 7 || so != "home=700\nclaude ran\n" || strings.Contains(se, "mise") {
			t.Errorf("%s: exit %d\nstdout:\n%s\nstderr:\n%s", name, code, so, se)
		}
	}
	// A failed install exits 123 before the command runs.
	so, se, code := runMise([]string{"parent/proj/mise.toml"}, "1")
	if code != container.ExitMise || strings.Contains(so, "claude ran") || !strings.Contains(se, "mise install failed with exit 1") {
		t.Errorf("failed mise: exit %d\nstdout:\n%s\nstderr:\n%s", code, so, se)
	}
	// A mise exit above 128 passes through.
	for _, c := range []int{130, 143} {
		so, se, code := runMise([]string{"parent/proj/mise.toml"}, strconv.Itoa(c))
		if code != c || strings.Contains(so, "claude ran") || strings.Contains(se, "mise install failed") {
			t.Errorf("mise exit %d: exit %d\nstdout:\n%s\nstderr:\n%s", c, code, so, se)
		}
	}
	// With the global config mounted, mise install runs in a project dir
	// without a mise config too. The dir is under the host home, because
	// podman machine shares the home dir, not /tmp.
	hostHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	gdir, err := os.MkdirTemp(hostHome, ".stillsuit-test-global-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(gdir) })
	if err := os.WriteFile(filepath.Join(gdir, "config.toml"), []byte("[tools]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	globalDir = gdir
	for name, files := range map[string][]string{"no config": nil, "config in the parent": {"parent/mise.toml"}} {
		so, se, code := runMise(files, "0")
		if code != 7 || so != "home=700\ncmd-after-mise\nclaude ran\n" || !strings.Contains(se, wantRan) {
			t.Errorf("global config, %s: exit %d\nstdout:\n%s\nstderr:\n%s", name, code, so, se)
		}
	}
	so, se, code = runMise(nil, "1")
	if code != container.ExitMise || strings.Contains(so, "claude ran") || !strings.Contains(se, "mise install failed with exit 1") {
		t.Errorf("global config, failed mise: exit %d\nstdout:\n%s\nstderr:\n%s", code, so, se)
	}
	globalDir = ""

	// A HOME whose mode cannot be set gets a warning, the command runs.
	o, code = run(append(append([]string(nil), good...), "HOME=/"), container.SSHOptional, "sh", "-c", "echo claude ran; exit 7")
	if code != 7 || !strings.Contains(o, "claude ran") || !strings.Contains(o, "stillsuit: warning: could not set / to mode 0700") {
		t.Errorf("HOME mode: exit %d\n%s", code, o)
	}
}
