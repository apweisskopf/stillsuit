package container

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"stillsuit/internal/proxyenv"
	"stillsuit/internal/session"
)

const hostName = proxyenv.HostName

// The SSH relay in the image, see Spec.SSH.
const (
	// SSHStartScript starts the relay, waits for its socket and then runs
	// its args in its place.
	SSHStartScript = "/usr/local/bin/stillsuit-ssh-start"
	// SSHAuthSock is the relay socket.
	SSHAuthSock = "/tmp/stillsuit-ssh/agent.sock"
	// ExitSSHRelay is the exit code of SSHStartScript with SSHRequired
	// when the relay socket does not show up.
	ExitSSHRelay = 122
)

// SSHMode is the first argument of SSHStartScript. It says what a relay
// that does not start does.
type SSHMode string

const (
	// SSHRequired makes SSHStartScript exit ExitSSHRelay before the
	// command runs.
	SSHRequired SSHMode = "required"
	// SSHOptional makes SSHStartScript print a warning and run the
	// command.
	SSHOptional SSHMode = "optional"
)

// Built is the result of BuildArgs.
type Built struct {
	// Args are the arguments for `podman`, starting with "run".
	Args []string
	// Env holds the values for the `--env KEY` args. Set them in the
	// environment of the podman process.
	Env map[string]string
}

// LabelSession is the label key on every container that has a session id.
// The value is Spec.SessionID. The orphan sweep finds containers with
// `podman ps -a --filter label=stillsuit.session`.
const LabelSession = "stillsuit.session"

// CheckPath reports whether p can be used in a -v or --mount value. It must
// be absolute and must not contain ':' or ',', because those cannot be
// written safely there. Call it early to refuse a bad path before any side
// effects.
func CheckPath(p string) error {
	if !filepath.IsAbs(p) {
		return fmt.Errorf("container: path %q is not absolute", p)
	}
	if strings.ContainsAny(p, ":,") {
		return fmt.Errorf("container: path %q contains ':' or ',', which is not supported", p)
	}
	return nil
}

// BuildArgs builds the `podman run` args. It is pure. hostEnv is the host
// environment in os.Environ form. tty says whether stdin and stdout are
// terminals.
//
// Mounts use -v. Paths with ':' or ',' are rejected, because they cannot
// be written safely in a -v value.
func BuildArgs(spec Spec, hostEnv []string, tty bool) (Built, error) {
	if spec.Image == "" {
		return Built{}, errors.New("container: image is empty")
	}
	if !filepath.IsAbs(spec.Workdir) {
		return Built{}, fmt.Errorf("container: workdir %q is not absolute", spec.Workdir)
	}
	if !filepath.IsAbs(spec.HomeDir) {
		return Built{}, fmt.Errorf("container: home dir %q is not absolute", spec.HomeDir)
	}
	if spec.Name == "" {
		return Built{}, errors.New("container: name is empty")
	}

	env, err := buildEnv(spec, hostEnv)
	if err != nil {
		return Built{}, err
	}

	// --init puts a small init at PID 1, so signals reach claude and
	// zombies are reaped. --http-proxy=false stops podman from copying the
	// host proxy vars, buildEnv is the only source of proxy env.
	args := []string{"run", "--rm", "--init", "--userns=keep-id",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--http-proxy=false",
		"--name", spec.Name, "-i"}
	if spec.SessionID != "" {
		args = append(args, "--label", LabelSession+"="+spec.SessionID)
	}
	if tty {
		args = append(args, "-t")
	}
	if spec.UID != 0 || spec.GID != 0 {
		// Without --user the image default (root) wins over keep-id.
		args = append(args, "--user", fmt.Sprintf("%d:%d", spec.UID, spec.GID))
	}
	args = append(args, NetworkArgs(spec.Platform)...)
	args = append(args, "--workdir", spec.Workdir)

	// HOME is the host path, which does not exist in the image. An
	// anonymous volume there, owned by the container user, makes it
	// writable. It is on disk, so tool caches do not fill RAM. --rm and
	// `podman rm -v` remove it with the container. podman creates it with
	// mode 0755, SSHStartScript sets 0700. Podman puts the nested mounts
	// below on top of it.
	if err := CheckPath(spec.HomeDir); err != nil {
		return Built{}, err
	}
	args = append(args, "--mount", "type=volume,destination="+spec.HomeDir+",U=true")

	mounts := Mounts(spec)
	seen := map[string]bool{}
	for _, m := range mounts {
		if seen[m.Container] {
			return Built{}, fmt.Errorf("container: two mounts at %s", m.Container)
		}
		seen[m.Container] = true
		v, err := mountArg(m)
		if err != nil {
			return Built{}, err
		}
		args = append(args, "-v", v)
	}
	if spec.MiseVolume != "" {
		if seen[MiseDir] {
			return Built{}, fmt.Errorf("container: two mounts at %s", MiseDir)
		}
		if err := checkVolumeName(spec.MiseVolume); err != nil {
			return Built{}, err
		}
		// The overlay keeps the volume as it is. If podman rejects :O, the
		// start fails. A rw mount would let the session write the volume.
		args = append(args, "-v", spec.MiseVolume+":"+MiseDir+":O")
	}
	if spec.MiseGlobalDir != "" {
		if seen[MiseConfigDir] {
			return Built{}, fmt.Errorf("container: two mounts at %s", MiseConfigDir)
		}
		v, err := mountArg(session.Mount{Host: spec.MiseGlobalDir, Container: MiseConfigDir, ReadOnly: true})
		if err != nil {
			return Built{}, err
		}
		args = append(args, "-v", v)
	}

	args = append(args, envArgs(env)...)
	args = append(args, spec.Image)
	if spec.SSH != "" {
		args = append(args, SSHStartScript, string(spec.SSH))
	}
	if len(spec.Command) > 0 {
		args = append(args, spec.Command...)
	} else {
		args = append(args, "claude")
		args = append(args, spec.Contribution.ClaudeArgs...)
	}
	args = append(args, spec.ClaudeArgs...)
	return Built{Args: args, Env: env}, nil
}

