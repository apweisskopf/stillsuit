package image

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"stillsuit/internal/ca"
	"stillsuit/internal/container"
	"stillsuit/internal/session"
)

func TestTagStableAndSensitive(t *testing.T) {
	a, err := Tag([]byte("cert-a"), nil)
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := Tag([]byte("cert-a"), nil)
	b, _ := Tag([]byte("cert-b"), nil)
	if a != a2 {
		t.Errorf("tag not stable: %s vs %s", a, a2)
	}
	if a == b {
		t.Errorf("tag ignores the CA cert: %s", a)
	}
	if !strings.HasPrefix(a, "stillsuit:") {
		t.Errorf("bad tag %q", a)
	}
}

func TestEnsureRejectsEmptyCA(t *testing.T) {
	if _, err := Ensure(t.Context(), Options{}); err == nil {
		t.Fatal("want error")
	}
}

func TestTagDependsOnFiles(t *testing.T) {
	base := fstest.MapFS{
		"files/Containerfile": {Data: []byte("FROM x")},
		"files/gh-wrapper.sh": {Data: []byte("#!/bin/sh")},
	}
	a, err := tag(base, []byte("ca"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(fstest.MapFS){
		"containerfile": func(m fstest.MapFS) { m["files/Containerfile"] = &fstest.MapFile{Data: []byte("FROM y")} },
		"wrapper":       func(m fstest.MapFS) { m["files/gh-wrapper.sh"] = &fstest.MapFile{Data: []byte("#!/bin/bash")} },
		"rename": func(m fstest.MapFS) {
			m["files/renamed.sh"] = m["files/gh-wrapper.sh"]
			delete(m, "files/gh-wrapper.sh")
		},
		"new file": func(m fstest.MapFS) { m["files/extra"] = &fstest.MapFile{Data: []byte("x")} },
	} {
		m := fstest.MapFS{}
		for k, v := range base {
			m[k] = v
		}
		mod(m)
		if b, _ := tag(m, []byte("ca"), nil); b == a {
			t.Errorf("%s change does not change the tag", name)
		}
	}
}

// The Containerfile COPY sources must exist in the embedded files, or the
// build fails.
func TestContainerfileCopySources(t *testing.T) {
	data, err := files.ReadFile("files/Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[0] != "COPY" {
			continue
		}
		for _, src := range f[1 : len(f)-1] {
			if src == "ca.crt" || src == "proxy-ca.crt" {
				continue // written by build
			}
			n++
			if _, err := fs.Stat(files, "files/"+src); err != nil {
				t.Errorf("COPY source %s: %v", src, err)
			}
		}
	}
	if n == 0 {
		t.Error("no COPY source found, the check is broken")
	}
}

func TestContainerfileUsesRefreshArg(t *testing.T) {
	data, err := files.ReadFile("files/Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	var declared, used bool
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "ARG "+refreshBuildArg {
			declared = true
		}
		if strings.HasPrefix(line, "RUN ") && (strings.Contains(line, "${"+refreshBuildArg+"}") || strings.Contains(line, "$"+refreshBuildArg)) {
			used = true
		}
	}
	if !declared {
		t.Errorf("Containerfile has no ARG %s", refreshBuildArg)
	}
	if !used {
		t.Errorf("no RUN line uses %s", refreshBuildArg)
	}
}

// fakePodman puts a script named podman first in PATH. It records its args
// (one per line) and the proxy env in the returned dir, then runs body.
func fakePodman(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + dir + "/calls'\nprintf '%s\\n' \"$HTTPS_PROXY\" > '" + dir + "/proxy'\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func TestEnsureExistingImage(t *testing.T) {
	dir := fakePodman(t, "exit 0")
	tag, err := Ensure(t.Context(), Options{CACertPEM: []byte("ca")})
	if err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if strings.Contains(string(calls), "build") {
		t.Errorf("built an existing image:\n%s", calls)
	}
	if !strings.Contains(string(calls), tag) {
		t.Errorf("exists check lacks the tag:\n%s", calls)
	}
}

func TestEnsureBuildsOnExit1(t *testing.T) {
	// $5 is the Containerfile path in `build -t TAG -f PATH ...`.
	dir := fakePodman(t, `if [ "$1" = image ]; then exit 1; fi
echo building
d=$(dirname "$5")
test -f "$d/ca.crt" && test -f "$d/proxy-ca.crt" && test -f "$d/gh-wrapper.sh" && echo files-ok`)
	t.Setenv("HTTPS_PROXY", "http://localhost:3128")
	t.Setenv("NO_PROXY", "")
	t.Setenv("HTTP_PROXY", "")
	var out bytes.Buffer
	if _, err := Ensure(t.Context(), Options{CACertPEM: []byte("ca"), Out: &out}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	c := string(calls)
	if !strings.Contains(c, "\nbuild\n") && !strings.HasPrefix(c, "build\n") {
		t.Errorf("no build call:\n%s", c)
	}
	if strings.Contains(c, "--no-cache") || strings.Contains(c, "--pull") {
		t.Errorf("rebuild flags without Rebuild:\n%s", c)
	}
	if !strings.Contains(c, "--build-arg\nHTTPS_PROXY\n") || strings.Contains(c, "localhost") || strings.Contains(c, "HTTP_PROXY\n--") {
		t.Errorf("proxy build args:\n%s", c)
	}
	if !strings.Contains(out.String(), "files-ok") {
		t.Errorf("build dir lacks files:\n%s", out.String())
	}
	if p, _ := os.ReadFile(filepath.Join(dir, "proxy")); strings.TrimSpace(string(p)) != "http://host.containers.internal:3128" {
		t.Errorf("proxy in build env: %q", p)
	}
}

func TestEnsureRebuildSkipsExists(t *testing.T) {
	dir := fakePodman(t, "exit 0")
	if _, err := Ensure(t.Context(), Options{CACertPEM: []byte("ca"), Rebuild: true}); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	c := string(calls)
	if strings.Contains(c, "exists") || strings.Contains(c, "--no-cache") || !strings.Contains(c, "--pull=newer\n") {
		t.Errorf("calls:\n%s", c)
	}
}

func TestEnsureRebuildAllSkipsExists(t *testing.T) {
	dir := fakePodman(t, "exit 0")
	if _, err := Ensure(t.Context(), Options{CACertPEM: []byte("ca"), Rebuild: true, RebuildAll: true}); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	c := string(calls)
	if strings.Contains(c, "exists") || !strings.Contains(c, "--no-cache\n--pull=newer\n") {
		t.Errorf("calls:\n%s", c)
	}
}

func refreshArg(t *testing.T, args []string) string {
	t.Helper()
	for i, a := range args {
		if v, ok := strings.CutPrefix(a, refreshBuildArg+"="); ok && i > 0 && args[i-1] == "--build-arg" && v != "" {
			return v
		}
	}
	t.Fatalf("no refresh build arg: %v", args)
	return ""
}

func TestBuildArgsRefreshAndCacheFlags(t *testing.T) {
	plain, _ := buildArgs("/d", "t:1", false, false, nil)
	again, _ := buildArgs("/d", "t:1", false, false, nil)
	if refreshArg(t, plain) == refreshArg(t, again) {
		t.Error("refresh arg is the same on two builds")
	}
	rebuild, _ := buildArgs("/d", "t:1", true, false, nil)
	both, _ := buildArgs("/d", "t:1", true, true, nil)
	all, _ := buildArgs("/d", "t:1", false, true, nil)
	refreshArg(t, rebuild)
	if slices.Contains(plain, "--no-cache") || slices.Contains(plain, "--pull=newer") {
		t.Errorf("plain build: %v", plain)
	}
	if slices.Contains(rebuild, "--no-cache") || !slices.Contains(rebuild, "--pull=newer") {
		t.Errorf("rebuild: %v", rebuild)
	}
	for _, a := range [][]string{both, all} {
		refreshArg(t, a)
		if !slices.Contains(a, "--no-cache") || !slices.Contains(a, "--pull=newer") {
			t.Errorf("rebuild all: %v", a)
		}
	}
}

func TestEnsureErrorsCarryOutput(t *testing.T) {
	fakePodman(t, `if [ "$1" = image ]; then echo "storage is broken" >&2; exit 2; fi`)
	_, err := Ensure(t.Context(), Options{CACertPEM: []byte("ca")})
	if err == nil || !strings.Contains(err.Error(), "storage is broken") {
		t.Errorf("exists error: %v", err)
	}

	fakePodman(t, `if [ "$1" = image ]; then exit 1; fi
i=0; while [ $i -lt 400 ]; do echo "filler line $i"; i=$((i+1)); done
echo "E: package not found" >&2; exit 100`)
	_, err = Ensure(t.Context(), Options{CACertPEM: []byte("ca")})
	if err == nil || !strings.Contains(err.Error(), "package not found") || strings.Contains(err.Error(), "filler line 0\n") {
		t.Errorf("build error: %v", err)
	}
}

func TestBuildArgsSecretsOnlyInEnv(t *testing.T) {
	host := []string{
		"HTTPS_PROXY=http://u:pw@127.0.0.1:3128", "no_proxy=localhost,x.com", "PATH=/bin", "AWS_SECRET_ACCESS_KEY=s",
	}
	args, env := buildArgs("/d", "t:1", false, false, host)
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "pw") || strings.Contains(joined, "3128") || strings.Contains(joined, "AWS_") {
		t.Errorf("value in args: %s", joined)
	}
	if !strings.Contains(joined, "--build-arg HTTPS_PROXY") || !strings.Contains(joined, "--build-arg no_proxy") {
		t.Errorf("args: %s", joined)
	}
	if strings.Contains(joined, "--build-arg PATH") {
		t.Errorf("non-proxy build arg: %s", joined)
	}
	got := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	if got["HTTPS_PROXY"] != "http://u:pw@host.containers.internal:3128" || got["no_proxy"] != "localhost,x.com" {
		t.Errorf("env: %v", got)
	}
}

func TestTagDependsOnProxyCA(t *testing.T) {
	none, _ := Tag([]byte("ca"), nil)
	empty, _ := Tag([]byte("ca"), []byte{})
	a, _ := Tag([]byte("ca"), []byte("proxy-a"))
	a2, _ := Tag([]byte("ca"), []byte("proxy-a"))
	b, _ := Tag([]byte("ca"), []byte("proxy-b"))
	if none != empty {
		t.Errorf("empty proxy CA changes the tag: %s vs %s", none, empty)
	}
	if a == none || a != a2 || a == b {
		t.Errorf("tags: none=%s a=%s a2=%s b=%s", none, a, a2, b)
	}
}

// Without a proxy CA the tag is the hash scheme from before the option, so
// existing images stay valid.
func TestTagWithoutProxyCAMatchesOldScheme(t *testing.T) {
	fsys := fstest.MapFS{"files/Containerfile": {Data: []byte("FROM x")}}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%d\x00", "files/Containerfile", 6)
	h.Write([]byte("FROM x"))
	fmt.Fprintf(h, "ca\x00%d\x00", 2)
	h.Write([]byte("ca"))
	want := "stillsuit:" + hex.EncodeToString(h.Sum(nil))[:12]
	if got, _ := tag(fsys, []byte("ca"), nil); got != want {
		t.Errorf("tag = %s, want %s", got, want)
	}
}

func TestLoadProxyCA(t *testing.T) {
	c, err := ca.LoadOrCreate(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	key := []byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n")
	bad := []byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n")

	got, err := LoadProxyCA(write("ok.pem", append(append([]byte("# note\n"), key...), c.CertPEM()...)))
	if err != nil || !bytes.Contains(got, c.CertPEM()) {
		t.Errorf("valid file: %v", err)
	}
	for name, data := range map[string][]byte{
		"empty": nil, "text": []byte("hello"), "key only": key, "bad cert": bad,
	} {
		if _, err := LoadProxyCA(write(name+".pem", data)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if _, err := LoadProxyCA(filepath.Join(dir, "missing.pem")); err == nil {
		t.Error("missing file: want error")
	}
}

func TestEnsureBuildWritesProxyCA(t *testing.T) {
	// $5 is the Containerfile path in `build -t TAG -f PATH ...`.
	fakePodman(t, `if [ "$1" = image ]; then exit 1; fi
d=$(dirname "$5")
cat "$d/proxy-ca.crt"; echo "size=$(wc -c < "$d/proxy-ca.crt" | tr -d ' ')"`)
	var out bytes.Buffer
	if _, err := Ensure(t.Context(), Options{CACertPEM: []byte("ca"), ProxyCAPEM: []byte("PROXY"), Out: &out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "PROXY") {
		t.Errorf("proxy CA not in build dir:\n%s", out.String())
	}
	out.Reset()
	if _, err := Ensure(t.Context(), Options{CACertPEM: []byte("ca"), Out: &out}); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "size=0" {
		t.Errorf("proxy-ca.crt not empty without a proxy CA:\n%s", out.String())
	}
}

// The start script, the relay, the Containerfile and the container package
// agree on the paths and the exit code.
func TestSSHRelayPaths(t *testing.T) {
	read := func(name string) string {
		b, err := files.ReadFile("files/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	start, relay, cf := read("ssh-start.sh"), read("ssh-relay.py"), read("Containerfile")
	if !strings.Contains(start, "sock="+container.SSHAuthSock+"\n") {
		t.Errorf("start script does not use %s", container.SSHAuthSock)
	}
	if !strings.Contains(relay, `SOCK = SOCK_DIR + "/agent.sock"`) || !strings.Contains(relay, `SOCK_DIR = "`+filepath.Dir(container.SSHAuthSock)+`"`) {
		t.Errorf("relay does not use %s", container.SSHAuthSock)
	}
	if !strings.Contains(start, "exit "+strconv.Itoa(container.ExitSSHRelay)+"\n") {
		t.Errorf("start script does not exit %d", container.ExitSSHRelay)
	}
	if !strings.HasSuffix(start, "\nexec \"$@\"\n") {
		t.Error("start script does not end with exec \"$@\"")
	}
	if !strings.Contains(start, "/usr/bin/python3 -I /usr/local/lib/stillsuit/ssh-relay.py &") {
		t.Error("start script does not run the relay with /usr/bin/python3")
	}
	for _, want := range []string{
		"COPY ssh-relay.py /usr/local/lib/stillsuit/ssh-relay.py\n",
		"COPY ssh-start.sh " + container.SSHStartScript + "\n",
	} {
		if !strings.Contains(cf, want) {
			t.Errorf("Containerfile has no %q", want)
		}
	}
	for _, env := range []string{session.EnvSSHAgent, session.EnvSSHAgentPassword} {
		if !strings.Contains(relay, `"`+env+`"`) {
			t.Errorf("relay does not read %s", env)
		}
	}
}
