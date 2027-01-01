package rules

import "testing"

// TestCrossRepo covers the REST reads of an allowed repo that show data
// of other repos.
func TestCrossRepo(t *testing.T) {
	runDecide(t, []decideCase{
		// /forks
		{"forks", cfgRead, r("GET", api, "/repos/o/r/forks", ""), false, "cross-repo", Done},
		{"forks head", cfgRead, r("HEAD", api, "/repos/o/r/forks", ""), false, "cross-repo", Done},
		{"forks query", cfgRead, r("GET", api, "/repos/o/r/forks", "sort=newest"), false, "cross-repo", Done},
		{"forks upper", cfgRead, r("GET", api, "/repos/o/r/FORKS", ""), false, "cross-repo", Done},
		{"forks escaped", cfgRead, r("GET", api, "/repos/o/r/%66orks", ""), false, "cross-repo", Done},
		{"forks below", cfgRead, r("GET", api, "/repos/o/r/forks/x", ""), false, "cross-repo", Done},
		{"forks repos upper", cfgRead, r("GET", api, "/REPOS/o/r/Forks", ""), false, "cross-repo", Done},
		// A trailing slash fails the request checks first.
		{"forks trailing slash", cfgRead, r("GET", api, "/repos/o/r/forks/", ""), false, "rest", Done},
		{"forks prefix", cfgRead, r("GET", api, "/repos/o/r/forksx", ""), true, "rest-read", Done},

		// /compare/{basehead} with a ":"
		{"compare owner branch", cfgRead, r("GET", api, "/repos/o/r/compare/main...x:feature", ""), false, "cross-repo", Done},
		{"compare escaped colon", cfgRead, r("GET", api, "/repos/o/r/compare/main...x%3Afeature", ""), false, "cross-repo", Done},
		{"compare escaped colon lower", cfgRead, r("GET", api, "/repos/o/r/compare/main...x%3afeature", ""), false, "cross-repo", Done},
		{"compare colon in base", cfgRead, r("GET", api, "/repos/o/r/compare/x:main...feature", ""), false, "cross-repo", Done},
		{"compare colon after slash", cfgRead, r("GET", api, "/repos/o/r/compare/fix/a...x:b", ""), false, "cross-repo", Done},
		{"compare colon deep", cfgRead, r("GET", api, "/repos/o/r/compare/a/b/c...x:d/e", ""), false, "cross-repo", Done},
		{"compare upper", cfgRead, r("GET", api, "/repos/o/r/Compare/main...x:y", ""), false, "cross-repo", Done},
		{"compare same repo", cfgRead, r("GET", api, "/repos/o/r/compare/main...feature", ""), true, "rest-read", Done},
		{"compare slash branch", cfgRead, r("GET", api, "/repos/o/r/compare/main...fix/a", ""), true, "rest-read", Done},
		{"compare escaped other", cfgRead, r("GET", api, "/repos/o/r/compare/main...a%20b", ""), true, "rest-read", Done},
		{"colon outside compare", cfgRead, r("GET", api, "/repos/o/r/contents/a:b", ""), true, "rest-read", Done},

		// /issues/{n}/timeline, sub_issues, parent, dependencies
		{"timeline", cfgRead, r("GET", api, "/repos/o/r/issues/1/timeline", ""), false, "cross-repo", Done},
		{"timeline upper", cfgRead, r("GET", api, "/repos/o/r/Issues/1/TIMELINE", ""), false, "cross-repo", Done},
		{"timeline escaped", cfgRead, r("GET", api, "/repos/o/r/issues/1/%74imeline", ""), false, "cross-repo", Done},
		{"timeline below", cfgRead, r("GET", api, "/repos/o/r/issues/1/timeline/x", ""), false, "cross-repo", Done},
		{"timeline not a number", cfgRead, r("GET", api, "/repos/o/r/issues/x/timeline", ""), false, "cross-repo", Done},
		{"sub issues", cfgRead, r("GET", api, "/repos/o/r/issues/1/sub_issues", ""), false, "cross-repo", Done},
		{"sub issues priority", cfgRead, r("GET", api, "/repos/o/r/issues/1/sub_issues/priority", ""), false, "cross-repo", Done},
		{"parent", cfgRead, r("GET", api, "/repos/o/r/issues/1/parent", ""), false, "cross-repo", Done},
		{"dependencies", cfgRead, r("GET", api, "/repos/o/r/issues/1/dependencies", ""), false, "cross-repo", Done},
		{"blocked by", cfgRead, r("GET", api, "/repos/o/r/issues/1/dependencies/blocked_by", ""), false, "cross-repo", Done},
		{"blocking", cfgRead, r("GET", api, "/repos/o/r/issues/1/dependencies/blocking", ""), false, "cross-repo", Done},
		{"issue", cfgRead, r("GET", api, "/repos/o/r/issues/1", ""), true, "rest-read", Done},
		{"issue comments", cfgRead, r("GET", api, "/repos/o/r/issues/1/comments", ""), true, "rest-read", Done},
		{"issue events", cfgRead, r("GET", api, "/repos/o/r/issues/1/events", ""), true, "rest-read", Done},
		{"issues timeline no number", cfgRead, r("GET", api, "/repos/o/r/issues/timeline", ""), true, "rest-read", Done},
		{"pull timeline", cfgRead, r("GET", api, "/repos/o/r/pulls/1/timeline", ""), true, "rest-read", Done},

		// /commits/{ref}/pulls
		{"commit list", cfgRead, r("GET", api, "/repos/o/r/commits", ""), true, "rest-read", Done},
		{"commit list page", cfgRead, r("GET", api, "/repos/o/r/commits", "per_page=1"), true, "rest-read", Done},
		{"commit list sha", cfgRead, r("GET", api, "/repos/o/r/commits", "sha=main"), true, "rest-read", Done},
		{"commit list head", cfgRead, r("HEAD", api, "/repos/o/r/commits", ""), true, "rest-read", Done},
		{"commit list no section", cfgNone, r("GET", api, "/repos/o/r/commits", ""), false, "rest-read", Done},
		{"commit pulls", cfgRead, r("GET", api, "/repos/o/r/commits/abc/pulls", ""), false, "cross-repo", Done},
		{"commit pulls upper", cfgRead, r("GET", api, "/repos/o/r/Commits/abc/Pulls", ""), false, "cross-repo", Done},
		{"commit pulls below", cfgRead, r("GET", api, "/repos/o/r/commits/abc/pulls/x", ""), false, "cross-repo", Done},
		{"commit pulls slash ref", cfgRead, r("GET", api, "/repos/o/r/commits/fix/a/pulls", ""), false, "cross-repo", Done},
		{"commit", cfgRead, r("GET", api, "/repos/o/r/commits/abc", ""), true, "rest-read", Done},
		{"commit status", cfgRead, r("GET", api, "/repos/o/r/commits/abc/status", ""), true, "rest-read", Done},
		{"commit ref named pulls", cfgRead, r("GET", api, "/repos/o/r/commits/pulls", ""), true, "rest-read", Done},
		{"pulls", cfgRead, r("GET", api, "/repos/o/r/pulls", ""), true, "rest-read", Done},

		// The table is step 3, before the config rule.
		{"forks no section", cfgNone, r("GET", api, "/repos/o/r/forks", ""), false, "cross-repo", Done},
		{"forks no match", Config{HasSection: true, Rules: []Rule{{Match: "x/y", Permission: PermRead}}},
			r("GET", api, "/repos/o/r/forks", ""), false, "cross-repo", Done},
		// Writes keep their own rules.
		{"post forks", cfgWrite, r("POST", api, "/repos/o/r/forks", ""), false, "never", Done},
		{"post sub issues", cfgWrite, r("POST", api, "/repos/o/r/issues/1/sub_issues", ""), false, "rest-write", Done},
	})
}

