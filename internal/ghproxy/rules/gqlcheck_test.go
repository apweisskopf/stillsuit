package rules

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

const noRuleGraphQL = "stillsuit: denied by GitHub proxy: no rule allows POST /graphql: "

// gqlCase is a GraphQL document and what Decide should say. An empty
// why means allowed.
type gqlCase struct {
	name  string
	query string
	vars  any
	why   string
}

func runGQL(t *testing.T, cfg Config, tests []gqlCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(mutReq(t, tt.query, tt.vars), cfg)
			if tt.why == "" {
				if !d.Allow || d.Rule != "graphql-query" {
					t.Fatalf("got %+v", d)
				}
				return
			}
			if d.Allow || d.Pending != Done || d.Rule != "graphql" || d.Lookup != nil {
				t.Fatalf("got %+v", d)
			}
			if want := noRuleGraphQL + tt.why; d.Reason != want {
				t.Errorf("reason %q, want %q", d.Reason, want)
			}
		})
	}
}

// checkWith runs checkQuery on query with tbl and returns why.
func checkWith(t *testing.T, tbl table, query string) string {
	t.Helper()
	doc, err := parser.ParseQuery(&ast.Source{Input: query})
	if err != nil {
		t.Fatal(err)
	}
	_, why := checkQuery(doc, nil, tbl)
	return why
}

