package rules

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ghRequest is one request of a gh fixture in testdata/gh. A fixture
// file holds the requests one gh command sends, each after a header line
// that names the gh version and the source function:
//
//	# gh v2.103.3 pkg/cmd/pr/shared/finder.go findByNumber
//	# variables: {"owner":"o","pr_number":1,"repo":"r"}
//	query PullRequestByNumber(...) { ... }
//
// A REST request is one line, like "GET /search/issues?q=...". Every
// fixture names the repo o/r.
type ghRequest struct {
	name   string
	query  string
	vars   json.RawMessage
	method string
	path   string
	rawQ   string
}

// mutation reports whether the request is a GraphQL mutation.
func (g ghRequest) mutation() bool {
	return strings.HasPrefix(strings.TrimSpace(g.query), "mutation")
}

func (g ghRequest) request(t *testing.T) Request {
	t.Helper()
	if g.method != "" {
		return r(g.method, api, g.path, g.rawQ)
	}
	body := map[string]any{"query": g.query}
	if g.vars != nil {
		body["variables"] = g.vars
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return Request{Method: "POST", Host: api, Path: "/graphql", Body: b, ContentType: jsonCT}
}

// ghFixtures reads every request of every fixture, in file order.
func ghFixtures(t *testing.T) []ghRequest {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "gh", "*.txt"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no gh fixtures: %v", err)
	}
	var out []ghRequest
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			t.Fatal(err)
		}
		var cur *ghRequest
		n := 0
		sc := bufio.NewScanner(fh)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "# command:"):
			case strings.HasPrefix(line, "# gh "):
				n++
				out = append(out, ghRequest{name: filepath.Base(f) + " " + strings.TrimPrefix(line, "# gh ")})
				cur = &out[len(out)-1]
			case cur == nil:
				if strings.TrimSpace(line) != "" {
					t.Fatalf("%s: text before the first request", f)
				}
			case strings.HasPrefix(line, "# variables: "):
				cur.vars = json.RawMessage(strings.TrimPrefix(line, "# variables: "))
			case cur.query == "" && strings.HasPrefix(line, "GET "):
				target := strings.TrimPrefix(line, "GET ")
				cur.method = "GET"
				cur.path, cur.rawQ, _ = strings.Cut(target, "?")
			default:
				cur.query += line + "\n"
			}
		}
		fh.Close()
		if err := sc.Err(); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			t.Fatalf("%s: no request", f)
		}
	}
	return out
}

// decideGH decides req and answers a node lookup with nodes in repo:
// ids that start with PR_ are pull requests, I_ issues, R_ repos.
func decideGH(req Request, cfg Config, repo string) Decision {
	d := Decide(req, cfg)
	if d.Pending != NeedLookup {
		return d
	}
	typeOf := func(id string) NodeType {
		switch {
		case strings.HasPrefix(id, "PR_"):
			return NodePullRequest
		case strings.HasPrefix(id, "I_"):
			return NodeIssue
		case strings.HasPrefix(id, "R_"):
			return NodeRepository
		}
		return ""
	}
	if d.Lookup.Mutation != "" {
		req.Node = &Node{ID: d.Lookup.ID, Type: typeOf(d.Lookup.ID), Repo: repo}
	}
	for _, id := range d.Lookup.IDs {
		req.Nodes = append(req.Nodes, &Node{ID: id, Type: typeOf(id), Repo: repo})
	}
	return Decide(req, cfg)
}

// ghKnownDenied are fixture requests the spec denies, with the reason.
// Projects belong to an owner, not a repo, so projectItems is denied.
var ghKnownDenied = map[string]string{
	"issue-view.txt v2.103.3 api/queries_projects_v2.go ProjectsV2ItemsForIssue":           "field Issue.projectItems is not allowed",
	"pr-edit.txt v2.103.3 api/queries_projects_v2.go ProjectsV2ItemsForPullRequest":        "field PullRequest.projectItems is not allowed",
	"pr-view.txt v2.103.3 api/queries_projects_v2.go ProjectsV2ItemsForPullRequest":        "field PullRequest.projectItems is not allowed",
	"pr-view-branch.txt v2.103.3 api/queries_projects_v2.go ProjectsV2ItemsForPullRequest": "field PullRequest.projectItems is not allowed",
	"pr-view-number.txt v2.103.3 api/queries_projects_v2.go ProjectsV2ItemsForPullRequest": "field PullRequest.projectItems is not allowed",
}

