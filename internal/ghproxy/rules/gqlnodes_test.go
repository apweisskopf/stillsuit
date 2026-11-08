package rules

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

// ids builds n node ids.
func ids(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("I_%d", i)
	}
	return out
}

// repeat builds n copies of id.
func repeat(id string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = id
	}
	return out
}

// nodesAt answers a lookup: every id is an Issue in repo.
func nodesAt(repo string, ids ...string) []*Node {
	out := make([]*Node, len(ids))
	for i, id := range ids {
		out[i] = &Node{ID: id, Type: NodeIssue, Repo: repo}
	}
	return out
}

func TestNodeRootChecks(t *testing.T) {
	list := map[string]any{"ids": []string{"I_1", "PR_2"}}
	one := map[string]any{"id": "I_1"}
	runGQL(t, cfgRead, []gqlCase{
		{"100 and 1 in two roots", `{ a: nodes(ids: ["` + strings.Join(ids(100), `","`) + `"]) { id } b: node(id: "x") { id } }`, nil,
			"more than 100 node ids"},
		{"fragment spread twice", `{ ...F ...F } fragment F on Query { nodes(ids: ["` + strings.Join(ids(60), `","`) + `"]) { id } }`, nil,
			"more than 100 node ids"},
		{"101 copies of one id", `query($ids: [ID!]!) { nodes(ids: $ids) { id } }`, map[string]any{"ids": repeat("I_1", 101)}, "more than 100 node ids"},
		{"nodes 101 literals", `{ nodes(ids: ["` + strings.Join(ids(101), `","`) + `"]) { id } }`, nil, "more than 100 node ids"},
		{"nodes 101 in a variable", `query($ids: [ID!]!) { nodes(ids: $ids) { id } }`, map[string]any{"ids": ids(101)}, "more than 100 node ids"},
		{"node variable missing", `query($id: ID!) { node(id: $id) { id } }`, map[string]any{}, "node id must be a string literal or a string variable"},
		{"node variable number", `query($id: ID!) { node(id: $id) { id } }`, map[string]any{"id": 1}, "node id must be a string literal or a string variable"},
		{"node int", `{ node(id: 1) { id } }`, nil, "node id must be a string literal or a string variable"},
		{"node extra argument", `{ node(id: "I_1", x: 1) { id } }`, nil, "node takes id only, once"},
		{"node no argument", `{ node { id } }`, nil, "node takes id only, once"},
		{"nodes wrong argument", `{ nodes(id: "I_1") { id } }`, nil, "nodes takes ids only, once"},
		{"nodes string", `{ nodes(ids: "I_1") { id } }`, nil, "nodes ids must be a list of strings"},
		{"nodes variable not a list", `query($ids: [ID!]!) { nodes(ids: $ids) { id } }`, map[string]any{"ids": "I_1"}, "nodes ids must be a list of strings"},
		{"nodes variable null element", `query($ids: [ID]!) { nodes(ids: $ids) { id } }`, map[string]any{"ids": []any{"I_1", nil}}, "nodes ids must be a list of strings"},
		{"nodes variable missing", `query($ids: [ID!]!) { nodes(ids: $ids) { id } }`, nil, "nodes ids must be a list of strings"},
		{"nodes int element", `{ nodes(ids: ["I_1", 2]) { id } }`, nil, "nodes ids must hold string literals or string variables"},
		{"bad id", `{ node(id: "a b") { id } }`, nil, "node id holds a bad node id"},
		{"empty id", `{ nodes(ids: [""]) { id } }`, nil, "nodes ids holds a bad node id"},
		{"nodes empty literal", `{ nodes(ids: []) { id } }`, nil, "nodes ids must not be empty"},
		{"nodes empty variable", `query($ids: [ID!]!) { nodes(ids: $ids) { id } }`, map[string]any{"ids": []string{}}, "nodes ids must not be empty"},
		{"nodes empty next to viewer", `{ viewer { login } nodes(ids: []) { id } }`, nil, "nodes ids must not be empty"},
		{"field not in the table", `{ node(id: "I_1") { ... on Issue { timelineItems { totalCount } } } }`, nil, "field Issue.timelineItems is not allowed"},
		{"other type fragment", `{ node(id: "I_1") { ... on Repository { id } } }`, nil, "fragment on Repository is not allowed at node"},
	})
	// These pass the checks and wait for the lookup.
	for _, c := range []gqlCase{
		{"node literal", `{ node(id: "I_1") { id } }`, nil, ""},
		{"node variable", `query($id: ID!) { node(id: $id) { id } }`, one, ""},
		{"nodes literal", `{ nodes(ids: ["I_1", "PR_2"]) { id } }`, nil, ""},
		{"nodes variable", `query($ids: [ID!]!) { nodes(ids: $ids) { id } }`, list, ""},
		{"nodes literal with variables", `query($a: ID!) { nodes(ids: [$a, "PR_2"]) { id } }`, map[string]any{"a": "I_1"}, ""},
		{"fragments", `{ node(id: "I_1") { ...F } } fragment F on Issue { id url }`, nil, ""},
		{"100 copies of one id", `query($ids: [ID!]!) { nodes(ids: $ids) { id } }`, map[string]any{"ids": repeat("I_1", 100)}, ""},
		{"fragment spread twice, 50 ids", `{ ...F ...F } fragment F on Query { nodes(ids: ["` + strings.Join(ids(50), `","`) + `"]) { id } }`, nil, ""},
		{"100 ids", `query($ids: [ID!]!) { nodes(ids: $ids) { id } }`, map[string]any{"ids": ids(100)}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := Decide(mutReq(t, c.query, c.vars), cfgRead)
			if d.Allow || d.Pending != NeedLookup || d.Lookup == nil || len(d.Lookup.IDs) == 0 {
				t.Fatalf("got %+v", d)
			}
		})
	}
}

