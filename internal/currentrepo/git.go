// Package currentrepo reads the remotes of the repo in the current dir with
// the host git and turns them into default grants. See
// docs/spec/current-repo.md.
package currentrepo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/session"
)

// gitTimeout bounds each git call. The calls only read config.
const gitTimeout = 10 * time.Second

// maxGitErrOut is the cut length of the git error line in a GitError. The
// raw line is cut first, then escaped.
const maxGitErrOut = 256

// Known first lines of git errors under LC_ALL=C. They are matched as a
// prefix of the first stderr line, so a path or a name later in the text
// cannot match.
const (
	msgNotRepo     = "fatal: not a git repository (or any"
	msgNotWorkTree = "fatal: this operation must be run in a work tree"
	msgNoRemote    = "error: No such remote "
)

// ErrGitMissing means there is no git on the host PATH.
var ErrGitMissing = errors.New("git not found on the host")

// discoveryVars are removed on top of the list of git rev-parse
// --local-env-vars. They change how git finds the repo.
var discoveryVars = []string{"GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM"}

// bootstrapVars are removed for the call that asks git for its list. That
// call reads no repo, this only keeps it from looking at one.
var bootstrapVars = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_CONFIG",
	"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
}

// Kind tells what the current dir is to git.
type Kind int

const (
	// NotRepo is a dir that is not in a git repo.
	NotRepo Kind = iota
	// NotTopLevel is a dir inside a repo that is not the top level of a work
	// tree: a subdir, a bare repo or a dir inside .git. It gets no default
	// grant.
	NotTopLevel
	// TopLevel is the top level of a work tree, a linked worktree included.
	TopLevel
)

// Repo is what git reports about the current dir.
type Repo struct {
	Kind Kind
	// Remotes is set only for TopLevel. It is sorted by name in byte order.
	Remotes []Remote
	// ContainerErr is why the container view of the URLs failed. Every
	// ContainerURLs is then empty. It never fails the read.
	ContainerErr error
}

// Remote is one remote of the repo with its URLs as git resolves them.
type Remote struct {
	// Name is the remote name as git has it. It is untrusted, see EscapeName.
	Name string
	// URLs are the fetch URLs, then the push URLs, each URL once. They are
	// raw and may hold a user and a password.
	URLs []string
	// ContainerURLs are the same URLs as git in the container sees them:
	// without the global and the system config, so without their insteadOf
	// rewrites. The container has no such config. Only the SSH warning uses
	// them, see SSHWarnings.
	ContainerURLs []string
}

// GitError is a git call that failed. Stderr is the first line of the git
// error, escaped for output. Error escapes each arg like a remote name, as
// an arg can be one.
type GitError struct {
	Args   []string
	Stderr string
	Err    error
	// raw is the whole stderr, unescaped, to tell known messages apart.
	raw string
}

func (e *GitError) Error() string {
	args := make([]string, len(e.Args))
	for i, a := range e.Args {
		args[i] = EscapeName(a)
	}
	msg := "git " + strings.Join(args, " ") + ": "
	if e.Stderr != "" {
		return msg + e.Stderr
	}
	return msg + e.Err.Error()
}

func (e *GitError) Unwrap() error { return e.Err }

// Read asks the host git about dir. A dir that is not in a repo gives
// NotRepo and no error. git missing gives ErrGitMissing. Any other git
// failure gives a *GitError.
//
// git runs in dir, with the env vars that point it at another repo
// removed. Only these calls run, none starts a hook, a filter or
// core.fsmonitor:
//
//	git rev-parse --local-env-vars
//	git rev-parse --show-toplevel
//	git config -z --get-regexp ^remote\.
//	git remote get-url --all -- <name>
//	git remote get-url --push --all -- <name>
//
// With containerView, the two get-url calls run a second time like git in
// the container, for Remote.ContainerURLs, see containerEnv. gl is the
// gitlab section, nil without one. A failure there never fails Read. It
// sets Repo.ContainerErr and leaves every ContainerURLs empty.
func Read(ctx context.Context, dir string, gl *config.GitLab, containerView bool) (Repo, error) {
	g, err := newGit(dir, os.Environ())
	if err != nil {
		return Repo{}, err
	}
	g.containerView = containerView
	g.rewrites = session.GitHubRewrites()
	if gl != nil {
		g.rewrites = append(g.rewrites, session.GitLabRewrites(session.GitLabBase(gl.Host, gl.Root), gl.Host)...)
	}
	return g.read(ctx)
}

