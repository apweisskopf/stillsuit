package currentrepo

import (
	"strconv"
	"strings"

	"stillsuit/internal/config"
)

// SSHRemote is one SSH remote URL that git in the session cannot use.
type SSHRemote struct {
	// Remote is raw, see EscapeName.
	Remote string
	// URL is raw. Strip a user and password before output.
	URL string
}

// SSHWarnings returns the SSH remote URLs that git in the session cannot
// use, in remote order. It looks at Remote.ContainerURLs, the URLs as git in
// the container sees them, after the insteadOf rewrites of the container.
// An SSH URL there was not rewritten to HTTPS. It works only when its user,
// host and port are in the SSH allowlist. Every other SSH URL goes out as
// plain ssh, and it fails on the host key check or in the agent filter.
//
// Without a gitlab section, a URL on a host that gets the GitLab hint is
// left to the hint, see HintLevel and HintHosts. Nothing is returned when no
// level can grant anything, as the remotes are then read for the hint only.
func SSHWarnings(remotes []Remote, cfg config.Config, hosts []config.SSHHost) []SSHRemote {
	if !AnyLevel(cfg) {
		return nil
	}
	hinted := map[string]bool{}
	if HintLevel(cfg) {
		for _, h := range HintHosts(remotes) {
			hinted[h] = true
		}
	}
	var out []SSHRemote
	for _, r := range remotes {
	urls:
		for _, u := range r.ContainerURLs {
			user, host, port, ok := splitSSH(u)
			if !ok {
				continue
			}
			if h, ok := hintHost(u); ok && hinted[h] {
				continue
			}
			for _, h := range hosts {
				hp := h.Port
				if hp == 0 {
					hp = sshPort
				}
				if user != "" && user == h.User && strings.EqualFold(host, h.Host) && port == hp {
					continue urls
				}
			}
			out = append(out, SSHRemote{Remote: r.Name, URL: u})
		}
	}
	return out
}

// sshPort is the port of an SSH URL without one.
const sshPort = 22

// splitSSH tells whether a remote URL uses SSH and returns its user, host
// and port. The user is empty when the URL has none. The port is 22 when
// the URL has none, and 0 when it is not a valid port. SSH URLs are the
// schemes ssh, git+ssh and ssh+git, and the scp-like form: a ":" with no
// "/" before it. The scp-like form has no port. A URL with no host is not
// SSH.
func splitSSH(u string) (user, host string, port int, ok bool) {
	port = sshPort
	if i := strings.Index(u, "://"); i >= 0 {
		switch strings.ToLower(u[:i]) {
		case "ssh", "git+ssh", "ssh+git":
		default:
			return "", "", 0, false
		}
		auth, _, _ := strings.Cut(u[i+len("://"):], "/")
		if j := strings.LastIndexByte(auth, '@'); j >= 0 {
			user, auth = auth[:j], auth[j+1:]
		}
		h, p, hasPort := strings.Cut(auth, ":")
		host = h
		if hasPort {
			port = 0
			if validPort(p) {
				port, _ = strconv.Atoi(p)
			}
		}
	} else {
		before, _, found := strings.Cut(u, ":")
		if !found || strings.Contains(before, "/") {
			return "", "", 0, false
		}
		host = before
		if j := strings.LastIndexByte(before, '@'); j >= 0 {
			user, host = before[:j], before[j+1:]
		}
	}
	if host == "" {
		return "", "", 0, false
	}
	return user, host, port, true
}