func TestQueryRoots(t *testing.T) {
	ownerName := map[string]any{"owner": "o", "name": "r"}
	runGQL(t, cfgRead, []gqlCase{
		{"viewer", `{ viewer { login } }`, nil, ""},
		{"repository literal", `{ repository(owner: "o", name: "r") { name } }`, nil, ""},
		{"repository variables", `query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { name } }`, ownerName, ""},
		{"repository dot repo", `{ repository(owner: "o", name: ".github") { name } }`, nil, ""},
		{"typename", `{ __typename }`, nil, ""},
		{"aliases", `{ a: repository(owner: "o", name: "r") { n: name } b: viewer { l: login } t: __typename }`, nil, ""},
		{"root fragment", `{ ...F } fragment F on Query { viewer { login } }`, nil, ""},
		{"root inline fragment", `{ ... on Query { viewer { login } } ... { __typename } }`, nil, ""},
		{"escaped owner", `{ repository(owner: "\u006f", name: "r") { name } }`, nil, ""},

		{"variable missing", `query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { name } }`, map[string]any{"owner": "o"},
			"repository name must be a string literal or a string variable"},
		{"variable default only", `query($name: String = "r") { repository(owner: "o", name: $name) { name } }`, nil,
			"repository name must be a string literal or a string variable"},
		{"variable number", `query($name: String!) { repository(owner: "o", name: $name) { name } }`, map[string]any{"name": 1},
			"repository name must be a string literal or a string variable"},
		{"variable list", `query($name: String!) { repository(owner: "o", name: $name) { name } }`, map[string]any{"name": []string{"r"}},
			"repository name must be a string literal or a string variable"},
		{"variable null", `query($name: String) { repository(owner: "o", name: $name) { name } }`, map[string]any{"name": nil},
			"repository name must be a string literal or a string variable"},
		{"variables not an object", `query($name: String!) { repository(owner: "o", name: $name) { name } }`, []string{"r"},
			"repository name must be a string literal or a string variable"},
		{"int literal", `{ repository(owner: 1, name: "r") { name } }`, nil, "repository owner must be a string literal or a string variable"},
		{"enum literal", `{ repository(owner: o, name: "r") { name } }`, nil, "repository owner must be a string literal or a string variable"},
		{"null literal", `{ repository(owner: null, name: "r") { name } }`, nil, "repository owner must be a string literal or a string variable"},
		{"block string", `{ repository(owner: """o""", name: "r") { name } }`, nil, "repository owner must be a string literal or a string variable"},
		{"no name", `{ repository(owner: "o") { name } }`, nil, "repository needs owner and name"},
		{"no arguments", `{ repository { name } }`, nil, "repository needs owner and name"},
		{"follow renames", `{ repository(owner: "o", name: "r", followRenames: false) { name } }`, nil, "repository takes owner and name only, each once"},
		{"owner twice", `{ repository(owner: "o", owner: "p", name: "r") { name } }`, nil, "repository takes owner and name only, each once"},
		{"dot in owner", `{ repository(owner: "secret.", name: "r") { name } }`, nil, "bad owner or repo name"},
		{"repo dot git", `{ repository(owner: "o", name: "r.git") { name } }`, nil, "bad owner or repo name"},
		{"repo dot wiki", `{ repository(owner: "o", name: "r.WIKI") { name } }`, nil, "bad owner or repo name"},
		{"repo dots", `{ repository(owner: "o", name: "..r") { name } }`, nil, "bad owner or repo name"},
		{"repo slash", `{ repository(owner: "o", name: "r/x") { name } }`, nil, "bad owner or repo name"},
		{"repo empty", `{ repository(owner: "o", name: "") { name } }`, nil, "bad owner or repo name"},
		{"repo escaped slash", `{ repository(owner: "o", name: "r\u002Fx") { name } }`, nil, "bad owner or repo name"},
		{"viewer argument", `{ viewer(x: 1) { login } }`, nil, "viewer takes no arguments"},
		{"typename selection", `{ __typename { x } }`, nil, "__typename takes no arguments and no selection"},

		// Enabled later with the node lookup and the search check.
		{"node", `{ node(id: "I_1") { id } }`, nil, "root field node is not allowed"},
		{"nodes", `{ nodes(ids: ["I_1"]) { id } }`, nil, "root field nodes is not allowed"},
		{"search", `{ search(query: "repo:o/r", type: ISSUE, first: 1) { issueCount } }`, nil, "root field search is not allowed"},

		{"organization", `{ organization(login: "o") { name } }`, nil, "root field organization is not allowed"},
		{"user", `{ user(login: "u") { login } }`, nil, "root field user is not allowed"},
		{"repositoryOwner", `{ repositoryOwner(login: "o") { login } }`, nil, "root field repositoryOwner is not allowed"},
		{"relay", `{ relay { viewer { login } } }`, nil, "root field relay is not allowed"},
		{"resource", `{ resource(url: "https://github.com/o/r") { url } }`, nil, "root field resource is not allowed"},
		{"schema", `{ __schema { types { name } } }`, nil, "root field __schema is not allowed"},
		{"unknown after allowed", `{ viewer { login } rateLimit { remaining } }`, nil, "root field rateLimit is not allowed"},
		{"unknown in second query", `query A { viewer { login } } query B { user(login: "u") { login } }`, nil, "root field user is not allowed"},
		{"unknown in root fragment", `{ ...F } fragment F on Query { user(login: "u") { login } }`, nil, "root field user is not allowed"},
		{"root fragment on other type", `{ ...F } fragment F on User { login }`, nil, "fragment on User is not allowed at the root"},
		{"root inline on other type", `{ ... on Mutation { viewer { login } } }`, nil, "fragment on Mutation is not allowed at the root"},
	})
}

