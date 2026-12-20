package image

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/container"
	"stillsuit/internal/gitlab"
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
	if !strings.HasPrefix(a, repo+":") {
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

// Some tools ignore the system store, so the image must point them at the
// system bundle that holds both CAs.
func TestContainerfileSetsCABundleVars(t *testing.T) {
	data, err := files.ReadFile("files/Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	for _, name := range []string{"AWS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE"} {
		want := "ENV " + name + "=/etc/ssl/certs/ca-certificates.crt"
		if !slices.Contains(lines, want) {
			t.Errorf("Containerfile has no %q", want)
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
	lines := strings.Split(string(data), "\n")
	argAt, copyAt, installAt := -1, -1, -1
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "ARG "+refreshBuildArg {
			declared = true
			argAt = i
		}
		if strings.HasPrefix(line, "COPY glab-install.sh ") {
			copyAt = i
		}
		if strings.Contains(line, "glab-install.sh") && strings.HasPrefix(line, "&&") {
			installAt = i
		}
		if strings.HasPrefix(line, "RUN ") && (strings.Contains(line, "${"+refreshBuildArg+"}") || strings.Contains(line, "$"+refreshBuildArg)) {
			used = true
		}
	}
	// The install script is copied before the arg and runs in the refresh
	// layer, after it.
	if copyAt < 0 || argAt < 0 || installAt < 0 || copyAt > argAt || installAt < argAt {
		t.Errorf("glab install order: copy line %d, arg line %d, install line %d", copyAt, argAt, installAt)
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

// The full image IDs of the fake podman of idBody.
const (
	oldID = "1111111111111111111111111111111111111111111111111111111111111111"
	newID = "2222222222222222222222222222222222222222222222222222222222222222"
)

// idBody is the start of a fake podman body for the image ID. A build
// leaves a mark. `image inspect` prints old before a build and newID
// after it. With old empty it fails before a build, as for a missing tag.
func idBody(old string) string {
	return `d=$(dirname "$0")
if [ "$1" = build ]; then touch "$d/built"; fi
if [ "$1" = image ] && [ "$2" = inspect ]; then
  if [ -e "$d/built" ]; then echo ` + newID + `; exit 0; fi
  if [ -n "` + old + `" ]; then echo ` + old + `; exit 0; fi
  echo "image not known" >&2; exit 125
fi
`
}

func TestEnsureExistingImage(t *testing.T) {
	dir := fakePodman(t, idBody(oldID)+"exit 0")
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
	dir := fakePodman(t, idBody("")+`if [ "$1" = image ]; then exit 1; fi
echo building
echo "build-proxy=$HTTPS_PROXY"
d=$(dirname "$5")
test -f "$d/ca.crt" && test -f "$d/proxy-ca.crt" && test -f "$d/gh-wrapper.sh" && test -f "$d/glab-wrapper.sh" && test -f "$d/glab-install.sh" && echo files-ok`)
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
	// The image ID read after the build sees the host env, so the proxy
	// file of fakePodman does not show the build env.
	if !strings.Contains(out.String(), "build-proxy=http://host.containers.internal:3128\n") {
		t.Errorf("proxy in build env:\n%s", out.String())
	}
}

func TestEnsureRebuildSkipsExists(t *testing.T) {
	dir := fakePodman(t, idBody("")+"exit 0")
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
	dir := fakePodman(t, idBody("")+"exit 0")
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
	// Integration builds set testRefresh. Check the value of a real run.
	defer func(v string) { testRefresh = v }(testRefresh)
	testRefresh = ""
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
	want := repo + ":" + hex.EncodeToString(h.Sum(nil))[:12]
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
	fakePodman(t, idBody("")+`if [ "$1" = image ]; then exit 1; fi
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
	if !strings.Contains(start, "\n"+string(container.SSHRequired)+" | "+string(container.SSHOptional)+") ;;\n") ||
		!strings.Contains(start, `if [ "$mode" = `+string(container.SSHOptional)+" ]; then\n") {
		t.Errorf("start script does not know the modes %s and %s", container.SSHRequired, container.SSHOptional)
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

// The start script checks the same mise config files as the host, sets
// the HOME mode first and runs mise install after the relay and before the
// command.
func TestStartScriptMise(t *testing.T) {
	b, err := files.ReadFile("files/ssh-start.sh")
	if err != nil {
		t.Fatal(err)
	}
	start := string(b)
	i := strings.Index(start, "\nfor f in ")
	if i < 0 {
		t.Fatal("start script has no mise config loop")
	}
	loop, _, _ := strings.Cut(start[i+len("\nfor f in "):], "; do\n")
	if got := strings.Fields(loop); !slices.Equal(got, container.MiseConfigFiles) {
		t.Errorf("start script checks %q, want %q", got, container.MiseConfigFiles)
	}
	if !strings.Contains(start, "\n    if [ -f \"$f\" ]; then\n") {
		t.Error("start script does not test the files with -f")
	}
	if !strings.Contains(start, "exit "+strconv.Itoa(container.ExitMise)+"\n") {
		t.Errorf("start script does not exit %d", container.ExitMise)
	}
	// The ceiling is a prefix of the command, so it is not in the env of
	// claude. mise stdout goes to stderr.
	install := `MISE_CEILING_PATHS=$(dirname "$(pwd -P)") mise install >&2` + "\n"
	if !strings.Contains(start, install) || strings.Count(start, "MISE_CEILING_PATHS=") != 1 ||
		strings.Contains(start, "export") {
		t.Error("start script does not run mise install with the ceiling for this command only")
	}
	if !strings.Contains(start, "if [ \"$rc\" -gt 128 ]; then\n        exit \"$rc\"\n") {
		t.Error("start script does not pass a mise exit above 128 through")
	}
	// The generated global config makes mise install run too, after the
	// config files and without one.
	if !strings.Contains(start, "\nif [ -z \"$run_mise\" ] && [ -f /etc/stillsuit/mise/config.toml ]; then\n    run_mise=1\n") ||
		!strings.Contains(start, "\nif [ -n \"$run_mise\" ]; then\n") ||
		!strings.Contains(start, "[ -f "+container.MiseConfigDir+"/config.toml ]") {
		t.Error("start script does not run mise install when the global config exists")
	}
	if !strings.Contains(start, "mkdir -p ~/.terraform.d") ||
		!strings.Contains(start, "ln -sfn /etc/stillsuit/tfc/default.tfrc.json ~/.terraform.d/credentials.tfrc.json") ||
		!strings.Contains(start, "warning: could not link ~/.terraform.d/credentials.tfrc.json") {
		t.Error("start script does not create ~/.terraform.d and the link with a warning")
	}
	order := []string{
		"\nif ! chmod 700 \"$HOME\"; then\n",
		"\nif ! mkdir -p ~/.terraform.d ",
		"\nmode=$1\n",
		"/usr/bin/python3 -I /usr/local/lib/stillsuit/ssh-relay.py &",
		"\nwhile [ ! -S \"$sock\" ]; do\n",
		install,
		"\nexec \"$@\"\n",
	}
	last := -1
	for _, o := range order {
		j := strings.Index(start, o)
		if j <= last {
			t.Errorf("start script: %q at %d, not after %d", o, j, last)
		}
		last = j
	}
}

// glabWrapperSetup writes a fake glab that records its env and args, and returns the
// dir and the path of a copy of the wrapper that runs the fake. The wrapper
// is the embedded file with its paths replaced. tokenFile is the fake token
// path.
func glabWrapperSetup(t *testing.T) (dir, wrapper, tokenFile string) {
	t.Helper()
	dir = t.TempDir()
	tokenFile = filepath.Join(dir, "token")
	fake := filepath.Join(dir, "glab")
	script := "#!/bin/sh\nenv > '" + dir + "/env'\nprintf '%s\\n' \"$@\" > '" + dir + "/args'\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	src, err := files.ReadFile("files/glab-wrapper.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if !strings.Contains(s, "token_file="+gitlab.ContainerToken+"\n") || !strings.Contains(s, "exec /usr/bin/glab ") {
		t.Fatal("wrapper does not use the expected token path or real glab")
	}
	if !strings.Contains(s, `"${`+session.EnvGitLabHost+`:-}"`) || !strings.Contains(s, `"$`+session.EnvGitLabHost+`"`) {
		t.Fatalf("wrapper does not read %s", session.EnvGitLabHost)
	}
	if !strings.Contains(s, `"${`+session.EnvGitLabRoot+`:-}"`) || !strings.Contains(s, `"$`+session.EnvGitLabRoot+`"`) {
		t.Fatalf("wrapper does not read %s", session.EnvGitLabRoot)
	}
	s = strings.Replace(s, "token_file="+gitlab.ContainerToken, "token_file="+tokenFile, 1)
	s = strings.Replace(s, "exec /usr/bin/glab ", "exec "+fake+" ", 1)
	wrapper = filepath.Join(dir, "wrapper.sh")
	if err := os.WriteFile(wrapper, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, wrapper, tokenFile
}

// runWrapper runs the wrapper with only env as its environment.
func runWrapper(t *testing.T, wrapper string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("/bin/sh", append([]string{wrapper}, args...)...)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func envMap(t *testing.T, path string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("fake tool did not run: %v", err)
	}
	m := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			m[k] = v
		}
	}
	return m
}

func TestGlabWrapperEnv(t *testing.T) {
	dir, wrapper, tokenFile := glabWrapperSetup(t)
	if err := os.WriteFile(tokenFile, []byte("session-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The outer vars must be gone and must not leak into glab.
	out, err := runWrapper(t, wrapper, []string{
		"STILLSUIT_GITLAB_HOST=gitlab.example.com",
		"GITLAB_TOKEN=outer-1", "GITLAB_ACCESS_TOKEN=outer-2", "OAUTH_TOKEN=outer-3",
		"GITLAB_HOST=other.example.com", "GLAB_API_PROTOCOL=http", "GLAB_NO_PROMPT=0",
	}, "mr", "view", "5")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	env := envMap(t, filepath.Join(dir, "env"))
	for k, want := range map[string]string{
		"GITLAB_TOKEN":        "session-token",
		"GITLAB_HOST":         "gitlab.example.com",
		"GLAB_API_PROTOCOL":   "https",
		"GLAB_GIT_PROTOCOL":   "https",
		"GLAB_NO_PROMPT":      "1",
		"GLAB_CHECK_UPDATE":   "false",
		"GLAB_SEND_TELEMETRY": "false",
	} {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}
	for _, k := range []string{"GITLAB_ACCESS_TOKEN", "OAUTH_TOKEN"} {
		if v, ok := env[k]; ok {
			t.Errorf("%s leaked: %q", k, v)
		}
	}
	for k, v := range env {
		if strings.Contains(v, "outer-") {
			t.Errorf("outer value leaked in %s=%s", k, v)
		}
	}
	if args, _ := os.ReadFile(filepath.Join(dir, "args")); string(args) != "mr\nview\n5\n" {
		t.Errorf("args: %q", args)
	}
}

// The gh wrapper turns off gh telemetry, also over an outer value.
func TestGhWrapperTelemetry(t *testing.T) {
	src, err := files.ReadFile("files/gh-wrapper.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if !strings.Contains(s, "exec /usr/bin/gh ") {
		t.Fatal("wrapper does not run the real gh")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "gh")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nenv > '"+dir+"/env'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(dir, "wrapper.sh")
	if err := os.WriteFile(wrapper, []byte(strings.Replace(s, "exec /usr/bin/gh ", "exec "+fake+" ", 1)), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"STILLSUIT_GITHUB_PROXY=http://p:1", "GH_TELEMETRY=enabled"}
	if out, err := runWrapper(t, wrapper, env, "pr", "list"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := envMap(t, filepath.Join(dir, "env"))["GH_TELEMETRY"]; got != "false" {
		t.Errorf("GH_TELEMETRY = %q, want false", got)
	}
}

// The wrapper removes outer host settings of glab and sets GITLAB_SUBFOLDER
// from STILLSUIT_GITLAB_ROOT only when that is set and not empty.
func TestGlabWrapperContextRoot(t *testing.T) {
	outer := []string{
		"GITLAB_URI=https://other.example.com", "GL_HOST=other.example.com",
		"GITLAB_API_HOST=other.example.com/x", "GITLAB_SUBFOLDER=outer-root",
	}
	cases := map[string]struct {
		root    []string
		want    string
		wantSet bool
	}{
		"root":       {[]string{"STILLSUIT_GITLAB_ROOT=git/Sub"}, "git/Sub", true},
		"no root":    {nil, "", false},
		"empty root": {[]string{"STILLSUIT_GITLAB_ROOT="}, "", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir, wrapper, tokenFile := glabWrapperSetup(t)
			if err := os.WriteFile(tokenFile, []byte("session-token\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			env := append([]string{"STILLSUIT_GITLAB_HOST=gitlab.example.com"}, outer...)
			if out, err := runWrapper(t, wrapper, append(env, tc.root...)); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			got := envMap(t, filepath.Join(dir, "env"))
			for _, k := range []string{"GITLAB_URI", "GL_HOST", "GITLAB_API_HOST"} {
				if v, ok := got[k]; ok {
					t.Errorf("%s leaked: %q", k, v)
				}
			}
			v, ok := got["GITLAB_SUBFOLDER"]
			if ok != tc.wantSet || v != tc.want {
				t.Errorf("GITLAB_SUBFOLDER = %q (set %v), want %q (set %v)", v, ok, tc.want, tc.wantSet)
			}
			if got["GITLAB_HOST"] != "gitlab.example.com" {
				t.Errorf("GITLAB_HOST = %q", got["GITLAB_HOST"])
			}
		})
	}
}

// The token is read again on each call.
func TestGlabWrapperRereadsToken(t *testing.T) {
	dir, wrapper, tokenFile := glabWrapperSetup(t)
	for _, tok := range []string{"first", "second"} {
		if err := os.WriteFile(tokenFile, []byte(tok), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := runWrapper(t, wrapper, []string{"STILLSUIT_GITLAB_HOST=h.example.com"}); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if got := envMap(t, filepath.Join(dir, "env"))["GITLAB_TOKEN"]; got != tok {
			t.Errorf("token = %q, want %q", got, tok)
		}
	}
}

func ptr(s string) *string { return &s }

func TestGlabWrapperRefusesWithoutConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		// token is nil for no file, "" for an empty file.
		token *string
		env   []string
		want  string
	}{
		"no token file":    {nil, []string{"STILLSUIT_GITLAB_HOST=h.example.com"}, "session has no GitLab token"},
		"empty token file": {ptr(""), []string{"STILLSUIT_GITLAB_HOST=h.example.com"}, "session has no GitLab token"},
		"no host var":      {ptr("tok"), nil, session.EnvGitLabHost + " is not set"},
		"empty host":       {ptr("tok"), []string{session.EnvGitLabHost + "="}, session.EnvGitLabHost + " is not set"},
		"nothing":          {nil, nil, session.EnvGitLabHost + " is not set"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, wrapper, tokenFile := glabWrapperSetup(t)
			if tc.token != nil {
				if err := os.WriteFile(tokenFile, []byte(*tc.token), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out, err := runWrapper(t, wrapper, append([]string{"GITLAB_TOKEN=outer"}, tc.env...), "auth", "status")
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 1 {
				t.Errorf("want exit 1, got %v", err)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("message %q lacks %q", out, tc.want)
			}
			if _, err := os.Stat(filepath.Join(dir, "env")); err == nil {
				t.Error("glab ran")
			}
		})
	}
}

// installRig is a PATH with fake curl, dpkg, apt-get and sha256sum.
type installRig struct {
	dir string
	// api is the body the release API call returns.
	api string
	// checksums is the body of checksums.txt, deb is the .deb content.
	checksums, deb string
}

const goodAPI = `{"name":"v1.128.0","tag_name":"v1.128.0","description":"x"}`

func newInstallRig(t *testing.T, arch string) *installRig {
	t.Helper()
	r := &installRig{dir: t.TempDir(), api: goodAPI}
	bin := filepath.Join(r.dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	d := r.dir
	// curl: log the URL, write a file per URL kind. A file named fail-<n>
	// in the rig dir makes the n-th call fail.
	write("curl", `out=; url=
while [ $# -gt 0 ]; do
    case "$1" in
        -o) out=$2; shift ;;
        -*) ;;
        *) url=$1 ;;
    esac
    shift
done
echo "$url" >> '`+d+`/urls'
n=$(wc -l < '`+d+`/urls' | tr -d ' ')
if [ -f '`+d+`/fail-'$n ]; then echo "curl: failed" >&2; exit 22; fi
case "$url" in
    */releases/permalink/latest) cp '`+d+`/api' "$out" ;;
    */checksums.txt) cp '`+d+`/checksums' "$out" ;;
    *.deb) cp '`+d+`/deb' "$out" ;;
    *) echo "unexpected url $url" >&2; exit 1 ;;
esac`)
	write("dpkg", `test "$1" = --print-architecture || exit 1
echo `+arch)
	write("apt-get", `echo "$@" > '`+d+`/apt'
for a in "$@"; do case "$a" in *.deb) cp "$a" '`+d+`/installed' ;; esac; done`)
	// The image has sha256sum. macOS does not, so shim it with shasum.
	// Check the dirs the script sees, not the test PATH, which may hold
	// a sha256sum from another place.
	have := false
	for _, dir := range []string{"/usr/bin", "/bin"} {
		if _, err := os.Stat(filepath.Join(dir, "sha256sum")); err == nil {
			have = true
		}
	}
	if !have {
		write("sha256sum", `exec shasum -a 256 "$@"`)
	}
	return r
}

func (r *installRig) run(t *testing.T) (string, error) {
	t.Helper()
	for name, body := range map[string]string{"api": r.api, "checksums": r.checksums, "deb": r.deb} {
		if err := os.WriteFile(filepath.Join(r.dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src, err := files.ReadFile("files/glab-install.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(r.dir, "install.sh")
	if err := os.WriteFile(script, src, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", script)
	cmd.Env = []string{"PATH=" + filepath.Join(r.dir, "bin") + ":/usr/bin:/bin", "TMPDIR=" + r.dir}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *installRig) urls(t *testing.T) []string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(r.dir, "urls"))
	return strings.Fields(string(b))
}

func sumLine(content, name string) string {
	h := sha256.Sum256([]byte(content))
	return hex.EncodeToString(h[:]) + "  " + name + "\n"
}

func TestGlabInstallOK(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			r := newInstallRig(t, arch)
			deb := "glab_1.128.0_linux_" + arch + ".deb"
			r.deb = "deb-content"
			// Other lines, also for the other arch, must not confuse the lookup.
			r.checksums = sumLine("other", "glab_1.128.0_linux_other.deb") + sumLine(r.deb, deb) + sumLine("x", "glab_1.128.0_linux_amd64.rpm")
			if out, err := r.run(t); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			base := "https://gitlab.com/gitlab-org/cli/-/releases/v1.128.0/downloads/"
			want := []string{
				"https://gitlab.com/api/v4/projects/gitlab-org%2Fcli/releases/permalink/latest",
				base + deb,
				base + "checksums.txt",
			}
			if got := r.urls(t); !slices.Equal(got, want) {
				t.Errorf("urls:\n%q\nwant\n%q", got, want)
			}
			apt, _ := os.ReadFile(filepath.Join(r.dir, "apt"))
			if !strings.Contains(string(apt), "install -y") || !strings.Contains(string(apt), deb) {
				t.Errorf("apt-get args: %q", apt)
			}
			if got, _ := os.ReadFile(filepath.Join(r.dir, "installed")); string(got) != r.deb {
				t.Errorf("installed content %q", got)
			}
		})
	}
}

func TestGlabInstallParsesVersion(t *testing.T) {
	r := newInstallRig(t, "amd64")
	r.api = "{\n  \"tag_name\": \"v2.0.1\",\n  \"name\": \"x\"\n}\n"
	r.deb = "d"
	r.checksums = sumLine(r.deb, "glab_2.0.1_linux_amd64.deb")
	if out, err := r.run(t); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := r.urls(t); len(got) != 3 || !strings.Contains(got[1], "/v2.0.1/downloads/glab_2.0.1_linux_amd64.deb") {
		t.Errorf("urls: %q", got)
	}
}

func TestGlabInstallFails(t *testing.T) {
	deb := "glab_1.128.0_linux_amd64.deb"
	for name, tc := range map[string]struct {
		api, checksums string
		failCall       int
		want           string
	}{
		"checksum mismatch":    {goodAPI, sumLine("other-content", deb), 0, "checksum mismatch"},
		"missing checksum":     {goodAPI, sumLine("deb-content", "glab_1.128.0_linux_arm64.deb"), 0, "no checksum"},
		"empty checksums":      {goodAPI, "", 0, "no checksum"},
		"api call fails":       {goodAPI, sumLine("deb-content", deb), 1, "failed"},
		"deb download fails":   {goodAPI, sumLine("deb-content", deb), 2, "failed"},
		"checksums call fails": {goodAPI, sumLine("deb-content", deb), 3, "failed"},
		"no tag in api answer": {`{"name":"x"}`, sumLine("deb-content", deb), 0, "no release version"},
		"dot tag":              {`{"tag_name":"v."}`, sumLine("deb-content", deb), 0, "no release version"},
		"double dot tag":       {`{"tag_name":"v1..2"}`, sumLine("deb-content", deb), 0, "no release version"},
		"leading dot tag":      {`{"tag_name":"v.1"}`, sumLine("deb-content", deb), 0, "no release version"},
		"trailing dot tag":     {`{"tag_name":"v1."}`, sumLine("deb-content", deb), 0, "no release version"},
		"odd tag":              {`{"tag_name":"v1.2/../x"}`, sumLine("deb-content", deb), 0, "no release version"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newInstallRig(t, "amd64")
			r.api, r.checksums, r.deb = tc.api, tc.checksums, "deb-content"
			if tc.failCall > 0 {
				if err := os.WriteFile(filepath.Join(r.dir, "fail-"+strconv.Itoa(tc.failCall)), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out, err := r.run(t)
			if err == nil {
				t.Fatalf("want failure, got success\n%s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("output %q lacks %q", out, tc.want)
			}
			if _, err := os.Stat(filepath.Join(r.dir, "installed")); err == nil {
				t.Error("installed after a failure")
			}
		})
	}
}

func TestGlabInstallRejectsArch(t *testing.T) {
	r := newInstallRig(t, "riscv64")
	r.deb, r.checksums = "d", ""
	if out, err := r.run(t); err == nil || !strings.Contains(out, "unsupported architecture") {
		t.Errorf("want arch failure: %v %q", err, out)
	}
	if len(r.urls(t)) != 0 {
		t.Error("curl ran for an unsupported arch")
	}
}

func TestEnsureImageReportsBuild(t *testing.T) {
	// The tag exists with oldID before the build (--rebuild-image).
	fakePodman(t, idBody(oldID)+"exit 0")
	r, err := EnsureImage(t.Context(), Options{CACertPEM: []byte("ca"), Rebuild: true})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Built || r.ReplacedID != oldID || r.ID != newID || !strings.HasPrefix(r.Tag, repo+":") {
		t.Errorf("result: %+v", r)
	}
}

func TestEnsureImageNoPreviousID(t *testing.T) {
	fakePodman(t, idBody("")+`if [ "$1" = image ]; then exit 1; fi
