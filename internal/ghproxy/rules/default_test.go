package rules

import (
	"reflect"
	"strings"
	"testing"
)

const pre = "stillsuit: denied by GitHub proxy: "

// def builds a config with no section and the given default grants.
func def(grants ...DefaultGrant) Config {
	return Config{Defaults: grants}
}

var (
	defWrite = DefaultGrant{Repo: "me/app", Permission: PermWrite, Remote: "origin"}
	defRead  = DefaultGrant{Repo: "up/app", Permission: PermRead, Remote: "upstream"}
	defNo    = DefaultGrant{Repo: "no/app", Permission: "no", Remote: "other"}
)

// TestDefaultGrantLikeRule checks that read and write defaults behave
// like a rule with that permission set, and no like no remote.
func TestDefaultGrantLikeRule(t *testing.T) {
	cfg := def(defWrite, defRead, defNo)
	runDecide(t, []decideCase{
		{"write clone", cfg, r("GET", gh, "/me/app.git/info/refs", up), true, "git-upload-pack-refs", Done},
		{"write push refs", cfg, r("GET", gh, "/me/app.git/info/refs", rp), true, "git-receive-pack", Done},
		{"write push body", cfg, r("POST", gh, "/me/app.git/git-receive-pack", ""), false, "git-receive-pack", NeedPush},
		{"write release", cfg, r("POST", api, "/repos/me/app/releases", ""), true, "rest-write-releases", Done},
		{"write upload", cfg, r("POST", upl, "/repos/me/app/releases/1/assets", "name=a"), true, "rest-write-release-asset-upload", Done},
		{"write never", cfg, r("DELETE", api, "/repos/me/app/issues/1", ""), false, "never", Done},
		{"write unlisted", cfg, r("PUT", api, "/repos/me/app/pulls/1/merge", ""), false, "rest-write", Done},
		{"read clone", cfg, r("GET", gh, "/up/app.git/info/refs", up), true, "git-upload-pack-refs", Done},
		{"read rest", cfg, r("GET", api, "/repos/up/app/pulls", ""), true, "rest-read", Done},
		{"read push", cfg, r("GET", gh, "/up/app.git/info/refs", rp), false, "git-receive-pack", Done},
		{"read release", cfg, r("POST", api, "/repos/up/app/releases", ""), false, "rest-write-releases", Done},
		{"no clone", cfg, r("GET", gh, "/no/app.git/info/refs", up), false, "git-upload-pack-refs", Done},
		{"other repo", cfg, r("GET", gh, "/me/other.git/info/refs", up), false, "git-upload-pack-refs", Done},
		{"case repo", cfg, r("GET", gh, "/ME/App.git/info/refs", rp), true, "git-receive-pack", Done},
		{"case rest", cfg, r("POST", api, "/repos/Me/APP/releases", ""), true, "rest-write-releases", Done},
	})

	// Push body checks still apply.
	push := Request{Method: "POST", Host: gh, Path: "/me/app.git/git-receive-pack",
		Push: &Push{Commands: []PushCommand{{Old: oidA, New: oidB, Ref: "refs/heads/x"}}}}
	if d := Decide(push, cfg); !d.Allow || !d.Default || d.Cfg != 0 || d.Repo != "me/app" {
		t.Errorf("push: %+v", d)
	}
	push.Push.Commands[0].New = zeroOID
	d := Decide(push, cfg)
	if want := pre + "POST /me/app.git/git-receive-pack is never allowed: deletes refs/heads/x"; d.Allow || d.Reason != want || !d.Default {
		t.Errorf("push delete: %+v", d)
	}

	// Decision fields.
	d = Decide(r("GET", api, "/repos/up/app/pulls", ""), cfg)
	if !d.Allow || !d.Default || d.Cfg != 0 || d.Repo != "up/app" {
		t.Errorf("read fields: %+v", d)
	}
	d = Decide(r("GET", api, "/repos/no/app/pulls", ""), cfg)
	if d.Allow || d.Default || d.Cfg != 0 || d.Repo != "no/app" {
		t.Errorf("no fields: %+v", d)
	}
}

