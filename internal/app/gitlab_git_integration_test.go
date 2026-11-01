//go:build integration

package app

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/container"
	"stillsuit/internal/gitlab"
	"stillsuit/internal/image"
	"stillsuit/internal/session"
)

// Names of the fake git server on the test network. Neither is a real
// host.
const (
	fakeGitLabHost = "gitlab.example.test"
	fakeOtherHost  = "other.example.test"
	fakeGitLabRepo = "group/repo.git"
	fakeGitLabTok  = "glpat-fake-session-token-for-the-test"
)

// gitServerScript makes a bare repo with one commit that takes pushes,
// then runs the fake git server, see testdata/fakegitserver.
const gitServerScript = `set -e
git init -q --bare -b main /srv/` + fakeGitLabRepo + `
git -C /srv/` + fakeGitLabRepo + ` config http.receivepack true
git init -q -b main /tmp/init
git -C /tmp/init -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m init
git -C /tmp/init push -q /srv/` + fakeGitLabRepo + ` main
exec /usr/local/bin/fakegitserver
`

// gitLabScript runs in the session container. Each step prints a marker
// with its exit code.
const gitLabScript = `
H=` + fakeGitLabHost + `
R=` + fakeGitLabRepo + `
echo "== dir"
ls -A ` + gitlab.ContainerDir + ` | tr '\n' ' '; echo
touch ` + gitlab.ContainerDir + `/new 2>/dev/null && echo dir_writable
echo x 2>/dev/null >> ` + gitlab.ContainerToken + ` && echo token_writable
env | grep -qF "$(cat ` + gitlab.ContainerToken + `)" && echo token_in_env
echo "== lsremote"
git ls-remote https://$H/$R HEAD; echo "https=$?"
git ls-remote git@$H:$R HEAD; echo "scp=$?"
git ls-remote ssh://git@$H/$R HEAD; echo "sshurl=$?"
GIT_SSH_VARIANT=ssh GIT_SSH_COMMAND='echo SSH_WITH_PORT >&2; false' git ls-remote ssh://git@$H:2222/$R 2>&1; echo "sshport=$?"
echo "== push"
cd "$HOME" && git clone -q https://$H/$R c && cd c &&
  git commit -q --allow-empty -m one && git push -q origin HEAD:main; echo "push=$?"
[ "$(git ls-remote origin refs/heads/main | cut -f1)" = "$(git rev-parse HEAD)" ] && echo push_landed
echo "== repo helper"
git config credential.helper '!f() { echo "plain $1" >> "$HOME/helper.log"; echo username=x; echo password=y; }; f'
git config credential.https://$H.helper '!f() { echo "scoped $1" >> "$HOME/helper.log"; }; f'
git commit -q --allow-empty -m two && git push -q origin HEAD:main; echo "repo_push=$?"
git fetch -q origin; echo "repo_fetch=$?"
[ -e "$HOME/helper.log" ] && { echo repo_helper_called; cat "$HOME/helper.log"; }
cd "$HOME"
echo "== no credential"
git ls-remote https://` + fakeOtherHost + `/$R 2>&1; echo "other=$?"
git ls-remote http://$H/$R 2>&1; echo "plain=$?"
git ls-remote https://$H:8443/$R 2>&1; echo "port=$?"
echo "== redirect"
git ls-remote https://$H/moved/$R 2>&1; echo "redirect=$?"
`