exit 0`)
	r, err := EnsureImage(t.Context(), Options{CACertPEM: []byte("ca")})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Built || r.ReplacedID != "" || r.ID != newID {
		t.Errorf("result: %+v", r)
	}
}

func TestEnsureImageExistingNotBuilt(t *testing.T) {
	dir := fakePodman(t, idBody(oldID)+"exit 0")
	r, err := EnsureImage(t.Context(), Options{CACertPEM: []byte("ca")})
	if err != nil {
		t.Fatal(err)
	}
	if r.Built || r.ReplacedID != "" || r.ID != oldID {
		t.Errorf("result: %+v", r)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if strings.Contains(string(calls), "rmi") || strings.Contains(string(calls), "build") {
		t.Errorf("calls:\n%s", calls)
	}
}

func TestEnsureRemovesNothing(t *testing.T) {
	dir := fakePodman(t, idBody(oldID)+"exit 0")
	if _, err := EnsureImage(t.Context(), Options{CACertPEM: []byte("ca"), RebuildAll: true}); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if strings.Contains(string(calls), "rmi") || strings.Contains(string(calls), "images\n") {
		t.Errorf("calls:\n%s", calls)
	}
}

// A failed or odd image ID read ends the image check with an error.
func TestEnsureImageIDErrors(t *testing.T) {
	for name, body := range map[string]string{
		"inspect fails": `if [ "$2" = inspect ]; then echo "storage is broken" >&2; exit 125; fi