func TestTypeRoot(t *testing.T) {
	runGQL(t, cfgRead, []gqlCase{
		{"gh search type", `query { SearchType: __type(name: "SearchType") { enumValues(includeDeprecated: true) { name } } }`, nil, ""},
		{"fields", `{ __type(name: "PullRequest") { name fields(includeDeprecated: false) { name } } }`, nil, ""},
		{"no includeDeprecated", `{ __type(name: "X") { fields { name } enumValues { name } } }`, nil, ""},
		{"includeDeprecated variable", `query($d: Boolean) { __type(name: "X") { fields(includeDeprecated: $d) { name } } }`, map[string]any{"d": true}, ""},
		{"typename", `{ __type(name: "X") { __typename fields { __typename name } } }`, nil, ""},

		{"name variable", `query($n: String!) { __type(name: $n) { name } }`, map[string]any{"n": "X"}, "__type takes only name, as a string literal"},
		{"name number", `{ __type(name: 1) { name } }`, nil, "__type takes only name, as a string literal"},
		{"no name", `{ __type { name } }`, nil, "__type takes only name, as a string literal"},
		{"extra argument", `{ __type(name: "X", x: 1) { name } }`, nil, "__type takes only name, as a string literal"},
		{"description", `{ __type(name: "X") { description } }`, nil, "field __Type.description is not allowed"},
		{"kind", `{ __type(name: "X") { name kind } }`, nil, "field __Type.kind is not allowed"},
		{"enumValues description", `{ __type(name: "X") { enumValues { name description } } }`, nil, "field __EnumValue.description is not allowed"},
		{"fields type", `{ __type(name: "X") { fields { name type { name } } } }`, nil, "field __Field.type is not allowed"},
		{"fields args", `{ __type(name: "X") { fields { args { name } } } }`, nil, "field __Field.args is not allowed"},
		{"other argument", `{ __type(name: "X") { fields(first: 1) { name } } }`, nil, "argument first of __Type.fields is not allowed"},
		{"two arguments", `{ __type(name: "X") { fields(includeDeprecated: true, x: 1) { name } } }`, nil, "argument x of __Type.fields is not allowed"},
		{"argument on name", `{ __type(name: "X") { name(includeDeprecated: true) } }`, nil, "argument includeDeprecated of __Type.name is not allowed"},
		{"argument below", `{ __type(name: "X") { enumValues { name(includeDeprecated: true) } } }`, nil, "argument includeDeprecated of __EnumValue.name is not allowed"},
		{"name selection", `{ __type(name: "X") { name { x } } }`, nil, "fields under __Type.name are not allowed"},
		{"typename below", `{ viewer { __type(name: "X") { name } } }`, nil, "field User.__type is not allowed"},
	})
}

func TestQueryFields(t *testing.T) {
	runGQL(t, cfgRead, []gqlCase{
		{"typename anywhere", `{ viewer { __typename login } repository(owner: "o", name: "r") { __typename } }`, nil, ""},
		{"include and skip", `query($a: Boolean!) { viewer @include(if: $a) { login @skip(if: true) ...F @include(if: true) ... on User @skip(if: false) { login } } } fragment F on User { login }`, map[string]any{"a": true}, ""},

		{"field arguments", `{ repository(owner: "o", name: "r") { name(x: 1) } }`, nil, "argument x of Repository.name is not allowed"},
		{"unknown field", `{ viewer { email } }`, nil, "field User.email is not allowed"},
		{"forks", `{ repository(owner: "o", name: "r") { forks(first: 1) { nodes { name } } } }`, nil, "field Repository.forks is not allowed"},
		{"known field at the wrong place", `{ viewer { nameWithOwner } }`, nil, "field User.nameWithOwner is not allowed"},
		{"viewer field under repository", `{ repository(owner: "o", name: "r") { login } }`, nil, "field Repository.login is not allowed"},
		{"viewer repositories", `{ viewer { login repositories(first: 1) { nodes { name } } } }`, nil, "field User.repositories is not allowed"},
		{"place not in table", `{ viewer { login { x } } }`, nil, "fields under User.login are not allowed"},
		{"alias does not hide the field", `{ viewer { login: email } }`, nil, "field User.email is not allowed"},
		{"typename argument", `{ viewer { __typename(x: 1) } }`, nil, "__typename takes no arguments and no selection"},
		{"other directive", `{ viewer { login @deprecated } }`, nil, "directive @deprecated is not allowed"},
		{"directive on spread", `{ viewer { ...F @x } } fragment F on User { login }`, nil, "directive @x is not allowed"},
		{"directive on operation", `query @x { viewer { login } }`, nil, "directives are not allowed on an operation"},
		{"directive on fragment", `{ viewer { ...F } } fragment F on User @x { login }`, nil, "directives are not allowed on a fragment definition"},
		{"directive on root field", `{ viewer @x { login } }`, nil, "directive @x is not allowed"},
		{"directive on inline fragment", `{ viewer { ... on User @x { login } } }`, nil, "directive @x is not allowed"},
		{"include on operation", `query @include(if: true) { viewer { login } }`, nil, "directives are not allowed on an operation"},
		{"skip on fragment", `{ viewer { ...F } } fragment F on User @skip(if: false) { login }`, nil, "directives are not allowed on a fragment definition"},
		{"directive on variable", `query($a: Boolean @x) { viewer @include(if: $a) { login } }`, map[string]any{"a": true}, "directives are not allowed on a variable definition"},
		{"include on variable", `query($a: Boolean @include(if: true)) { viewer @include(if: $a) { login } }`, map[string]any{"a": true}, "directives are not allowed on a variable definition"},
	})
}

