package rules

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// createIssue is shaped like the mutation gh sends for gh issue create.
const createIssue = `mutation IssueCreate($input: CreateIssueInput!) {
  createIssue(input: $input) { issue { url } }
}`

// mutReq builds a POST /graphql request with the given document and
// variables.
func mutReq(t *testing.T, query string, vars any) Request {
	t.Helper()
	body := map[string]any{"query": query}
	if vars != nil {
		body["variables"] = vars
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return Request{Method: "POST", Host: api, Path: "/graphql", Body: b, ContentType: jsonCT}
}

func input(field, id string) map[string]any {
	return map[string]any{"input": map[string]any{field: id, "title": "t"}}
}

// mutDoc builds a one-field mutation document for name.
func mutDoc(name string) string {
	return "mutation M($input: X!) { " + name + "(input: $input) { clientMutationId } }"
}

// TestMutationList checks every allowed mutation and its lookup.
func TestMutationList(t *testing.T) {
	tests := []struct {
		name, field string
		types       []NodeType
	}{
		{"createPullRequest", "repositoryId", []NodeType{NodeRepository}},
		{"updatePullRequest", "pullRequestId", []NodeType{NodePullRequest}},
		{"closePullRequest", "pullRequestId", []NodeType{NodePullRequest}},
		{"reopenPullRequest", "pullRequestId", []NodeType{NodePullRequest}},
		{"convertPullRequestToDraft", "pullRequestId", []NodeType{NodePullRequest}},
		{"markPullRequestReadyForReview", "pullRequestId", []NodeType{NodePullRequest}},
		{"createIssue", "repositoryId", []NodeType{NodeRepository}},
		{"updateIssue", "id", []NodeType{NodeIssue}},
		{"closeIssue", "issueId", []NodeType{NodeIssue}},
		{"reopenIssue", "issueId", []NodeType{NodeIssue}},
		{"addComment", "subjectId", []NodeType{NodeIssue, NodePullRequest}},
		{"updateIssueComment", "id", []NodeType{NodeIssueComment}},
	}
	if len(tests) != len(mutations) {
		t.Fatalf("test lists %d mutations, rules list %d", len(tests), len(mutations))
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := mutReq(t, mutDoc(tt.name), input(tt.field, "N_1"))
			d := Decide(req, cfgWrite)
			if d.Allow || d.Pending != NeedLookup || d.Rule != "graphql-mutation" || d.Reason != "" {
				t.Fatalf("first call: %+v", d)
			}
			want := &Lookup{ID: "N_1", Types: tt.types, Mutation: tt.name}
			if !reflect.DeepEqual(d.Lookup, want) {
				t.Fatalf("Lookup = %+v, want %+v", d.Lookup, want)
			}
			for _, typ := range tt.types {
				req.Node = &Node{ID: "N_1", Type: typ, Repo: "o/r"}
				d = Decide(req, cfgWrite)
				if !d.Allow || d.Rule != "graphql-mutation" || d.Repo != "o/r" || d.Cfg != 1 {
					t.Errorf("second call with %s: %+v", typ, d)
				}
			}
			// The wrong id field is not read.
			other := "otherId"
			req = mutReq(t, mutDoc(tt.name), input(other, "N_1"))
			if d := Decide(req, cfgWrite); d.Pending != Done || d.Rule != "graphql" {
				t.Errorf("wrong id field: %+v", d)
			}
		})
	}
}

