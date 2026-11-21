// Package rules matches GitLab project paths against the ordered access
// rules of the config and maps a permission set to token permission names.
// It is pure and imports nothing from stillsuit.
package rules

import (
	"slices"
	"strings"
)

// Rule is one access rule. The config checks the pattern, see
// docs/spec/cli.md.
type Rule struct {
	// Match is a project path pattern.
	Match string
	// Permissions is the permission set name, "read" or "write".
	Permissions string
}

// Find returns the index of the first rule that matches path. The bool is
// false when no rule matches, which means no access. A placeholder rule, a
// match that starts with "@", matches the paths in its entry of sets,
// compared without case. A placeholder with no entry matches nothing.
func Find(rules []Rule, sets map[string][]string, path string) (int, bool) {
	for i, r := range rules {
		if strings.HasPrefix(r.Match, "@") {
			if slices.ContainsFunc(sets[r.Match], func(s string) bool { return strings.EqualFold(s, path) }) {
				return i, true
			}
		} else if Match(r.Match, path) {
			return i, true
		}
	}
	return -1, false
}

// Match reports whether the project path matches the pattern, ignoring case.
// A "*" stands for any run of characters inside one segment. A "**" segment
// stands for any number of whole segments, also none.
func Match(pattern, path string) bool {
	return matchSegs(
		strings.Split(strings.ToLower(pattern), "/"),
		strings.Split(strings.ToLower(path), "/"),
	)
}

func matchSegs(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			// Collapse a run of "**" and try every split point.
			for len(pat) > 0 && pat[0] == "**" {
				pat = pat[1:]
			}
			if len(pat) == 0 {
				return true
			}
			for i := 0; i <= len(segs); i++ {
				if matchSegs(pat, segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 || !matchSeg(pat[0], segs[0]) {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
}

// matchSeg matches one segment with "*" as any run of characters.
func matchSeg(pat, s string) bool {
	star, mark := -1, 0
	p, i := 0, 0
	for i < len(s) {
		switch {
		case p < len(pat) && pat[p] == '*':
			star, mark = p, i
			p++
		case p < len(pat) && pat[p] == s[i]:
			p++
			i++
		case star >= 0:
			mark++
			i = mark
			p = star + 1
		default:
			return false
		}
	}
	for p < len(pat) && pat[p] == '*' {
		p++
	}
	return p == len(pat)
}
