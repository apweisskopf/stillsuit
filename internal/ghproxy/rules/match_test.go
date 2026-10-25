package rules

import "testing"

func TestMatchRepo(t *testing.T) {
	tests := []struct {
		pattern, repo string
		want          bool
	}{
		{"o/r", "o/r", true},
		{"o/r", "O/R", true},
		{"MyOrg/Repo", "myorg/repo", true},
		{"o/r", "o/rr", false},
		{"o/r", "oo/r", false},
		{"o/*", "o/r", true},
		{"o/*", "o/.github", true},
		{"o/*", "p/r", false},
		{"*/*", "o/r", true},
		{"*/r", "any/r", true},
		{"*/r", "any/x", false},
		{"o/pre*", "o/pre", true},
		{"o/pre*", "o/prefix", true},
		{"o/pre*", "o/xpre", false},
		{"o/*suf", "o/suf", true},
		{"o/*suf", "o/a-suf", true},
		{"o/*suf", "o/suffix", false},
		{"o/a*b*c", "o/abc", true},
		{"o/a*b*c", "o/axxbyyc", true},
		{"o/a*b*c", "o/axxbyy", false},
		{"o/a*b*c", "o/acb", false},
		{"o/**", "o/r", true},
		{"o*/r", "org/r", true},
		{"*", "o/r", false},
		{"*/*/*", "o/r", false},
		{"o/*", "o/r/x", false},
		{"o/", "o/r", false},
		{"/r", "o/r", false},
		{"", "o/r", false},
		{"o/r", "", false},
		{"o/*", "o/", false},
		{"o*", "o/r", false},
		{"o/r*", "o/r/x", false},
		{"secret./*", "secret./x", false},
		{"se.cret/*", "se.cret/x", false},
		{"*./*", "secret./x", false},
		{"o/r.x", "o/r.x", true},
		{"o_/*", "o_/r", true},
	}
	for _, tt := range tests {
		if got := MatchRepo(tt.pattern, tt.repo); got != tt.want {
			t.Errorf("MatchRepo(%q, %q) = %v, want %v", tt.pattern, tt.repo, got, tt.want)
		}
	}
}

func TestMatchRepoNoBacktrackBlowup(t *testing.T) {
	pattern := "o/" + "a*a*a*a*a*a*a*a*a*a*a*a*b"
	repo := "o/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if MatchRepo(pattern, repo) {
		t.Error("matched")
	}
}

func TestPermissionGrants(t *testing.T) {
	tests := []struct {
		have, need Permission
		want       bool
	}{
		{PermRead, PermRead, true},
		{PermRead, PermWrite, false},
		{PermWrite, PermRead, true},
		{PermWrite, PermWrite, true},
		{"", PermRead, false},
		{"admin", PermRead, false},
		{"Write", PermWrite, false},
		{PermWrite, "", false},
	}
	for _, tt := range tests {
		if got := tt.have.grants(tt.need); got != tt.want {
			t.Errorf("%q grants %q = %v", tt.have, tt.need, got)
		}
	}
}