// TestGHFixtures checks that the requests gh sends pass with a read rule
// on the repo, or a write rule for a mutation.
func TestGHFixtures(t *testing.T) {
	read := Config{HasSection: true, Rules: []Rule{{Match: "o/r", Permission: PermRead}}}
	write := Config{HasSection: true, Rules: []Rule{{Match: "o/r", Permission: PermWrite}}}
	for _, g := range ghFixtures(t) {
		t.Run(g.name, func(t *testing.T) {
			cfg := read
			if g.mutation() {
				cfg = write
			}
			d := decideGH(g.request(t), cfg, "o/r")
			if why, ok := ghKnownDenied[g.name]; ok {
				if d.Allow || d.Reason != noRuleGraphQL+why {
					t.Fatalf("got %+v", d)
				}
				// gh ignores the project query only when the error text has "Resource not accessible by".
				if !d.Project || d.Rule != ruleProject {
					t.Fatalf("not a project deny: %+v", d)
				}
				return
			}
			if !d.Allow {
				t.Fatalf("denied: %s", d.Reason)
			}
		})
	}
}

// TestGHFixturesOtherRepo checks that every fixture that names a repo is
// denied when no rule matches it.
func TestGHFixturesOtherRepo(t *testing.T) {
	cfg := Config{HasSection: true, Rules: []Rule{{Match: "other/x", Permission: PermWrite}}}
	for _, g := range ghFixtures(t) {
		if _, ok := ghKnownDenied[g.name]; ok {
			continue
		}
		t.Run(g.name, func(t *testing.T) {
			req := g.request(t)
			d := decideGH(req, cfg, "o/r")
			if g.method == "" && !strings.Contains(g.query, "repository(") && !strings.Contains(g.query, "node(") &&
				!strings.Contains(g.query, "search(") && !g.mutation() {
				// Only viewer and __type: repo-less, allowed with any rule.
				if !d.Allow || d.Repo != "" {
					t.Fatalf("got %+v", d)
				}
				return
			}
			// A node root names the node id, not its repo.
			if d.Allow || !strings.HasSuffix(d.Reason, ", no github rule matches o/r") &&
				!strings.Contains(d.Reason, ", no github rule matches the repo of node ") {
				t.Fatalf("got %+v", d)
			}
		})
	}
}

