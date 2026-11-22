package ghproxy

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"stillsuit/internal/ghproxy/rules"
)

// nodesQ builds a GraphQL body with a nodes root for ids.
func nodesQ(ids ...string) string {
	b, _ := json.Marshal(map[string]any{
		"query":     "query($ids: [ID!]!) { nodes(ids: $ids) { id } }",
		"variables": map[string]any{"ids": ids},
	})
	return string(b)
}

func nodeQ(id string) string {
	b, _ := json.Marshal(map[string]any{
		"query":     "query($id: ID!) { node(id: $id) { id } }",
		"variables": map[string]any{"id": id},
	})
	return string(b)
}

// lookupIDs returns the ids of the nodes lookups the upstream got.
func lookupIDs(t *testing.T, u *upstream) [][]string {
	t.Helper()
	var out [][]string
	for _, r := range u.lookups() {
		var q struct {
			Variables struct{ IDs []string } `json:"variables"`
		}
		if json.Unmarshal(r.Body, &q) != nil || !strings.Contains(string(r.Body), "nodes(ids: $ids)") {
			continue
		}
		out = append(out, q.Variables.IDs)
	}
	return out
}

func TestNodesOneUpstreamCall(t *testing.T) {
	h := newHarness(t, withRules(readAll))
	h.up.setNode("I_1", "Issue", "o/a")
	h.up.setNode("I_2", "Issue", "o/b")
	h.up.setNode("PR_1", "PullRequest", "o/a")
	code, body := h.send("POST", gqlURL, "application/json", nodesQ("I_1", "PR_1", "I_2", "I_1"))
	if code != 200 {
		t.Fatalf("got %d %q", code, body)
	}
	lk := h.up.lookups()
	if len(lk) != 1 {
		t.Fatalf("upstream got %d lookups, want 1", len(lk))
	}
	if s := lk[0]; s.Host != "api.github.com" || s.Header.Get("Authorization") != "token "+testToken {
		t.Errorf("lookup host %q auth %q", s.Host, s.Header.Get("Authorization"))
	}
	if got := lookupIDs(t, h.up); len(got) != 1 || strings.Join(got[0], ",") != "I_1,PR_1,I_2" {
		t.Errorf("ids %v", got)
	}
	if n := len(h.up.requests()); n != 2 {
		t.Errorf("upstream saw %d requests, want the lookup and the query", n)
	}
	h.wantLog(
		"ghproxy: lookup nodes type=Issue id=I_1 repo=o/a",
		"ghproxy: lookup nodes type=PullRequest id=PR_1 repo=o/a",
		"ghproxy: lookup nodes type=Issue id=I_2 repo=o/b",
		"ghproxy: allow POST api.github.com /graphql rule=graphql-query cfg=1,1,1,1",
	)
	if n := strings.Count(h.log.String(), "ghproxy: lookup "); n != 3 {
		t.Errorf("%d lookup lines, want 3:\n%s", n, h.log.String())
	}
}

func TestNodesCache(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "o/*", Permission: rules.PermRead}}}))
	h.up.setNode("I_1", "Issue", "o/a")
	h.up.setNode("PR_1", "PullRequest", "o/a")
	// A document of cached ids only makes no upstream call.
	if code, body := h.send("POST", gqlURL, "application/json", nodeQ("PR_1")); code != 200 {
		t.Fatalf("got %d %q", code, body)
	}
	if code, body := h.send("POST", gqlURL, "application/json", nodeQ("PR_1")); code != 200 {
		t.Fatalf("got %d %q", code, body)
	}
	if n := len(h.up.lookups()); n != 1 {
		t.Fatalf("upstream got %d lookups, want 1", n)
	}
	// An Issue id always goes upstream, with the others of the document.
	for i := 0; i < 2; i++ {
		if code, body := h.send("POST", gqlURL, "application/json", nodesQ("I_1", "PR_1")); code != 200 {
			t.Fatalf("got %d %q", code, body)
		}
	}
	got := lookupIDs(t, h.up)
	if len(got) != 3 || strings.Join(got[1], ",") != "I_1" || strings.Join(got[2], ",") != "I_1" {
		t.Errorf("ids %v", got)
	}
	h.wantLog(
		"ghproxy: lookup nodes type=PullRequest id=PR_1 repo=o/a cached",
		"ghproxy: lookup nodes type=Issue id=I_1 repo=o/a",
	)
	// A transferred issue is seen at once.
	h.up.setNode("I_1", "Issue", "p/q")
	before := len(h.up.requests())
	code, body := h.send("POST", gqlURL, "application/json", nodeQ("I_1"))
	if code != 403 || body != denyJSON("stillsuit: denied by GitHub proxy: POST /graphql, no github rule matches the repo of node I_1") {
		t.Errorf("after transfer: got %d %q", code, body)
	}
	// Only the lookup reached the upstream, the query was not forwarded.
	if n := len(h.up.requests()) - before; n != 1 {
		t.Errorf("upstream saw %d requests for the denied query, want the lookup only", n)
	}
	h.wantLog(
		"ghproxy: lookup nodes type=Issue id=I_1 repo=p/q",
		"ghproxy: deny POST api.github.com /graphql rule=graphql-query cfg=none",
	)
}