// TestDefaultGrantNoIsNoRemote checks that a default of no gives the
// same texts as a repo with no remote.
func TestDefaultGrantNoIsNoRemote(t *testing.T) {
	req := r("GET", api, "/repos/no/app/pulls", "")
	for _, c := range []struct {
		name string
		cfg  Config
		want string
	}{
		{"no section", def(defNo), "GET /repos/no/app/pulls, no github section in the config"},
		{"empty list", Config{HasSection: true, Defaults: []DefaultGrant{defNo}}, "GET /repos/no/app/pulls, no github rule matches no/app"},
		{"other rule", Config{HasSection: true, Rules: []Rule{{Match: "x/*", Permission: PermWrite}}, Defaults: []DefaultGrant{defNo}},
			"GET /repos/no/app/pulls, no github rule matches no/app"},
		{"unknown level", def(DefaultGrant{Repo: "no/app", Permission: "admin", Remote: "x"}), "GET /repos/no/app/pulls, no github section in the config"},
		{"empty level", def(DefaultGrant{Repo: "no/app", Remote: "x"}), "GET /repos/no/app/pulls, no github section in the config"},
		// The first entry for a repo decides, so a later write does not
		// lift a no.
		{"duplicate", def(defNo, DefaultGrant{Repo: "No/App", Permission: PermWrite, Remote: "x"}), "GET /repos/no/app/pulls, no github section in the config"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := Decide(req, c.cfg)
			if d.Allow || d.Default || d.Reason != pre+c.want {
				t.Errorf("got %+v, want %q", d, c.want)
			}
		})
	}

	// A default of no takes nothing away from a rule.
	cfg := Config{HasSection: true, Rules: []Rule{{Match: "no/app", Permission: PermWrite}}, Defaults: []DefaultGrant{defNo}}
	if d := Decide(r("POST", api, "/repos/no/app/releases", ""), cfg); !d.Allow || d.Cfg != 1 || d.Default {
		t.Errorf("rule with no default: %+v", d)
	}
}

// TestDefaultGrantRuleWins checks that a matching rule decides, also
// when it grants less than the default.
func TestDefaultGrantRuleWins(t *testing.T) {
	cfg := Config{HasSection: true,
		Rules: []Rule{
			{Match: "x/y", Permission: PermWrite},
			{Match: "me/*", Permission: PermRead},
		},
		Defaults: []DefaultGrant{defWrite, defRead}}

	// The rule grants less: write is denied with the rule text.
	d := Decide(r("POST", api, "/repos/me/app/releases", ""), cfg)
	if want := pre + "POST /repos/me/app/releases needs permission write, rule 2 (me/*) grants read"; d.Allow || d.Reason != want || d.Cfg != 2 || d.Default {
		t.Errorf("rule grants less: %+v", d)
	}
	d = Decide(r("GET", api, "/repos/me/app/pulls", ""), cfg)
	if !d.Allow || d.Cfg != 2 || d.Default {
		t.Errorf("rule read: %+v", d)
	}

	// The rule grants more than the default.
	more := Config{HasSection: true, Rules: []Rule{{Match: "up/*", Permission: PermWrite}}, Defaults: []DefaultGrant{defRead}}
	if d := Decide(r("POST", api, "/repos/up/app/releases", ""), more); !d.Allow || d.Cfg != 1 || d.Default {
		t.Errorf("rule grants more: %+v", d)
	}

	// No rule matches up/app, so the default applies.
	d = Decide(r("GET", api, "/repos/up/app/pulls", ""), cfg)
	if !d.Allow || d.Cfg != 0 || !d.Default {
		t.Errorf("default after rules: %+v", d)
	}
}

// TestDefaultGrantAddedRule checks that a rule added to the list lowers
// a default grant but does not remove it.
func TestDefaultGrantAddedRule(t *testing.T) {
	cfg := Config{HasSection: true, Defaults: []DefaultGrant{defWrite}}
	write := r("POST", api, "/repos/me/app/releases", "")
	read := r("GET", gh, "/me/app.git/info/refs", up)
	if d := Decide(write, cfg); !d.Allow || !d.Default {
		t.Fatalf("before: %+v", d)
	}
	cfg.Rules = append(cfg.Rules, Rule{Match: "me/app", Permission: PermRead})
	d := Decide(write, cfg)
	if want := pre + "POST /repos/me/app/releases needs permission write, rule 1 (me/app) grants read"; d.Allow || d.Reason != want {
		t.Errorf("lowered: %+v", d)
	}
	if d := Decide(read, cfg); !d.Allow || d.Cfg != 1 {
		t.Errorf("read after lowering: %+v", d)
	}
}