// TestMutationShape covers the shape checks. All of these are denied
// with rule graphql before any lookup.
func TestMutationShape(t *testing.T) {
	in := input("repositoryId", "R_1")
	tests := []struct {
		name  string
		query string
		vars  any
	}{
		{"not listed", mutDoc("mergePullRequest"), input("pullRequestId", "P_1")},
		{"label mutation", mutDoc("addLabelsToLabelable"), input("labelableId", "P_1")},
		{"delete mutation", mutDoc("deleteIssue"), input("issueId", "I_1")},
		{"star", mutDoc("addStar"), input("starrableId", "R_1")},
		{"two root fields", `mutation($input: X!) { createIssue(input: $input) { clientMutationId } closeIssue(input: $input) { clientMutationId } }`, in},
		{"typename sibling", `mutation($input: X!) { createIssue(input: $input) { clientMutationId } __typename }`, in},
		{"fragment spread at root", `mutation($input: X!) { ...F } fragment F on Mutation { createIssue(input: $input) { clientMutationId } }`, in},
		{"inline fragment at root", `mutation($input: X!) { ... on Mutation { createIssue(input: $input) { clientMutationId } } }`, in},
		{"fragment definition", createIssue + ` fragment F on Issue { url }`, in},
		{"two mutations", createIssue + ` mutation B($input: X!) { closeIssue(input: $input) { clientMutationId } }`, in},
		{"mutation and query", createIssue + ` query Q { viewer { login } }`, in},
		{"query and mutation", `query Q { viewer { login } } ` + createIssue, in},
		{"inline input", `mutation { createIssue(input: {repositoryId: "R_1", title: "t"}) { clientMutationId } }`, nil},
		{"inline input with vars", `mutation { createIssue(input: {repositoryId: "R_1", title: "t"}) { clientMutationId } }`, in},
		{"other variable name", `mutation($i: X!) { createIssue(input: $i) { clientMutationId } }`, map[string]any{"i": map[string]any{"repositoryId": "R_1"}}},
		{"other argument name", `mutation($input: X!) { createIssue(data: $input) { clientMutationId } }`, in},
		{"two arguments", `mutation($input: X!) { createIssue(input: $input, x: 1) { clientMutationId } }`, in},
		{"no argument", `mutation { createIssue { clientMutationId } }`, in},
		{"extra variable", `mutation($input: X!, $x: Int) { createIssue(input: $input) { clientMutationId } }`, in},
		{"default value", `mutation($input: X = {repositoryId: "R_2"}) { createIssue(input: $input) { clientMutationId } }`, in},
		{"directive on field", `mutation($input: X!) { createIssue(input: $input) @include(if: true) { clientMutationId } }`, in},
		{"directive on operation", `mutation($input: X!) @x { createIssue(input: $input) { clientMutationId } }`, in},
		{"no variables", createIssue, nil},
		{"variables null", createIssue, json.RawMessage(`null`)},
		{"variables extra key", createIssue, map[string]any{"input": map[string]any{"repositoryId": "R_1"}, "x": 1}},
		{"input not object", createIssue, map[string]any{"input": "R_1"}},
		{"input null", createIssue, map[string]any{"input": nil}},
		{"id missing", createIssue, map[string]any{"input": map[string]any{"title": "t"}}},
		{"id number", createIssue, map[string]any{"input": map[string]any{"repositoryId": 1}}},
		{"id empty", createIssue, input("repositoryId", "")},
		{"id with space", createIssue, input("repositoryId", "R 1")},
		{"id too long", createIssue, input("repositoryId", strings.Repeat("R", 300))},
		{"id wrong case key", createIssue, map[string]any{"input": map[string]any{"RepositoryId": "R_1"}}},
		{"subscription", `subscription($input: X!) { createIssue(input: $input) { clientMutationId } }`, in},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(mutReq(t, tt.query, tt.vars), cfgWrite)
			if d.Allow || d.Pending != Done || d.Rule != "graphql" || d.Lookup != nil {
				t.Fatalf("got %+v", d)
			}
			if !strings.HasPrefix(d.Reason, "stillsuit: denied by GitHub proxy: no rule allows POST /graphql") {
				t.Errorf("reason %q", d.Reason)
			}
		})
	}
}