// TestNodesRuleDenyNotForwarded checks that a node in a repo with no
// rule denies before the query goes upstream, and that the 403 names the
// node, not the repo. The repo is only in the log.
func TestNodesRuleDenyNotForwarded(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "o/r", Permission: rules.PermRead}}}))
	h.up.setNode("I_1", "Issue", "o/r")
	h.up.setNode("I_2", "Issue", "secret/repo")
	code, body := h.send("POST", gqlURL, "application/json", nodesQ("I_1", "I_2"))
	if code != 403 || body != denyJSON("stillsuit: denied by GitHub proxy: POST /graphql, no github rule matches the repo of node I_2") {
		t.Errorf("got %d %q", code, body)
	}
	if got, lk := len(h.up.requests()), len(h.up.lookups()); got != 1 || lk != 1 {
		t.Errorf("upstream saw %d requests, %d of them lookups, want the lookup only", got, lk)
	}
	h.wantLog(
		"ghproxy: lookup nodes type=Issue id=I_2 repo=secret/repo",
		"ghproxy: deny POST api.github.com /graphql rule=graphql-query cfg=none",
	)
}

// TestNodesEmptyListDenied checks that nodes(ids: []) is denied without
// a lookup and without going upstream.
func TestNodesEmptyListDenied(t *testing.T) {
	h := newHarness(t, withRules(readAll))
	empty := `{"query":"query($ids: [ID!]!) { nodes(ids: $ids) { id } }","variables":{"ids":[]}}`
	code, body := h.send("POST", gqlURL, "application/json", empty)
	if code != 403 || !strings.Contains(body, "nodes ids must not be empty") {
		t.Errorf("got %d %q", code, body)
	}
	if n := len(h.up.requests()); n != 0 {
		t.Errorf("upstream saw %d requests", n)
	}
}

// TestNodesReorderedAnswerDenies checks that an answer whose ids come
// back in another order denies the batch and caches nothing.
func TestNodesReorderedAnswerDenies(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "o/r", Permission: rules.PermRead}}}))
	h.up.setNode("PR_1", "PullRequest", "o/r")
	h.up.hook = func(w http.ResponseWriter, r *http.Request) bool {
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), "nodes(ids: $ids)") {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":{"nodes":[`+
			`{"id":"PR_2","__typename":"PullRequest","repository":{"nameWithOwner":"o/r"}},`+
			`{"id":"PR_1","__typename":"PullRequest","repository":{"nameWithOwner":"x/y"}}]}}`)
		return true
	}
	code, body := h.send("POST", gqlURL, "application/json", nodesQ("PR_1", "PR_2"))
	if code != 403 || !strings.Contains(body, "could not tie the request to a repo: lookup failed") {
		t.Errorf("got %d %q", code, body)
	}
	h.wantLog(
		"ghproxy: lookup nodes type=Issue,PullRequest id=PR_1 failed: answer does not match the ids",
		"ghproxy: deny POST api.github.com /graphql rule=repo-unknown",
	)
	// Nothing was cached: the next query looks PR_1 up again. The hook
	// kept the first lookup out of the recorded requests.
	h.up.hook = nil
	if code, body := h.send("POST", gqlURL, "application/json", nodeQ("PR_1")); code != 200 {
		t.Fatalf("got %d %q", code, body)
	}
	if got := lookupIDs(t, h.up); len(got) != 1 || strings.Join(got[0], ",") != "PR_1" {
		t.Errorf("ids %v", got)
	}
	if strings.Contains(h.log.String(), "cached") {
		t.Errorf("a lookup came from the cache:\n%s", h.log.String())
	}
}