// TestNodeCountBoundsCost sends one variable with 100 long ids aliased
// thousands of times. The document must deny at the second root, before
// the walk decodes the list again for each root.
func TestNodeCountBoundsCost(t *testing.T) {
	long := strings.Repeat("x", 100)
	l := make([]string, 100)
	for i := range l {
		l[i] = fmt.Sprintf("I_%03d%s", i, long)
	}
	vars, err := json.Marshal(map[string]any{"v": l})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("query($v: [ID!]!) {")
	for i := 0; i < 5000; i++ {
		fmt.Fprintf(&b, " a%d: nodes(ids: $v) { id }", i)
	}
	b.WriteString(" }")
	doc, perr := parser.ParseQuery(&ast.Source{Input: b.String()})
	if perr != nil {
		t.Fatal(perr)
	}
	var why string
	allocs := testing.AllocsPerRun(5, func() {
		_, _, why = checkQuery(doc, vars, gqlTable)
	})
	if why != "more than 100 node ids" {
		t.Fatalf("why %q", why)
	}
	// Two roots are decoded before the stop. Walking all 5000 roots
	// takes about 100000 allocations.
	if allocs > 2000 {
		t.Errorf("%v allocations, the walk does not stop early", allocs)
	}
	start := time.Now()
	checkQuery(doc, vars, gqlTable)
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("took %v", d)
	}
}

func TestNodeLookupNamesAllIDs(t *testing.T) {
	d := Decide(mutReq(t, `{ a: node(id: "I_1") { id } b: nodes(ids: ["PR_2", "I_1"]) { id } c: viewer { login } }`, nil), cfgRead)
	if d.Pending != NeedLookup || d.Allow {
		t.Fatalf("got %+v", d)
	}
	if want := []string{"I_1", "PR_2"}; !reflect.DeepEqual(d.Lookup.IDs, want) {
		t.Errorf("ids %v, want %v", d.Lookup.IDs, want)
	}
	if d.Lookup.ID != "" || d.Lookup.Mutation != "" {
		t.Errorf("lookup %+v", d.Lookup)
	}
}