func TestMutationAllowedVariants(t *testing.T) {
	in := input("repositoryId", "R_1")
	for _, q := range []string{
		createIssue,
		`mutation { x: createIssue(input: $input) { clientMutationId } }`,
		`mutation($input: CreateIssueInput!) { createIssue(input: $input) { issue { ... on Issue { url } __typename } } }`,
	} {
		if d := Decide(mutReq(t, q, in), cfgWrite); d.Pending != NeedLookup {
			t.Errorf("%s: got %+v", q, d)
		}
	}
	// Fields like labels inside the input pass.
	vars := map[string]any{"input": map[string]any{"repositoryId": "R_1", "labelIds": []string{"L_1"}}}
	if d := Decide(mutReq(t, createIssue, vars), cfgWrite); d.Pending != NeedLookup {
		t.Errorf("labels in input: %+v", d)
	}
}

// TestMutationLookup covers the second call with a lookup result.
func TestMutationLookup(t *testing.T) {
	req := mutReq(t, createIssue, input("repositoryId", "R_1"))
	split := Config{HasSection: true, Rules: []Rule{
		{Match: "o/x", Permission: PermWrite},
		{Match: "o/*", Permission: PermRead},
	}}
	tests := []struct {
		name string
		cfg  Config
		node *Node
		rule string
		want string
	}{
		{"failed lookup", cfgWrite, &Node{ID: "R_1", Type: NodeRepository}, "repo-unknown",
			"POST /graphql createIssue, could not tie the request to a repo: lookup failed"},
		{"other id", cfgWrite, &Node{ID: "R_2", Type: NodeRepository, Repo: "o/r"}, "repo-unknown",
			"POST /graphql createIssue, could not tie the request to a repo: lookup is for another node"},
		{"wrong type", cfgWrite, &Node{ID: "R_1", Type: NodeIssue, Repo: "o/r"}, "repo-unknown",
			"POST /graphql createIssue, could not tie the request to a repo: node is not of the expected type"},
		{"bad repo name", cfgWrite, &Node{ID: "R_1", Type: NodeRepository, Repo: "o/r.git"}, "repo-unknown",
			"POST /graphql createIssue, could not tie the request to a repo: lookup failed"},
		{"repo without owner", cfgWrite, &Node{ID: "R_1", Type: NodeRepository, Repo: "r"}, "repo-unknown",
			"POST /graphql createIssue, could not tie the request to a repo: lookup failed"},
		{"read only repo", split, &Node{ID: "R_1", Type: NodeRepository, Repo: "o/r"}, "graphql-mutation",
			"POST /graphql createIssue needs permission write, rule 2 (o/*) grants read"},
		{"no match", split, &Node{ID: "R_1", Type: NodeRepository, Repo: "p/r"}, "graphql-mutation",
			"POST /graphql createIssue, no github rule matches the repo of node R_1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := req
			req.Node = tt.node
			d := Decide(req, tt.cfg)
			if d.Allow || d.Pending != Done || d.Rule != tt.rule {
				t.Fatalf("got %+v", d)
			}
			if want := "stillsuit: denied by GitHub proxy: " + tt.want; d.Reason != want {
				t.Errorf("reason %q, want %q", d.Reason, want)
			}
		})
	}

	// The matching repo gets through.
	req.Node = &Node{ID: "R_1", Type: NodeRepository, Repo: "o/x"}
	if d := Decide(req, split); !d.Allow || d.Repo != "o/x" || d.Cfg != 1 {
		t.Errorf("allowed: %+v", d)
	}

	// No rule grants write: denied before any lookup, also with no
	// section at all.
	req.Node = nil
	for _, cfg := range []Config{cfgNone, cfgEmpty, cfgRead} {
		d := Decide(req, cfg)
		if d.Allow || d.Pending != Done || d.Lookup != nil || d.Need != PermWrite || d.Rule != "graphql-mutation" {
			t.Errorf("no write: %+v", d)
		}
	}
}

