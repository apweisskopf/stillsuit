package rules

import (
	"encoding/json"
	"strings"
	"testing"
)

// ghPRView is shaped like the query `gh pr view` sends (PullRequestByNumber
// style, written from memory of gh's source, not captured from a real run).
const ghPRView = `query PullRequestByNumber($owner: String!, $repo: String!, $pr_number: Int!) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $pr_number) {
      id
      number
      title
      state
      body
      url
      author { login }
      labels(first: 100) { nodes { name } }
      commits { totalCount }
      statusCheckRollup: commits(last: 1) {
        nodes { commit { statusCheckRollup { state } } }
      }
      ...prFields
    }
  }
}
fragment prFields on PullRequest { isDraft headRefName baseRefName }`

func gql(t *testing.T, query string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"query":     query,
		"variables": map[string]any{"owner": "o", "repo": "r", "pr_number": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// jsonCT is the Content-Type gh sends for GraphQL.
var jsonCT = []string{"application/json; charset=utf-8"}

func TestCheck(t *testing.T) {
	up := "service=git-upload-pack"
	tests := []struct {
		name  string
		req   Request
		allow bool
		rule  string
	}{
		// git
		{"git info/refs upload", Request{"GET", "github.com", "/o/r/info/refs", up, nil, nil}, true, "git-upload-pack-refs"},
		{"git info/refs .git", Request{"GET", "github.com", "/o/r.git/info/refs", up, nil, nil}, true, "git-upload-pack-refs"},
		{"git info/refs host case and port", Request{"GET", "GitHub.COM:443", "/o/r/info/refs", up, nil, nil}, true, "git-upload-pack-refs"},
		{"git upload-pack post", Request{"POST", "github.com", "/o/r.git/git-upload-pack", "", nil, nil}, true, "git-upload-pack"},
		{"git upload-pack get", Request{"GET", "github.com", "/o/r/git-upload-pack", "", nil, nil}, false, "git-upload-pack"},
		{"git receive-pack refs", Request{"GET", "github.com", "/o/r/info/refs", "service=git-receive-pack", nil, nil}, false, "git-receive-pack"},
		{"git receive-pack post", Request{"POST", "github.com", "/o/r/git-receive-pack", "", nil, nil}, false, "git-receive-pack"},
		{"git no service", Request{"GET", "github.com", "/o/r/info/refs", "", nil, nil}, false, "git-info-refs"},
		{"git dup service", Request{"GET", "github.com", "/o/r/info/refs", up + "&service=git-receive-pack", nil, nil}, false, "git-info-refs"},
		{"git dup service same", Request{"GET", "github.com", "/o/r/info/refs", up + "&" + up, nil, nil}, false, "git-info-refs"},
		{"git extra param", Request{"GET", "github.com", "/o/r/info/refs", up + "&x=1", nil, nil}, false, "git-info-refs"},
		{"git bad query", Request{"GET", "github.com", "/o/r/info/refs", "service=git-upload-pack;service=git-receive-pack", nil, nil}, false, "git-info-refs"},
		{"git encoded service", Request{"GET", "github.com", "/o/r/info/refs", "service=git-receive%2Dpack", nil, nil}, false, "git-receive-pack"},
		{"git post info/refs", Request{"POST", "github.com", "/o/r/info/refs", up, nil, nil}, false, "git-info-refs"},
		{"git dotdot", Request{"GET", "github.com", "/o/../x/r/info/refs", up, nil, nil}, false, "git"},
		{"git dotdot repo", Request{"GET", "github.com", "/o/../info/refs", up, nil, nil}, false, "git"},
		{"git double slash", Request{"GET", "github.com", "//o/r/info/refs", up, nil, nil}, false, "git"},
		{"git double slash mid", Request{"GET", "github.com", "/o//r/info/refs", up, nil, nil}, false, "git"},
		{"git encoded slash", Request{"GET", "github.com", "/o%2Fr/info/refs", up, nil, nil}, false, "git"},
		{"git encoded dot", Request{"GET", "github.com", "/o/%2e%2e/info/refs", up, nil, nil}, false, "git"},
		{"git encoded letter", Request{"POST", "github.com", "/o/r/git-upload-%70ack", "", nil, nil}, false, "git"},
		{"git trailing slash", Request{"POST", "github.com", "/o/r/git-upload-pack/", "", nil, nil}, false, "git"},
		{"git extra segment", Request{"POST", "github.com", "/o/r/x/git-upload-pack", "", nil, nil}, false, "git"},
		{"git backslash", Request{"POST", "github.com", "/o\\r/git-upload-pack", "", nil, nil}, false, "git"},
		{"git newline", Request{"POST", "github.com", "/o/r\n/git-upload-pack", "", nil, nil}, false, "git"},
		{"git empty repo", Request{"POST", "github.com", "/o/.git/git-upload-pack", "", nil, nil}, false, "git"},
		{"git other path", Request{"GET", "github.com", "/o/r", "", nil, nil}, false, "git"},
		{"git root", Request{"GET", "github.com", "/", "", nil, nil}, false, "git"},
		{"git empty path", Request{"GET", "github.com", "", "", nil, nil}, false, "git"},
		{"git lfs", Request{"POST", "github.com", "/o/r.git/info/lfs/objects/batch", "", nil, nil}, false, "git"},

		// hosts
		{"other host", Request{"GET", "example.com", "/o/r/info/refs", up, nil, nil}, false, "host"},
		{"subdomain", Request{"GET", "evil.github.com", "/o/r/info/refs", up, nil, nil}, false, "host"},
		{"suffix host", Request{"GET", "github.com.evil.com", "/o/r/info/refs", up, nil, nil}, false, "host"},
		{"prefix host", Request{"GET", "xgithub.com", "/o/r/info/refs", up, nil, nil}, false, "host"},
		{"trailing dot host", Request{"GET", "github.com.", "/o/r/info/refs", up, nil, nil}, false, "host"},
		{"empty host", Request{"GET", "", "/o/r/info/refs", up, nil, nil}, false, "host"},
		{"bad port", Request{"GET", "github.com:", "/o/r/info/refs", up, nil, nil}, false, "host"},
		{"userinfo host", Request{"GET", "x@github.com", "/o/r/info/refs", up, nil, nil}, false, "host"},
		{"raw github host", Request{"GET", "raw.githubusercontent.com", "/o/r/main/x", "", nil, nil}, false, "host"},

		// REST
		{"rest get", Request{"GET", "api.github.com", "/repos/o/r/pulls/1", "", nil, nil}, true, "rest-read"},
		{"rest head", Request{"HEAD", "api.github.com", "/repos/o/r", "", nil, nil}, true, "rest-read"},
		{"rest get host case port", Request{"GET", "API.GitHub.com:443", "/user", "", nil, nil}, true, "rest-read"},
		{"rest get encoded space", Request{"GET", "api.github.com", "/repos/o/r/contents/a%20b", "", nil, nil}, true, "rest-read"},
		{"rest post", Request{"POST", "api.github.com", "/repos/o/r/issues", "", nil, nil}, false, "rest-read"},
		{"rest put", Request{"PUT", "api.github.com", "/repos/o/r/pulls/1/merge", "", nil, nil}, false, "rest-read"},
		{"rest patch", Request{"PATCH", "api.github.com", "/repos/o/r", "", nil, nil}, false, "rest-read"},
		{"rest delete", Request{"DELETE", "api.github.com", "/repos/o/r", "", nil, nil}, false, "rest-read"},
		{"rest lowercase method", Request{"get", "api.github.com", "/user", "", nil, nil}, false, "rest-read"},
		{"rest options", Request{"OPTIONS", "api.github.com", "/user", "", nil, nil}, false, "rest-read"},
		{"rest dotdot", Request{"GET", "api.github.com", "/repos/../graphql", "", nil, nil}, false, "rest"},
		{"rest double slash", Request{"GET", "api.github.com", "//graphql", "", nil, nil}, false, "rest"},
		{"rest encoded slash", Request{"GET", "api.github.com", "/repos%2Fo", "", nil, nil}, false, "rest"},
		{"rest encoded dot", Request{"GET", "api.github.com", "/repos/%2E%2E/user", "", nil, nil}, false, "rest"},

		// GraphQL
		{"graphql get", Request{"GET", "api.github.com", "/graphql", "query=mutation{x}", nil, nil}, false, "graphql"},
		{"graphql head", Request{"HEAD", "api.github.com", "/graphql", "", nil, nil}, false, "graphql"},
		{"graphql get slash", Request{"GET", "api.github.com", "/graphql/", "", nil, nil}, false, "rest"},
		{"graphql get upper", Request{"GET", "api.github.com", "/GraphQL", "", nil, nil}, false, "graphql"},
		{"graphql get encoded", Request{"GET", "api.github.com", "/%67raphql", "", nil, nil}, false, "graphql"},
		{"graphql post slash", Request{"POST", "api.github.com", "/graphql/", "", gql(t, "{ viewer { login } }"), jsonCT}, false, "rest"},
		{"graphql post upper", Request{"POST", "api.github.com", "/GRAPHQL", "", gql(t, "{ viewer { login } }"), jsonCT}, false, "graphql"},
		{"graphql post encoded", Request{"POST", "api.github.com", "/%67raphql", "", gql(t, "{ viewer { login } }"), jsonCT}, false, "graphql"},
		{"graphql put", Request{"PUT", "api.github.com", "/graphql", "", gql(t, "{ viewer { login } }"), jsonCT}, false, "graphql"},
		{"graphql on git host", Request{"POST", "github.com", "/graphql", "", gql(t, "{ viewer { login } }"), nil}, false, "git"},
		{"graphql gh pr view", Request{"POST", "api.github.com", "/graphql", "", gql(t, ghPRView), jsonCT}, true, "graphql-query"},
		{"graphql anonymous", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ viewer { login } }"), jsonCT}, true, "graphql-query"},
		{"graphql named query", Request{"POST", "api.github.com", "/graphql", "", gql(t, "query Q { viewer { login } }"), jsonCT}, true, "graphql-query"},
		{"graphql two queries", Request{"POST", "api.github.com", "/graphql", "", gql(t, "query A { viewer { login } } query B { viewer { id } }"), jsonCT}, true, "graphql-query"},
		{"graphql with operationName", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"query A { viewer { login } }","operationName":"A","variables":{}}`), jsonCT}, true, "graphql-query"},
		{"graphql null operationName", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ viewer { login } }","operationName":null,"variables":null}`), jsonCT}, true, "graphql-query"},
		{"graphql url query param", Request{"POST", "api.github.com", "/graphql", "query=mutation%7Bx%7D", gql(t, "{ viewer { login } }"), jsonCT}, false, "graphql-query"},
		{"graphql url operationName param", Request{"POST", "api.github.com", "/graphql", "operationName=M", gql(t, "{ viewer { login } }"), jsonCT}, false, "graphql-query"},
		{"graphql url variables param", Request{"POST", "api.github.com", "/graphql", "variables=%7B%7D", gql(t, "{ viewer { login } }"), jsonCT}, false, "graphql-query"},
		{"graphql mutation", Request{"POST", "api.github.com", "/graphql", "", gql(t, `mutation { addStar(input: {starrableId: "x"}) { clientMutationId } }`), jsonCT}, false, "graphql-query"},
		{"graphql named mutation", Request{"POST", "api.github.com", "/graphql", "", gql(t, `mutation M($i: ID!) { closeIssue(input: {issueId: $i}) { clientMutationId } }`), jsonCT}, false, "graphql-query"},
		{"graphql subscription", Request{"POST", "api.github.com", "/graphql", "", gql(t, "subscription { x }"), jsonCT}, false, "graphql-query"},
		{"graphql query and mutation", Request{"POST", "api.github.com", "/graphql", "", gql(t, `query A { viewer { login } } mutation B { addStar(input: {starrableId: "x"}) { clientMutationId } }`), jsonCT}, false, "graphql-query"},
		{"graphql mutation then query", Request{"POST", "api.github.com", "/graphql", "", gql(t, `mutation B { addStar(input: {starrableId: "x"}) { clientMutationId } } query A { viewer { login } }`), jsonCT}, false, "graphql-query"},
		{"graphql fragments only", Request{"POST", "api.github.com", "/graphql", "", gql(t, "fragment F on User { login }"), jsonCT}, false, "graphql-query"},
		{"graphql garbage query", Request{"POST", "api.github.com", "/graphql", "", gql(t, "this is not graphql {{{"), jsonCT}, false, "graphql-query"},
		{"graphql unclosed", Request{"POST", "api.github.com", "/graphql", "", gql(t, "query { viewer { login }"), jsonCT}, false, "graphql-query"},
		{"graphql empty query", Request{"POST", "api.github.com", "/graphql", "", gql(t, ""), jsonCT}, false, "graphql-query"},
		{"graphql blank query", Request{"POST", "api.github.com", "/graphql", "", gql(t, "  \n "), jsonCT}, false, "graphql-query"},
		{"graphql comment only", Request{"POST", "api.github.com", "/graphql", "", gql(t, "# query { a }"), jsonCT}, false, "graphql-query"},
		{"graphql missing query", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"variables":{}}`), jsonCT}, false, "graphql-query"},
		{"graphql null query", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":null}`), jsonCT}, false, "graphql-query"},
		{"graphql number query", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":1}`), jsonCT}, false, "graphql-query"},
		{"graphql nil body", Request{"POST", "api.github.com", "/graphql", "", nil, nil}, false, "graphql-query"},
		{"graphql empty body", Request{"POST", "api.github.com", "/graphql", "", []byte{}, jsonCT}, false, "graphql-query"},
		{"graphql not json", Request{"POST", "api.github.com", "/graphql", "", []byte("query { viewer { login } }"), jsonCT}, false, "graphql-query"},
		{"graphql batch array", Request{"POST", "api.github.com", "/graphql", "", []byte(`[{"query":"{ viewer { login } }"}]`), jsonCT}, false, "graphql-query"},
		{"graphql batch mutation array", Request{"POST", "api.github.com", "/graphql", "", []byte(`[{"query":"{ a }"},{"query":"mutation { b }"}]`), jsonCT}, false, "graphql-query"},
		{"graphql string body", Request{"POST", "api.github.com", "/graphql", "", []byte(`"{ a }"`), jsonCT}, false, "graphql-query"},
		{"graphql duplicate query", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","query":"mutation { b }"}`), jsonCT}, false, "graphql-query"},
		{"graphql duplicate query reversed", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"mutation { b }","query":"{ a }"}`), jsonCT}, false, "graphql-query"},
		{"graphql case-different key", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","Query":"mutation { b }"}`), jsonCT}, false, "graphql-query"},
		{"graphql only wrong-case key", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"QUERY":"{ a }"}`), jsonCT}, false, "graphql-query"},
		{"graphql unknown field", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","extensions":{}}`), jsonCT}, false, "graphql-query"},
		{"graphql trailing data", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }"}{"query":"mutation { b }"}`), jsonCT}, false, "graphql-query"},
		{"graphql trailing garbage", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }"} x`), jsonCT}, false, "graphql-query"},
		{"graphql bad operationName", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","operationName":5}`), jsonCT}, false, "graphql-query"},
		{"graphql too large", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","variables":"` + strings.Repeat("x", 2<<20) + `"}`), jsonCT}, false, "graphql-query"},

		// GraphQL Content-Type
		{"graphql ct plain json", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/json"}}, true, "graphql-query"},
		{"graphql ct case and spaces", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"Application/JSON ; Charset=UTF-8"}}, true, "graphql-query"},
		{"graphql ct missing", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), nil}, false, "graphql-query"},
		{"graphql ct empty", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{""}}, false, "graphql-query"},
		{"graphql ct duplicate", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/json", "application/json"}}, false, "graphql-query"},
		{"graphql ct list", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/json, application/x-www-form-urlencoded"}}, false, "graphql-query"},
		{"graphql ct form", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ viewer { login } } #&query=mutation%7BaddStar%7D&x="}`), []string{"application/x-www-form-urlencoded"}}, false, "graphql-query"},
		{"graphql ct multipart", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"multipart/form-data; boundary=x"}}, false, "graphql-query"},
		{"graphql ct graphql", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/graphql"}}, false, "graphql-query"},
		{"graphql ct text", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"text/plain"}}, false, "graphql-query"},
		{"graphql ct other charset", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/json; charset=utf-16"}}, false, "graphql-query"},
		{"graphql ct extra param", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/json; boundary=x"}}, false, "graphql-query"},

		// GraphQL path variants
		{"graphql json suffix", Request{"GET", "api.github.com", "/graphql.json", "query=mutation%7Bx%7D", nil, nil}, false, "graphql"},
		{"graphql json suffix post", Request{"POST", "api.github.com", "/graphql.json", "", gql(t, "{ a }"), jsonCT}, false, "graphql"},
		{"graphql semicolon", Request{"GET", "api.github.com", "/graphql;x", "", nil, nil}, false, "graphql"},
		{"graphql upper suffix", Request{"GET", "api.github.com", "/GraphQL.json", "", nil, nil}, false, "graphql"},
		{"graphql encoded suffix", Request{"GET", "api.github.com", "/%67raphql.json", "", nil, nil}, false, "graphql"},
		{"api prefix graphql", Request{"GET", "api.github.com", "/api/graphql", "", nil, nil}, false, "rest"},
		{"api prefix post graphql", Request{"POST", "api.github.com", "/api/graphql", "", gql(t, "{ a }"), jsonCT}, false, "rest"},
		{"api prefix upper", Request{"GET", "api.github.com", "/API/v3/user", "", nil, nil}, false, "rest"},
		{"api prefix encoded", Request{"GET", "api.github.com", "/%61pi/graphql", "", nil, nil}, false, "rest"},
		{"rest apps not api", Request{"GET", "api.github.com", "/apps/x", "", nil, nil}, true, "rest-read"},

		// more git
		{"git upload-pack post query", Request{"POST", "github.com", "/o/r/git-upload-pack", "service=git-receive-pack", nil, nil}, false, "git-upload-pack"},
		{"git upload-pack post any query", Request{"POST", "github.com", "/o/r.git/git-upload-pack", "x", nil, nil}, false, "git-upload-pack"},
		{"git dot repo", Request{"GET", "github.com", "/o/.github/info/refs", up, nil, nil}, true, "git-upload-pack-refs"},
		{"git dotdot repo name", Request{"GET", "github.com", "/o/..git/info/refs", up, nil, nil}, false, "git"},
		{"git dots owner", Request{"GET", "github.com", "/.../r/info/refs", up, nil, nil}, false, "git"},
		{"git dots repo", Request{"GET", "github.com", "/o/.../info/refs", up, nil, nil}, false, "git"},
		{"git dot owner", Request{"GET", "github.com", "/.o/r/info/refs", up, nil, nil}, false, "git"},
		{"git dotdot prefix repo", Request{"GET", "github.com", "/o/..r/info/refs", up, nil, nil}, false, "git"},
		{"git upper info/refs", Request{"GET", "github.com", "/o/r/INFO/refs", up, nil, nil}, false, "git"},
		{"git upper upload-pack", Request{"POST", "github.com", "/o/r/Git-Upload-Pack", "", nil, nil}, false, "git"},

		// parser and encoding edge cases
		{"graphql comment ended by cr", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a } # x\rmutation { b }"), jsonCT}, false, "graphql-query"},
		{"graphql bom before mutation", Request{"POST", "api.github.com", "/graphql", "", gql(t, "\ufeffmutation { b }"), jsonCT}, false, "graphql-query"},
		{"graphql escaped key duplicate", Request{"POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","\u0071uery":"mutation { b }"}`), jsonCT}, false, "graphql-query"},
		// Not a valid document for GitHub, but every operation is a query.
		{"graphql shorthand and named", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a } query B { b }"), jsonCT}, true, "graphql-query"},
		{"graphql shorthand and mutation", Request{"POST", "api.github.com", "/graphql", "", gql(t, "{ a } mutation B { b }"), jsonCT}, false, "graphql-query"},
		// %252f decodes to %2f, not to a slash. Allowed by design.
		{"rest double encoded slash", Request{"GET", "api.github.com", "/repos/o%252fr", "", nil, nil}, true, "rest-read"},

		// everything else
		{"api root post", Request{"POST", "api.github.com", "/", "", nil, nil}, false, "rest"},
		{"api empty path", Request{"GET", "api.github.com", "", "", nil, nil}, false, "rest"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Check(tt.req)
			if d.Allow != tt.allow {
				t.Fatalf("Allow = %v, want %v (rule %q, reason %q)", d.Allow, tt.allow, d.Rule, d.Reason)
			}
			if d.Rule != tt.rule {
				t.Errorf("Rule = %q, want %q", d.Rule, tt.rule)
			}
			if !d.Allow && !strings.HasPrefix(d.Reason, "stillsuit: denied by GitHub proxy, no rule allows") {
				t.Errorf("unexpected deny reason %q", d.Reason)
			}
		})
	}
}

func TestDenyMessage(t *testing.T) {
	d := Check(Request{Method: "POST", Host: "api.github.com", Path: "/repos/o/r/issues"})
	want := "stillsuit: denied by GitHub proxy, no rule allows POST /repos/o/r/issues (read-only MVP)"
	if d.Allow || d.Reason != want {
		t.Fatalf("got %+v, want reason %q", d, want)
	}
}

func TestDenyMessageSanitized(t *testing.T) {
	d := Check(Request{Method: "GET", Host: "evil\r\nx: y", Path: "/a\r\nb"})
	if d.Allow || strings.ContainsAny(d.Reason, "\r\n") {
		t.Fatalf("reason has control characters: %q", d.Reason)
	}
}

func TestSanitizeTruncates(t *testing.T) {
	got := sanitize(strings.Repeat("a", 199) + "\x00" + strings.Repeat("b", 50))
	if want := strings.Repeat("a", 199) + "?"; got != want {
		t.Errorf("sanitize = %q, want %q", got, want)
	}
}