// TestFieldArguments checks that a field below the root takes only the
// arguments its row lists, whatever their values.
func TestFieldArguments(t *testing.T) {
	tbl := newTable([]placeRow{
		{"repository", "Repository", "", "issue name", "issue:number"},
		{"repository.issue", "Issue", "", "title", ""},
	})
	repo := func(sel string) string { return `{ repository(owner: "o", name: "r") { ` + sel + ` } }` }
	tests := []struct{ name, query, why string }{
		{"listed", repo("issue(number: 1) { title }"), ""},
		{"listed variable", `query($n: Int!) { repository(owner: "o", name: "r") { issue(number: $n) { title } } }`, ""},
		{"listed aliased", repo("i: issue(number: 1) { title }"), ""},
		{"no arguments", repo("issue { title } name"), ""},
		{"unlisted", repo("issue(number: 1, owner: \"x\") { title }"), "argument owner of Repository.issue is not allowed"},
		{"unlisted aliased", repo("number: issue(owner: \"x\") { title }"), "argument owner of Repository.issue is not allowed"},
		{"unlisted variable", `query($o: String!) { repository(owner: "o", name: "r") { issue(owner: $o) { title } } }`, "argument owner of Repository.issue is not allowed"},
		{"no args list", repo("name(number: 1)"), "argument number of Repository.name is not allowed"},
		{"no args list below", repo("issue(number: 1) { title(number: 1) }"), "argument number of Issue.title is not allowed"},
		{"in a fragment", repo("...F") + ` fragment F on Repository { issue(owner: "x") { title } }`, "argument owner of Repository.issue is not allowed"},
		{"in an inline fragment", repo(`... on Repository { issue(owner: "x") { title } }`), "argument owner of Repository.issue is not allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if why := checkWith(t, tbl, tt.query); why != tt.why {
				t.Errorf("got %q, want %q", why, tt.why)
			}
		})
	}
}

