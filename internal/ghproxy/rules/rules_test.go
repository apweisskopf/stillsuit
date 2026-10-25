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

// rq builds a Request from the fields the read-only rules use.
func rq(method, host, path, query string, body []byte, ct []string) Request {
	return Request{Method: method, Host: host, Path: path, Query: query, Body: body, ContentType: ct}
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
		{"git info/refs upload", rq("GET", "github.com", "/o/r/info/refs", up, nil, nil), true, "git-upload-pack-refs"},
		{"git info/refs .git", rq("GET", "github.com", "/o/r.git/info/refs", up, nil, nil), true, "git-upload-pack-refs"},
		{"git info/refs host case and port", rq("GET", "GitHub.COM:443", "/o/r/info/refs", up, nil, nil), true, "git-upload-pack-refs"},
		{"git upload-pack post", rq("POST", "github.com", "/o/r.git/git-upload-pack", "", nil, nil), true, "git-upload-pack"},
		{"git upload-pack get", rq("GET", "github.com", "/o/r/git-upload-pack", "", nil, nil), false, "git-upload-pack"},
		{"git receive-pack refs", rq("GET", "github.com", "/o/r/info/refs", "service=git-receive-pack", nil, nil), false, "git-receive-pack"},
		{"git receive-pack post", rq("POST", "github.com", "/o/r/git-receive-pack", "", nil, nil), false, "git-receive-pack"},
		{"git no service", rq("GET", "github.com", "/o/r/info/refs", "", nil, nil), false, "git-info-refs"},
		{"git dup service", rq("GET", "github.com", "/o/r/info/refs", up+"&service=git-receive-pack", nil, nil), false, "git-info-refs"},
		{"git dup service same", rq("GET", "github.com", "/o/r/info/refs", up+"&"+up, nil, nil), false, "git-info-refs"},
		{"git extra param", rq("GET", "github.com", "/o/r/info/refs", up+"&x=1", nil, nil), false, "git-info-refs"},
		{"git bad query", rq("GET", "github.com", "/o/r/info/refs", "service=git-upload-pack;service=git-receive-pack", nil, nil), false, "git-info-refs"},
		{"git encoded service", rq("GET", "github.com", "/o/r/info/refs", "service=git-receive%2Dpack", nil, nil), false, "git-receive-pack"},
		{"git post info/refs", rq("POST", "github.com", "/o/r/info/refs", up, nil, nil), false, "git-info-refs"},
		{"git dotdot", rq("GET", "github.com", "/o/../x/r/info/refs", up, nil, nil), false, "git"},
		{"git dotdot repo", rq("GET", "github.com", "/o/../info/refs", up, nil, nil), false, "git"},
		{"git double slash", rq("GET", "github.com", "//o/r/info/refs", up, nil, nil), false, "git"},
		{"git double slash mid", rq("GET", "github.com", "/o//r/info/refs", up, nil, nil), false, "git"},
		{"git encoded slash", rq("GET", "github.com", "/o%2Fr/info/refs", up, nil, nil), false, "git"},
		{"git encoded dot", rq("GET", "github.com", "/o/%2e%2e/info/refs", up, nil, nil), false, "git"},
		{"git encoded letter", rq("POST", "github.com", "/o/r/git-upload-%70ack", "", nil, nil), false, "git"},
		{"git trailing slash", rq("POST", "github.com", "/o/r/git-upload-pack/", "", nil, nil), false, "git"},
		{"git extra segment", rq("POST", "github.com", "/o/r/x/git-upload-pack", "", nil, nil), false, "git"},
		{"git backslash", rq("POST", "github.com", "/o\\r/git-upload-pack", "", nil, nil), false, "git"},
		{"git newline", rq("POST", "github.com", "/o/r\n/git-upload-pack", "", nil, nil), false, "git"},
		{"git empty repo", rq("POST", "github.com", "/o/.git/git-upload-pack", "", nil, nil), false, "git"},
		{"git other path", rq("GET", "github.com", "/o/r", "", nil, nil), false, "git"},
		{"git root", rq("GET", "github.com", "/", "", nil, nil), false, "git"},
		{"git empty path", rq("GET", "github.com", "", "", nil, nil), false, "git"},
		{"git lfs", rq("POST", "github.com", "/o/r.git/info/lfs/objects/batch", "", nil, nil), false, "git"},

		// hosts
		{"other host", rq("GET", "example.com", "/o/r/info/refs", up, nil, nil), false, "host"},
		{"subdomain", rq("GET", "evil.github.com", "/o/r/info/refs", up, nil, nil), false, "host"},
		{"suffix host", rq("GET", "github.com.evil.com", "/o/r/info/refs", up, nil, nil), false, "host"},
		{"prefix host", rq("GET", "xgithub.com", "/o/r/info/refs", up, nil, nil), false, "host"},
		{"trailing dot host", rq("GET", "github.com.", "/o/r/info/refs", up, nil, nil), false, "host"},
		{"empty host", rq("GET", "", "/o/r/info/refs", up, nil, nil), false, "host"},
		{"bad port", rq("GET", "github.com:", "/o/r/info/refs", up, nil, nil), false, "host"},
		{"userinfo host", rq("GET", "x@github.com", "/o/r/info/refs", up, nil, nil), false, "host"},
		{"raw github host", rq("GET", "raw.githubusercontent.com", "/o/r/main/x", "", nil, nil), false, "host"},

		// REST
		{"rest get", rq("GET", "api.github.com", "/repos/o/r/pulls/1", "", nil, nil), true, "rest-read"},
		{"rest head", rq("HEAD", "api.github.com", "/repos/o/r", "", nil, nil), true, "rest-read"},
		{"rest get host case port", rq("GET", "API.GitHub.com:443", "/user", "", nil, nil), true, "rest-read"},
		{"rest get encoded space", rq("GET", "api.github.com", "/repos/o/r/contents/a%20b", "", nil, nil), true, "rest-read"},
		{"rest post", rq("POST", "api.github.com", "/repos/o/r/issues", "", nil, nil), false, "rest-read"},
		{"rest put", rq("PUT", "api.github.com", "/repos/o/r/pulls/1/merge", "", nil, nil), false, "rest-read"},
		{"rest patch", rq("PATCH", "api.github.com", "/repos/o/r", "", nil, nil), false, "rest-read"},
		{"rest delete", rq("DELETE", "api.github.com", "/repos/o/r", "", nil, nil), false, "rest-read"},
		{"rest lowercase method", rq("get", "api.github.com", "/user", "", nil, nil), false, "rest-read"},
		{"rest options", rq("OPTIONS", "api.github.com", "/user", "", nil, nil), false, "rest-read"},
		{"rest dotdot", rq("GET", "api.github.com", "/repos/../graphql", "", nil, nil), false, "rest"},
		{"rest double slash", rq("GET", "api.github.com", "//graphql", "", nil, nil), false, "rest"},
		{"rest encoded slash", rq("GET", "api.github.com", "/repos%2Fo", "", nil, nil), false, "rest"},
		{"rest encoded dot", rq("GET", "api.github.com", "/repos/%2E%2E/user", "", nil, nil), false, "rest"},

		// GraphQL
		{"graphql get", rq("GET", "api.github.com", "/graphql", "query=mutation{x}", nil, nil), false, "graphql"},
		{"graphql head", rq("HEAD", "api.github.com", "/graphql", "", nil, nil), false, "graphql"},
		{"graphql get slash", rq("GET", "api.github.com", "/graphql/", "", nil, nil), false, "rest"},
		{"graphql get upper", rq("GET", "api.github.com", "/GraphQL", "", nil, nil), false, "graphql"},
		{"graphql get encoded", rq("GET", "api.github.com", "/%67raphql", "", nil, nil), false, "graphql"},
		{"graphql post slash", rq("POST", "api.github.com", "/graphql/", "", gql(t, "{ viewer { login } }"), jsonCT), false, "rest"},
		{"graphql post upper", rq("POST", "api.github.com", "/GRAPHQL", "", gql(t, "{ viewer { login } }"), jsonCT), false, "graphql"},
		{"graphql post encoded", rq("POST", "api.github.com", "/%67raphql", "", gql(t, "{ viewer { login } }"), jsonCT), false, "graphql"},
		{"graphql put", rq("PUT", "api.github.com", "/graphql", "", gql(t, "{ viewer { login } }"), jsonCT), false, "graphql"},
		{"graphql on git host", rq("POST", "github.com", "/graphql", "", gql(t, "{ viewer { login } }"), nil), false, "git"},
		{"graphql gh pr view", rq("POST", "api.github.com", "/graphql", "", gql(t, ghPRView), jsonCT), true, "graphql-query"},
		{"graphql anonymous", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ viewer { login } }"), jsonCT), true, "graphql-query"},
		{"graphql named query", rq("POST", "api.github.com", "/graphql", "", gql(t, "query Q { viewer { login } }"), jsonCT), true, "graphql-query"},
		{"graphql two queries", rq("POST", "api.github.com", "/graphql", "", gql(t, "query A { viewer { login } } query B { viewer { id } }"), jsonCT), true, "graphql-query"},
		{"graphql with operationName", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"query A { viewer { login } }","operationName":"A","variables":{}}`), jsonCT), true, "graphql-query"},
		{"graphql null operationName", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ viewer { login } }","operationName":null,"variables":null}`), jsonCT), true, "graphql-query"},
		{"graphql url query param", rq("POST", "api.github.com", "/graphql", "query=mutation%7Bx%7D", gql(t, "{ viewer { login } }"), jsonCT), false, "graphql-query"},
		{"graphql url operationName param", rq("POST", "api.github.com", "/graphql", "operationName=M", gql(t, "{ viewer { login } }"), jsonCT), false, "graphql-query"},
		{"graphql url variables param", rq("POST", "api.github.com", "/graphql", "variables=%7B%7D", gql(t, "{ viewer { login } }"), jsonCT), false, "graphql-query"},
		{"graphql mutation", rq("POST", "api.github.com", "/graphql", "", gql(t, `mutation { addStar(input: {starrableId: "x"}) { clientMutationId } }`), jsonCT), false, "graphql-query"},
		{"graphql named mutation", rq("POST", "api.github.com", "/graphql", "", gql(t, `mutation M($i: ID!) { closeIssue(input: {issueId: $i}) { clientMutationId } }`), jsonCT), false, "graphql-query"},
		{"graphql subscription", rq("POST", "api.github.com", "/graphql", "", gql(t, "subscription { x }"), jsonCT), false, "graphql-query"},
		{"graphql query and mutation", rq("POST", "api.github.com", "/graphql", "", gql(t, `query A { viewer { login } } mutation B { addStar(input: {starrableId: "x"}) { clientMutationId } }`), jsonCT), false, "graphql-query"},
		{"graphql mutation then query", rq("POST", "api.github.com", "/graphql", "", gql(t, `mutation B { addStar(input: {starrableId: "x"}) { clientMutationId } } query A { viewer { login } }`), jsonCT), false, "graphql-query"},
		{"graphql fragments only", rq("POST", "api.github.com", "/graphql", "", gql(t, "fragment F on User { login }"), jsonCT), false, "graphql-query"},
		{"graphql garbage query", rq("POST", "api.github.com", "/graphql", "", gql(t, "this is not graphql {{{"), jsonCT), false, "graphql-query"},
		{"graphql unclosed", rq("POST", "api.github.com", "/graphql", "", gql(t, "query { viewer { login }"), jsonCT), false, "graphql-query"},
		{"graphql empty query", rq("POST", "api.github.com", "/graphql", "", gql(t, ""), jsonCT), false, "graphql-query"},
		{"graphql blank query", rq("POST", "api.github.com", "/graphql", "", gql(t, "  \n "), jsonCT), false, "graphql-query"},
		{"graphql comment only", rq("POST", "api.github.com", "/graphql", "", gql(t, "# query { a }"), jsonCT), false, "graphql-query"},
		{"graphql missing query", rq("POST", "api.github.com", "/graphql", "", []byte(`{"variables":{}}`), jsonCT), false, "graphql-query"},
		{"graphql null query", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":null}`), jsonCT), false, "graphql-query"},
		{"graphql number query", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":1}`), jsonCT), false, "graphql-query"},
		{"graphql nil body", rq("POST", "api.github.com", "/graphql", "", nil, nil), false, "graphql-query"},
		{"graphql empty body", rq("POST", "api.github.com", "/graphql", "", []byte{}, jsonCT), false, "graphql-query"},
		{"graphql not json", rq("POST", "api.github.com", "/graphql", "", []byte("query { viewer { login } }"), jsonCT), false, "graphql-query"},
		{"graphql batch array", rq("POST", "api.github.com", "/graphql", "", []byte(`[{"query":"{ viewer { login } }"}]`), jsonCT), false, "graphql-query"},
		{"graphql batch mutation array", rq("POST", "api.github.com", "/graphql", "", []byte(`[{"query":"{ a }"},{"query":"mutation { b }"}]`), jsonCT), false, "graphql-query"},
		{"graphql string body", rq("POST", "api.github.com", "/graphql", "", []byte(`"{ a }"`), jsonCT), false, "graphql-query"},
		{"graphql duplicate query", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","query":"mutation { b }"}`), jsonCT), false, "graphql-query"},
		{"graphql duplicate query reversed", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"mutation { b }","query":"{ a }"}`), jsonCT), false, "graphql-query"},
		{"graphql case-different key", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","Query":"mutation { b }"}`), jsonCT), false, "graphql-query"},
		{"graphql only wrong-case key", rq("POST", "api.github.com", "/graphql", "", []byte(`{"QUERY":"{ a }"}`), jsonCT), false, "graphql-query"},
		{"graphql unknown field", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","extensions":{}}`), jsonCT), false, "graphql-query"},
		{"graphql trailing data", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }"}{"query":"mutation { b }"}`), jsonCT), false, "graphql-query"},
		{"graphql trailing garbage", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }"} x`), jsonCT), false, "graphql-query"},
		{"graphql bad operationName", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","operationName":5}`), jsonCT), false, "graphql-query"},
		{"graphql too large", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","variables":"`+strings.Repeat("x", 2<<20)+`"}`), jsonCT), false, "graphql-query"},

		// GraphQL Content-Type
		{"graphql ct plain json", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/json"}), true, "graphql-query"},
		{"graphql ct case and spaces", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"Application/JSON ; Charset=UTF-8"}), true, "graphql-query"},
		{"graphql ct missing", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), nil), false, "graphql-query"},
		{"graphql ct empty", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{""}), false, "graphql-query"},
		{"graphql ct duplicate", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/json", "application/json"}), false, "graphql-query"},
		{"graphql ct list", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/json, application/x-www-form-urlencoded"}), false, "graphql-query"},
		{"graphql ct form", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ viewer { login } } #&query=mutation%7BaddStar%7D&x="}`), []string{"application/x-www-form-urlencoded"}), false, "graphql-query"},
		{"graphql ct multipart", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"multipart/form-data; boundary=x"}), false, "graphql-query"},
		{"graphql ct graphql", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/graphql"}), false, "graphql-query"},
		{"graphql ct text", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"text/plain"}), false, "graphql-query"},
		{"graphql ct other charset", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/json; charset=utf-16"}), false, "graphql-query"},
		{"graphql ct extra param", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a }"), []string{"application/json; boundary=x"}), false, "graphql-query"},

		// GraphQL path variants
		{"graphql json suffix", rq("GET", "api.github.com", "/graphql.json", "query=mutation%7Bx%7D", nil, nil), false, "graphql"},
		{"graphql json suffix post", rq("POST", "api.github.com", "/graphql.json", "", gql(t, "{ a }"), jsonCT), false, "graphql"},
		{"graphql semicolon", rq("GET", "api.github.com", "/graphql;x", "", nil, nil), false, "graphql"},
		{"graphql upper suffix", rq("GET", "api.github.com", "/GraphQL.json", "", nil, nil), false, "graphql"},
		{"graphql encoded suffix", rq("GET", "api.github.com", "/%67raphql.json", "", nil, nil), false, "graphql"},
		{"api prefix graphql", rq("GET", "api.github.com", "/api/graphql", "", nil, nil), false, "rest"},
		{"api prefix post graphql", rq("POST", "api.github.com", "/api/graphql", "", gql(t, "{ a }"), jsonCT), false, "rest"},
		{"api prefix upper", rq("GET", "api.github.com", "/API/v3/user", "", nil, nil), false, "rest"},
		{"api prefix encoded", rq("GET", "api.github.com", "/%61pi/graphql", "", nil, nil), false, "rest"},
		{"rest apps not api", rq("GET", "api.github.com", "/apps/x", "", nil, nil), true, "rest-read"},

		// more git
		{"git upload-pack post query", rq("POST", "github.com", "/o/r/git-upload-pack", "service=git-receive-pack", nil, nil), false, "git-upload-pack"},
		{"git upload-pack post any query", rq("POST", "github.com", "/o/r.git/git-upload-pack", "x", nil, nil), false, "git-upload-pack"},
		{"git dot repo", rq("GET", "github.com", "/o/.github/info/refs", up, nil, nil), true, "git-upload-pack-refs"},
		{"git dotdot repo name", rq("GET", "github.com", "/o/..git/info/refs", up, nil, nil), false, "git"},
		{"git dots owner", rq("GET", "github.com", "/.../r/info/refs", up, nil, nil), false, "git"},
		{"git dots repo", rq("GET", "github.com", "/o/.../info/refs", up, nil, nil), false, "git"},
		{"git dot owner", rq("GET", "github.com", "/.o/r/info/refs", up, nil, nil), false, "git"},
		{"git dotdot prefix repo", rq("GET", "github.com", "/o/..r/info/refs", up, nil, nil), false, "git"},
		{"git upper info/refs", rq("GET", "github.com", "/o/r/INFO/refs", up, nil, nil), false, "git"},
		{"git upper upload-pack", rq("POST", "github.com", "/o/r/Git-Upload-Pack", "", nil, nil), false, "git"},

		// parser and encoding edge cases
		{"graphql comment ended by cr", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a } # x\rmutation { b }"), jsonCT), false, "graphql-query"},
		{"graphql bom before mutation", rq("POST", "api.github.com", "/graphql", "", gql(t, "\ufeffmutation { b }"), jsonCT), false, "graphql-query"},
		{"graphql escaped key duplicate", rq("POST", "api.github.com", "/graphql", "", []byte(`{"query":"{ a }","\u0071uery":"mutation { b }"}`), jsonCT), false, "graphql-query"},
		// Not a valid document for GitHub, but every operation is a query.
		{"graphql shorthand and named", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a } query B { b }"), jsonCT), true, "graphql-query"},
		{"graphql shorthand and mutation", rq("POST", "api.github.com", "/graphql", "", gql(t, "{ a } mutation B { b }"), jsonCT), false, "graphql-query"},
		// %252f decodes to %2f, not to a slash. Allowed by design.
		{"rest double encoded slash", rq("GET", "api.github.com", "/repos/o%252fr", "", nil, nil), true, "rest-read"},

		// everything else
		{"api root post", rq("POST", "api.github.com", "/", "", nil, nil), false, "rest"},
		{"api empty path", rq("GET", "api.github.com", "", "", nil, nil), false, "rest"},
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
