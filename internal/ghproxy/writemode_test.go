package ghproxy

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/ghproxy/rules"
)

// writeRules gives write on o/* except o/ro, and read on everything else.
var writeRules = rules.Config{HasSection: true, Rules: []rules.Rule{
	{Match: "o/ro", Permission: rules.PermRead},
	{Match: "o/*", Permission: rules.PermWrite},
	{Match: "*/*", Permission: rules.PermRead},
}}

func withRules(rc rules.Config) func(*Config) {
	return func(c *Config) { c.Rules = rc }
}

const (
	zeroOID  = "0000000000000000000000000000000000000000"
	oidA     = "1111111111111111111111111111111111111111"
	oidB     = "2222222222222222222222222222222222222222"
	packTail = "PACK\x00\x00\x00\x02\x00\x00\x00\x00fake pack bytes"
)

// pkt encodes one pkt-line.
func pkt(line string) string {
	return fmt.Sprintf("%04x%s", len(line)+4, line)
}

// pushBody builds a receive-pack body: commands, flush, then a pack.
func pushBody(cmds ...string) string {
	var b strings.Builder
	for i, c := range cmds {
		if i == 0 {
			c += "\x00report-status side-band-64k"
		}
		b.WriteString(pkt(c + "\n"))
	}
	b.WriteString("0000")
	b.WriteString(packTail)
	return b.String()
}

func (h *harness) send(method, u, ct, body string) (int, string) {
	h.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, u, rd)
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	req.Header.Set("Authorization", "token dummy")
	return h.do(req)
}

func (h *harness) wantLog(lines ...string) {
	h.t.Helper()
	lg := h.log.String()
	for _, l := range lines {
		if !strings.Contains(lg, l+"\n") {
			h.t.Errorf("log lacks %q:\n%s", l, lg)
		}
	}
}

// mutation builds a GraphQL body for an allowed mutation shape.
func mutation(name, field, id string) string {
	b, _ := json.Marshal(map[string]any{
		"query":     "mutation($input: " + strings.ToUpper(name[:1]) + name[1:] + "Input!) { " + name + "(input: $input) { clientMutationId } }",
		"variables": map[string]any{"input": map[string]any{field: id, "body": "x"}},
	})
	return string(b)
}

func TestPushAllowed(t *testing.T) {
	h := newHarness(t, withRules(writeRules))
	if code, body := h.send("GET", "https://github.com/o/r.git/info/refs?service=git-receive-pack", "", ""); code != 200 {
		t.Fatalf("info/refs got %d %q", code, body)
	}
	for _, cmds := range [][]string{
		{zeroOID + " " + oidA + " refs/heads/new"},
		{oidA + " " + oidB + " refs/heads/main", zeroOID + " " + oidA + " refs/tags/v1"},
		{}, // a probe, only a flush packet
	} {
		body := pushBody(cmds...)
		code, resp := h.send("POST", "https://github.com/o/r.git/git-receive-pack", "application/x-git-receive-pack-request", body)
		if code != 200 {
			t.Fatalf("%v: got %d %q", cmds, code, resp)
		}
		seen := h.up.requests()
		last := seen[len(seen)-1]
		if string(last.Body) != body {
			t.Errorf("%v: upstream body %q, want %q", cmds, last.Body, body)
		}
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+testToken))
		if got := last.Header.Values("Authorization"); len(got) != 1 || got[0] != want {
			t.Errorf("Authorization upstream = %q", got)
		}
	}
	h.wantLog(
		"ghproxy: allow GET github.com /o/r.git/info/refs rule=git-receive-pack cfg=2",
		"ghproxy: allow POST github.com /o/r.git/git-receive-pack rule=git-receive-pack cfg=2",
	)
}

// TestPushStreamsPack checks that the pack is not buffered: the upstream
// gets the commands and the first pack bytes before the client sends the
// rest.
func TestPushStreamsPack(t *testing.T) {
	h := newHarness(t, withRules(writeRules))
	head := pushBody(oidA+" "+oidB+" refs/heads/main") + "first part"
	got := make(chan string, 1)
	h.up.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
			return false
		}
		buf := make([]byte, len(head))
		if _, err := io.ReadFull(r.Body, buf); err != nil {
			got <- "read error " + err.Error()
			return true
		}
		got <- string(buf)
		rest, _ := io.ReadAll(r.Body)
		io.WriteString(w, "rest="+string(rest))
		return true
	}
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", "https://github.com/o/r/git-receive-pack", pr)
	type result struct {
		code int
		body string
	}
	done := make(chan result, 1)
	go func() {
		code, body := h.do(req)
		done <- result{code, body}
	}()
	go pw.Write([]byte(head))
	select {
	case s := <-got:
		if s != head {
			t.Fatalf("upstream got %q, want %q", s, head)
		}
	case <-time.After(5 * time.Second):
		pw.Close()
		t.Fatal("upstream got nothing before the body ended, the pack was buffered")
	}
	io.WriteString(pw, " second part")
	pw.Close()
	r := <-done
	if r.code != 200 || r.body != "rest= second part" {
		t.Errorf("got %d %q", r.code, r.body)
	}
}

