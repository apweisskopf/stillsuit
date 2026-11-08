package currentrepo

import (
	"sort"

	"stillsuit/internal/config"
)

// originRemote is the remote that gets the origin level. Names compare
// exactly, so "Origin" is another remote.
const originRemote = "origin"

// Grant is the default level of one forge repo of the current dir.
type Grant struct {
	Repo ForgeRepo
	// Level is config.LevelNo, config.PermRead or config.PermWrite.
	Level string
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

// Level returns the level of a remote on one forge. An empty level counts as
// config.PermRead.
func Level(l config.ForgeLevels, remote string) string {
	lv := l.OtherRemotes
	if remote == originRemote {
		lv = l.Origin
	}
	if lv == "" {
		return config.PermRead
	}
	return lv
}

// ForgeLevels returns the levels of a forge in cfg.
func ForgeLevels(cfg config.Config, f Forge) config.ForgeLevels {
	if f == GitLab {
		return cfg.CurrentRepo.GitLab
	}
	return cfg.CurrentRepo.GitHub
}

// Grants returns one grant per forge repo behind the remotes, sorted by
// forge and path, and the URLs that point at no forge. A repo behind origin
// gets the origin level, also when other remotes point at it too. Every
// other repo gets the other_remotes level. Levels of config.LevelNo are
// kept, the caller drops them. GitLab URLs count only with a gitlab section.
func Grants(remotes []Remote, cfg config.Config) ([]Grant, []Ignored) {
	type seen struct {
		repo    ForgeRepo
		remotes []string
	}
	byKey := map[string]*seen{}
	var keys []string
	var ignored []Ignored
	for _, r := range remotes {
		for _, u := range r.URLs {
			fr, err := ParseURL(u, cfg.GitLab)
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
	grants := make([]Grant, 0, len(keys))
	for _, k := range keys {
		s := byKey[k]
		name := s.remotes[0]
		for _, n := range s.remotes {
			if n == originRemote || (name != originRemote && n < name) {
				name = n
			}
		}
		grants = append(grants, Grant{
			Repo:   s.repo,
			Level:  Level(ForgeLevels(cfg, s.repo.Forge), name),
			Remote: name,
		})
	}
	return grants, ignored
}