// TestMutationDefaultGrant checks the mutation checks with a default
// grant.
func TestMutationDefaultGrant(t *testing.T) {
	req := mutReq(t, createIssue, input("repositoryId", "R_1"))
	me := DefaultGrant{Repo: "me/app", Permission: PermWrite, Remote: "origin"}
	upRead := DefaultGrant{Repo: "up/app", Permission: PermRead, Remote: "upstream"}

	// A default write alone gets past the pre-check to the lookup, also
	// next to a rule for another repo.
	for _, cfg := range []Config{{Defaults: []DefaultGrant{me}}, {HasSection: true, Rules: []Rule{{Match: "o/*", Permission: PermRead}}, Defaults: []DefaultGrant{me}}} {
		if d := Decide(req, cfg); d.Pending != NeedLookup || d.Lookup == nil {
			t.Errorf("pre-check: %+v", d)
		}
	}

	// No rule and no default grant write: denied before any lookup. A
	// default write whose repo a rule matches does not count, the rule
	// decides for that repo.
	for _, cfg := range []Config{
		{Defaults: []DefaultGrant{upRead}},
		{Defaults: []DefaultGrant{{Repo: "me/app", Permission: "no"}}},
		{HasSection: true, Rules: []Rule{{Match: "*/*", Permission: PermRead}}, Defaults: []DefaultGrant{upRead}},
		{HasSection: true, Rules: []Rule{{Match: "*/*", Permission: PermRead}}, Defaults: []DefaultGrant{me}},
		{HasSection: true, Rules: []Rule{{Match: "ME/APP", Permission: PermRead}}, Defaults: []DefaultGrant{me}},
	} {
		d := Decide(req, cfg)
		if want := "stillsuit: denied by GitHub proxy: POST /graphql createIssue needs permission write, no rule grants write"; d.Allow || d.Pending != Done || d.Lookup != nil || d.Reason != want {
			t.Errorf("no write: %+v", d)
		}
	}

	cfg := Config{HasSection: true,
		Rules:    []Rule{{Match: "o/*", Permission: PermRead}},
		Defaults: []DefaultGrant{me, upRead}}
	tests := []struct {
		name  string
		repo  string
		allow bool
		want  string
	}{
		{"default write", "me/app", true, ""},
		{"default write case", "Me/App", true, ""},
		{"default read", "up/app", false, "POST /graphql createIssue needs permission write, the default for remote upstream grants read"},
		{"rule read", "o/r", false, "POST /graphql createIssue needs permission write, rule 1 (o/*) grants read"},
		{"no match", "p/r", false, "POST /graphql createIssue, no github rule matches the repo of node R_1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := req
			req.Node = &Node{ID: "R_1", Type: NodeRepository, Repo: tt.repo}
			d := Decide(req, cfg)
			if d.Allow != tt.allow || d.Pending != Done {
				t.Fatalf("got %+v", d)
			}
			if tt.allow && (!d.Default || d.Cfg != 0 || d.Repo != tt.repo) {
				t.Errorf("allow fields: %+v", d)
			}
			if !tt.allow && d.Reason != "stillsuit: denied by GitHub proxy: "+tt.want {
				t.Errorf("reason %q, want %q", d.Reason, tt.want)
			}
		})
	}

	// A rule that matches the default write repo decides. The write rule
	// for another repo gets the request past the pre-check.
	lower := Config{HasSection: true, Rules: []Rule{{Match: "me/app", Permission: PermRead}, {Match: "o/*", Permission: PermWrite}}, Defaults: []DefaultGrant{me}}
	req.Node = &Node{ID: "R_1", Type: NodeRepository, Repo: "me/app"}
	if d := Decide(req, lower); d.Allow || d.Cfg != 1 || d.Default {
		t.Errorf("rule lowers default: %+v", d)
	}
}

func TestNodeTypeCacheable(t *testing.T) {
	for typ, want := range map[NodeType]bool{
		NodeRepository: true, NodePullRequest: true, NodeIssue: false, NodeIssueComment: false, "Other": false,
	} {
		if got := typ.Cacheable(); got != want {
			t.Errorf("%s: Cacheable = %v", typ, got)
		}
	}
}