// Mounts returns the bind mounts of spec in the order BuildArgs passes
// them: the project dir and the added dirs, then the mounts of the
// contribution. The HOME volume is not in it. It is pure.
func Mounts(spec Spec) []session.Mount {
	return append(dirMounts(spec.Workdir, spec.AddDirs), spec.Contribution.Mounts...)
}

// dirMounts returns the read-write mounts of the project dir and the added
// dirs, each at its host path. The project dir comes first, then the added
// dirs in the given order. An added dir that contains the project dir
// replaces the project mount. The project dir is visible through it.
func dirMounts(workdir string, added []string) []session.Mount {
	var out []session.Mount
	project := true
	for _, d := range added {
		if contains(d, workdir) {
			project = false
		}
		out = append(out, session.Mount{Host: d, Container: d})
	}
	if project {
		out = append([]session.Mount{{Host: workdir, Container: workdir}}, out...)
	}
	return out
}

// contains reports whether p is strictly inside dir.
func contains(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func mountArg(m session.Mount) (string, error) {
	for _, p := range []string{m.Host, m.Container} {
		if err := CheckPath(p); err != nil {
			return "", err
		}
	}
	v := m.Host + ":" + m.Container
	if m.ReadOnly {
		v += ":ro"
	}
	return v, nil
}

var proxyVars = []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"}
var noProxyVars = []string{"NO_PROXY", "no_proxy"}

// ownedEnv are the keys that BuildArgs sets itself. A contribution must not
// set them, because one of the two values would silently win.
var ownedEnv = func() map[string]bool {
	m := map[string]bool{"HOME": true, "SSH_AUTH_SOCK": true, "MISE_TRUSTED_CONFIG_PATHS": true, "MISE_CONFIG_DIR": true, "TERM_PROGRAM": true}
	for _, k := range append(append([]string{}, proxyVars...), noProxyVars...) {
		m[k] = true
	}
	for _, k := range []string{
		"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL",
		"GIT_TERMINAL_PROMPT",
	} {
		m[k] = true
	}
	return m
}()

func buildEnv(spec Spec, hostEnv []string) (map[string]string, error) {
	env := map[string]string{}
	for k, v := range spec.Contribution.Env {
		if k == "" || strings.Contains(k, "=") {
			return nil, fmt.Errorf("container: bad env var name %q", k)
		}
		if ownedEnv[k] {
			return nil, fmt.Errorf("container: env var %s is set by the container package, a contribution must not set it", k)
		}
		env[k] = v
	}
	env["HOME"] = spec.HomeDir
	// mise trusts the config files at or below the project dir without
	// asking. Added dirs outside it stay untrusted. The value is a list
	// split at ':', so a path with ':' would trust more than one dir.
	if err := CheckPath(spec.Workdir); err != nil {
		return nil, err
	}
	env["MISE_TRUSTED_CONFIG_PATHS"] = spec.Workdir
	if spec.MiseGlobalDir != "" {
		// mise loads config.toml there as its global config. It trusts it
		// without the trusted paths, and the ro mount keeps it as it is.
		env["MISE_CONFIG_DIR"] = MiseConfigDir
	}
	switch spec.SSH {
	case "":
	case SSHRequired, SSHOptional:
		if env[session.EnvSSHAgent] == "" || env[session.EnvSSHAgentPassword] == "" {
			return nil, fmt.Errorf("container: SSH is set but %s or %s is missing", session.EnvSSHAgent, session.EnvSSHAgentPassword)
		}
		env["SSH_AUTH_SOCK"] = SSHAuthSock
	default:
		return nil, fmt.Errorf("container: bad SSH mode %q", spec.SSH)
	}

	host := hostMap(hostEnv)

	// Host HTTP proxy.
	addProxyEnv(env, host)

	// The terminal name. Claude Code enables extended keys, such as
	// shift-enter, only for a known name. Under tmux it gets none in the
	// container and tmux does not answer its probe. The container talks to
	// the same terminal, so the host value is true there. TERM, TMUX and
	// the other terminal vars stay out. TMUX holds the host socket path.
	if v := host["TERM_PROGRAM"]; v != "" {
		env["TERM_PROGRAM"] = v
	}

	// Git identity. HOME is an empty volume, so there is no .gitconfig.
	if spec.GitName != "" {
		env["GIT_AUTHOR_NAME"] = spec.GitName
		env["GIT_COMMITTER_NAME"] = spec.GitName
	}
	if spec.GitEmail != "" {
		env["GIT_AUTHOR_EMAIL"] = spec.GitEmail
		env["GIT_COMMITTER_EMAIL"] = spec.GitEmail
	}
	env["GIT_TERMINAL_PROMPT"] = "0"

	// Git config through GIT_CONFIG_*, appended after any entries a
	// contribution already set. This package owns the git wiring, the image
	// has no git config. SSH remotes for GitHub are rewritten to HTTPS, so
	// they go through the GitHub proxy. gh reads the proxy env var itself.
	n := 0
	if c := env["GIT_CONFIG_COUNT"]; c != "" {
		var err error
		n, err = strconv.Atoi(c)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("container: bad GIT_CONFIG_COUNT %q", c)
		}
	}
	add := func(k, v string) {
		env[fmt.Sprintf("GIT_CONFIG_KEY_%d", n)] = k
		env[fmt.Sprintf("GIT_CONFIG_VALUE_%d", n)] = v
		n++
	}
	if gp := env[session.EnvGitHubProxy]; gp != "" {
		gp = proxyenv.RewriteProxyURL(gp)
		env[session.EnvGitHubProxy] = gp
		add("http.https://github.com/.proxy", gp)
	}
	for _, e := range session.GitHubRewrites() {
		add(e.Key, e.Value)
	}
	// Then the entries of the contribution, for example the GitLab host.
	for _, e := range spec.Contribution.GitConfig {
		if e.Key == "" {
			return nil, errors.New("container: empty git config key")
		}
		add(e.Key, e.Value)
	}
	env["GIT_CONFIG_COUNT"] = strconv.Itoa(n)
	return env, nil
}