func TestQueryFragments(t *testing.T) {
	runGQL(t, cfgRead, []gqlCase{
		{"named fragment", `{ viewer { ...U } } fragment U on User { login }`, nil, ""},
		{"used twice", `{ a: viewer { ...U } b: viewer { ...U } } fragment U on User { login }`, nil, ""},
		{"nested fragments", `{ viewer { ...A } } fragment A on User { ...B } fragment B on User { login }`, nil, ""},
		{"inline fragment", `{ viewer { ... on User { login } } }`, nil, ""},
		{"fragment in second query", `query A { viewer { login } } query B { viewer { ...U } } fragment U on User { login }`, nil, ""},

		{"spreads itself", `{ viewer { ...A } } fragment A on User { login ...A }`, nil, "fragment A spreads itself"},
		{"spreads itself through others", `{ viewer { ...A } } fragment A on User { ...B } fragment B on User { ... on User { ...A } }`, nil, "fragment A spreads itself"},
		{"cycle not reached", `{ viewer { login } } fragment A on User { ...B } fragment B on User { ...A }`, nil, "fragment A spreads itself"},
		{"undefined", `{ viewer { ...A } }`, nil, "fragment A is not defined"},
		{"undefined in fragment", `{ viewer { ...A } } fragment A on User { ...B }`, nil, "fragment B is not defined"},
		{"unused", `{ viewer { login } } fragment A on User { login }`, nil, "fragment A is never used"},
		{"used only by unused", `{ viewer { ...B } } fragment A on User { ...B } fragment B on User { login }`, nil, "fragment A is never used"},
		{"defined twice", `{ viewer { ...A } } fragment A on User { login } fragment A on User { login }`, nil, "fragment A is defined twice"},
		{"unknown type condition", `{ viewer { ...A } } fragment A on Organization { login }`, nil, "fragment on Organization is not allowed at viewer"},
		{"inline unknown type condition", `{ viewer { ... on Bot { login } } }`, nil, "fragment on Bot is not allowed at viewer"},
		{"unknown field in fragment", `{ viewer { ...A } } fragment A on User { email }`, nil, "field User.email is not allowed"},
		{"fragment at the wrong place", `{ viewer { ...A } repository(owner: "o", name: "r") { ...A } } fragment A on User { login }`, nil, "fragment on User is not allowed at repository"},
	})
}

// TestFragmentEveryUse checks that a fragment passing at one place says
// nothing about another place of the same type.
func TestFragmentEveryUse(t *testing.T) {
	tbl := newTable([]placeRow{
		{"viewer", "User", "", "login email", ""},
		{"repository", "Repository", "", "owner", ""},
		{"repository.owner", "User", "Organization", "login", ""},
	})
	if why := checkWith(t, tbl, `{ viewer { ...U } repository(owner: "o", name: "r") { owner { ... on Organization { login } } } } fragment U on User { login email }`); why != "" {
		t.Errorf("one use: %s", why)
	}
	why := checkWith(t, tbl, `{ viewer { ...U } repository(owner: "o", name: "r") { owner { ...U } } } fragment U on User { login email }`)
	if why != "field User.email is not allowed" {
		t.Errorf("second use: %q", why)
	}
}

func TestQueryDepth(t *testing.T) {
	// viewer.a.a... with login at every level.
	var rows []placeRow
	path := "viewer"
	for range 40 {
		rows = append(rows, placeRow{path, "T", "", "a login", ""})
		path += ".a"
	}
	tbl := newTable(rows)
	nest := func(levels int, leaf string) string {
		return "{ viewer " + strings.Repeat("{ a ", levels) + "{ " + leaf + " }" + strings.Repeat(" }", levels) + " }"
	}
	// viewer, 23 times a and login are 25 levels.
	if why := checkWith(t, tbl, nest(23, "login")); why != "" {
		t.Errorf("25 deep: %s", why)
	}
	if why := checkWith(t, tbl, nest(24, "login")); why != "fields nest deeper than 25" {
		t.Errorf("26 deep: %q", why)
	}
	// __typename is a field and counts.
	if why := checkWith(t, tbl, nest(24, "__typename")); why != "fields nest deeper than 25" {
		t.Errorf("26 deep typename: %q", why)
	}
	// Fragments and inline fragments add no level.
	q := "{ viewer " + strings.Repeat("{ ... on T { a ", 23) + "{ ...L }" + strings.Repeat(" } }", 23) + " } fragment L on T { ... { login } }"
	if why := checkWith(t, tbl, q); why != "" {
		t.Errorf("25 deep with fragments: %s", why)
	}
	// A fragment that is shallow at one place is too deep at another.
	q = nest(22, "...F") + " fragment F on T { a { login } }"
	if why := checkWith(t, tbl, q); why != "" {
		t.Errorf("fragment at 25: %s", why)
	}
	q = "{ x: viewer { ...F } " + nest(23, "...F")[1:] + " fragment F on T { a { login } }"
	if why := checkWith(t, tbl, q); why != "fields nest deeper than 25" {
		t.Errorf("fragment at 26: %q", why)
	}
	// The limit holds for mutations too, counted from the root field.
	rows = nil
	path = "CreateIssuePayload"
	for range 40 {
		rows = append(rows, placeRow{path, "T", "", "a clientMutationId", ""})
		path += ".a"
	}
	tbl = newTable(rows)
	for levels, want := range map[int]string{23: "", 24: "fields nest deeper than 25"} {
		q := "mutation { createIssue(input: $input) " + strings.Repeat("{ a ", levels) + "{ clientMutationId }" + strings.Repeat(" }", levels) + " }"
		doc, err := parser.ParseQuery(&ast.Source{Input: q})
		if err != nil {
			t.Fatal(err)
		}
		if why := checkPayload(doc, doc.Operations[0].SelectionSet[0].(*ast.Field), tbl); why != want {
			t.Errorf("mutation %d levels: %q, want %q", levels, why, want)
		}
	}
}