func TestNodeDecisions(t *testing.T) {
	cfg := Config{HasSection: true, Rules: []Rule{{Match: "o/r", Permission: PermRead}}}
	deny := func(rule, text string) func(Decision) string {
		return func(d Decision) string {
			if d.Allow || d.Pending != Done || d.Rule != rule || d.Reason != denyPrefix+text {
				return fmt.Sprintf("got %+v", d)
			}
			return ""
		}
	}
	const q = `{ nodes(ids: ["I_1", "PR_2"]) { id } }`
	for _, c := range []struct {
		name  string
		query string
		nodes []*Node
		check func(Decision) string
	}{
		{"allowed", q, []*Node{{ID: "I_1", Type: NodeIssue, Repo: "o/r"}, {ID: "PR_2", Type: NodePullRequest, Repo: "o/r"}},
			func(d Decision) string {
				if !d.Allow || d.Rule != "graphql-query" || d.Repo != "o/r" || !reflect.DeepEqual(d.Cfgs, []int{1, 1}) {
					return fmt.Sprintf("got %+v", d)
				}
				return ""
			}},
		{"no rule for the repo", q, nodesAt("p/q", "I_1", "PR_2"),
			deny("graphql-query", "POST /graphql, no github rule matches the repo of node I_1")},
		{"second node in a repo with no rule", q, []*Node{{ID: "I_1", Type: NodeIssue, Repo: "o/r"}, {ID: "PR_2", Type: NodePullRequest, Repo: "p/q"}},
			deny("graphql-query", "POST /graphql, no github rule matches the repo of node PR_2")},
		{"repo with no rule logs the repo", q, nodesAt("p/q", "I_1", "PR_2"),
			func(d Decision) string {
				if d.Allow || d.Repo != "p/q" || strings.Contains(d.Reason, "p/q") {
					return fmt.Sprintf("got %+v", d)
				}
				return ""
			}},
		{"unresolved id", q, []*Node{{ID: "I_1", Type: NodeIssue, Repo: "o/r"}, {ID: "PR_2"}},
			deny("repo-unknown", "POST /graphql, could not tie the request to a repo: lookup failed")},
		{"no answer for an id", q, nodesAt("o/r", "I_1"),
			deny("repo-unknown", "POST /graphql, could not tie the request to a repo: lookup failed")},
		{"DiscussionComment", q, []*Node{{ID: "I_1", Type: NodeIssue, Repo: "o/r"}, {ID: "PR_2", Type: "DiscussionComment"}},
			deny("repo-unknown", "POST /graphql, could not tie the request to a repo: node is not of the expected type")},
		{"a repository id", q, []*Node{{ID: "I_1", Type: NodeRepository, Repo: "o/r"}, {ID: "PR_2", Type: NodePullRequest, Repo: "o/r"}},
			deny("repo-unknown", "POST /graphql, could not tie the request to a repo: node is not of the expected type")},
		{"bad repo name", q, nodesAt("o/r.git", "I_1", "PR_2"),
			deny("repo-unknown", "POST /graphql, could not tie the request to a repo: lookup failed")},
		{"earlier root decides", `{ repository(owner: "p", name: "q") { name } nodes(ids: ["I_1"]) { id } }`, nodesAt("o/r", "I_1"),
			deny("graphql-query", "POST /graphql, no github rule matches p/q")},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := mutReq(t, c.query, nil)
			d := Decide(req, cfg)
			if d.Pending != NeedLookup {
				t.Fatalf("first call: %+v", d)
			}
			req.Nodes = c.nodes
			if msg := c.check(Decide(req, cfg)); msg != "" {
				t.Error(msg)
			}
		})
	}

	t.Run("default grant", func(t *testing.T) {
		cfg := Config{Defaults: []DefaultGrant{{Repo: "o/r", Permission: PermRead, Remote: "origin"}}}
		req := mutReq(t, q, nil)
		if d := Decide(req, cfg); d.Pending != NeedLookup {
			t.Fatalf("got %+v", d)
		}
		req.Nodes = nodesAt("o/r", "I_1", "PR_2")
		d := Decide(req, cfg)
		if !d.Allow || !d.Default || !reflect.DeepEqual(d.Cfgs, []int{0, 0}) {
			t.Errorf("got %+v", d)
		}
		req.Nodes = nodesAt("p/q", "I_1", "PR_2")
		if d := Decide(req, cfg); d.Allow || !strings.Contains(d.Reason, "no github section in the config") {
			t.Errorf("got %+v", d)
		}
	})

	// Step 6 for a node root: a rule that matches the node repo but
	// grants nothing denies.
	t.Run("rule grants none", func(t *testing.T) {
		cfg := Config{HasSection: true, Rules: []Rule{{Match: "o/r", Permission: "no"}}}
		req := mutReq(t, q, nil)
		if d := Decide(req, cfg); d.Pending != NeedLookup {
			t.Fatalf("got %+v", d)
		}
		req.Nodes = nodesAt("o/r", "I_1", "PR_2")
		d := Decide(req, cfg)
		want := denyPrefix + "POST /graphql needs permission read, rule 1 (o/r) grants no"
		if d.Allow || d.Rule != "graphql-query" || d.Need != PermRead || d.Reason != want {
			t.Errorf("got %+v", d)
		}
	})
}