// TestDefaultGrantRepoLess checks that a default grant alone opens the
// account-level reads and GraphQL queries, but no repo-less write.
func TestDefaultGrantRepoLess(t *testing.T) {
	gqlq := Request{Method: "POST", Host: api, Path: "/graphql", Body: []byte(`{"query":"{ viewer { login } }"}`), ContentType: jsonCT}
	reads := []Request{r("GET", api, "/", ""), r("GET", api, "/user", ""), r("GET", api, "/users/u", ""), gqlq}
	for _, cfg := range []Config{def(defRead), def(defWrite), {HasSection: true, Defaults: []DefaultGrant{defRead}}} {
		for _, req := range reads {
			if d := Decide(req, cfg); !d.Allow || d.Repo != "" || d.Default {
				t.Errorf("%s %s: %+v", req.Method, req.Path, d)
			}
		}
		if d := Decide(r("POST", api, "/user", ""), cfg); d.Allow || d.Rule != "rest-write" {
			t.Errorf("repo-less write: %+v", d)
		}
		// A search without a repo is not a repo-less read.
		if d := Decide(r("GET", api, "/search/code", "q=x"), cfg); d.Allow || d.Rule != "search" {
			t.Errorf("free search: %+v", d)
		}
	}

	// A default of no or a bad repo opens nothing.
	for name, c := range map[string]struct {
		cfg  Config
		want string
	}{
		"no":          {def(defNo), "GET /user, no github section in the config"},
		"no in list":  {Config{HasSection: true, Defaults: []DefaultGrant{defNo}}, "GET /user, no github rule matches"},
		"bad repo":    {def(DefaultGrant{Repo: "a.b/c", Permission: PermRead}), "GET /user, no github section in the config"},
		"no repo":     {def(DefaultGrant{Permission: PermRead}), "GET /user, no github section in the config"},
		"duplicate":   {def(defNo, DefaultGrant{Repo: "no/app", Permission: PermRead}), "GET /user, no github section in the config"},
		"glob repo":   {def(DefaultGrant{Repo: "*/*", Permission: PermRead}), "GET /user, no github section in the config"},
		"kelvin repo": {def(DefaultGrant{Repo: "K/app", Permission: PermRead}), "GET /user, no github section in the config"},
	} {
		if d := Decide(r("GET", api, "/user", ""), c.cfg); d.Allow || d.Reason != pre+c.want {
			t.Errorf("%s: %+v", name, d)
		}
	}

	// A default never matches by glob or by Unicode case folding.
	for _, g := range []DefaultGrant{{Repo: "*/*", Permission: PermWrite}, {Repo: "K/app", Permission: PermWrite}} {
		if d := Decide(r("GET", api, "/repos/k/app/pulls", ""), def(g)); d.Allow {
			t.Errorf("%q matched k/app: %+v", g.Repo, d)
		}
	}
}

// TestDefaultGrantDenyText checks the deny text and that the rule
// numbers do not shift.
func TestDefaultGrantDenyText(t *testing.T) {
	cfg := Config{HasSection: true,
		Rules: []Rule{
			{Match: "x/*", Permission: PermRead},
			{Match: "o/*", Permission: PermRead},
		},
		Defaults: []DefaultGrant{defRead}}
	d := Decide(r("POST", api, "/repos/up/app/releases", ""), cfg)
	if want := pre + "POST /repos/up/app/releases needs permission write, the default for remote upstream grants read"; d.Allow || d.Reason != want {
		t.Errorf("got %q, want %q", d.Reason, want)
	}
	if !d.Default || d.Cfg != 0 || d.Need != PermWrite || d.Repo != "up/app" {
		t.Errorf("fields: %+v", d)
	}
	d = Decide(r("POST", api, "/repos/o/r/releases", ""), cfg)
	if want := pre + "POST /repos/o/r/releases needs permission write, rule 2 (o/*) grants read"; d.Reason != want || d.Default {
		t.Errorf("rule number shifted: %q", d.Reason)
	}

	// The escaped remote name is shown whole, also when long. Bytes
	// outside printable ASCII never get through.
	long := `"` + strings.Repeat(`\x41`, 64) + `"...`
	d = Decide(r("POST", api, "/repos/up/app/releases", ""), def(DefaultGrant{Repo: "up/app", Permission: PermRead, Remote: long}))
	if want := pre + "POST /repos/up/app/releases needs permission write, the default for remote " + long + " grants read"; d.Reason != want {
		t.Errorf("long remote: %q", d.Reason)
	}
	d = Decide(r("POST", api, "/repos/up/app/releases", ""), def(DefaultGrant{Repo: "up/app", Permission: PermRead, Remote: "a\r\nb"}))
	if strings.ContainsAny(d.Reason, "\r\n") {
		t.Errorf("control bytes in %q", d.Reason)
	}
}