func TestQueryFieldCount(t *testing.T) {
	logins := func(n int) string { return strings.Repeat("login ", n) }
	runGQL(t, cfgRead, []gqlCase{
		// viewer and 9999 logins are 10000 fields.
		{"at the limit", "{ viewer { " + logins(9999) + "} }", nil, ""},
		{"one over", "{ viewer { " + logins(10000) + "} }", nil, "more than 10000 fields"},
		// 10 G of 10 F of 100 logins, plus viewer.
		{"expanded at the limit", "{ viewer { " + strings.Repeat("...G ", 9) + strings.Repeat("...F ", 9) + logins(99) + "} } " +
			"fragment G on User { " + strings.Repeat("...F ", 10) + "} fragment F on User { " + logins(100) + "}", nil, ""},
		{"expanded one over", "{ viewer { " + strings.Repeat("...G ", 10) + "} } " +
			"fragment G on User { " + strings.Repeat("...F ", 10) + "} fragment F on User { " + logins(100) + "}", nil, "more than 10000 fields"},
		{"over across roots", "{ a: viewer { " + logins(5000) + "} b: viewer { " + logins(5000) + "} }", nil, "more than 10000 fields"},
		{"over across queries", "query A { viewer { " + logins(5000) + "} } query B { viewer { " + logins(5000) + "} }", nil, "more than 10000 fields"},
	})

	// The limit holds for a mutation payload too, counted with the root
	// field.
	for n, want := range map[int]string{9999: "", 10000: "more than 10000 fields"} {
		q := "mutation { createIssue(input: $input) { " + strings.Repeat("clientMutationId ", n) + "} }"
		doc, err := parser.ParseQuery(&ast.Source{Input: q})
		if err != nil {
			t.Fatal(err)
		}
		if why := checkPayload(doc, doc.Operations[0].SelectionSet[0].(*ast.Field), gqlTable); why != want {
			t.Errorf("mutation with %d payload fields: %q, want %q", n, why, want)
		}
	}

	// Fragments that each spread the next one twice expand to 2^60
	// fields. The check stops at the limit and does not walk them all.
	var b strings.Builder
	b.WriteString("{ viewer { ...F0 } }")
	for i := range 60 {
		fmt.Fprintf(&b, " fragment F%d on User { ...F%d ...F%d }", i, i+1, i+1)
	}
	b.WriteString(" fragment F60 on User { login }")
	runGQL(t, cfgRead, []gqlCase{{"exponential", b.String(), nil, "more than 10000 fields"}})
}