// envArgs returns a `--env KEY` arg for each key of env, sorted.
func envArgs(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var args []string
	for _, k := range keys {
		args = append(args, "--env", k)
	}
	return args
}

// hostMap turns hostEnv in os.Environ form into a map.
func hostMap(hostEnv []string) map[string]string {
	host := map[string]string{}
	for _, kv := range hostEnv {
		if k, v, ok := strings.Cut(kv, "="); ok {
			host[k] = v
		}
	}
	return host
}

// addProxyEnv sets the upstream proxy vars of host in env. The session and
// the mise install step use the same rules.
func addProxyEnv(env, host map[string]string) {
	anyProxy := false
	for _, k := range proxyVars {
		if v := host[k]; v != "" {
			env[k] = proxyenv.RewriteProxyURL(v)
			anyProxy = true
		}
	}
	if anyProxy {
		// Curl and git read the lowercase name first, Go tools the
		// uppercase one. Both get the same value.
		noProxy := host["NO_PROXY"]
		if noProxy == "" {
			noProxy = host["no_proxy"]
		}
		for _, k := range noProxyVars {
			env[k] = fixNoProxy(noProxy)
		}
	}
}

// fixNoProxy removes the GitHub entries, so git does not skip the GitHub
// proxy (libcurl honors NO_PROXY even for git's per-URL http.proxy), and
// adds host.containers.internal, so the GitHub proxy is reached directly.
func fixNoProxy(s string) string {
	var out []string
	for _, e := range strings.Split(s, ",") {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		switch strings.ToLower(e) {
		case "github.com", "api.github.com", "uploads.github.com", ".github.com", "*.github.com":
			continue
		}
		out = append(out, e)
	}
	return strings.Join(append(out, hostName), ",")
}