func TestPushDenied(t *testing.T) {
	h := newHarness(t, withRules(writeRules))
	cases := []struct {
		name, path, body, want, log string
	}{
		{"delete", "/o/r.git/git-receive-pack", pushBody(oidA + " " + zeroOID + " refs/heads/x"),
			"POST /o/r.git/git-receive-pack is never allowed: deletes refs/heads/x",
			"deny POST github.com /o/r.git/git-receive-pack rule=never cfg=2"},
		{"tag move", "/o/r.git/git-receive-pack", pushBody(oidA + " " + oidB + " refs/tags/v1"),
			"POST /o/r.git/git-receive-pack is never allowed: moves tag refs/tags/v1",
			"deny POST github.com /o/r.git/git-receive-pack rule=never cfg=2"},
		{"delete after a good command", "/o/r.git/git-receive-pack",
			pushBody(oidA+" "+oidB+" refs/heads/main", oidA+" "+zeroOID+" refs/heads/old"),
			"is never allowed: deletes refs/heads/old", "rule=never cfg=2"},
		{"other ref", "/o/r.git/git-receive-pack", pushBody(zeroOID + " " + oidA + " refs/notes/x"),
			"no rule allows POST /o/r.git/git-receive-pack: ref refs/notes/x is outside refs/heads/ and refs/tags/",
			"deny POST github.com /o/r.git/git-receive-pack rule=git-receive-pack cfg=2"},
		{"push cert", "/o/r.git/git-receive-pack", pkt("push-cert\x00report-status\n") + "0000",
			"push certificates are not allowed", "rule=git-receive-pack cfg=2"},
		{"read rule", "/o/ro.git/git-receive-pack", pushBody(zeroOID + " " + oidA + " refs/heads/x"),
			"POST /o/ro.git/git-receive-pack needs permission write, rule 1 (o/ro) grants read",
			"deny POST github.com /o/ro.git/git-receive-pack rule=git-receive-pack need=write cfg=1"},
		{"read rule info/refs", "/x/y/info/refs?service=git-receive-pack", "",
			"GET /x/y/info/refs needs permission write, rule 3 (*/*) grants read",
			"deny GET github.com /x/y/info/refs rule=git-receive-pack need=write cfg=3"},
	}
	for _, c := range cases {
		method := "POST"
		if c.body == "" {
			method = "GET"
		}
		code, body := h.send(method, "https://github.com"+c.path, "", c.body)
		if code != 403 || !strings.Contains(body, c.want) {
			t.Errorf("%s: got %d %q, want %q", c.name, code, body, c.want)
		}
		if !strings.Contains(h.log.String(), c.log) {
			t.Errorf("%s: log lacks %q", c.name, c.log)
		}
	}
	if n := len(h.up.requests()); n != 0 {
		t.Errorf("upstream saw %d requests", n)
	}
}

func TestReleaseWrites(t *testing.T) {
	h := newHarness(t, withRules(writeRules))
	for _, c := range []struct{ method, url, body string }{
		{"POST", "https://api.github.com/repos/o/r/releases", `{"tag_name":"v1"}`},
		{"PATCH", "https://api.github.com/repos/o/r/releases/7", `{"draft":false}`},
		{"PATCH", "https://api.github.com/repos/o/r/releases/assets/9", `{"label":"x"}`},
		{"POST", "https://api.github.com/repos/o/r/releases/generate-notes", `{"tag_name":"v1"}`},
	} {
		if code, body := h.send(c.method, c.url, "application/json", c.body); code != 200 {
			t.Errorf("%s %s: got %d %q", c.method, c.url, code, body)
		}
	}
	h.wantLog(
		"ghproxy: allow POST api.github.com /repos/o/r/releases rule=rest-write-releases cfg=2",
		"ghproxy: allow PATCH api.github.com /repos/o/r/releases/7 rule=rest-write-releases cfg=2",
		"ghproxy: allow POST api.github.com /repos/o/r/releases/generate-notes rule=rest-write-releases cfg=2",
	)
	for _, s := range h.up.requests() {
		if s.Host != "api.github.com" || s.Header.Get("Authorization") != "token "+testToken {
			t.Errorf("%s %s: host %q auth %q", s.Method, s.URI, s.Host, s.Header.Get("Authorization"))
		}
	}

	code, body := h.send("POST", "https://api.github.com/repos/o/ro/releases", "application/json", `{}`)
	if code != 403 || !strings.Contains(body, "POST /repos/o/ro/releases needs permission write, rule 1 (o/ro) grants read") {
		t.Errorf("read repo: got %d %q", code, body)
	}
	h.wantLog("ghproxy: deny POST api.github.com /repos/o/ro/releases rule=rest-write-releases need=write cfg=1")
}