type git struct {
	path string
	dir  string
	env  []string
	// rewrites are the insteadOf entries of the container, for the
	// container view of the URLs.
	rewrites []session.GitConfigEntry
	// containerView turns on the container view of the URLs.
	containerView bool
}

func newGit(dir string, env []string) (*git, error) {
	path, err := exec.LookPath("git")
	if err != nil {
		return nil, ErrGitMissing
	}
	return &git{path: path, dir: dir, env: env}, nil
}

func (g *git) read(ctx context.Context) (Repo, error) {
	g.env = withoutVars(g.env, bootstrapVars)
	out, err := g.run(ctx, "rev-parse", "--local-env-vars")
	if err != nil {
		return Repo{}, err
	}
	g.env = withoutVars(g.env, append(strings.Fields(string(out)), discoveryVars...))

	top, err := g.run(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		var ge *GitError
		if errors.As(err, &ge) {
			switch line := ge.rawFirstLine(); {
			case strings.HasPrefix(line, msgNotRepo):
				return Repo{Kind: NotRepo}, nil
			case strings.HasPrefix(line, msgNotWorkTree):
				return Repo{Kind: NotTopLevel}, nil
			}
		}
		return Repo{}, err
	}
	if !sameDir(strings.TrimSuffix(string(top), "\n"), g.dir) {
		return Repo{Kind: NotTopLevel}, nil
	}

	names, err := g.remoteNames(ctx)
	if err != nil {
		return Repo{}, err
	}
	repo := Repo{Kind: TopLevel}
	for _, name := range names {
		fetch, err := g.run(ctx, "remote", "get-url", "--all", "--", name)
		if noSuchRemote(err) {
			continue
		}
		if err != nil {
			return Repo{}, err
		}
		push, err := g.run(ctx, "remote", "get-url", "--push", "--all", "--", name)
		if noSuchRemote(err) {
			continue
		}
		if err != nil {
			return Repo{}, err
		}
		repo.Remotes = append(repo.Remotes, Remote{Name: name, URLs: urlLines(fetch, push)})
	}
	if g.containerView {
		repo.ContainerErr = g.containerURLs(ctx, repo.Remotes)
	}
	return repo, nil
}

// containerURLs fills ContainerURLs of each remote. On the first error it
// stops, empties every ContainerURLs and returns the error. Only the SSH
// warning uses them, so the error never touches the grants or the pins.
func (g *git) containerURLs(ctx context.Context, remotes []Remote) error {
	env := g.containerEnv()
	for i, r := range remotes {
		fetch, err := g.runEnv(ctx, env, "remote", "get-url", "--all", "--", r.Name)
		if err == nil {
			var push []byte
			push, err = g.runEnv(ctx, env, "remote", "get-url", "--push", "--all", "--", r.Name)
			remotes[i].ContainerURLs = urlLines(fetch, push)
		}
		if err != nil {
			for j := range remotes {
				remotes[j].ContainerURLs = nil
			}
			return err
		}
	}
	return nil
}

// noSuchRemote tells whether git remote get-url failed because the remote
// does not exist. The name list comes from every config level, but get-url
// only knows remotes with a key in the repo config. So a key like
// remote.origin.prune in the global config names a remote that is not
// there. git exits 2 for it.
func noSuchRemote(err error) bool {
	var ge *GitError
	var ee *exec.ExitError
	return errors.As(err, &ge) && errors.As(ge.Err, &ee) && ee.ExitCode() == 2 &&
		strings.HasPrefix(ge.rawFirstLine(), msgNoRemote)
}

