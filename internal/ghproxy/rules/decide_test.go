package rules

import (
	"strings"
	"testing"
)

var (
	cfgNone  = Config{}
	cfgEmpty = Config{HasSection: true}
	cfgRead  = Config{HasSection: true, Rules: []Rule{{Match: "*/*", Permission: PermRead}}}
	cfgWrite = Config{HasSection: true, Rules: []Rule{{Match: "*/*", Permission: PermWrite}}}
)

const (
	gh  = "github.com"
	api = "api.github.com"
	upl = "uploads.github.com"
	up  = "service=git-upload-pack"
	rp  = "service=git-receive-pack"
)

// r builds a Request without a body.
func r(method, host, path, query string) Request {
	return Request{Method: method, Host: host, Path: path, Query: query}
}

type decideCase struct {
	name  string
	cfg   Config
	req   Request
	allow bool
	rule  string
	// pending is the expected Pending, Done by default.
	pending Pending
}

func runDecide(t *testing.T, tests []decideCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(tt.req, tt.cfg)
			if d.Allow != tt.allow || d.Pending != tt.pending {
				t.Fatalf("Allow = %v, Pending = %v, want %v, %v (rule %q, reason %q)",
					d.Allow, d.Pending, tt.allow, tt.pending, d.Rule, d.Reason)
			}
			if d.Rule != tt.rule {
				t.Errorf("Rule = %q, want %q (reason %q)", d.Rule, tt.rule, d.Reason)
			}
			denied := !d.Allow && d.Pending == Done
			if denied && !strings.HasPrefix(d.Reason, "stillsuit: denied by GitHub proxy: ") {
				t.Errorf("deny reason %q lacks the prefix", d.Reason)
			}
			if !denied && d.Reason != "" {
				t.Errorf("reason %q on a non-deny", d.Reason)
			}
		})
	}
}

// TestWriteTable is the write table of the spec, plus near misses.
func TestWriteTable(t *testing.T) {
	runDecide(t, []decideCase{
		{"create release", cfgWrite, r("POST", api, "/repos/o/r/releases", ""), true, "rest-write-releases", Done},
		{"edit release", cfgWrite, r("PATCH", api, "/repos/o/r/releases/123", ""), true, "rest-write-releases", Done},
		{"edit release asset", cfgWrite, r("PATCH", api, "/repos/o/r/releases/assets/9", ""), true, "rest-write-releases", Done},
		{"generate notes", cfgWrite, r("POST", api, "/repos/o/r/releases/generate-notes", ""), true, "rest-write-releases", Done},
		{"upload asset", cfgWrite, r("POST", upl, "/repos/o/r/releases/1/assets", "name=a.zip"), true, "rest-write-release-asset-upload", Done},
		{"upload asset label", cfgWrite, r("POST", upl, "/repos/o/r/releases/1/assets", "name=a.zip&label=A"), true, "rest-write-release-asset-upload", Done},
		{"upload asset label first", cfgWrite, r("POST", upl, "/repos/o/r/releases/1/assets", "label=A&name=a.zip"), true, "rest-write-release-asset-upload", Done},
		{"upload host port", cfgWrite, r("POST", "Uploads.GitHub.com:443", "/repos/o/r/releases/1/assets", "name=a"), true, "rest-write-release-asset-upload", Done},
		{"repos any case", cfgWrite, r("POST", api, "/REPOS/o/r/releases", ""), true, "rest-write-releases", Done},

		// near misses
		{"create release trailing slash", cfgWrite, r("POST", api, "/repos/o/r/releases/", ""), false, "rest", Done},
		{"create release query", cfgWrite, r("POST", api, "/repos/o/r/releases", "x=1"), false, "rest-write-releases", Done},
		{"edit release query", cfgWrite, r("PATCH", api, "/repos/o/r/releases/1", "x=1"), false, "rest-write-releases", Done},
		{"edit release not id", cfgWrite, r("PATCH", api, "/repos/o/r/releases/latest", ""), false, "rest-write", Done},
		{"edit release encoded id", cfgWrite, r("PATCH", api, "/repos/o/r/releases/%31", ""), false, "rest-write", Done},
		{"edit release negative id", cfgWrite, r("PATCH", api, "/repos/o/r/releases/-1", ""), false, "rest-write", Done},
		{"post release id", cfgWrite, r("POST", api, "/repos/o/r/releases/1", ""), false, "rest-write", Done},
		{"put release", cfgWrite, r("PUT", api, "/repos/o/r/releases/1", ""), false, "rest-write", Done},
		{"patch generate notes", cfgWrite, r("PATCH", api, "/repos/o/r/releases/generate-notes", ""), false, "rest-write", Done},
		{"releases upper", cfgWrite, r("POST", api, "/repos/o/r/Releases", ""), false, "rest-write", Done},
		{"asset upload on api", cfgWrite, r("POST", api, "/repos/o/r/releases/1/assets", "name=a"), false, "rest-write", Done},
		{"release on uploads", cfgWrite, r("POST", upl, "/repos/o/r/releases", ""), false, "uploads", Done},
		{"upload no query", cfgWrite, r("POST", upl, "/repos/o/r/releases/1/assets", ""), false, "rest-write-release-asset-upload", Done},
		{"upload empty name", cfgWrite, r("POST", upl, "/repos/o/r/releases/1/assets", "name="), false, "rest-write-release-asset-upload", Done},
		{"upload label only", cfgWrite, r("POST", upl, "/repos/o/r/releases/1/assets", "label=a"), false, "rest-write-release-asset-upload", Done},
		{"upload dup name", cfgWrite, r("POST", upl, "/repos/o/r/releases/1/assets", "name=a&name=b"), false, "rest-write-release-asset-upload", Done},
		{"upload dup label", cfgWrite, r("POST", upl, "/repos/o/r/releases/1/assets", "name=a&label=b&label=c"), false, "rest-write-release-asset-upload", Done},
		{"upload other key", cfgWrite, r("POST", upl, "/repos/o/r/releases/1/assets", "name=a&x=1"), false, "rest-write-release-asset-upload", Done},
		{"upload semicolon", cfgWrite, r("POST", upl, "/repos/o/r/releases/1/assets", "name=a;x=1"), false, "rest-write-release-asset-upload", Done},
		{"upload get", cfgWrite, r("GET", upl, "/repos/o/r/releases/1/assets", "name=a"), false, "uploads", Done},
		{"upload put", cfgWrite, r("PUT", upl, "/repos/o/r/releases/1/assets", "name=a"), false, "uploads", Done},
		{"upload bad id", cfgWrite, r("POST", upl, "/repos/o/r/releases/x/assets", "name=a"), false, "uploads", Done},
		{"upload trailing slash", cfgWrite, r("POST", upl, "/repos/o/r/releases/1/assets/", "name=a"), false, "uploads", Done},
		{"upload root", cfgWrite, r("GET", upl, "/", ""), false, "uploads", Done},
		{"upload bad repo name", cfgWrite, r("POST", upl, "/repos/o/r.git/releases/1/assets", "name=a"), false, "repo-unknown", Done},

		// with read only
		{"create release read", cfgRead, r("POST", api, "/repos/o/r/releases", ""), false, "rest-write-releases", Done},
		{"upload asset read", cfgRead, r("POST", upl, "/repos/o/r/releases/1/assets", "name=a"), false, "rest-write-release-asset-upload", Done},

		// not in v1
		{"create issue", cfgWrite, r("POST", api, "/repos/o/r/issues", ""), false, "rest-write", Done},
		{"create pull", cfgWrite, r("POST", api, "/repos/o/r/pulls", ""), false, "rest-write", Done},
		{"comment", cfgWrite, r("POST", api, "/repos/o/r/issues/1/comments", ""), false, "rest-write", Done},
		{"merge", cfgWrite, r("PUT", api, "/repos/o/r/pulls/1/merge", ""), false, "rest-write", Done},
		{"merge upstream", cfgWrite, r("POST", api, "/repos/o/r/merge-upstream", ""), false, "rest-write", Done},
		{"review", cfgWrite, r("POST", api, "/repos/o/r/pulls/1/reviews", ""), false, "rest-write", Done},
		{"labels", cfgWrite, r("POST", api, "/repos/o/r/issues/1/labels", ""), false, "rest-write", Done},
		{"create ref", cfgWrite, r("POST", api, "/repos/o/r/git/refs", ""), false, "rest-write", Done},
		{"user write", cfgWrite, r("PATCH", api, "/user", ""), false, "rest-write", Done},
		{"api root post", cfgWrite, r("POST", api, "/", ""), false, "rest-write", Done},
		{"options", cfgWrite, r("OPTIONS", api, "/repos/o/r", ""), false, "rest-write", Done},
		{"lowercase get", cfgWrite, r("get", api, "/repos/o/r", ""), false, "rest-write", Done},
	})
}