// TestNodeDeniedBeforeLookup checks that a query with node roots is
// denied before any lookup when no rule exists and no default grant
// gives read or write.
func TestNodeDeniedBeforeLookup(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  Config
		text string
	}{
		{"no section", cfgNone, "no github section in the config"},
		{"empty list", cfgEmpty, "no github rule matches"},
		{"default without access", Config{Defaults: []DefaultGrant{{Repo: "o/r", Permission: "no", Remote: "origin"}}}, "no github section in the config"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := Decide(mutReq(t, `{ node(id: "I_1") { id } }`, nil), c.cfg)
			want := denyPrefix + "POST /graphql, " + c.text
			if d.Allow || d.Pending != Done || d.Lookup != nil || d.Rule != "graphql-query" || d.Reason != want {
				t.Errorf("got %+v", d)
			}
		})
	}
	// A default grant of write or read lets the lookup run.
	for _, p := range []Permission{PermRead, PermWrite} {
		cfg := Config{Defaults: []DefaultGrant{{Repo: "o/r", Permission: p, Remote: "origin"}}}
		if d := Decide(mutReq(t, `{ node(id: "I_1") { id } }`, nil), cfg); d.Pending != NeedLookup {
			t.Errorf("default %s: got %+v", p, d)
		}
	}
}

// isRequiredQuery reads isRequired(pullRequestId: arg) below the root
// root, like gh pr checks.
func isRequiredQuery(root, arg string) string {
	return `query($id: ID) { ` + root + ` { commits(last: 1) { nodes { commit { statusCheckRollup { contexts(first: 100) { nodes { ` +
		`... on CheckRun { name isRequired(pullRequestId: ` + arg + `) } } } } } } } } }`
}