// TestGraphQLRequestChecks covers the body rules for queries and
// mutations alike.
func TestGraphQLRequestChecks(t *testing.T) {
	q := []byte(`{"query":"{ viewer { login } }"}`)
	m := func(body string) []byte { return []byte(body) }
	tests := []struct {
		name  string
		req   Request
		allow bool
	}{
		{"query", Request{Method: "POST", Host: api, Path: "/graphql", Body: q, ContentType: jsonCT}, true},
		{"two queries", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"query A { viewer { login } } query B { viewer { login } }"}`), ContentType: jsonCT}, true},
		{"url query", Request{Method: "POST", Host: api, Path: "/graphql", Query: "x=1", Body: q, ContentType: jsonCT}, false},
		{"no content type", Request{Method: "POST", Host: api, Path: "/graphql", Body: q}, false},
		{"form", Request{Method: "POST", Host: api, Path: "/graphql", Body: q, ContentType: []string{"application/x-www-form-urlencoded"}}, false},
		{"two content types", Request{Method: "POST", Host: api, Path: "/graphql", Body: q, ContentType: []string{"application/json", "application/json"}}, false},
		{"content encoding", Request{Method: "POST", Host: api, Path: "/graphql", Body: q, ContentType: jsonCT, ContentEncoding: []string{"gzip"}}, false},
		{"empty content encoding", Request{Method: "POST", Host: api, Path: "/graphql", Body: q, ContentType: jsonCT, ContentEncoding: []string{""}}, false},
		{"empty body", Request{Method: "POST", Host: api, Path: "/graphql", ContentType: jsonCT}, false},
		{"too large", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"{ viewer { login } }","variables":{"x":"` + strings.Repeat("x", MaxGraphQLBody) + `"}}`), ContentType: jsonCT}, false},
		{"dup top key", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"{ viewer { login } }","query":"{ viewer { login } }"}`), ContentType: jsonCT}, false},
		{"dup key in variables", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"{ viewer { login } }","variables":{"x":1,"x":2}}`), ContentType: jsonCT}, false},
		{"dup key deep", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"{ viewer { login } }","variables":{"x":[{"y":{"z":1,"z":2}}]}}`), ContentType: jsonCT}, false},
		{"dup key escaped", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"{ viewer { login } }","variables":{"x":1,"\u0078":2}}`), ContentType: jsonCT}, false},
		{"same key in sibling objects", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"{ viewer { login } }","variables":{"a":{"x":1},"b":{"x":2},"c":[{"x":1},{"x":2}]}}`), ContentType: jsonCT}, true},
		{"upper QUERY", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"QUERY":"{ viewer { login } }"}`), ContentType: jsonCT}, false},
		{"extra field", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"{ viewer { login } }","extensions":{}}`), ContentType: jsonCT}, false},
		{"trailing data", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"{ viewer { login } }"} {}`), ContentType: jsonCT}, false},
		{"array", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`[{"query":"{ viewer { login } }"}]`), ContentType: jsonCT}, false},
		{"operationName number", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"{ viewer { login } }","operationName":1}`), ContentType: jsonCT}, false},
		{"operationName null", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"{ viewer { login } }","operationName":null}`), ContentType: jsonCT}, true},
		{"does not parse", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"{ a "}`), ContentType: jsonCT}, false},
		{"fragments only", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"fragment F on User { login }"}`), ContentType: jsonCT}, false},
		{"subscription", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"subscription { a }"}`), ContentType: jsonCT}, false},
		{"bom then mutation", Request{Method: "POST", Host: api, Path: "/graphql", Body: m(`{"query":"\ufeffmutation { b }"}`), ContentType: jsonCT}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(tt.req, cfgWrite)
			if d.Allow != tt.allow {
				t.Fatalf("got %+v", d)
			}
			want := "graphql-query"
			if !tt.allow {
				want = "graphql"
			}
			if d.Rule != want {
				t.Errorf("Rule = %q, want %q", d.Rule, want)
			}
		})
	}
}