// TestGHFixturesCrossRepo adds fields that reach other repos to the
// queries gh sends. Each one is denied.
func TestGHFixturesCrossRepo(t *testing.T) {
	read := Config{HasSection: true, Rules: []Rule{{Match: "o/r", Permission: PermRead}}}
	byName := map[string]ghRequest{}
	for _, g := range ghFixtures(t) {
		byName[g.name] = g
	}
	const v, v2 = "v2.103.3 ", "v2.108.0 "
	tests := []struct {
		name, fixture, old, new string
		rule, why               string
	}{
		{"forks", "repository-info.txt " + v + "api/queries_repo.go GitHubRepo",
			"mergeCommitAllowed", "forks(first: 10) { nodes { nameWithOwner } } mergeCommitAllowed",
			"graphql", "field Repository.forks is not allowed"},
		{"forks of the parent", "repository-info.txt " + v + "api/queries_repo.go GitHubRepo",
			"parent {", "parent { forks(first: 10) { nodes { nameWithOwner } }",
			"graphql", "field Repository.forks is not allowed"},
		{"owner repositories", "repo-view.txt " + v + "api/queries_repo.go FetchRepository",
			"owner{id,login}", "owner{id,login,repositories(first:10){nodes{nameWithOwner}}}",
			"graphql", "field RepositoryOwner.repositories is not allowed"},
		{"owner repositories in a fragment", "repo-view.txt " + v + "api/queries_repo.go FetchRepository",
			"owner{id,login}", "owner{id,login,...on User{repositories(first:10){nodes{nameWithOwner}}}}",
			"graphql", "fragment on User is not allowed at repository.owner"},
		{"author repositories", "pr-view-number.txt " + v + "pkg/cmd/pr/shared/finder.go findByNumber",
			"author{login,...on User{id,name}}", "author{login,...on User{id,name,repositories(first:10){nodes{name}}}}",
			"graphql", "field User.repositories is not allowed"},
		{"associatedPullRequests", "pr-view-number.txt " + v + "pkg/cmd/pr/shared/finder.go findByNumber",
			"commit {statusCheckRollup", "commit {associatedPullRequests(first: 10) { nodes { body } },statusCheckRollup",
			"graphql", "field Commit.associatedPullRequests is not allowed"},
		{"body under parent", "issue-view.txt " + v + "pkg/cmd/issue/shared/lookup.go FindIssueOrPR",
			"parent{id,number,title,url,state,", "parent{id,number,title,url,state,body,",
			"graphql", "field Issue.body is not allowed"},
		{"comments under parent", "issue-view.txt " + v + "pkg/cmd/issue/shared/lookup.go FindIssueOrPR",
			"parent{id,number,title,url,state,", "parent{id,number,title,url,state,comments(first:10){nodes{body}},",
			"graphql", "field Issue.comments is not allowed"},
		{"body under subIssues", "issue-view.txt " + v + "pkg/cmd/issue/shared/lookup.go FindIssueOrPR",
			"subIssues(first:100){nodes{id,", "subIssues(first:100){nodes{body,id,",
			"graphql", "field Issue.body is not allowed"},
		{"body under closingIssuesReferences", "nodes.txt " + v + "pkg/cmd/pr/shared/finder.go preloadPrClosingIssuesReferences",
			"nodes{id,number,url,", "nodes{id,number,url,body,",
			"graphql", "field Issue.body is not allowed"},
		{"body under closedByPullRequestsReferences", "nodes.txt " + v + "pkg/cmd/issue/view/http.go preloadClosedByPullRequestsReferences",
			"nodes{id,number,url,", "nodes{id,number,url,body,",
			"graphql", "field PullRequest.body is not allowed"},
		{"issues of a linked repo", "nodes.txt " + v + "pkg/cmd/pr/shared/finder.go preloadPrClosingIssuesReferences",
			"repository{id,name,", "repository{id,name,issues(first:10){nodes{body}},",
			"graphql", "field Repository.issues is not allowed"},
		{"issues of headRepository", "pr-view-number.txt " + v + "pkg/cmd/pr/shared/finder.go findByNumber",
			"headRepository{id,name,nameWithOwner}", "headRepository{id,name,nameWithOwner,issues(first:10){nodes{body}}}",
			"graphql", "field Repository.issues is not allowed"},
		{"pull request of headRepository", "pr-view-number.txt " + v + "pkg/cmd/pr/shared/finder.go findByNumber",
			"headRepository{id,name,nameWithOwner}", "headRepository{id,name,nameWithOwner,pullRequest(number:1){body}}",
			"graphql", "field Repository.pullRequest is not allowed"},
		{"repositories of headRepositoryOwner", "pr-view-number.txt " + v + "pkg/cmd/pr/shared/finder.go findByNumber",
			"headRepositoryOwner{id,login,", "headRepositoryOwner{id,login,repositories(first:10){nodes{name}},",
			"graphql", "field RepositoryOwner.repositories is not allowed"},
		{"body under templateRepository", "repo-view-json.txt " + v2 + "api/queries_repo.go FetchRepository",
			"templateRepository{id,", "templateRepository{issues(first:10){nodes{body}},id,",
			"graphql", "field Repository.issues is not allowed"},
		{"projects of the owner", "repo-view-json.txt " + v2 + "api/queries_repo.go FetchRepository",
			"pushedAt", "pushedAt,projectsV2(first:100){nodes{title}}",
			"graphql", "field Repository.projectsV2 is not allowed"},
		{"emails of the account", "repo-view-json.txt " + v2 + "api/queries_repo.go FetchRepository",
			"pushedAt", "pushedAt,viewerPossibleCommitEmails",
			"graphql", "field Repository.viewerPossibleCommitEmails is not allowed"},
		{"repositories of an assignable user", "repo-view-json.txt " + v2 + "api/queries_repo.go FetchRepository",
			"assignableUsers(first:100){nodes{id,", "assignableUsers(first:100){nodes{repositories(first:10){nodes{name}},id,",
			"graphql", "field User.repositories is not allowed"},
		{"repositories of a commit author", "pr-view-json.txt " + v2 + "pkg/cmd/pr/shared/finder.go findByNumber",
			"user{id,login}", "user{id,login,repositories(first:10){nodes{name}}}",
			"graphql", "field User.repositories is not allowed"},
		{"associatedPullRequests of mergeCommit", "pr-view-json.txt " + v2 + "pkg/cmd/pr/shared/finder.go findByNumber",
			"mergeCommit{oid}", "mergeCommit{oid,associatedPullRequests(first:10){nodes{body}}}",
			"graphql", "field Commit.associatedPullRequests is not allowed"},
		{"code of a linked branch", "issue-develop-list.txt " + v2 + "api/queries_branch_issue_reference.go ListLinkedBranches",
			"ref{name,", "ref{name,target{oid},",
			"graphql", "field Ref.target is not allowed"},
		{"issues of the repo of a linked branch", "issue-develop-list.txt " + v2 + "api/queries_branch_issue_reference.go ListLinkedBranches",
			"repository{url}", "repository{url,issues(first:10){nodes{body}}}",
			"graphql", "field Repository.issues is not allowed"},
		{"conditions of a ruleset", "ruleset-list.txt " + v2 + "pkg/cmd/ruleset/shared/http.go ListRepoRulesets",
			"enforcement", "enforcement conditions { repositoryName { include } }",
			"graphql", "field RepositoryRuleset.conditions is not allowed"},
		{"repositories of a ruleset owner", "ruleset-list.txt " + v2 + "pkg/cmd/ruleset/shared/http.go ListRepoRulesets",
			"owner: login", "owner: login repositories(first: 10) { nodes { name } }",
			"graphql", "field Organization.repositories is not allowed"},
		{"commit through object", "repo-read-dir.txt " + v2 + "pkg/cmd/repo/read-dir/http.go fetchTree",
			"... on Tree{", "... on Commit{associatedPullRequests(first:10){nodes{body}}},... on Tree{",
			"graphql", "fragment on Commit is not allowed at repository.object"},
		{"target of a ref", "release-create-tag.txt " + v2 + "pkg/cmd/release/create/http.go remoteTagExists",
			"{id}", "{id,target{oid}}",
			"graphql", "field Ref.target is not allowed"},
		{"repositories of a discussion author", "discussion-view.txt " + v2 + "pkg/cmd/discussion/client/client.go GetWithComments",
			"... on User{id,", "... on User{repositories(first:10){nodes{name}},id,",
			"graphql", "field User.repositories is not allowed"},
		{"second repo in the search text", "pr-list-search.txt " + v + "pkg/cmd/pr/list/http.go searchPullRequests",
			"", "", "search", "search needs exactly one repo: qualifier"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, ok := byName[tt.fixture]
			if !ok {
				t.Fatalf("no fixture %q", tt.fixture)
			}
			if tt.old != "" {
				if strings.Count(g.query, tt.old) == 0 {
					t.Fatalf("%q not in the fixture", tt.old)
				}
				g.query = strings.Replace(g.query, tt.old, tt.new, 1)
			} else {
				var vars map[string]any
				if err := json.Unmarshal(g.vars, &vars); err != nil {
					t.Fatal(err)
				}
				vars["q"] = vars["q"].(string) + " repo:other/x"
				b, err := json.Marshal(vars)
				if err != nil {
					t.Fatal(err)
				}
				g.vars = b
			}
			d := decideGH(g.request(t), read, "o/r")
			if d.Allow || d.Project || d.Rule != tt.rule || d.Reason != noRuleGraphQL+tt.why {
				t.Fatalf("got %+v", d)
			}
		})
	}
}