func TestAssetUpload(t *testing.T) {
	h := newHarness(t, withRules(writeRules))
	data := strings.Repeat("asset bytes ", 1000)
	code, body := h.send("POST", "https://uploads.github.com/repos/o/r/releases/7/assets?name=a.tar.gz&label=A", "application/gzip", data)
	if code != 200 || body != "upstream ok uploads.github.com" {
		t.Fatalf("got %d %q", code, body)
	}
	s := h.up.requests()[0]
	if s.Host != "uploads.github.com" || s.URI != "/repos/o/r/releases/7/assets?name=a.tar.gz&label=A" || string(s.Body) != data {
		t.Errorf("upstream saw host %q uri %q body %d bytes", s.Host, s.URI, len(s.Body))
	}
	if got := s.Header.Values("Authorization"); len(got) != 1 || got[0] != "token "+testToken {
		t.Errorf("Authorization upstream = %q", got)
	}
	h.wantLog("ghproxy: allow POST uploads.github.com /repos/o/r/releases/7/assets rule=rest-write-release-asset-upload cfg=2")

	for _, c := range []struct{ method, url, want string }{
		{"GET", "https://uploads.github.com/repos/o/r/releases/7/assets?name=a", "no rule allows GET"},
		{"POST", "https://uploads.github.com/repos/o/r/releases/7/assets?name=a&x=1", "only the name and label"},
		{"POST", "https://uploads.github.com/repos/o/ro/releases/7/assets?name=a", "needs permission write, rule 1 (o/ro) grants read"},
		{"DELETE", "https://uploads.github.com/repos/o/r/releases/7/assets", "is never allowed"},
	} {
		if code, body := h.send(c.method, c.url, "", "x"); code != 403 || !strings.Contains(body, c.want) {
			t.Errorf("%s %s: got %d %q", c.method, c.url, code, body)
		}
	}
	if n := len(h.up.requests()); n != 1 {
		t.Errorf("upstream saw %d requests, want 1", n)
	}
}

func TestUploadsHostIntercepted(t *testing.T) {
	h := newHarness(t, nil)
	tc, _ := h.innerTLS("uploads.github.com")
	if err := tc.VerifyHostname("uploads.github.com"); err != nil {
		t.Errorf("leaf is not for uploads.github.com: %v", err)
	}
}

const gqlURL = "https://api.github.com/graphql"

func TestLookupCachedForRepository(t *testing.T) {
	h := newHarness(t, withRules(writeRules))
	h.up.setNode("R_1", "Repository", "o/r")
	h.up.setNode("PR_1", "PullRequest", "o/r")
	for i := 0; i < 2; i++ {
		if code, body := h.send("POST", gqlURL, "application/json", mutation("createPullRequest", "repositoryId", "R_1")); code != 200 {
			t.Fatalf("createPullRequest %d: got %d %q", i, code, body)
		}
		if code, body := h.send("POST", gqlURL, "application/json", mutation("addComment", "subjectId", "PR_1")); code != 200 {
			t.Fatalf("addComment %d: got %d %q", i, code, body)
		}
	}
	lk := h.up.lookups()
	if len(lk) != 2 {
		t.Fatalf("upstream got %d lookups, want 2", len(lk))
	}
	for _, s := range lk {
		if s.Host != "api.github.com" || s.Header.Get("Authorization") != "token "+testToken {
			t.Errorf("lookup host %q auth %q", s.Host, s.Header.Get("Authorization"))
		}
	}
	if !strings.Contains(string(lk[0].Body), `"id":"R_1"`) {
		t.Errorf("lookup body %s", lk[0].Body)
	}
	h.wantLog(
		"ghproxy: lookup createPullRequest type=Repository id=R_1 repo=o/r",
		"ghproxy: lookup createPullRequest type=Repository id=R_1 repo=o/r cached",
		"ghproxy: lookup addComment type=PullRequest id=PR_1 repo=o/r",
		"ghproxy: lookup addComment type=PullRequest id=PR_1 repo=o/r cached",
		"ghproxy: allow POST api.github.com /graphql rule=graphql-mutation cfg=2",
	)
}