func TestNodesLookupFailureDenies(t *testing.T) {
	for _, c := range []struct {
		name, body, log string
	}{
		{"not found", nodesQ("I_missing"), "ghproxy: lookup nodes type=Issue,PullRequest id=I_missing failed: node not found"},
		{"discussion comment", nodesQ("I_1", "DC_1"), "ghproxy: lookup nodes type=Issue,PullRequest id=DC_1 failed: node is a DiscussionComment"},
		{"repository", nodeQ("R_1"), "ghproxy: lookup nodes type=Issue,PullRequest id=R_1 failed: node is a Repository"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, withRules(readAll))
			h.up.setNode("I_1", "Issue", "o/a")
			h.up.setNode("DC_1", "DiscussionComment", "o/a")
			h.up.setNode("R_1", "Repository", "o/a")
			code, body := h.send("POST", gqlURL, "application/json", c.body)
			if code != 403 || !strings.Contains(body, "POST /graphql, could not tie the request to a repo") {
				t.Errorf("got %d %q", code, body)
			}
			h.wantLog(c.log, "ghproxy: deny POST api.github.com /graphql rule=repo-unknown")
			// Only the lookup reached the upstream.
			if got, lk := len(h.up.requests()), len(h.up.lookups()); got != lk {
				t.Errorf("upstream saw %d requests, %d of them lookups", got, lk)
			}
		})
	}
}

func TestNodesUpstreamErrorDenies(t *testing.T) {
	h := newHarness(t, withRules(readAll))
	h.up.hook = func(w http.ResponseWriter, r *http.Request) bool {
		io.Copy(io.Discard, r.Body)
		http.Error(w, "boom", http.StatusBadGateway)
		return true
	}
	code, body := h.send("POST", gqlURL, "application/json", nodesQ("I_1", "I_2"))
	if code != 403 || !strings.Contains(body, "could not tie the request to a repo: lookup failed") {
		t.Errorf("got %d %q", code, body)
	}
	h.wantLog(
		"ghproxy: lookup nodes type=Issue,PullRequest id=I_1 failed: upstream status 502 Bad Gateway",
		"ghproxy: lookup nodes type=Issue,PullRequest id=I_2 failed: upstream status 502 Bad Gateway",
	)
}

func TestNodesDeniedBeforeLookup(t *testing.T) {
	for name, rc := range map[string]rules.Config{
		"no section": {},
		"empty list": {HasSection: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, withRules(rc))
			code, body := h.send("POST", gqlURL, "application/json", nodesQ("I_1"))
			if code != 403 || !strings.Contains(body, "POST /graphql, no github") {
				t.Errorf("got %d %q", code, body)
			}
			if n := len(h.up.requests()); n != 0 {
				t.Errorf("upstream saw %d requests", n)
			}
			if strings.Contains(h.log.String(), "lookup") {
				t.Errorf("a lookup ran:\n%s", h.log.String())
			}
		})
	}
}

func TestParseNodes(t *testing.T) {
	ids := []string{"a", "b"}
	for _, c := range []struct{ name, raw, why string }{
		{"errors", `{"data":{"nodes":[null,null]},"errors":[{}]}`, "answer has errors"},
		{"short", `{"data":{"nodes":[null]}}`, "answer does not match the ids"},
		{"no data", `{}`, "answer does not match the ids"},
		{"not JSON", `x`, "answer is not JSON"},
		{"ok", `{"data":{"nodes":[null,{"id":"b","__typename":"Issue","repository":{"nameWithOwner":"o/r"}}]}}`, ""},
		// An id in another format than the one asked is matched by
		// position. An id missing from the answer too.
		{"other id format", `{"data":{"nodes":[null,{"id":"next-gen-b","__typename":"Issue","repository":{"nameWithOwner":"o/r"}}]}}`, ""},
		{"no id", `{"data":{"nodes":[null,{"__typename":"Issue","repository":{"nameWithOwner":"o/r"}}]}}`, ""},
		{"swapped", `{"data":{"nodes":[{"id":"b","__typename":"Issue","repository":{"nameWithOwner":"x/y"}},` +
			`{"id":"a","__typename":"Issue","repository":{"nameWithOwner":"o/r"}}]}}`, "answer does not match the ids"},
		{"other asked id", `{"data":{"nodes":[null,{"id":"a","__typename":"Issue","repository":{"nameWithOwner":"o/r"}}]}}`, "answer does not match the ids"},
	} {
		n, why := parseNodes([]byte(c.raw), ids)
		if why != c.why {
			t.Errorf("%s: why %q, want %q", c.name, why, c.why)
		}
		if c.why == "" && (n[0] != nil || n[1].ID != "b" || n[1].Repo != "o/r") {
			t.Errorf("%s: nodes %+v", c.name, n)
		}
	}
}