// TestNeverList checks the never allowed list with write on every repo.
func TestNeverList(t *testing.T) {
	never := []Request{
		r("DELETE", api, "/repos/o/r", ""),
		r("DELETE", api, "/repos/o/r/issues/1", ""),
		r("DELETE", api, "/user", ""),
		r("DELETE", api, "/", ""),
		r("DELETE", api, "/repos/o/r/releases/1", ""),
		r("DELETE", upl, "/repos/o/r/releases/1/assets", "name=a"),
		r("DELETE", gh, "/o/r/info/refs", up),
		r("DELETE", gh, "/o/r.git/git-receive-pack", ""),
		r("DELETE", gh, "/o/r", ""),
		r("PATCH", api, "/repos/o/r", ""),
		r("PUT", api, "/repos/o/r/branches/main/protection", ""),
		r("POST", api, "/repos/o/r/branches/main/protection/required_signatures", ""),
		r("PUT", api, "/repos/o/r/rulesets/1", ""),
		r("POST", api, "/repos/o/r/rulesets", ""),
		r("POST", api, "/repos/o/r/pages", ""),
		r("PUT", api, "/repos/o/r/environments/prod", ""),
		r("POST", api, "/user/repos", ""),
		r("POST", api, "/orgs/o/repos", ""),
		r("POST", api, "/repos/o/r/transfer", ""),
		r("POST", api, "/repos/o/r/forks", ""),
		r("POST", api, "/repos/o/r/hooks", ""),
		r("PATCH", api, "/repos/o/r/hooks/1", ""),
		r("POST", api, "/repos/o/r/keys", ""),
		r("PUT", api, "/repos/o/r/collaborators/u", ""),
		r("PATCH", api, "/repos/o/r/invitations/1", ""),
		r("POST", api, "/repos/o/r/actions/workflows/1/dispatches", ""),
		r("PUT", api, "/repos/o/r/actions/secrets/X", ""),
		r("PUT", api, "/repos/o/r/actions", ""),
		r("PUT", api, "/repos/o/r/dependabot/secrets/X", ""),
		r("PUT", api, "/repos/o/r/codespaces/secrets/X", ""),
		r("POST", api, "/repos/o/r/dispatches", ""),
		r("PATCH", api, "/repos/o/r/git/refs/heads/main", ""),
		r("PATCH", api, "/repos/o/r/git/refs", ""),
		r("POST", api, "/REPOS/o/r/Hooks", ""),
		r("POST", api, "/repos/o/r/%68ooks", ""),
	}
	for _, req := range never {
		for _, cfg := range []Config{cfgWrite, cfgNone} {
			d := Decide(req, cfg)
			want := "stillsuit: denied by GitHub proxy: " + req.Method + " " + req.Path + " is never allowed"
			if d.Allow || d.Rule != "never" || d.Reason != want {
				t.Errorf("%s %s %s: got %+v", req.Method, req.Host, req.Path, d)
			}
		}
	}

	// Reads on the same paths follow rest-read. Writes near the list
	// that are not on it get the normal no-rule message.
	runDecide(t, []decideCase{
		{"get actions", cfgRead, r("GET", api, "/repos/o/r/actions/runs", ""), true, "rest-read", Done},
		{"head hooks", cfgRead, r("HEAD", api, "/repos/o/r/hooks", ""), true, "rest-read", Done},
		{"get protection", cfgRead, r("GET", api, "/repos/o/r/branches/main/protection", ""), true, "rest-read", Done},
		{"put repo", cfgWrite, r("PUT", api, "/repos/o/r", ""), false, "rest-write", Done},
		{"post repo", cfgWrite, r("POST", api, "/repos/o/r", ""), false, "rest-write", Done},
		{"patch branch", cfgWrite, r("PATCH", api, "/repos/o/r/branches/main", ""), false, "rest-write", Done},
		{"post transfer extra", cfgWrite, r("POST", api, "/repos/o/r/transfer/x", ""), false, "rest-write", Done},
		{"put forks", cfgWrite, r("PUT", api, "/repos/o/r/forks", ""), false, "rest-write", Done},
		{"post git refs", cfgWrite, r("POST", api, "/repos/o/r/git/refs", ""), false, "rest-write", Done},
		{"post user other", cfgWrite, r("POST", api, "/user/emails", ""), false, "rest-write", Done},
	})
}