func TestLookupUncachedForIssue(t *testing.T) {
	h := newHarness(t, withRules(writeRules))
	h.up.setNode("I_1", "Issue", "o/r")
	h.up.setNode("IC_1", "IssueComment", "o/r")
	for i := 0; i < 2; i++ {
		if code, body := h.send("POST", gqlURL, "application/json", mutation("closeIssue", "issueId", "I_1")); code != 200 {
			t.Fatalf("closeIssue: got %d %q", code, body)
		}
		if code, body := h.send("POST", gqlURL, "application/json", mutation("updateIssueComment", "id", "IC_1")); code != 200 {
			t.Fatalf("updateIssueComment: got %d %q", code, body)
		}
	}
	// The issue moves to a repo with read only. The next lookup sees it.
	h.up.setNode("I_1", "Issue", "o/ro")
	code, body := h.send("POST", gqlURL, "application/json", mutation("closeIssue", "issueId", "I_1"))
	if code != 403 || !strings.Contains(body, "POST /graphql closeIssue needs permission write, rule 1 (o/ro) grants read") {
		t.Errorf("after transfer: got %d %q", code, body)
	}
	if n := len(h.up.lookups()); n != 5 {
		t.Errorf("upstream got %d lookups, want 5", n)
	}
	if strings.Contains(h.log.String(), "cached") {
		t.Errorf("issue lookup was cached:\n%s", h.log.String())
	}
	h.wantLog(
		"ghproxy: lookup closeIssue type=Issue id=I_1 repo=o/ro",
		"ghproxy: deny POST api.github.com /graphql rule=graphql-mutation need=write cfg=1",
	)
}

func TestLookupFailureDenies(t *testing.T) {
	h := newHarness(t, withRules(writeRules))
	h.up.setNode("PR_1", "PullRequest", "o/r")
	h.up.setNode("R_bad", "Repository", "o/r.git")
	cases := []struct {
		body, want, log string
	}{
		{mutation("createIssue", "repositoryId", "R_missing"),
			"POST /graphql createIssue, could not tie the request to a repo: lookup failed",
			"ghproxy: lookup createIssue type=Repository id=R_missing failed: node not found"},
		{mutation("closeIssue", "issueId", "PR_1"),
			"POST /graphql closeIssue, could not tie the request to a repo: node is not of the expected type",
			"ghproxy: lookup closeIssue type=Issue id=PR_1 failed: node is a PullRequest"},
		{mutation("createIssue", "repositoryId", "R_bad"),
			"could not tie the request to a repo: lookup failed",
			"ghproxy: lookup createIssue type=Repository id=R_bad repo=o/r.git"},
	}
	for _, c := range cases {
		code, body := h.send("POST", gqlURL, "application/json", c.body)
		if code != 403 || !strings.Contains(body, c.want) {
			t.Errorf("got %d %q, want %q", code, body, c.want)
		}
		h.wantLog(c.log)
	}
	h.wantLog("ghproxy: deny POST api.github.com /graphql rule=repo-unknown")
	// Only the lookups reached the upstream, no mutation.
	if got, lk := len(h.up.requests()), len(h.up.lookups()); got != lk {
		t.Errorf("upstream saw %d requests, %d of them lookups", got, lk)
	}
}

func TestLookupUpstreamErrorDenies(t *testing.T) {
	h := newHarness(t, withRules(writeRules))
	h.up.hook = func(w http.ResponseWriter, r *http.Request) bool {
		http.Error(w, "boom", http.StatusBadGateway)
		return true
	}
	code, body := h.send("POST", gqlURL, "application/json", mutation("createIssue", "repositoryId", "R_1"))
	if code != 403 || !strings.Contains(body, "lookup failed") {
		t.Errorf("got %d %q", code, body)
	}
	h.wantLog("ghproxy: lookup createIssue type=Repository id=R_1 failed: upstream status 502 Bad Gateway")
}