// TestQueryRepos covers several roots and repos in one document.
func TestQueryRepos(t *testing.T) {
	cfg := Config{HasSection: true, Rules: []Rule{
		{Match: "o/a", Permission: PermRead},
		{Match: "o/b", Permission: PermWrite},
		{Match: "p/*", Permission: PermRead},
	}}
	repo := func(alias, owner, name string) string {
		return alias + `: repository(owner: "` + owner + `", name: "` + name + `") { name } `
	}
	tests := []struct {
		name  string
		cfg   Config
		query string
		allow bool
		repo  string
		cfgN  int
		cfgs  []int
		want  string
	}{
		{"mixed rules", cfg, "{ " + repo("a", "o", "a") + repo("b", "o", "b") + "viewer { login } " + repo("c", "p", "x") + "}", true, "o/a", 1, []int{1, 2, 3}, ""},
		{"same repo twice", cfg, "{ " + repo("a", "o", "b") + repo("b", "O", "B") + "}", true, "o/b", 2, []int{2, 2}, ""},
		{"repo-less first", cfg, "{ viewer { login } " + repo("a", "p", "y") + "}", true, "p/y", 3, []int{3}, ""},
		{"only repo-less", cfg, "{ viewer { login } __typename }", true, "", 0, nil, ""},
		{"one repo without rule", cfg, "{ " + repo("a", "o", "a") + repo("b", "o", "c") + "}", false, "o/c", 0, nil,
			"POST /graphql, no github rule matches o/c"},
		{"first failure decides", cfg, "{ " + repo("a", "o", "a") + repo("b", "x", "y") + repo("c", "z", "w") + "}", false, "x/y", 0, nil,
			"POST /graphql, no github rule matches x/y"},
		{"failure in second query", cfg, "query A { " + repo("a", "o", "a") + "} query B { " + repo("b", "x", "y") + "}", false, "x/y", 0, nil,
			"POST /graphql, no github rule matches x/y"},
		{"failure in root fragment", cfg, "{ ...F } fragment F on Query { " + repo("b", "x", "y") + "}", false, "x/y", 0, nil,
			"POST /graphql, no github rule matches x/y"},
		{"no section", cfgNone, "{ " + repo("a", "o", "a") + "}", false, "o/a", 0, nil,
			"POST /graphql, no github section in the config"},
		{"no section repo-less first", cfgNone, "{ viewer { login } " + repo("a", "o", "a") + "}", false, "", 0, nil,
			"POST /graphql, no github section in the config"},
		{"empty list", cfgEmpty, "{ " + repo("a", "o", "a") + "}", false, "o/a", 0, nil,
			"POST /graphql, no github rule matches o/a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(mutReq(t, tt.query, nil), tt.cfg)
			if d.Allow != tt.allow || d.Rule != "graphql-query" || d.Pending != Done || d.Repo != tt.repo ||
				d.Cfg != tt.cfgN || !reflect.DeepEqual(d.Cfgs, tt.cfgs) {
				t.Fatalf("got %+v", d)
			}
			if tt.want != "" && d.Reason != "stillsuit: denied by GitHub proxy: "+tt.want {
				t.Errorf("reason %q", d.Reason)
			}
		})
	}
}