// TestRepoLessReads checks the closed list of reads that need no repo.
func TestRepoLessReads(t *testing.T) {
	gqlq := Request{Method: "POST", Host: api, Path: "/graphql", Body: []byte(`{"query":"{ viewer { login } }"}`), ContentType: jsonCT}
	allowed := []Request{
		r("GET", api, "/", ""),
		r("HEAD", api, "/", ""),
		r("GET", api, "/user", ""),
		r("HEAD", api, "/user", ""),
		r("GET", api, "/users/u", ""),
		r("HEAD", api, "/users/u", ""),
		r("GET", api, "/rate_limit", ""),
		r("GET", api, "/meta", ""),
		r("GET", api, "/licenses", ""),
		r("GET", api, "/licenses/mit", ""),
		r("GET", "API.GitHub.com:443", "/user", ""),
		gqlq,
	}
	for _, req := range allowed {
		// Any rule makes them work, also a narrow read rule.
		for _, cfg := range []Config{cfgRead, cfgWrite, {HasSection: true, Rules: []Rule{{Match: "x/y", Permission: PermRead}}}} {
			if d := Decide(req, cfg); !d.Allow || d.Repo != "" || d.Cfg != 0 {
				t.Errorf("%s %s: got %+v", req.Method, req.Path, d)
			}
		}
		d := Decide(req, cfgNone)
		if want := "stillsuit: denied by GitHub proxy: " + req.Method + " " + req.Path + ", no github section in the config"; d.Allow || d.Reason != want {
			t.Errorf("%s %s no section: got %+v", req.Method, req.Path, d)
		}
		d = Decide(req, cfgEmpty)
		if want := "stillsuit: denied by GitHub proxy: " + req.Method + " " + req.Path + ", no github rule matches"; d.Allow || d.Reason != want {
			t.Errorf("%s %s empty list: got %+v", req.Method, req.Path, d)
		}
	}

	runDecide(t, []decideCase{
		{"gists", cfgWrite, r("GET", api, "/gists", ""), false, "repo-unknown", Done},
		{"emojis", cfgWrite, r("GET", api, "/emojis", ""), false, "repo-unknown", Done},
		{"octocat", cfgWrite, r("GET", api, "/octocat", ""), false, "repo-unknown", Done},
		{"user orgs", cfgWrite, r("GET", api, "/user/orgs", ""), false, "repo-unknown", Done},
		{"user repos", cfgWrite, r("GET", api, "/user/repos", ""), false, "repo-unknown", Done},
		{"user trailing slash", cfgWrite, r("GET", api, "/user/", ""), false, "rest", Done},
		{"orgs repos", cfgWrite, r("GET", api, "/orgs/o/repos", ""), false, "repo-unknown", Done},
		{"org", cfgWrite, r("GET", api, "/orgs/o", ""), false, "repo-unknown", Done},
		{"notifications", cfgWrite, r("GET", api, "/notifications", ""), false, "repo-unknown", Done},
		{"users repos", cfgWrite, r("GET", api, "/users/u/repos", ""), false, "repo-unknown", Done},
		{"users list", cfgWrite, r("GET", api, "/users", ""), false, "repo-unknown", Done},
		{"rate limit sub", cfgWrite, r("GET", api, "/rate_limit/x", ""), false, "repo-unknown", Done},
		{"meta sub", cfgWrite, r("GET", api, "/meta/x", ""), false, "repo-unknown", Done},
		{"licenses deep", cfgWrite, r("GET", api, "/licenses/mit/x", ""), false, "repo-unknown", Done},
		{"search without repo", cfgWrite, r("GET", api, "/search/code", "q=x"), false, "search", Done},
		{"search root", cfgWrite, r("GET", api, "/search", ""), false, "search", Done},
		{"user events", cfgWrite, r("GET", api, "/users/u/events", ""), false, "repo-unknown", Done},
		{"head notifications", cfgWrite, r("HEAD", api, "/notifications", ""), false, "repo-unknown", Done},
		{"user upper", cfgWrite, r("GET", api, "/User", ""), false, "repo-unknown", Done},
		{"repositories by id", cfgWrite, r("GET", api, "/repositories/1/pulls", ""), false, "repo-unknown", Done},
		{"networks", cfgWrite, r("GET", api, "/networks/o/r/events", ""), false, "repo-unknown", Done},
		{"repos without repo", cfgWrite, r("GET", api, "/repos/o", ""), false, "repo-unknown", Done},
		{"repos only", cfgWrite, r("GET", api, "/repos", ""), false, "repo-unknown", Done},
		{"escaped repos", cfgWrite, r("GET", api, "/%72epos/o/r", ""), false, "rest", Done},
		{"escaped owner", cfgWrite, r("GET", api, "/repos/%6f/r", ""), false, "rest", Done},
		{"escaped user", cfgWrite, r("GET", api, "/%75ser", ""), false, "rest", Done},
		{"escape deep is fine", cfgWrite, r("GET", api, "/repos/o/r/contents/a%20b", ""), true, "rest-read", Done},
		{"user post", cfgWrite, r("POST", api, "/user", ""), false, "rest-write", Done},
	})
}

