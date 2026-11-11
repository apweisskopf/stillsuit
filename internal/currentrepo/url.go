package currentrepo

import (
	"errors"
	"sort"
	"strings"

	"stillsuit/internal/config"
	"stillsuit/internal/ghproxy/rules"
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

// splitURL cuts a remote URL into host, path and the https flag. It applies
// the checks of ParseURL up to the host test. The host has no user and no
// port.
func splitURL(u string) (host, path string, https bool, err error) {
	for i := 0; i < len(u); i++ {
		ch := u[i]
		if ch <= ' ' || ch > '~' || ch == '\\' {
			return "", "", false, errors.New("URL has a space, a backslash, a control byte or a non-ASCII byte")
		}
	}
	if strings.ContainsAny(u, "?#%") {
		return "", "", false, errors.New("URL has a query, a fragment or a %")
	}
	switch {
	case strings.HasPrefix(u, "https://"):
		https = true
		auth, p, ok := strings.Cut(u[len("https://"):], "/")
		if !ok {
			return "", "", false, errors.New("URL has no path")
		}
		h, port, hasPort := strings.Cut(dropUser(auth), ":")
		if hasPort && port != "443" {
			return "", "", false, errors.New("HTTPS URL has a port other than 443")
		}
		host, path = h, p
	case strings.HasPrefix(u, "ssh://"):
		auth, p, ok := strings.Cut(u[len("ssh://"):], "/")
		if !ok {
			return "", "", false, errors.New("URL has no path")
		}
		h, port, hasPort := strings.Cut(dropUser(auth), ":")
		if hasPort && !validPort(port) {
			return "", "", false, errors.New("ssh URL has a bad port")
		}
		host, path = h, p
	case strings.Contains(u, "://"):
		return "", "", false, errors.New("URL scheme is not https or ssh")
	default:
		// scp-like: a ":" with no "/" before it. Anything else is a local
		// path, as git sees it.
		before, p, ok := strings.Cut(u, ":")
		if !ok || strings.Contains(before, "/") {
			return "", "", false, errors.New("URL is a local path")
		}
		host, path = dropUser(before), p
	}

	return host, path, https, nil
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
	host, path, https, err := splitURL(u)
	if err != nil {
		return ForgeRepo{}, err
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
	if !rules.ValidOwner(owner) || !rules.ValidRepo(repo) {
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

// HintHosts returns the hosts of the remote URLs that could be a GitLab host
// but are not covered: URLs in a form of ParseURL with a host other than
// github.com. The hosts are lowercase, sorted, each once, with no user, no
// password and no port. They are raw, see EscapeURL. Local paths and other
// schemes give none.
func HintHosts(remotes []Remote) []string {
	seen := map[string]bool{}
	var hosts []string
	for _, r := range remotes {
		for _, u := range r.URLs {
			host, ok := hintHost(u)
			if !ok {
				continue
			}
			if !seen[host] {
				seen[host] = true
				hosts = append(hosts, host)
			}
		}
	}
	sort.Strings(hosts)
	return hosts
}

// hintHost returns the host of a URL that HintHosts counts, in lowercase.
func hintHost(u string) (string, bool) {
	host, _, _, err := splitURL(u)
	if err != nil || host == "" || strings.EqualFold(host, githubHost) {
		return "", false
	}
	return strings.ToLower(host), true
}