func TestMutationDeniedBeforeLookup(t *testing.T) {
	for name, rc := range map[string]rules.Config{
		"read only":  readAll,
		"no section": {},
		"empty list": {HasSection: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, withRules(rc))
			code, body := h.send("POST", gqlURL, "application/json", mutation("createIssue", "repositoryId", "R_1"))
			want := "stillsuit: denied by GitHub proxy: POST /graphql createIssue needs permission write, no rule grants write\n"
			if code != 403 || body != want {
				t.Errorf("got %d %q", code, body)
			}
			if n := len(h.up.requests()); n != 0 {
				t.Errorf("upstream saw %d requests", n)
			}
			if strings.Contains(h.log.String(), "lookup") {
				t.Errorf("a lookup ran:\n%s", h.log.String())
			}
			h.wantLog("ghproxy: deny POST api.github.com /graphql rule=graphql-mutation need=write")
		})
	}
}

func TestNoSectionAndEmptyList(t *testing.T) {
	cases := []struct {
		name string
		rc   rules.Config
		user string
		repo string
		log  string
	}{
		{"no section", rules.Config{},
			"GET /user, no github section in the config",
			"GET /o/r.git/info/refs, no github section in the config",
			"ghproxy: deny GET github.com /o/r.git/info/refs rule=git-upload-pack-refs cfg=none"},
		{"empty list", rules.Config{HasSection: true},
			"GET /user, no github rule matches",
			"GET /o/r.git/info/refs, no github rule matches o/r",
			"ghproxy: deny GET github.com /o/r.git/info/refs rule=git-upload-pack-refs cfg=none"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, withRules(c.rc))
			code, body := h.send("GET", "https://api.github.com/user", "", "")
			if code != 403 || body != "stillsuit: denied by GitHub proxy: "+c.user+"\n" {
				t.Errorf("/user: got %d %q", code, body)
			}
			code, body = h.send("GET", "https://github.com/o/r.git/info/refs?service=git-upload-pack", "", "")
			if code != 403 || body != "stillsuit: denied by GitHub proxy: "+c.repo+"\n" {
				t.Errorf("info/refs: got %d %q", code, body)
			}
			code, _ = h.send("POST", gqlURL, "application/json", `{"query":"query { viewer { login } }"}`)
			if code != 403 {
				t.Errorf("GraphQL query: got %d", code)
			}
			if n := len(h.up.requests()); n != 0 {
				t.Errorf("upstream saw %d requests", n)
			}
			h.wantLog("ghproxy: deny GET api.github.com /user rule=rest-read", c.log)
		})
	}
}

func TestLogFields(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{HasSection: true, Rules: []rules.Rule{
		{Match: "o/ro", Permission: rules.PermRead},
		{Match: "o/*", Permission: rules.PermWrite},
	}}))
	h.send("GET", "https://api.github.com/user", "", "")
	h.send("GET", "https://api.github.com/repos/o/r/releases", "", "")
	h.send("GET", "https://api.github.com/repos/x/y/releases?secret=1", "", "")
	h.send("POST", "https://api.github.com/repos/o/r/releases", "application/json", "{}")
	h.send("POST", "https://api.github.com/repos/o/ro/releases", "application/json", "{}")
	h.send("PUT", "https://api.github.com/repos/o/r/pulls/1/merge", "", "")
	h.wantLog(
		"ghproxy: allow GET api.github.com /user rule=rest-read",
		"ghproxy: allow GET api.github.com /repos/o/r/releases rule=rest-read cfg=2",
		"ghproxy: deny GET api.github.com /repos/x/y/releases rule=rest-read cfg=none",
		"ghproxy: allow POST api.github.com /repos/o/r/releases rule=rest-write-releases cfg=2",
		"ghproxy: deny POST api.github.com /repos/o/ro/releases rule=rest-write-releases need=write cfg=1",
		"ghproxy: deny PUT api.github.com /repos/o/r/pulls/1/merge rule=rest-write",
	)
	if strings.Contains(h.log.String(), "secret") {
		t.Errorf("query in log:\n%s", h.log.String())
	}
}