// TestMutationPayload checks the selection of a mutation against the
// field allowlist, starting at the payload type.
func TestMutationPayload(t *testing.T) {
	comment := func(sel string) string {
		return "mutation($input: AddCommentInput!) { addComment(input: $input) " + sel + " }"
	}
	in := input("subjectId", "I_1")
	allowed := []string{
		comment("{ commentEdge { node { url } } }"),
		comment("{ clientMutationId __typename commentEdge { __typename node { ... on IssueComment { url } } } }"),
	}
	for _, q := range allowed {
		if d := Decide(mutReq(t, q, in), cfgWrite); d.Pending != NeedLookup {
			t.Errorf("%s: got %+v", q, d)
		}
	}
	cin := input("repositoryId", "R_1")
	if d := Decide(mutReq(t, createIssue, cin), cfgWrite); d.Pending != NeedLookup {
		t.Errorf("createIssue: got %+v", d)
	}
	tests := []struct {
		name, query string
		vars        any
		why         string
	}{
		{"subject", comment("{ subject { id } }"), in, "field AddCommentPayload.subject is not allowed"},
		{"subject body", comment("{ subject { ... on Issue { body } } }"), in, "field AddCommentPayload.subject is not allowed"},
		{"subject aliased", comment("{ x: subject { id } }"), in, "field AddCommentPayload.subject is not allowed"},
		{"timeline edge", comment("{ timelineEdge { node { __typename } } }"), in, "field AddCommentPayload.timelineEdge is not allowed"},
		{"comment body", comment("{ commentEdge { node { body } } }"), in, "field IssueComment.body is not allowed"},
		{"comment repository", comment("{ commentEdge { node { repository { name } } } }"), in, "field IssueComment.repository is not allowed"},
		{"unknown payload field", `mutation($input: X!) { createIssue(input: $input) { foo } }`, cin, "field CreateIssuePayload.foo is not allowed"},
		{"issue title", `mutation($input: X!) { createIssue(input: $input) { issue { title } } }`, cin, "field Issue.title is not allowed"},
		{"issue repository", `mutation($input: X!) { createIssue(input: $input) { issue { repository { name } } } }`, cin, "field Issue.repository is not allowed"},
		{"leaf with selection", `mutation($input: X!) { createIssue(input: $input) { clientMutationId { x } } }`, cin, "fields under CreateIssuePayload.clientMutationId are not allowed"},
		{"wrong type condition", `mutation($input: X!) { createIssue(input: $input) { issue { ... on PullRequest { url } } } }`, cin, "fragment on PullRequest is not allowed at CreateIssuePayload.issue"},
		{"other directive", `mutation($input: X!) { createIssue(input: $input) { issue @x { url } } }`, cin, "directive @x is not allowed"},
		{"payload argument", `mutation($input: X!) { createIssue(input: $input) { issue(x: 1) { url } } }`, cin, "argument x of CreateIssuePayload.issue is not allowed"},
		{"query field in payload", `mutation($input: X!) { closeIssue(input: $input) { issue { url } } }`, input("issueId", "I_1"), "field CloseIssuePayload.issue is not allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(mutReq(t, tt.query, tt.vars), cfgWrite)
			if d.Allow || d.Pending != Done || d.Rule != "graphql" || d.Lookup != nil {
				t.Fatalf("got %+v", d)
			}
			if want := noRuleGraphQL + tt.why; d.Reason != want {
				t.Errorf("reason %q, want %q", d.Reason, want)
			}
		})
	}
}

// pickers are fields that pick a repo or a node by an argument. No row
// may let them take one.
var pickers = []string{"repository", "repositoryOwner", "organization", "user", "node", "nodes", "search", "resource"}

// TestGraphQLTable checks that the table hangs together: every place
// below a root is reached from its parent, every mutation has a payload
// row and no field that picks a repo or a node takes an argument.
func TestGraphQLTable(t *testing.T) {
	for path, p := range gqlTable {
		if p.typ == "" || len(p.fields) == 0 {
			t.Errorf("%s: no type or no fields", path)
		}
		for _, f := range pickers {
			if len(p.args[f]) > 0 {
				t.Errorf("%s: %s takes arguments", path, f)
			}
		}
		i := strings.LastIndex(path, ".")
		if i < 0 {
			continue
		}
		parent := gqlTable[path[:i]]
		if parent == nil || !parent.fields[path[i+1:]] {
			t.Errorf("%s: parent does not allow %s", path, path[i+1:])
		}
	}
	for name := range mutations {
		if p := gqlTable[payloadType(name)]; p == nil || p.typ != payloadType(name) {
			t.Errorf("%s: no payload row", name)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("duplicate place did not panic")
		}
	}()
	newTable([]placeRow{{"viewer", "User", "", "login", ""}, {"viewer", "User", "", "login", ""}})
}

func TestGraphQLTableBadArgs(t *testing.T) {
	for _, args := range []string{"name", "name:", ":x", "url:x"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%q did not panic", args)
				}
			}()
			newTable([]placeRow{{"viewer", "User", "", "login name", args}})
		}()
	}
}