exit 0`,
		"short id": `if [ "$2" = inspect ]; then echo abc123; fi
exit 0`,
		"id with prefix": `if [ "$2" = inspect ]; then echo sha256:` + newID + `; fi
exit 0`,
	} {
		fakePodman(t, body)
		_, err := EnsureImage(t.Context(), Options{CACertPEM: []byte("ca")})
		if err == nil || !strings.Contains(err.Error(), "image ID") {
			t.Errorf("%s: %v", name, err)
		}
		if name == "inspect fails" && err != nil && !strings.Contains(err.Error(), "storage is broken") {
			t.Errorf("%s: no podman stderr: %v", name, err)
		}
	}
}

// cleanupPodman is a stub with an image list. rmi fails for the refs in
// failures, a map from ref to the stderr text.
func cleanupPodman(t *testing.T, list string, failures map[string]string) string {
	t.Helper()
	body := "if [ \"$1\" = images ]; then printf '%s' '" + list + "'; exit 0; fi\nif [ \"$1\" = rmi ]; then\ncase \"$2\" in\n"
	for ref, msg := range failures {
		body += ref + ") echo '" + msg + "' >&2; exit 2;;\n"
	}
	body += "esac\nfi\nexit 0"
	return fakePodman(t, body)
}

func rmiCalls(t *testing.T, dir string) []string {
	t.Helper()
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	var out []string
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	for i, l := range lines {
		if l == "rmi" {
			// Any extra arg such as --force would show up here.
			out = append(out, strings.Join(lines[i+1:i+2], " "))
			if i+2 < len(lines) && strings.HasPrefix(lines[i+2], "-") {
				t.Errorf("rmi with a flag: %s", lines[i+2])
			}
		}
	}
	return out
}

// cleanupList is a function because repo is set in an init function.
func cleanupList() string {
	return "localhost/" + repo + "\told1\tid-old1\n" +
		"localhost/" + repo + "\tnew\tid-new\n" +
		"localhost/" + repo + "\told2\tid-old2\n" +
		"localhost/" + repo + "-other\tx\tid-test\n" +
		"docker.io/library/debian\t" + repo + "\tid-deb\n" +
		"<none>\t<none>\tid-none\n" +
		"localhost/" + repo + "\t<none>\tid-untagged\n"
}

func TestCleanupRemovesOldTags(t *testing.T) {
	dir := cleanupPodman(t, cleanupList(), nil)
	var stderr bytes.Buffer
	var logged []string
	Cleanup(t.Context(), CleanupOptions{
		Tag: repo + ":new", Stderr: &stderr,
		Logf: func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) },
	})
	got := rmiCalls(t, dir)
	if !slices.Equal(got, []string{repo + ":old1", repo + ":old2"}) {
		t.Errorf("rmi calls: %v", got)
	}
	want := "stillsuit: removed old image " + repo + ":old1\nstillsuit: removed old image " + repo + ":old2\n"
	if stderr.String() != want {
		t.Errorf("stderr: %q", stderr.String())
	}
	if !slices.Equal(logged, []string{"removed old image " + repo + ":old1", "removed old image " + repo + ":old2"}) {
		t.Errorf("log: %q", logged)
	}
}

func TestCleanupRemovesReplacedID(t *testing.T) {
	dir := cleanupPodman(t, "localhost/"+repo+"\tnew\tid-new0000000\n", nil)
	var stderr bytes.Buffer
	Cleanup(t.Context(), CleanupOptions{Tag: repo + ":new", ReplacedID: "sha256:aaaaaaaaaaaaaaaaaaaa", Stderr: &stderr})
	got := rmiCalls(t, dir)
	if !slices.Equal(got, []string{"sha256:aaaaaaaaaaaaaaaaaaaa"}) {
		t.Errorf("rmi calls: %v", got)
	}
	if want := "stillsuit: removed old image sha256:aaaaa\n"; stderr.String() != want {
		t.Errorf("stderr: %q want %q", stderr.String(), want)
	}
}

func TestCleanupKeepsSameID(t *testing.T) {
	// The rebuild produced the same image, so there is nothing to remove.
	dir := cleanupPodman(t, "localhost/"+repo+"\tnew\taaaaaaaaaaaa\n", nil)
	Cleanup(t.Context(), CleanupOptions{Tag: repo + ":new", ReplacedID: "aaaaaaaaaaaaffffffff"})
	if got := rmiCalls(t, dir); len(got) != 0 {
		t.Errorf("rmi calls: %v", got)
	}
}

func TestCleanupInUseIsSilent(t *testing.T) {
	dir := cleanupPodman(t, cleanupList(), map[string]string{
		repo + ":old1": "Error: image used by abc: image is in use by a container: consider listing external containers and force-removing image",
	})
	var stderr bytes.Buffer
	var logged []string
	Cleanup(t.Context(), CleanupOptions{
		Tag: repo + ":new", Stderr: &stderr,
		Logf: func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) },
	})
	// The other old image is still tried and removed.
	if got := rmiCalls(t, dir); !slices.Equal(got, []string{repo + ":old1", repo + ":old2"}) {
		t.Errorf("rmi calls: %v", got)
	}
	if stderr.String() != "stillsuit: removed old image "+repo+":old2\n" || len(logged) != 1 {
		t.Errorf("stderr: %q log: %q", stderr.String(), logged)
	}
}

func TestCleanupOtherFailureWarns(t *testing.T) {
	cleanupPodman(t, cleanupList(), map[string]string{repo + ":old1": "Error: storage is broken"})
	var stderr bytes.Buffer
	var logged []string
	Cleanup(t.Context(), CleanupOptions{
		Tag: repo + ":new", Stderr: &stderr,
		Logf: func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) },
	})
	if !strings.Contains(stderr.String(), "stillsuit: warning: image: cannot remove "+repo+":old1: ") || !strings.Contains(stderr.String(), "storage is broken") {
		t.Errorf("stderr: %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "removed old image "+repo+":old2") {
		t.Errorf("later image not removed: %q", stderr.String())
	}
	if len(logged) != 2 || !strings.HasPrefix(logged[0], "warning: image: cannot remove "+repo+":old1") {
		t.Errorf("log: %q", logged)
	}
}

func TestCleanupListFailureWarns(t *testing.T) {
	dir := fakePodman(t, "exit 125")
	var stderr bytes.Buffer
	Cleanup(t.Context(), CleanupOptions{Tag: repo + ":new", Stderr: &stderr})
	if !strings.Contains(stderr.String(), "stillsuit: warning: image: cannot list the old images") {
		t.Errorf("stderr: %q", stderr.String())
	}
	if got := rmiCalls(t, dir); len(got) != 0 {
		t.Errorf("rmi calls: %v", got)
	}
}

func TestCleanupNilWriters(t *testing.T) {
	cleanupPodman(t, cleanupList(), map[string]string{repo + ":old1": "Error: boom"})
	Cleanup(t.Context(), CleanupOptions{Tag: repo + ":new"})
}

func TestCleanupStopsQuietlyOnCancel(t *testing.T) {
	dir := cleanupPodman(t, cleanupList(), nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var stderr bytes.Buffer
	Cleanup(ctx, CleanupOptions{Tag: repo + ":new", Stderr: &stderr})
	if stderr.Len() != 0 {
		t.Errorf("stderr: %q", stderr.String())
	}
	if got := rmiCalls(t, dir); len(got) != 0 {
		t.Errorf("rmi calls: %v", got)
	}
}

func TestCleanupStopsQuietlyWhenCancelledDuringRemove(t *testing.T) {
	// The context ends while the first rmi runs, after the listing worked.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	marker := filepath.Join(t.TempDir(), "cancel")
	dir := fakePodman(t, "if [ \"$1\" = images ]; then printf '%s' '"+cleanupList()+"'; exit 0; fi\n"+
		"if [ \"$1\" = rmi ]; then touch '"+marker+"'; exec sleep 5; fi\nexit 0")
	go func() {
		for {
			if _, err := os.Stat(marker); err == nil {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	var stderr bytes.Buffer
	Cleanup(ctx, CleanupOptions{Tag: repo + ":new", Stderr: &stderr})
	if stderr.Len() != 0 {
		t.Errorf("stderr: %q", stderr.String())
	}
	if got := rmiCalls(t, dir); len(got) != 1 {
		t.Errorf("rmi calls: %v", got)
	}
}
