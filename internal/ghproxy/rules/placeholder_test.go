package rules

import "testing"

// placeholders is a config with the placeholder sets of a repo with the
// remotes origin (me/app) and upstream (up/app).
func placeholders(rs ...Rule) Config {
	return Config{HasSection: true, Rules: rs, Sets: map[string][]string{
		"@origin":  {"me/app"},
		"@remotes": {"me/app", "up/app"},
	}}
}

// TestPlaceholderFirstMatch checks that a placeholder rule is an ordinary
// rule: the first match decides, and the deny text names its match.
func TestPlaceholderFirstMatch(t *testing.T) {
	cfg := placeholders(
		Rule{Match: "@origin", Permission: PermWrite},
		Rule{Match: "@remotes", Permission: PermRead},
	)
	for _, tc := range []struct {
		name  string
		cfg   Config
		path  string
		allow bool
		cfgN  int
		want  string
	}{
		{"origin write", cfg, "/repos/me/app/releases", true, 1, ""},
		{"case", cfg, "/repos/ME/App/releases", true, 1, ""},
		{"remotes read", cfg, "/repos/up/app/releases", false, 2,
			"POST /repos/up/app/releases needs permission write, rule 2 (@remotes) grants read"},
		{"not in a set", cfg, "/repos/me/other/releases", false, 0,
			"POST /repos/me/other/releases, no github rule matches me/other"},
		// A wildcard in front wins for the current repo too.
		{"wildcard first", placeholders(Rule{Match: "*/*", Permission: PermRead}, Rule{Match: "@origin", Permission: PermWrite}),
			"/repos/me/app/releases", false, 1, "POST /repos/me/app/releases needs permission write, rule 1 (*/*) grants read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(r("POST", api, tc.path, ""), tc.cfg)
			if d.Allow != tc.allow || d.Cfg != tc.cfgN {
				t.Fatalf("got %+v", d)
			}
			if tc.want != "" && d.Reason != denyPrefix+tc.want {
				t.Errorf("reason %q, want %q", d.Reason, denyPrefix+tc.want)
			}
		})
	}
}

// TestPlaceholderUnresolved checks that a placeholder with an empty set
// matches nothing, never every repo, and keeps the numbers of later rules.
func TestPlaceholderUnresolved(t *testing.T) {
	cfg := Config{HasSection: true, Rules: []Rule{
		{Match: "@origin", Permission: PermWrite},
		{Match: "o/*", Permission: PermRead},
	}, Sets: map[string][]string{"@origin": nil}}
	d := Decide(r("POST", api, "/repos/o/r/releases", ""), cfg)
	if want := denyPrefix + "POST /repos/o/r/releases needs permission write, rule 2 (o/*) grants read"; d.Reason != want || d.Cfg != 2 {
		t.Errorf("got %+v", d)
	}
	// No set at all, as in a config built without the sets.
	cfg.Sets = nil
	d = Decide(r("GET", api, "/repos/me/app/pulls", ""), cfg)
	if want := denyPrefix + "GET /repos/me/app/pulls, no github rule matches me/app"; d.Allow || d.Reason != want {
		t.Errorf("got %+v", d)
	}
	// The match itself is never a repo.
	if _, _, ok := cfg.Find("@origin"); ok {
		t.Error("@origin matched itself")
	}
}

// TestPlaceholderPreChecks checks that the pre-checks count every rule,
// an unresolved or shadowed placeholder rule too. The repo check after
// them still denies.
func TestPlaceholderPreChecks(t *testing.T) {
	unresolved := Config{HasSection: true, Rules: []Rule{{Match: "@origin", Permission: PermWrite}}}
	shadowed := placeholders(Rule{Match: "*/*", Permission: PermRead}, Rule{Match: "@origin", Permission: PermWrite})

	// A repo-less read.
	if d := Decide(r("GET", api, "/user", ""), unresolved); !d.Allow {
		t.Errorf("repo-less read: %+v", d)
	}
	// A query with node ids gets its lookup.
	nodes := mutReq(t, `{ node(id: "I_1") { id } }`, nil)
	if d := Decide(nodes, unresolved); d.Pending != NeedLookup {
		t.Errorf("node query: %+v", d)
	}
	// A mutation gets its lookup, then the repo check denies.
	for name, cfg := range map[string]Config{"unresolved": unresolved, "shadowed": shadowed} {
		mut := mutReq(t, createIssue, input("repositoryId", "R_1"))
		if d := Decide(mut, cfg); d.Pending != NeedLookup {
			t.Errorf("%s: mutation pre-check: %+v", name, d)
		}
		mut.Node = &Node{ID: "R_1", Type: NodeRepository, Repo: "me/app"}
		if d := Decide(mut, cfg); d.Allow {
			t.Errorf("%s: mutation allowed: %+v", name, d)
		}
	}
}