// TestDefaultGrantScope checks that search, the cross-repo table and the
// read body check treat a default-granted repo like a repo a rule
// matches.
func TestDefaultGrantScope(t *testing.T) {
	cfg := def(defWrite, defRead, defNo)
	list := Config{HasSection: true, Rules: []Rule{{Match: "x/*", Permission: PermRead}}, Defaults: []DefaultGrant{defRead}}
	body := r("GET", api, "/repos/me/app/pulls", "")
	body.HasBody = true
	runDecide(t, []decideCase{
		{"search write default", cfg, r("GET", api, "/search/issues", "q=repo:me/app+is:open"), true, "rest-read", Done},
		{"search read default", cfg, r("GET", api, "/search/code", "q=repo:up/app+x"), true, "rest-read", Done},
		{"search head", cfg, r("HEAD", api, "/search/commits", "q=repo:up/app"), true, "rest-read", Done},
		{"search case", cfg, r("GET", api, "/search/issues", "q=repo:Me/APP"), true, "rest-read", Done},
		{"search default after rules", list, r("GET", api, "/search/issues", "q=repo:up/app"), true, "rest-read", Done},
		{"search other repo", cfg, r("GET", api, "/search/issues", "q=repo:me/other"), false, "rest-read", Done},
		{"search no default", cfg, r("GET", api, "/search/issues", "q=repo:no/app"), false, "rest-read", Done},
		{"search other in list", list, r("GET", api, "/search/issues", "q=repo:me/app"), false, "rest-read", Done},
		{"search no repo", cfg, r("GET", api, "/search/issues", "q=is:open"), false, "search", Done},
		{"search two repos", cfg, r("GET", api, "/search/issues", "q=repo:me/app+repo:up/app"), false, "search", Done},
		{"forks", cfg, r("GET", api, "/repos/me/app/forks", ""), false, "cross-repo", Done},
		{"compare other", cfg, r("GET", api, "/repos/up/app/compare/main...x:main", ""), false, "cross-repo", Done},
		{"timeline", cfg, r("GET", api, "/repos/me/app/issues/1/timeline", ""), false, "cross-repo", Done},
		{"commit pulls", cfg, r("GET", api, "/repos/up/app/commits/abc/pulls", ""), false, "cross-repo", Done},
		{"compare same", cfg, r("GET", api, "/repos/up/app/compare/main...dev", ""), true, "rest-read", Done},
		{"read body", cfg, body, false, "rest", Done},
	})

	// The repo and the default level reach the decision.
	d := Decide(r("GET", api, "/search/issues", "q=repo:up/app"), cfg)
	if !d.Allow || !d.Default || d.Cfg != 0 || d.Repo != "up/app" {
		t.Errorf("search fields: %+v", d)
	}
	d = Decide(r("GET", api, "/search/issues", "q=repo:me/other"), cfg)
	if want := pre + "GET /search/issues, no github section in the config"; d.Allow || d.Reason != want || d.Repo != "me/other" {
		t.Errorf("search other: %+v", d)
	}
	d = Decide(r("GET", api, "/search/issues", "q=repo:me/app"), list)
	if want := pre + "GET /search/issues, no github rule matches me/app"; d.Allow || d.Reason != want {
		t.Errorf("search other in list: %+v", d)
	}

	// A default level that does not grant read leaves the search denied.
	for _, lvl := range []Permission{"no", "admin", ""} {
		low := def(DefaultGrant{Repo: "up/app", Permission: lvl, Remote: "upstream"})
		d := Decide(r("GET", api, "/search/issues", "q=repo:up/app"), low)
		if want := pre + "GET /search/issues, no github section in the config"; d.Allow || d.Default || d.Reason != want {
			t.Errorf("level %q: %+v", lvl, d)
		}
	}
	// A rule that matches decides the search, also when the default
	// would grant more.
	ruled := Config{HasSection: true, Rules: []Rule{{Match: "me/app", Permission: "no"}}, Defaults: []DefaultGrant{defWrite}}
	d = Decide(r("GET", api, "/search/issues", "q=repo:me/app"), ruled)
	if want := pre + "GET /search/issues needs permission read, rule 1 (me/app) grants no"; d.Allow || d.Default || d.Reason != want {
		t.Errorf("rule wins search: %+v", d)
	}
}

