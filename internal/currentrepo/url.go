package currentrepo

import (
	"errors"
	"strings"

	"stillsuit/internal/config"
)

// Forge names the forge a remote URL points at.
type Forge string

// The forges.
const (
	GitHub Forge = "github"
	GitLab Forge = "gitlab"
)

// githubHost is the only GitHub host a remote URL can name.
const githubHost = "github.com"

// ForgeRepo is a repo on a forge, parsed from a remote URL.
type ForgeRepo struct {
	Forge Forge
	// Path is "owner/repo" on GitHub and the project path on GitLab, as
	// written in the URL. It never holds the GitLab context root.
	Path string
}

// Key is the repo compared without case: the forge and the lowercased path.
func (r ForgeRepo) Key() string {
	return string(r.Forge) + ":" + strings.ToLower(r.Path)
}

// ParseURL tells whether a remote URL points at a repo on GitHub or on the
// GitLab host of gl. gl is nil without a gitlab section. A URL that does not
// count returns an error with the reason. The URL is never part of the
// error, so a password in it does not leak.
//
// Accepted forms, host compared without case:
//
//	https://[<userinfo>@]<host>[:443]/[<root>/]<path>
//	ssh://[<user>@]<host>[:<port>]/<path>
//	[<user>@]<host>:<path>
//
// One trailing "/" and then one ".git" are cut from the path.
func ParseURL(u string, gl *config.GitLab) (ForgeRepo, error) {
	for i := 0; i < len(u); i++ {
		ch := u[i]
		if ch <= ' ' || ch > '~' || ch == '\\' {
			return ForgeRepo{}, errors.New("URL has a space, a backslash, a control byte or a non-ASCII byte")
		}
	}
	if strings.ContainsAny(u, "?#%") {
		return ForgeRepo{}, errors.New("URL has a query, a fragment or a %")
	}
	var host, path string
	https := false
	switch {
	case strings.HasPrefix(u, "https://"):
		https = true
		auth, p, ok := strings.Cut(u[len("https://"):], "/")
		if !ok {
			return ForgeRepo{}, errors.New("URL has no path")
		}
		h, port, hasPort := strings.Cut(dropUser(auth), ":")
		if hasPort && port != "443" {
			return ForgeRepo{}, errors.New("HTTPS URL has a port other than 443")
		}
		host, path = h, p
	case strings.HasPrefix(u, "ssh://"):
		auth, p, ok := strings.Cut(u[len("ssh://"):], "/")
		if !ok {
			return ForgeRepo{}, errors.New("URL has no path")
		}
		h, port, hasPort := strings.Cut(dropUser(auth), ":")
		if hasPort && !validPort(port) {
			return ForgeRepo{}, errors.New("ssh URL has a bad port")
		}
		host, path = h, p
	case strings.Contains(u, "://"):
		return ForgeRepo{}, errors.New("URL scheme is not https or ssh")
	default:
		// scp-like: a ":" with no "/" before it. Anything else is a local
		// path, as git sees it.
		before, p, ok := strings.Cut(u, ":")
		if !ok || strings.Contains(before, "/") {
			return ForgeRepo{}, errors.New("URL is a local path")
		}
		host, path = dropUser(before), p
	}

	switch {
	case strings.EqualFold(host, githubHost):
		return parseGitHubPath(path)
	case gl != nil && strings.EqualFold(host, gl.Host):
		if https && gl.Root != "" {
			// The context root matches with case.
			rest, ok := strings.CutPrefix(path, gl.Root+"/")
			if !ok {
				return ForgeRepo{}, errors.New("GitLab URL does not start with the context root " + gl.Root)
			}
			path = rest
		}
		return parseGitLabPath(path)
	case gl != nil:
		return ForgeRepo{}, errors.New("host is not " + githubHost + " or " + gl.Host)
	default:
		return ForgeRepo{}, errors.New("host is not " + githubHost)
	}
}

// dropUser cuts a user part, with an optional password, from an authority.
// The last "@" ends the user part.
func dropUser(auth string) string {
	if i := strings.LastIndexByte(auth, '@'); i >= 0 {
		return auth[i+1:]
	}
	return auth
}

// validPort accepts 1 to 65535 with no leading zero.
func validPort(p string) bool {
	if p == "" || len(p) > 5 || p[0] == '0' {
		return false
	}
	n := 0
	for i := 0; i < len(p); i++ {
		if p[i] < '0' || p[i] > '9' {
			return false
		}
		n = n*10 + int(p[i]-'0')
	}
	return n <= 65535
}

// trimPath cuts one trailing "/" and then one ".git".
func trimPath(p string) string {
	p = strings.TrimSuffix(p, "/")
	return strings.TrimSuffix(p, ".git")
}

func parseGitHubPath(p string) (ForgeRepo, error) {
	owner, repo, ok := strings.Cut(trimPath(p), "/")
	if !ok || strings.Contains(repo, "/") {
		return ForgeRepo{}, errors.New("GitHub path is not owner/repo")
	}
	if !validOwner(owner) || !validRepo(repo) {
		return ForgeRepo{}, errors.New("GitHub path breaks the name rules")
	}
	return ForgeRepo{Forge: GitHub, Path: owner + "/" + repo}, nil
}

func parseGitLabPath(p string) (ForgeRepo, error) {
	p = trimPath(p)
	segs := strings.Split(p, "/")
	if len(segs) < 2 {
		return ForgeRepo{}, errors.New("GitLab path has fewer than two segments")
	}
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			return ForgeRepo{}, errors.New("GitLab path has an empty, . or .. segment")
		}
		for i := 0; i < len(s); i++ {
			if !nameByte(s[i]) {
				return ForgeRepo{}, errors.New("GitLab path has a character other than letters, digits, ., _ and -")
			}
		}
	}
	return ForgeRepo{Forge: GitLab, Path: p}, nil
}

func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.'
}

// The GitHub name rules below are the same as in internal/ghproxy/rules,
// see the path rules in docs/spec/github-proxy.md. They are copied, so that
// package stays free of this one and the other way round.

// validName reports whether s is a plausible GitHub owner or repo name.
// Names made only of dots or starting with ".." are refused. A single
// leading dot is fine, repos like ".github" exist.
func validName(s string) bool {
	if s == "" || strings.HasPrefix(s, "..") || strings.Trim(s, ".") == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !nameByte(s[i]) {
			return false
		}
	}
	return true
}

// validOwner applies the name rules to an owner. GitHub owner names never
// contain a dot.
func validOwner(s string) bool {
	return validName(s) && !strings.Contains(s, ".")
}

// validRepo applies the name rules to a repo name, after the ".git" suffix
// is gone. GitHub resolves "secret.git", "secret." and the like to
// "secret". Wikis are not supported.
func validRepo(s string) bool {
	if !validName(s) {
		return false
	}
	l := strings.ToLower(s)
	return !strings.HasSuffix(l, ".git") && !strings.HasSuffix(l, ".wiki") && !strings.HasSuffix(l, ".")
}
