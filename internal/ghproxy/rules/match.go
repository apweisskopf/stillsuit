package rules

import (
	"slices"
	"strings"
)

// Find returns the first rule that matches repo and its number, counted
// from 1. Later rules are not looked at, even if they grant more.
func (c Config) Find(repo string) (int, Rule, bool) {
	for i, r := range c.Rules {
		if c.matches(r.Match, repo) {
			return i + 1, r, true
		}
	}
	return 0, Rule{}, false
}

// matches reports whether a rule match covers repo. A placeholder, a
// match that starts with "@", covers the repos of its set, compared
// without case. A placeholder with no set matches nothing.
func (c Config) matches(match, repo string) bool {
	if strings.HasPrefix(match, "@") {
		return slices.ContainsFunc(c.Sets[match], func(s string) bool { return strings.EqualFold(s, repo) })
	}
	return MatchRepo(match, repo)
}

// anyGrants reports whether at least one rule grants need.
func (c Config) anyGrants(need Permission) bool {
	for _, r := range c.Rules {
		if r.Permission.grants(need) {
			return true
		}
	}
	return false
}

// MatchRepo reports whether the pattern "owner/repo" matches repo,
// ignoring case. A "*" stands for any run of characters, also none,
// inside one name. It never crosses the "/". A pattern or repo that is
// not two non-empty names never matches, and neither does a pattern
// with a dot in the owner part.
func MatchRepo(pattern, repo string) bool {
	po, pr, ok := splitRepo(pattern)
	// Owner names have no dots, so such a pattern matches nothing.
	if !ok || strings.Contains(po, ".") {
		return false
	}
	ro, rr, ok := splitRepo(repo)
	if !ok {
		return false
	}
	return glob(strings.ToLower(po), strings.ToLower(ro)) &&
		glob(strings.ToLower(pr), strings.ToLower(rr))
}

// splitRepo splits "owner/repo" into two non-empty names.
func splitRepo(s string) (string, string, bool) {
	owner, repo, ok := strings.Cut(s, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", false
	}
	return owner, repo, true
}

// glob matches name against pattern, where "*" stands for any run of
// bytes. It runs in linear time per star, without recursion.
func glob(pattern, name string) bool {
	px, nx := 0, 0
	nextPx, nextNx := 0, 0
	for px < len(pattern) || nx < len(name) {
		if px < len(pattern) {
			c := pattern[px]
			if c == '*' {
				// Try to match none first, come back for more.
				nextPx = px
				nextNx = nx + 1
				px++
				continue
			}
			if nx < len(name) && name[nx] == c {
				px++
				nx++
				continue
			}
		}
		if 0 < nextNx && nextNx <= len(name) {
			px = nextPx
			nx = nextNx
			continue
		}
		return false
	}
	return true
}