// TestNameRules covers the owner and repo name rules in git and REST paths.
func TestNameRules(t *testing.T) {
	runDecide(t, []decideCase{
		{"git plain", cfgRead, r("GET", gh, "/o/r/info/refs", up), true, "git-upload-pack-refs", Done},
		{"git .git", cfgRead, r("GET", gh, "/o/r.git/info/refs", up), true, "git-upload-pack-refs", Done},
		{"git dot repo", cfgRead, r("GET", gh, "/o/.github/info/refs", up), true, "git-upload-pack-refs", Done},
		{"git dot repo .git", cfgRead, r("GET", gh, "/o/.github.git/info/refs", up), true, "git-upload-pack-refs", Done},
		{"git double .git", cfgRead, r("GET", gh, "/o/secret.git.git/info/refs", up), false, "git", Done},
		{"git upper .GIT", cfgRead, r("GET", gh, "/o/secret.GIT/info/refs", up), false, "git", Done},
		{"git trailing dot", cfgRead, r("GET", gh, "/o/secret./info/refs", up), false, "git", Done},
		{"git trailing dot .git", cfgRead, r("GET", gh, "/o/secret..git/info/refs", up), false, "git", Done},
		{"git wiki", cfgRead, r("GET", gh, "/o/secret.wiki.git/info/refs", up), false, "git", Done},
		{"git wiki upper", cfgRead, r("GET", gh, "/o/secret.WIKI/info/refs", up), false, "git", Done},
		{"git dot owner", cfgRead, r("GET", gh, "/.o/r/info/refs", up), false, "git", Done},
		{"git owner trailing dot", cfgRead, r("GET", gh, "/secret./r/info/refs", up), false, "git", Done},
		{"git owner inner dot", cfgRead, r("GET", gh, "/se.cret/r/info/refs", up), false, "git", Done},
		{"git owner underscore", cfgRead, r("GET", gh, "/secret_/r/info/refs", up), true, "git-upload-pack-refs", Done},
		{"git dots repo", cfgRead, r("GET", gh, "/o/.../info/refs", up), false, "git", Done},
		{"git dotdot prefix", cfgRead, r("GET", gh, "/o/..r/info/refs", up), false, "git", Done},
		{"git only .git", cfgRead, r("POST", gh, "/o/.git/git-upload-pack", ""), false, "git", Done},
		{"git bad char", cfgRead, r("GET", gh, "/o/r+x/info/refs", up), false, "git", Done},
		{"git percent", cfgRead, r("GET", gh, "/o/r%20/info/refs", up), false, "git", Done},
		{"git bad name beats never", cfgRead, r("DELETE", gh, "/o/r.wiki/info/refs", up), false, "git", Done},

		{"rest plain", cfgRead, r("GET", api, "/repos/o/r", ""), true, "rest-read", Done},
		{"rest dot repo", cfgRead, r("GET", api, "/repos/o/.github/contents", ""), true, "rest-read", Done},
		{"rest .git", cfgRead, r("GET", api, "/repos/o/secret.git", ""), false, "repo-unknown", Done},
		{"rest .GIT", cfgRead, r("GET", api, "/repos/o/secret.GIT/pulls", ""), false, "repo-unknown", Done},
		{"rest wiki", cfgRead, r("GET", api, "/repos/o/secret.wiki", ""), false, "repo-unknown", Done},
		{"rest trailing dot", cfgRead, r("GET", api, "/repos/o/secret.", ""), false, "repo-unknown", Done},
		{"rest dot owner", cfgRead, r("GET", api, "/repos/.o/r", ""), false, "repo-unknown", Done},
		{"rest owner trailing dot", cfgRead, r("GET", api, "/repos/secret./r", ""), false, "repo-unknown", Done},
		{"rest owner inner dot", cfgRead, r("GET", api, "/repos/se.cret/r", ""), false, "repo-unknown", Done},
		{"rest owner underscore", cfgRead, r("GET", api, "/repos/secret_/r", ""), true, "rest-read", Done},
		{"upload owner dot", cfgWrite, r("POST", upl, "/repos/secret./r/releases/1/assets", "name=a"), false, "repo-unknown", Done},
		{"rest dots repo", cfgRead, r("GET", api, "/repos/o/.../x", ""), false, "repo-unknown", Done},
		{"rest bad char", cfgRead, r("GET", api, "/repos/o/r@x", ""), false, "repo-unknown", Done},
		{"rest bad name beats never", cfgRead, r("DELETE", api, "/repos/o/r.git", ""), false, "repo-unknown", Done},
	})
}