// rawFirstLine returns the first non-empty line of the raw stderr.
func (e *GitError) rawFirstLine() string {
	for _, l := range strings.Split(e.raw, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// remoteNames lists the remote names from the remote.<name>.<key> entries.
// With -z each entry is the key, a newline and the value, ended by a NUL. A
// key without a value has no newline. The name is everything between
// "remote." and the last dot, so it can hold dots, spaces and other bytes.
func (g *git) remoteNames(ctx context.Context) ([]string, error) {
	out, err := g.run(ctx, "config", "-z", "--get-regexp", `^remote\.`)
	if err != nil {
		var ge *GitError
		var ee *exec.ExitError
		// Exit code 1 means no key matched.
		if errors.As(err, &ge) && errors.As(ge.Err, &ee) && ee.ExitCode() == 1 && ge.raw == "" {
			return nil, nil
		}
		return nil, err
	}
	seen := map[string]bool{}
	var names []string
	for _, entry := range bytes.Split(out, []byte{0}) {
		key, _, _ := bytes.Cut(entry, []byte{'\n'})
		rest, ok := bytes.CutPrefix(key, []byte("remote."))
		if !ok {
			continue
		}
		i := bytes.LastIndexByte(rest, '.')
		if i < 0 {
			// remote.pushDefault and the like have no remote name.
			continue
		}
		name := string(rest[:i])
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// urlLines joins the fetch and push URL lists, each URL once, in order.
func urlLines(lists ...[]byte) []string {
	seen := map[string]bool{}
	var urls []string
	for _, l := range lists {
		for _, u := range strings.Split(string(l), "\n") {
			if u == "" || seen[u] {
				continue
			}
			seen[u] = true
			urls = append(urls, u)
		}
	}
	return urls
}

// containerEnv is the env of git like git in the container: no global and
// no system config, and the insteadOf rewrites of the container through
// GIT_CONFIG_*. git applies the longest matching insteadOf prefix once, so
// the rewrites must take part in the same lookup as the rules of the repo
// config.
//
// It also sets safe.directory to "*". The global config can trust a repo
// of another owner, and without it git would refuse the repo here. The
// calls with the full config already accepted the repo.
func (g *git) containerEnv() []string {
	env := make([]string, 0, len(g.env)+4+2*len(g.rewrites))
	for _, kv := range g.env {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case k == "GIT_CONFIG_GLOBAL", k == "GIT_CONFIG_SYSTEM", k == "GIT_CONFIG_NOSYSTEM",
			k == "GIT_CONFIG_COUNT", k == "GIT_CONFIG_PARAMETERS",
			strings.HasPrefix(k, "GIT_CONFIG_KEY_"), strings.HasPrefix(k, "GIT_CONFIG_VALUE_"):
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	entries := append([]session.GitConfigEntry{{Key: "safe.directory", Value: "*"}}, g.rewrites...)
	for i, e := range entries {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, e.Key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, e.Value))
	}
	return append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(entries)))
}

func (g *git) run(ctx context.Context, args ...string) ([]byte, error) {
	return g.runEnv(ctx, g.env, args...)
}

func (g *git) runEnv(ctx context.Context, env []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, g.path, args...)
	cmd.Dir = g.dir
	// LC_ALL=C keeps the git messages in English, so a dir that is not a
	// repo can be told apart from a real error.
	cmd.Env = append(withoutVars(env, []string{"LC_ALL"}), "LC_ALL=C")
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, ErrGitMissing
		}
		return nil, &GitError{Args: args, Stderr: firstLine(stderr.String()), Err: err, raw: stderr.String()}
	}
	return stdout.Bytes(), nil
}

// firstLine returns the first non-empty line of git's stderr, cut to 256
// bytes. It can hold a remote name from .git/config, so '\', control bytes
// and bytes outside ASCII are written as \xNN. Spaces stay, the line is
// for people. Quotes stay raw too, unlike EscapeURL. This is on purpose:
// git puts quotes around names, and the line is easier to read with them.
func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		cut := len(l) > maxGitErrOut
		if cut {
			l = l[:maxGitErrOut]
		}
		var b strings.Builder
		for i := 0; i < len(l); i++ {
			ch := l[i]
			if ch == '\\' || ch < ' ' || ch > '~' {
				b.WriteString(escapeBytes(l[i : i+1]))
				continue
			}
			b.WriteByte(ch)
		}
		if cut {
			b.WriteString("...")
		}
		return b.String()
	}
	return ""
}

// withoutVars returns env without the named vars.
func withoutVars(env, names []string) []string {
	drop := map[string]bool{}
	for _, n := range names {
		drop[n] = true
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if !drop[k] {
			out = append(out, kv)
		}
	}
	return out
}

// sameDir tells whether git's top level is dir. Both are compared as files,
// so symlinks and the spelling on a case-insensitive file system do not
// matter.
func sameDir(top, dir string) bool {
	a, err := os.Stat(top)
	if err != nil {
		return false
	}
	b, err := os.Stat(dir)
	if err != nil {
		return false
	}
	return os.SameFile(a, b)
}

// String names the kind for logs.
func (k Kind) String() string {
	switch k {
	case NotRepo:
		return "not a git repo"
	case NotTopLevel:
		return "not the top level of a git work tree"
	case TopLevel:
		return "top level of a git work tree"
	}
	return fmt.Sprintf("Kind(%d)", int(k))
}
