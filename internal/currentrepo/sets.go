package currentrepo

import "stillsuit/internal/config"

// Sets returns the repo paths of each placeholder per forge, taken from
// the repos of Repos and in their order. @origin holds the repos behind
// the remote origin, @remotes every repo. Every forge has an entry for
// every placeholder, empty when it is unresolved.
func Sets(repos []RemoteRepo) map[Forge]map[string][]string {
	out := map[Forge]map[string][]string{}
	for _, f := range []Forge{GitHub, GitLab} {
		out[f] = map[string][]string{}
		for _, p := range config.Placeholders {
			out[f][p] = nil
		}
	}
	for _, g := range repos {
		s := out[g.Repo.Forge]
		s[config.PlaceholderRemotes] = append(s[config.PlaceholderRemotes], g.Repo.Path)
		// Repos names origin whenever the repo is behind it.
		if g.Remote == originRemote {
			s[config.PlaceholderOrigin] = append(s[config.PlaceholderOrigin], g.Repo.Path)
		}
	}
	return out
}