// TestPaths covers the path rules shared by all hosts.
func TestPaths(t *testing.T) {
	runDecide(t, []decideCase{
		{"host other", cfgWrite, r("GET", "example.com", "/user", ""), false, "host", Done},
		{"host subdomain", cfgWrite, r("GET", "evil.github.com", "/user", ""), false, "host", Done},
		{"host trailing dot", cfgWrite, r("GET", "api.github.com.", "/user", ""), false, "host", Done},
		{"host other port", cfgWrite, r("GET", "api.github.com:8443", "/user", ""), false, "host", Done},
		{"host empty port", cfgWrite, r("GET", "api.github.com:", "/user", ""), false, "host", Done},
		{"host empty", cfgWrite, r("GET", "", "/user", ""), false, "host", Done},

		{"git upload-pack", cfgRead, r("POST", gh, "/o/r.git/git-upload-pack", ""), true, "git-upload-pack", Done},
		{"git upload-pack get", cfgRead, r("GET", gh, "/o/r/git-upload-pack", ""), false, "git-upload-pack", Done},
		{"git upload-pack query", cfgRead, r("POST", gh, "/o/r/git-upload-pack", "x"), false, "git-upload-pack", Done},
		{"git info/refs post", cfgRead, r("POST", gh, "/o/r/info/refs", up), false, "git-info-refs", Done},
		{"git no service", cfgRead, r("GET", gh, "/o/r/info/refs", ""), false, "git-info-refs", Done},
		{"git dup service", cfgRead, r("GET", gh, "/o/r/info/refs", up+"&"+up), false, "git-info-refs", Done},
		{"git extra key", cfgRead, r("GET", gh, "/o/r/info/refs", up+"&x=1"), false, "git-info-refs", Done},
		{"git encoded service", cfgWrite, r("GET", gh, "/o/r/info/refs", "service=git-receive%2Dpack"), false, "git-info-refs", Done},
		{"git unknown service", cfgRead, r("GET", gh, "/o/r/info/refs", "service=git-upload-archive"), false, "git-info-refs", Done},
		{"git dotdot", cfgRead, r("GET", gh, "/o/../x/r/info/refs", up), false, "git", Done},
		{"git double slash", cfgRead, r("GET", gh, "//o/r/info/refs", up), false, "git", Done},
		{"git backslash", cfgRead, r("POST", gh, "/o\\r/git-upload-pack", ""), false, "git", Done},
		{"git trailing slash", cfgRead, r("POST", gh, "/o/r/git-upload-pack/", ""), false, "git", Done},
		{"git extra segment", cfgRead, r("POST", gh, "/o/r/x/git-upload-pack", ""), false, "git", Done},
		{"git upper", cfgRead, r("POST", gh, "/o/r/Git-Upload-Pack", ""), false, "git", Done},
		{"git lfs", cfgRead, r("POST", gh, "/o/r.git/info/lfs/objects/batch", ""), false, "git", Done},
		{"git root", cfgRead, r("GET", gh, "/", ""), false, "git", Done},
		{"git empty", cfgRead, r("GET", gh, "", ""), false, "git", Done},
		{"git repo page", cfgRead, r("GET", gh, "/o/r", ""), false, "git", Done},
		{"git control byte", cfgRead, r("GET", gh, "/o/r\n/info/refs", up), false, "git", Done},
		{"git non-ascii", cfgRead, r("GET", gh, "/o/r\xc3\xa9/info/refs", up), false, "git", Done},

		{"rest dotdot", cfgRead, r("GET", api, "/repos/../graphql", ""), false, "rest", Done},
		{"rest double slash", cfgRead, r("GET", api, "//user", ""), false, "rest", Done},
		{"rest dot segment", cfgRead, r("GET", api, "/repos/o/r/./x", ""), false, "rest", Done},
		{"rest space", cfgRead, r("GET", api, "/repos/o/r/a b", ""), false, "rest", Done},
		{"rest encoded slash", cfgRead, r("GET", api, "/repos/o/r/a%2Fb", ""), false, "rest", Done},
		{"rest encoded dot", cfgRead, r("GET", api, "/repos/o/r/contents/%2e%2e", ""), false, "rest", Done},
		{"rest encoded backslash", cfgRead, r("GET", api, "/repos/o/r/a%5cb", ""), false, "rest", Done},
		{"rest encoded nul", cfgRead, r("GET", api, "/repos/o/r/a%00", ""), false, "rest", Done},
		{"rest bad escape", cfgRead, r("GET", api, "/repos/o/r/a%zz", ""), false, "rest", Done},
		{"rest empty", cfgRead, r("GET", api, "", ""), false, "rest", Done},
		{"rest double encoded slash", cfgRead, r("GET", api, "/repos/o/r/a%252f", ""), true, "rest-read", Done},

		{"api prefix", cfgRead, r("GET", api, "/api/graphql", ""), false, "rest", Done},
		{"api prefix upper", cfgRead, r("GET", api, "/API/v3/user", ""), false, "rest", Done},
		{"api prefix encoded", cfgRead, r("GET", api, "/%61pi/graphql", ""), false, "rest", Done},
		{"apps is not api", cfgRead, r("GET", api, "/apps/x", ""), false, "repo-unknown", Done},
		{"graphql get", cfgRead, r("GET", api, "/graphql", ""), false, "graphql", Done},
		{"graphql upper", cfgRead, r("POST", api, "/GraphQL", ""), false, "graphql", Done},
		{"graphql json", cfgRead, r("POST", api, "/graphql.json", ""), false, "graphql", Done},
		{"graphql encoded", cfgRead, r("POST", api, "/%67raphql", ""), false, "graphql", Done},
		{"graphql semicolon", cfgRead, r("GET", api, "/graphql;x", ""), false, "graphql", Done},
		{"graphql slash", cfgRead, r("POST", api, "/graphql/", ""), false, "rest", Done},
		{"graphql sub", cfgRead, r("POST", api, "/graphql/x", ""), false, "graphql", Done},
		{"graphql delete", cfgRead, r("DELETE", api, "/graphql", ""), false, "graphql", Done},
		{"graphql on git host", cfgRead, r("POST", gh, "/graphql", ""), false, "git", Done},
	})
}