// TestRESTReadBody covers a REST read with a body. GitHub might read
// parameters from it that the rules never saw.
func TestRESTReadBody(t *testing.T) {
	body := func(req Request) Request {
		req.HasBody = true
		return req
	}
	runDecide(t, []decideCase{
		{"search", cfgRead, body(r("GET", api, "/search/issues", "q=repo:o/r")), false, "rest", Done},
		{"search head", cfgRead, body(r("HEAD", api, "/search/issues", "q=repo:o/r")), false, "rest", Done},
		{"repo read", cfgRead, body(r("GET", api, "/repos/o/r/issues", "")), false, "rest", Done},
		{"repo-less read", cfgRead, body(r("GET", api, "/user", "")), false, "rest", Done},
		{"root", cfgRead, body(r("GET", api, "/", "")), false, "rest", Done},
		// The body check is a request check, before the config rule.
		{"no section", cfgNone, body(r("GET", api, "/repos/o/r", "")), false, "rest", Done},
		// GET /graphql keeps its own rule.
		{"graphql get", cfgRead, body(r("GET", api, "/graphql", "")), false, "graphql", Done},
		// Writes are not affected.
		{"release write", cfgWrite, body(r("POST", api, "/repos/o/r/releases", "")), true, "rest-write-releases", Done},
		// No body is fine.
		{"search no body", cfgRead, r("GET", api, "/search/issues", "q=repo:o/r"), true, "rest-read", Done},
	})
	d := Decide(body(r("GET", api, "/search/issues", "q=repo:o/r")), cfgRead)
	want := "stillsuit: denied by GitHub proxy: no rule allows GET /search/issues: a read must not have a body"
	if d.Reason != want {
		t.Errorf("reason %q", d.Reason)
	}
}

func TestIsActionsDownload(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"GET", "/repos/o/r/actions/runs/12/logs", true},
		{"GET", "/repos/o/r/actions/runs/12/attempts/3/logs", true},
		{"GET", "/repos/o/r/actions/jobs/12/logs", true},
		{"GET", "/repos/o/r/actions/artifacts/12/zip", true},
		{"HEAD", "/repos/o/r/actions/runs/12/logs", false},
		{"DELETE", "/repos/o/r/actions/runs/12/logs", false},
		{"GET", "/repos/o/r/actions/runs/x/logs", false},
		{"GET", "/repos/o/r/actions/runs//logs", false},
		{"GET", "/repos/o/r/actions/runs/12/attempts/x/logs", false},
		{"GET", "/repos/o/r/actions/runs/12/attempts/logs", false},
		{"GET", "/repos/o/r/actions/jobs/12/attempts/3/logs", false},
		{"GET", "/repos/o/r/actions/runs/12", false},
		{"GET", "/repos/o/r/actions/runs/12/zip", false},
		{"GET", "/repos/o/r/actions/runs/12/logs/", false},
		{"GET", "/repos/o/r/actions/runs/12/%6cogs", false},
		{"GET", "/repos/o/r/actions/artifacts/12/tar", false},
		{"GET", "/repos/o/r/contents/runs/12/logs", false},
		{"GET", "/repos/o/r/x/actions/runs/12/logs", false},
		{"GET", "/repositories/1/actions/runs/12/logs", false},
	} {
		if got := IsActionsDownload(c.method, c.path); got != c.want {
			t.Errorf("%s %s: got %v", c.method, c.path, got)
		}
	}
}