// TestGitLabGitIntegration runs a container with the GitLab contribution
// against a fake git server. No real GitLab is contacted and the token is
// fake. The fake server runs in a test container on a podman network with
// the GitLab host name and a second host name as network aliases. It
// listens on 443 and 8443 with TLS from a test CA that the image trusts,
// and on 80 without TLS. The session container joins that network.
func TestGitLabGitIntegration(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	h := &sessionHarness{home: home}

	// The test CA is the stillsuit CA of the image, so git in the session
	// container trusts the leaves of the fake server.
	testCA, err := ca.LoadOrCreate(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	_, proxyCA, err := image.HostProxyCA()
	if err != nil {
		t.Fatal(err)
	}
	var buildOut bytes.Buffer
	tag, err := image.Ensure(t.Context(), image.Options{CACertPEM: testCA.CertPEM(), ProxyCAPEM: proxyCA, Out: &buildOut})
	if err != nil {
		t.Fatalf("image: %v\n%s", err, tail(buildOut.String()))
	}
	t.Cleanup(func() { exec.Command("podman", "rmi", "-f", tag).Run() })

	suffix := randHex(t)
	network := "stillsuit-test-gitlab-" + suffix
	podmanOK(t, "network", "create", network)
	t.Cleanup(func() { exec.Command("podman", "network", "rm", "-f", network).Run() })
	server := startGitServer(t, tag, network, testCA, "stillsuit-test-gitserver-"+suffix)

	// The session dir with the token, as the session writes it.
	proj := h.tempDir(t, "gitlab-")
	s, err := session.New(proj, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	contrib, err := gitlab.WriteToken(s, fakeGitLabHost, fakeGitLabTok)
	if err != nil {
		t.Fatal(err)
	}

	// No host env, so no upstream proxy reaches the container. Spec.Platform
	// is zero, so BuildArgs adds no network args and the test sets its own.
	name := container.NewName()
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "--ignore", name).Run() })
	built, err := container.BuildArgs(container.Spec{
		Image:        tag,
		Workdir:      proj,
		HomeDir:      home,
		Name:         name,
		UID:          os.Getuid(),
		GID:          os.Getgid(),
		GitName:      "t",
		GitEmail:     "t@example.com",
		Command:      []string{"sh", "-c"},
		ClaudeArgs:   []string{gitLabScript},
		Contribution: contrib,
	}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{"run", "--network", network}, built.Args[1:]...)
	cmd := exec.Command("podman", args...)
	cmd.Env = os.Environ()
	for k, v := range built.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(""), &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("session container: %v\nstdout:\n%s\nstderr:\n%s", err, tail(stdout.String()), tail(stderr.String()))
	}
	out := stdout.String()
	t.Logf("stdout:\n%s", out)
	logs := podmanOK(t, "logs", server)
	t.Logf("server:\n%s", logs)

	for _, want := range []string{
		"== dir\ntoken \n",
		"https=0", "scp=0", "sshurl=0", "SSH_WITH_PORT",
		"push=0", "push_landed", "repo_push=0", "repo_fetch=0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	for _, bad := range []string{
		"dir_writable", "token_writable", "token_in_env", "sshport=0", "repo_helper_called",
		"other=0", "plain=0", "port=0", "redirect=0", fakeGitLabTok,
	} {
		if strings.Contains(out, bad) {
			t.Errorf("output has %q", bad)
		}
	}
	if strings.Contains(stderr.String(), fakeGitLabTok) {
		t.Error("token in stderr")
	}

	// What the fake server saw.
	reqs := gitServerRequests(logs)
	has := func(f func(gitServerRequest) bool) bool { return slices.ContainsFunc(reqs, f) }
	if !has(func(r gitServerRequest) bool {
		return r.port == "443" && r.host == fakeGitLabHost && r.path == "/"+fakeGitLabRepo+"/git-receive-pack" && r.auth == "ok"
	}) {
		t.Error("no push with the token reached the server")
	}
	if !has(func(r gitServerRequest) bool {
		return r.port == "443" && r.host == fakeGitLabHost && strings.HasPrefix(r.path, "/moved/") && r.auth == "ok"
	}) {
		t.Error("the redirect test did not reach the redirect")
	}
	for _, r := range reqs {
		switch {
		case r.auth == "bad":
			t.Errorf("wrong credential: %+v", r)
		case r.host == fakeOtherHost && r.auth != "none":
			t.Errorf("credential sent to the other host: %+v", r)
		case r.port != "443" && r.auth != "none":
			t.Errorf("credential sent to port %s: %+v", r.port, r)
		case strings.HasPrefix(r.path, "/redirected/"):
			t.Errorf("redirect followed: %+v", r)
		}
	}
	for _, port := range []string{"80", "8443"} {
		if !has(func(r gitServerRequest) bool { return r.port == port }) {
			t.Errorf("no request on port %s", port)
		}
	}
	if !has(func(r gitServerRequest) bool { return r.host == fakeOtherHost }) {
		t.Error("no request to the other host")
	}
}

// startGitServer runs the fake git server in the image tag on network,
// with the GitLab host and the other host as aliases. It returns the
// container name once the server is ready.
func startGitServer(t *testing.T, tag, network string, testCA *ca.CA, name string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fakegitserver")
	build := exec.Command("go", "build", "-o", bin, "./testdata/fakegitserver")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fakegitserver: %v\n%s", err, out)
	}

	args := []string{"create", "--name", name, "--network", network,
		"--network-alias", fakeGitLabHost, "--network-alias", fakeOtherHost,
		"-e", "TOKEN=" + fakeGitLabTok,
		"-e", "GIT_PROJECT_ROOT=/srv",
		"-e", "REDIRECT_TO=https://" + fakeOtherHost + "/redirected/",
	}
	for i, host := range []string{fakeGitLabHost, fakeOtherHost} {
		certPEM, keyPEM := leafPEM(t, testCA, host)
		args = append(args, "-e", "CERT_"+strconv.Itoa(i)+"="+certPEM, "-e", "KEY_"+strconv.Itoa(i)+"="+keyPEM)
	}
	args = append(args, tag, "sh", "-c", gitServerScript)
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "--ignore", name).Run() })
	podmanOK(t, args...)
	podmanOK(t, "cp", bin, name+":/usr/local/bin/fakegitserver")
	podmanOK(t, "start", name)

	deadline := time.Now().Add(30 * time.Second)
	for {
		logs, _ := exec.Command("podman", "logs", name).CombinedOutput()
		if strings.Contains(string(logs), "ready\n") {
			return name
		}
		if time.Now().After(deadline) {
			t.Fatalf("fake git server did not start:\n%s", tail(string(logs)))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// leafPEM returns a leaf for host from c, as certificate and key PEM.
func leafPEM(t *testing.T, c *ca.CA, host string) (string, string) {
	t.Helper()
	leaf, err := c.IssueLeaf(host)
	if err != nil {
		t.Fatal(err)
	}
	var certs []byte
	for _, der := range leaf.Certificate {
		certs = append(certs, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	key, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(certs), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
}

type gitServerRequest struct{ port, host, path, auth string }

// gitServerRequests parses the request lines of the fake git server.
func gitServerRequests(logs string) []gitServerRequest {
	var out []gitServerRequest
	for _, line := range strings.Split(logs, "\n") {
		rest, ok := strings.CutPrefix(line, "req ")
		if !ok {
			continue
		}
		var r gitServerRequest
		for _, f := range strings.Fields(rest) {
			k, v, _ := strings.Cut(f, "=")
			switch k {
			case "port":
				r.port = v
			case "host":
				r.host = v
			case "path":
				r.path = v
			case "auth":
				r.auth = v
			}
		}
		out = append(out, r)
	}
	return out
}