// TestEncodedSlash covers the routes that take %2F in a name.
func TestEncodedSlash(t *testing.T) {
	cfg := Config{HasSection: true, Rules: []Rule{{Match: "o/r", Permission: PermWrite}}}
	const encoded = "encoded path characters are not allowed"
	for _, route := range []string{"contents/", "git/ref/", "releases/tags/", "rules/branches/"} {
		p := "/repos/o/r/" + route
		for _, path := range []string{p + "a%2Fb", p + "a%2fb%2Fc%20d", p + "a/b%2Fc"} {
			for _, method := range []string{"GET", "HEAD"} {
				if d := Decide(r(method, api, path, ""), cfgRead); !d.Allow || d.Rule != "rest-read" || d.Repo != "o/r" {
					t.Errorf("%s %s: got %+v", method, path, d)
				}
			}
			if d := Decide(r("GET", api, strings.Replace(path, "/o/r/", "/o/x/", 1), ""), cfg); d.Allow || !strings.Contains(d.Reason, "no github rule matches o/x") {
				t.Errorf("%s in another repo: got %+v", path, d)
			}
			for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
				if d := Decide(r(method, api, path, ""), cfg); d.Allow || !strings.HasSuffix(d.Reason, encoded) {
					t.Errorf("%s %s: got %+v", method, path, d)
				}
			}
		}
		for name, why := range map[string]string{
			"a%2F..%2Fb": "unsupported path", "..%2Fa": "unsupported path", "a%2F.": "unsupported path",
			"a%2F%2Fb": "unsupported path", "%2Fa": "unsupported path", "a/%2Fb": "unsupported path",
			"a%2F": "unsupported path", "a%2Fb/": "unsupported path",
			"a%2F%2e%2e%2Fb": encoded, "a%2Fb%5cc": encoded, "a%2Fb%00": encoded,
			"a%2Fb%252Fc": encoded, "a%2F%252e%252e": encoded, "a%2F%25252e": encoded,
			"a%2Fb%zz": "bad path encoding", "a%%2F2e": "bad path encoding",
		} {
			if d := Decide(r("GET", api, p+name, ""), cfg); d.Allow || !strings.HasSuffix(d.Reason, why) {
				t.Errorf("GET %s: got %+v, want %q", p+name, d, why)
			}
		}
	}
	for _, path := range []string{
		"/repos/o%2Fr/r/contents/a", "/repos/o/r%2Fx/contents/a", "/repos%2Fo/r/contents/a/b", "/repos/o%2Fr/contents/a%2Fb",
		"/repos/o/r/contents%2Fa", "/repos/o/r/git%2Fref/a", "/repos/o/r/git/ref%2Fa", "/repos/o/r/releases%2Ftags/a",
		"/repos/o/r/rules%2Fbranches/a", "/repos/o/r/CONTENTS/a%2Fb", "/REPOS/o/r/contents/a%2Fb",
		"/repos/o/r/commits/a%2Fb", "/repos/o/r/compare/a%2Fb...c", "/repos/o/r/git/refs/a%2Fb", "/repos/o/r/actions/runs/1%2Flogs",
		"/users/a%2Fb", "/user%2Frepos",
	} {
		if d := Decide(r("GET", api, path, ""), cfg); d.Allow || !strings.HasSuffix(d.Reason, encoded) {
			t.Errorf("GET %s: got %+v", path, d)
		}
	}
}

// TestOwnerDotCannotDodgeRule checks that "secret." cannot get the
// permission of a wider rule than the one for the owner "secret".
func TestOwnerDotCannotDodgeRule(t *testing.T) {
	cfg := Config{HasSection: true, Rules: []Rule{
		{Match: "secret/*", Permission: PermRead},
		{Match: "*/*", Permission: PermWrite},
	}}
	for _, req := range []Request{
		r("POST", api, "/repos/secret./x/releases", ""),
		r("POST", api, "/repos/Secret./x/releases", ""),
		r("POST", upl, "/repos/secret./x/releases/1/assets", "name=a"),
		r("GET", gh, "/secret./x.git/info/refs", rp),
	} {
		if d := Decide(req, cfg); d.Allow || d.Pending != Done {
			t.Errorf("%s %s %s: got %+v", req.Method, req.Host, req.Path, d)
		}
	}
	// The real owner gets its own rule.
	d := Decide(r("POST", api, "/repos/secret/x/releases", ""), cfg)
	if d.Allow || d.Cfg != 1 || d.Need != PermWrite {
		t.Errorf("secret: %+v", d)
	}
	// A mutation whose node lookup names such an owner is not tied.
	req := mutReq(t, createIssue, input("repositoryId", "R_1"))
	req.Node = &Node{ID: "R_1", Type: NodeRepository, Repo: "secret./x"}
	if d := Decide(req, cfg); d.Allow || d.Rule != "repo-unknown" {
		t.Errorf("lookup: %+v", d)
	}
}

