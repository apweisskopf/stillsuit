package currentrepo

import (
	"sort"

	"stillsuit/internal/config"
)

// originRemote is the remote of @origin. Names compare exactly, so
// "Origin" is another remote.
const originRemote = "origin"

// RemoteRepo is one forge repo of the current dir.
type RemoteRepo struct {
	Repo ForgeRepo
	// Remote is the remote that messages name: "origin" when the repo is
	// behind it, else the first of its remotes in byte order. It is raw,
	// see EscapeName.
	Remote string
}

// Ignored is one remote URL that is not on a forge.
type Ignored struct {
	Remote string
	// URL is raw. Strip a user and password before output.
	URL    string
	Reason string
}

// Repos returns one entry per forge repo behind the remotes, sorted by
// forge and lowercase path, and the URLs that point at no forge. GitLab
// URLs count only with a gitlab section, gl not nil.
func Repos(remotes []Remote, gl *config.GitLab) ([]RemoteRepo, []Ignored) {
	type seen struct {
		repo    ForgeRepo
		remotes []string
	}
	byKey := map[string]*seen{}
	var keys []string
	var ignored []Ignored
	for _, r := range remotes {
		for _, u := range r.URLs {
			fr, err := ParseURL(u, gl)
			if err != nil {
				ignored = append(ignored, Ignored{Remote: r.Name, URL: u, Reason: err.Error()})
				continue
			}
			s := byKey[fr.Key()]
			if s == nil {
				s = &seen{repo: fr}
				byKey[fr.Key()] = s
				keys = append(keys, fr.Key())
			}
			s.remotes = append(s.remotes, r.Name)
		}
	}
	sort.Strings(keys)
	repos := make([]RemoteRepo, 0, len(keys))
	for _, k := range keys {
		s := byKey[k]
		name := s.remotes[0]
		for _, n := range s.remotes {
			if n == originRemote || (name != originRemote && n < name) {
				name = n
			}
		}
		repos = append(repos, RemoteRepo{Repo: s.repo, Remote: name})
	}
	return repos, ignored
}