// TestDefaultGrantGraphQLQuery checks that each root of a GraphQL query
// treats a default-granted repo like a repo a rule matches.
func TestDefaultGrantGraphQLQuery(t *testing.T) {
	repo := func(alias, owner, name string) string {
		return alias + `: repository(owner: "` + owner + `", name: "` + name + `") { name } `
	}
	cfg := def(defWrite, defRead, defNo)
	list := Config{HasSection: true, Rules: []Rule{{Match: "x/*", Permission: PermRead}, {Match: "o/*", Permission: PermRead}}, Defaults: []DefaultGrant{defRead}}
	ruled := Config{HasSection: true, Rules: []Rule{{Match: "me/app", Permission: "no"}}, Defaults: []DefaultGrant{defWrite}}
	tests := []struct {
		name  string
		cfg   Config
		query string
		allow bool
		repo  string
		cfgN  int
		def   bool
		cfgs  []int
		want  string
	}{
		{"write default", cfg, "{ " + repo("a", "me", "app") + "}", true, "me/app", 0, true, []int{0}, ""},
		{"read default", cfg, "{ " + repo("a", "up", "app") + "}", true, "up/app", 0, true, []int{0}, ""},
		{"case", cfg, "{ " + repo("a", "UP", "App") + "}", true, "UP/App", 0, true, []int{0}, ""},
		{"two defaults", cfg, "{ " + repo("a", "me", "app") + "viewer { login } " + repo("b", "up", "app") + "}", true, "me/app", 0, true, []int{0, 0}, ""},
		{"rule and default", list, "{ " + repo("a", "o", "r") + repo("b", "up", "app") + "}", true, "o/r", 2, false, []int{2, 0}, ""},
		{"default and rule", list, "{ " + repo("a", "up", "app") + repo("b", "o", "r") + "}", true, "up/app", 0, true, []int{0, 2}, ""},
		{"other repo", cfg, "{ " + repo("a", "me", "other") + "}", false, "me/other", 0, false, nil,
			"POST /graphql, no github section in the config"},
		{"other next to default", cfg, "{ " + repo("a", "me", "app") + repo("b", "me", "other") + "}", false, "me/other", 0, false, nil,
			"POST /graphql, no github section in the config"},
		{"other in list", list, "{ " + repo("a", "up", "app") + repo("b", "me", "app") + "}", false, "me/app", 0, false, nil,
			"POST /graphql, no github rule matches me/app"},
		{"default no", cfg, "{ " + repo("a", "no", "app") + "}", false, "no/app", 0, false, nil,
			"POST /graphql, no github section in the config"},
		{"rule wins", ruled, "{ " + repo("a", "me", "app") + "}", false, "me/app", 1, false, nil,
			"POST /graphql needs permission read, rule 1 (me/app) grants no"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(mutReq(t, tt.query, nil), tt.cfg)
			if d.Allow != tt.allow || d.Rule != "graphql-query" || d.Pending != Done || d.Repo != tt.repo ||
				d.Cfg != tt.cfgN || d.Default != tt.def || !reflect.DeepEqual(d.Cfgs, tt.cfgs) {
				t.Fatalf("got %+v", d)
			}
			if tt.want != "" && d.Reason != pre+tt.want {
				t.Errorf("reason %q", d.Reason)
			}
		})
	}

	// A default of no alone opens no root, also no repo-less one.
	for _, q := range []string{"{ viewer { login } }", "{ " + repo("a", "no", "app") + "}"} {
		d := Decide(mutReq(t, q, nil), def(defNo))
		if want := pre + "POST /graphql, no github section in the config"; d.Allow || d.Lookup != nil || d.Reason != want {
			t.Errorf("%s: %+v", q, d)
		}
	}

	// A mutation still needs write. A default read allows the query on
	// the repo but not the mutation.
	mut := mutReq(t, createIssue, input("repositoryId", "R_1"))
	mut.Node = &Node{ID: "R_1", Type: NodeRepository, Repo: "up/app"}
	d := Decide(mut, cfg)
	if want := pre + "POST /graphql createIssue needs permission write, the default for remote upstream grants read"; d.Allow || d.Reason != want || d.Need != PermWrite {
		t.Errorf("mutation on read default: %+v", d)
	}
}