// TestIsRequired checks that the pull request id of isRequired is looked
// up with the node root ids and decided like a node root.
func TestIsRequired(t *testing.T) {
	cfg := Config{HasSection: true, Rules: []Rule{{Match: "o/r", Permission: PermRead}}}
	onNode := `node(id: "PR_1") { ... on PullRequest`
	q := func(arg string) string { return isRequiredQuery(onNode, arg) + " }" }
	repoRoot := isRequiredQuery(`repository(owner: "o", name: "r") { pullRequest(number: 1)`, `"PR_2"`) + " }"
	pr := func(id, repo string) *Node { return &Node{ID: id, Type: NodePullRequest, Repo: repo} }
	for _, c := range []struct {
		name  string
		query string
		vars  map[string]any
		ids   []string
		nodes []*Node
		// want is the deny text, "" to allow.
		want string
	}{
		{"same id as the root", q("$id"), map[string]any{"id": "PR_1"}, []string{"PR_1"},
			[]*Node{pr("PR_1", "o/r")}, ""},
		{"other id in the rule repo", q(`"PR_2"`), nil, []string{"PR_1", "PR_2"},
			[]*Node{pr("PR_1", "o/r"), pr("PR_2", "o/r")}, ""},
		{"below a repository root", repoRoot, nil, []string{"PR_2"},
			[]*Node{pr("PR_2", "o/r")}, ""},
		{"other repo names the id", q(`"PR_2"`), nil, []string{"PR_1", "PR_2"},
			[]*Node{pr("PR_1", "o/r"), pr("PR_2", "p/q")},
			"POST /graphql, no github rule matches the repo of node PR_2"},
		{"below a repository root, other repo", repoRoot, nil, []string{"PR_2"},
			[]*Node{pr("PR_2", "p/q")},
			"POST /graphql, no github rule matches the repo of node PR_2"},
		{"an issue id", q(`"I_2"`), nil, []string{"PR_1", "I_2"},
			[]*Node{pr("PR_1", "o/r"), {ID: "I_2", Type: NodeIssue, Repo: "o/r"}},
			"POST /graphql, could not tie the request to a repo: node is not of the expected type"},
		{"unresolved id", q(`"PR_2"`), nil, []string{"PR_1", "PR_2"},
			[]*Node{pr("PR_1", "o/r"), {ID: "PR_2"}},
			"POST /graphql, could not tie the request to a repo: lookup failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := mutReq(t, c.query, c.vars)
			d := Decide(req, cfg)
			if d.Pending != NeedLookup || !reflect.DeepEqual(d.Lookup.IDs, c.ids) {
				t.Fatalf("first call: %+v", d)
			}
			req.Nodes = c.nodes
			d = Decide(req, cfg)
			if c.want == "" {
				if !d.Allow {
					t.Fatalf("denied: %s", d.Reason)
				}
				return
			}
			if d.Allow || d.Reason != denyPrefix+c.want {
				t.Fatalf("got %+v", d)
			}
		})
	}

	runGQL(t, cfgRead, []gqlCase{
		{"pullRequestNumber", isRequiredQuery(onNode, `1`) + " }", nil,
			"argument pullRequestId of CheckRun.isRequired must be a string literal or a string variable"},
		{"variable missing", q("$id"), nil,
			"argument pullRequestId of CheckRun.isRequired must be a string literal or a string variable"},
		{"variable null", q("$id"), map[string]any{"id": nil},
			"argument pullRequestId of CheckRun.isRequired must be a string literal or a string variable"},
		{"bad id", q(`"a b"`), nil, "argument pullRequestId of CheckRun.isRequired holds a bad node id"},
		{"other argument", `{ node(id: "PR_1") { ... on PullRequest { commits(last: 1) { nodes { commit { statusCheckRollup { ` +
			`contexts(first: 100) { nodes { ... on CheckRun { isRequired(pullRequestNumber: 1) } } } } } } } } } }`, nil,
			"argument pullRequestNumber of CheckRun.isRequired is not allowed"},
		{"counts against the node id limit", `{ nodes(ids: ["` + strings.Join(ids(100), `","`) + `"]) { ... on PullRequest { ` +
			`commits(last: 1) { nodes { commit { statusCheckRollup { contexts(first: 100) { nodes { ... on CheckRun { ` +
			`isRequired(pullRequestId: "PR_1") } } } } } } } } } }`, nil, "more than 100 node ids"},
	})
}