// TestRequestChecksBeforeNever pins step 1 before step 2: a DELETE that
// fails a request check gets the rule of that check, not never.
func TestRequestChecksBeforeNever(t *testing.T) {
	runDecide(t, []decideCase{
		{"delete graphql", cfgWrite, r("DELETE", api, "/graphql", ""), false, "graphql", Done},
		{"delete graphql json", cfgWrite, r("DELETE", api, "/graphql.json", ""), false, "graphql", Done},
		{"delete api", cfgWrite, r("DELETE", api, "/api/x", ""), false, "rest", Done},
		{"delete encoded slash", cfgWrite, r("DELETE", api, "/repos/o/r/a%2fb", ""), false, "rest", Done},
		{"delete git bad path", cfgWrite, r("DELETE", gh, "/o/r%20/info/refs", up), false, "git", Done},
		{"delete owner dot", cfgWrite, r("DELETE", api, "/repos/secret./r", ""), false, "repo-unknown", Done},
		{"delete plain", cfgWrite, r("DELETE", api, "/repos/o/r", ""), false, "never", Done},
	})
}

// TestDecisionOrder walks the order of the spec with one example per step.
func TestDecisionOrder(t *testing.T) {
	split := Config{HasSection: true, Rules: []Rule{
		{Match: "p/q", Permission: PermWrite},
		{Match: "o/*", Permission: PermRead},
	}}
	narrow := Config{HasSection: true, Rules: []Rule{
		{Match: "o/secret", Permission: PermRead},
		{Match: "o/*", Permission: PermWrite},
	}}
	tests := []struct {
		name string
		cfg  Config
		req  Request
		want string
	}{
		{"request check before never", cfgNone, r("DELETE", api, "//x", ""),
			"no rule allows DELETE //x: unsupported path"},
		{"never before config", cfgNone, r("DELETE", api, "/repos/o/r/issues/1", ""),
			"DELETE /repos/o/r/issues/1 is never allowed"},
		{"table before config", cfgNone, r("PUT", api, "/repos/o/r/pulls/1/merge", ""),
			"no rule allows PUT /repos/o/r/pulls/1/merge"},
		{"no section", cfgNone, r("GET", api, "/repos/o/r/releases", ""),
			"GET /repos/o/r/releases, no github section in the config"},
		{"empty list", cfgEmpty, r("GET", api, "/repos/o/r/releases", ""),
			"GET /repos/o/r/releases, no github rule matches o/r"},
		{"no match", split, r("GET", api, "/repos/x/r/releases", ""),
			"GET /repos/x/r/releases, no github rule matches x/r"},
		{"permission", split, r("POST", api, "/repos/o/r/releases", ""),
			"POST /repos/o/r/releases needs permission write, rule 2 (o/*) grants read"},
		{"first match wins", narrow, r("POST", api, "/repos/o/secret/releases", ""),
			"POST /repos/o/secret/releases needs permission write, rule 1 (o/secret) grants read"},
		{"first match wins any case", narrow, r("POST", api, "/repos/O/Secret/releases", ""),
			"POST /repos/O/Secret/releases needs permission write, rule 1 (o/secret) grants read"},
		{"git push permission", cfgRead, r("GET", gh, "/o/r.git/info/refs", rp),
			"GET /o/r.git/info/refs needs permission write, rule 1 (*/*) grants read"},
		{"git push no match", cfgEmpty, r("POST", gh, "/o/r.git/git-receive-pack", ""),
			"POST /o/r.git/git-receive-pack, no github rule matches o/r"},
		{"git fetch no section", cfgNone, r("POST", gh, "/o/r.git/git-upload-pack", ""),
			"POST /o/r.git/git-upload-pack, no github section in the config"},
		{"unknown permission grants nothing", Config{HasSection: true, Rules: []Rule{{Match: "*/*", Permission: "admin"}}},
			r("GET", api, "/repos/o/r", ""), "GET /repos/o/r needs permission read, rule 1 (*/*) grants admin"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(tt.req, tt.cfg)
			if want := "stillsuit: denied by GitHub proxy: " + tt.want; d.Allow || d.Reason != want {
				t.Errorf("got %q (allow %v), want %q", d.Reason, d.Allow, want)
			}
		})
	}

	// The matching rule shows up for the log.
	d := Decide(r("POST", api, "/repos/o/r/releases", ""), split)
	if d.Repo != "o/r" || d.Cfg != 2 || d.Need != PermWrite || d.Rule != "rest-write-releases" {
		t.Errorf("needs permission fields: %+v", d)
	}
	d = Decide(r("POST", api, "/repos/o/other/releases", ""), narrow)
	if !d.Allow || d.Repo != "o/other" || d.Cfg != 2 || d.Need != "" {
		t.Errorf("allow fields: %+v", d)
	}
	d = Decide(r("GET", gh, "/o/r.git/info/refs", up), Config{HasSection: true, Rules: []Rule{{Match: "x/*", Permission: PermRead}}})
	if d.Allow || d.Repo != "o/r" || d.Cfg != 0 {
		t.Errorf("no match fields: %+v", d)
	}
}