func TestDenyTextsFromProxy(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{HasSection: true, Rules: []rules.Rule{
		{Match: "o/*", Permission: rules.PermRead},
		{Match: "w/*", Permission: rules.PermWrite},
	}}))
	const pre = "stillsuit: denied by GitHub proxy: "
	for _, c := range []struct{ method, url, body, want string }{
		{"POST", "https://api.github.com/repos/o/r/releases", "{}", "POST /repos/o/r/releases needs permission write, rule 1 (o/*) grants read"},
		{"GET", "https://api.github.com/repos/x/r/releases", "", "GET /repos/x/r/releases, no github rule matches x/r"},
		{"DELETE", "https://api.github.com/repos/x/r/issues/1", "", "DELETE /repos/x/r/issues/1 is never allowed"},
		{"PUT", "https://api.github.com/repos/w/r/pulls/1/merge", "", "no rule allows PUT /repos/w/r/pulls/1/merge"},
		{"POST", "https://github.com/w/r.git/git-receive-pack", pushBody(oidA + " " + zeroOID + " refs/heads/x"), "POST /w/r.git/git-receive-pack is never allowed: deletes refs/heads/x"},
		{"GET", "https://api.github.com/repositories/1/releases", "", "GET /repositories/1/releases, could not tie the request to a repo"},
	} {
		code, body := h.send(c.method, c.url, "", c.body)
		if code != 403 || body != pre+c.want+"\n" {
			t.Errorf("%s %s: got %d %q, want %q", c.method, c.url, code, body, pre+c.want)
		}
	}
	if n := len(h.up.requests()); n != 0 {
		t.Errorf("upstream saw %d requests", n)
	}
}

// TestDefaultGrantInProxy checks that the proxy passes the default
// grants to the rules and logs cfg=default.
func TestDefaultGrantInProxy(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{
		HasSection: true,
		Rules:      []rules.Rule{{Match: "o/*", Permission: rules.PermRead}},
		Defaults: []rules.DefaultGrant{
			{Repo: "me/app", Permission: rules.PermWrite, Remote: "origin"},
			{Repo: "up/app", Permission: rules.PermRead, Remote: "upstream"},
			{Repo: "no/app", Permission: "no", Remote: "other"},
		},
	}))
	h.up.setNode("R_1", "Repository", "me/app")
	const pre = "stillsuit: denied by GitHub proxy: "
	if code, body := h.send("POST", "https://api.github.com/repos/me/app/releases", "application/json", "{}"); code != 200 {
		t.Errorf("default write: got %d %q", code, body)
	}
	if code, body := h.send("POST", gqlURL, "application/json", mutation("createIssue", "repositoryId", "R_1")); code != 200 {
		t.Errorf("mutation: got %d %q", code, body)
	}
	if code, body := h.send("GET", "https://api.github.com/repos/up/app/pulls", "", ""); code != 200 {
		t.Errorf("default read: got %d %q", code, body)
	}
	code, body := h.send("POST", "https://api.github.com/repos/up/app/releases", "application/json", "{}")
	if want := pre + "POST /repos/up/app/releases needs permission write, the default for remote upstream grants read\n"; code != 403 || body != want {
		t.Errorf("default read write: got %d %q", code, body)
	}
	code, body = h.send("GET", "https://api.github.com/repos/no/app/pulls", "", "")
	if want := pre + "GET /repos/no/app/pulls, no github rule matches no/app\n"; code != 403 || body != want {
		t.Errorf("default no: got %d %q", code, body)
	}
	h.wantLog(
		"ghproxy: allow POST api.github.com /repos/me/app/releases rule=rest-write-releases cfg=default",
		"ghproxy: allow POST api.github.com /graphql rule=graphql-mutation cfg=default",
		"ghproxy: allow GET api.github.com /repos/up/app/pulls rule=rest-read cfg=default",
		"ghproxy: deny POST api.github.com /repos/up/app/releases rule=rest-write-releases need=write cfg=default",
		"ghproxy: deny GET api.github.com /repos/no/app/pulls rule=rest-read cfg=none",
	)
}

func TestRulesFromConfig(t *testing.T) {
	got := RulesFromConfig(config.Config{HasGitHub: true, GitHub: []config.GitHubRule{
		{Match: "o/ro", Permissions: config.PermRead},
		{Match: "o/*", Permissions: config.PermWrite},
	}})
	want := rules.Config{HasSection: true, Rules: []rules.Rule{
		{Match: "o/ro", Permission: rules.PermRead},
		{Match: "o/*", Permission: rules.PermWrite},
	}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := RulesFromConfig(config.Config{}); got.HasSection || len(got.Rules) != 0 {
		t.Errorf("no section: got %+v", got)
	}
	if got := RulesFromConfig(config.Config{HasGitHub: true}); !got.HasSection || len(got.Rules) != 0 {
		t.Errorf("empty list: got %+v", got)
	}
}