// TestNoToken checks that only a clone or fetch with no matching rule may
// go out without the token, and that it is no allow.
func TestNoToken(t *testing.T) {
	refs, fetch := r("GET", gh, "/o/r.git/info/refs", up), r("POST", gh, "/o/r.git/git-upload-pack", "")
	noPerm := Config{HasSection: true, Rules: []Rule{{Match: "*/*", Permission: "admin"}}}
	for _, tt := range []struct {
		cfg  Config
		req  Request
		want bool
	}{
		{cfgNone, refs, true},
		{cfgEmpty, refs, true},
		{cfgNone, fetch, true},
		{cfgEmpty, fetch, true},
		{cfgRead, refs, false},
		{cfgWrite, fetch, false},
		{noPerm, refs, false},
		{cfgEmpty, r("GET", gh, "/o/r.git/info/refs", rp), false},
		{cfgEmpty, r("POST", gh, "/o/r.git/git-receive-pack", ""), false},
		{cfgEmpty, r("GET", gh, "/o/r.wiki.git/info/refs", up), false},
		{cfgEmpty, r("GET", api, "/repos/o/r", ""), false},
		{cfgEmpty, r("GET", api, "/user", ""), false},
	} {
		if d := Decide(tt.req, tt.cfg); d.NoToken != tt.want || (d.NoToken && (d.Allow || d.Reason == "")) {
			t.Errorf("%s %s %+v: got %+v", tt.req.Method, tt.req.Path, tt.cfg, d)
		}
	}
}

// TestDenyTexts checks the formats listed in the spec, word for word.
func TestDenyTexts(t *testing.T) {
	o2 := Config{HasSection: true, Rules: []Rule{
		{Match: "x/y", Permission: PermWrite},
		{Match: "o/*", Permission: PermRead},
	}}
	push := Request{Method: "POST", Host: gh, Path: "/o/r.git/git-receive-pack",
		Push: &Push{Commands: []PushCommand{{Old: oidA, New: zeroOID, Ref: "refs/heads/x"}}}}
	tests := []struct {
		cfg  Config
		req  Request
		want string
	}{
		{o2, r("POST", api, "/repos/o/r/releases", ""), "POST /repos/o/r/releases needs permission write, rule 2 (o/*) grants read"},
		{cfgEmpty, r("GET", api, "/repos/o/r/releases", ""), "GET /repos/o/r/releases, no github rule matches o/r"},
		{cfgNone, r("GET", api, "/repos/o/r/releases", ""), "GET /repos/o/r/releases, no github section in the config"},
		{cfgWrite, r("DELETE", api, "/repos/o/r/issues/1", ""), "DELETE /repos/o/r/issues/1 is never allowed"},
		{cfgWrite, r("PUT", api, "/repos/o/r/pulls/1/merge", ""), "no rule allows PUT /repos/o/r/pulls/1/merge"},
		{cfgRead, mutReq(t, createIssue, map[string]any{"input": map[string]any{"repositoryId": "R_1"}}), "POST /graphql createIssue needs permission write, no rule grants write"},
		{cfgWrite, push, "POST /o/r.git/git-receive-pack is never allowed: deletes refs/heads/x"},
		{cfgNone, r("GET", api, "/user", ""), "GET /user, no github section in the config"},
		{cfgEmpty, r("GET", api, "/user", ""), "GET /user, no github rule matches"},
		{cfgWrite, r("GET", api, "/repositories/1/pulls", ""), "GET /repositories/1/pulls, could not tie the request to a repo"},
		{cfgWrite, r("GET", api, "/search/issues", "q=x"), "no rule allows GET /search/issues: search needs exactly one repo: qualifier"},
		{cfgWrite, r("GET", api, "/repos/o/r/forks", ""), "no rule allows GET /repos/o/r/forks: reads other repos"},
		{cfgWrite, r("GET", api, "/orgs/o/repos", ""), "GET /orgs/o/repos, could not tie the request to a repo"},
	}
	for _, tt := range tests {
		d := Decide(tt.req, tt.cfg)
		if want := "stillsuit: denied by GitHub proxy: " + tt.want; d.Allow || d.Reason != want {
			t.Errorf("got %q, want %q", d.Reason, want)
		}
	}

	// The query never shows up in the text.
	d := Decide(r("GET", api, "/repos/o/r/pulls", "token=secret"), cfgEmpty)
	if strings.Contains(d.Reason, "secret") {
		t.Errorf("query in text: %q", d.Reason)
	}
}

func TestDenyTextSanitized(t *testing.T) {
	long := "/repos/o/r/" + strings.Repeat("a", 300)
	d := Decide(r("PUT", api, long, ""), cfgWrite)
	want := "stillsuit: denied by GitHub proxy: no rule allows PUT " + long[:200]
	if d.Reason != want {
		t.Errorf("got %q, want %q", d.Reason, want)
	}
	d = Decide(r("GET\r\nX", "evil\r\n", "/a\r\nb", ""), cfgWrite)
	if d.Allow || strings.ContainsAny(d.Reason, "\r\n") {
		t.Errorf("control characters in %q", d.Reason)
	}
	d = Decide(r("PUT\x7f", api, "/repos/o/r", ""), cfgWrite)
	if d.Allow || strings.ContainsRune(d.Reason, 0x7f) {
		t.Errorf("DEL in %q", d.Reason)
	}
}
