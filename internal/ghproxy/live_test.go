package ghproxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/control"
	"stillsuit/internal/currentrepo"
	"stillsuit/internal/ghproxy/rules"
)

const denyPre = "stillsuit: denied by GitHub proxy: "

// conn is one open connection to the proxy, intercepted for host.
type conn struct {
	h    *harness
	host string
	w    io.Writer
	br   *bufio.Reader
}

func (h *harness) openConn(host string) *conn {
	tc, br := h.innerTLS(host)
	return &conn{h: h, host: host, w: tc, br: br}
}

// get sends a GET on the open connection and reads the whole answer.
func (c *conn) get(path string) (int, string) {
	c.h.t.Helper()
	resp := c.start(path)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		c.h.t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// start sends a GET and returns the response with its body unread.
func (c *conn) start(path string) *http.Response {
	c.h.t.Helper()
	req, _ := http.NewRequest("GET", "https://"+c.host+path, nil)
	if err := req.Write(c.w); err != nil {
		c.h.t.Fatal(err)
	}
	resp, err := http.ReadResponse(c.br, req)
	if err != nil {
		c.h.t.Fatal(err)
	}
	return resp
}

func (h *harness) add(match, perm string, last bool) AddResult {
	h.t.Helper()
	raw, _ := json.Marshal(AddArgs{Match: match, Permissions: perm, Last: last})
	out, err := h.p.Kind().Add(context.Background(), raw)
	if err != nil {
		h.t.Fatalf("add %s %s: %v", match, perm, err)
	}
	var res AddResult
	if err := json.Unmarshal(out, &res); err != nil {
		h.t.Fatal(err)
	}
	return res
}

func (h *harness) remove(matches ...string) (RemoveResult, error) {
	h.t.Helper()
	raw, _ := json.Marshal(RemoveArgs{Matches: matches})
	out, err := h.p.Kind().Remove(context.Background(), raw)
	if err != nil {
		return RemoveResult{}, err
	}
	var res RemoveResult
	if err := json.Unmarshal(out, &res); err != nil {
		h.t.Fatal(err)
	}
	return res, nil
}

func (h *harness) list() ListItems {
	h.t.Helper()
	out, err := h.p.Kind().List()
	if err != nil {
		h.t.Fatal(err)
	}
	var l ListItems
	if err := json.Unmarshal(out, &l); err != nil {
		h.t.Fatal(err)
	}
	return l
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var e *control.Error
	if !errors.As(err, &e) || e.Code != code {
		t.Errorf("got %v, want code %s", err, code)
	}
}

// The first rule in a session with no section starts the list. Requests
// on a connection that was open before the add see it, the account-level
// reads included.
func TestLiveAddOnOpenConnection(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{}))
	if n, ok := h.p.Kind().Count(); ok || n != 0 {
		t.Errorf("count before: %d %v", n, ok)
	}
	c := h.openConn(hostAPI)
	for _, tc := range []struct{ path, want string }{
		{"/user", "GET /user, no github section in the config"},
		{"/repos/o/r/releases", "GET /repos/o/r/releases, no github section in the config"},
	} {
		if code, body := c.get(tc.path); code != 403 || body != denyPre+tc.want+"\n" {
			t.Errorf("before %s: got %d %q", tc.path, code, body)
		}
	}

	res := h.add("o/r", "read", false)
	if !res.Started || res.Number != 1 || len(res.Replaced) != 0 {
		t.Errorf("add result: %+v", res)
	}
	for _, p := range []string{"/user", "/repos/o/r/releases"} {
		if code, body := c.get(p); code != 200 {
			t.Errorf("after %s: got %d %q", p, code, body)
		}
	}
	if code, body := c.get("/repos/x/y/releases"); code != 403 || body != denyPre+"GET /repos/x/y/releases, no github rule matches x/y\n" {
		t.Errorf("other repo: got %d %q", code, body)
	}
	if n, ok := h.p.Kind().Count(); !ok || n != 1 {
		t.Errorf("count after: %d %v", n, ok)
	}
	h.wantLog(
		"control: add github 1=o/r:read",
		"control: github rules 1=o/r:read",
		"ghproxy: allow GET api.github.com /user rule=rest-read",
		"ghproxy: allow GET api.github.com /repos/o/r/releases rule=rest-read cfg=1",
	)
}

// A new rule goes to the front, or to the end with last. Deny messages
// and cfg= use the numbers of the new list.
func TestLiveNumbering(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{HasSection: true, Rules: []rules.Rule{
		{Match: "o/*", Permission: rules.PermRead},
	}}))
	c := h.openConn(hostAPI)
	if res := h.add("w/*", "write", false); res.Number != 1 || res.Started {
		t.Errorf("add front: %+v", res)
	}
	if res := h.add("x/*", "read", true); res.Number != 3 {
		t.Errorf("add last: %+v", res)
	}
	h.wantLog(
		"control: add github 1=w/*:write",
		"control: github rules 1=w/*:write 2=o/*:read",
		"control: add github 3=x/*:read",
		"control: github rules 1=w/*:write 2=o/*:read 3=x/*:read",
	)

	code, body := h.send("POST", "https://api.github.com/repos/o/r/releases", "application/json", "{}")
	if want := denyPre + "POST /repos/o/r/releases needs permission write, rule 2 (o/*) grants read\n"; code != 403 || body != want {
		t.Errorf("deny: got %d %q", code, body)
	}
	c.get("/repos/x/y/releases")
	h.wantLog(
		"ghproxy: deny POST api.github.com /repos/o/r/releases rule=rest-write-releases need=write cfg=2",
		"ghproxy: allow GET api.github.com /repos/x/y/releases rule=rest-read cfg=3",
	)

	want := ListItems{Section: true, Rules: []ListRule{
		{"w/*", "write", SourceAdded}, {"o/*", "read", SourceConfig}, {"x/*", "read", SourceAdded},
	}}
	if got := h.list(); !reflect.DeepEqual(got, want) {
		t.Errorf("list: %+v", got)
	}
}

// A rule with the same match, compared without case, is replaced. Also
// with last, and also a config rule.
func TestLiveAddReplaces(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{HasSection: true, Rules: []rules.Rule{
		{Match: "a/*", Permission: rules.PermRead},
		{Match: "o/r", Permission: rules.PermRead},
		{Match: "O/R", Permission: rules.PermRead},
	}}))
	res := h.add("o/R", "write", false)
	if res.Number != 1 || !reflect.DeepEqual(res.Replaced, []ListRule{{"o/r", "read", SourceConfig}, {"O/R", "read", SourceConfig}}) {
		t.Errorf("add: %+v", res)
	}
	res = h.add("A/*", "write", true)
	if res.Number != 2 || len(res.Replaced) != 1 {
		t.Errorf("add last: %+v", res)
	}
	want := []ListRule{{"o/R", "write", SourceAdded}, {"A/*", "write", SourceAdded}}
	if got := h.list(); !got.Section || !reflect.DeepEqual(got.Rules, want) {
		t.Errorf("list: %+v", got)
	}
	h.wantLog("control: github rules 1=o/R:write 2=A/*:write")
}

// A remove applies to the next request on an open connection. It takes
// every rule with the match, config rules too. Removing the last rule
// denies all.
func TestLiveRemoveOnOpenConnection(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{HasSection: true, Rules: []rules.Rule{
		{Match: "o/r", Permission: rules.PermWrite},
		{Match: "x/*", Permission: rules.PermRead},
		{Match: "O/R", Permission: rules.PermRead},
	}}))
	c := h.openConn(hostAPI)
	if code, _ := c.get("/repos/o/r/releases"); code != 200 {
		t.Fatalf("before: %d", code)
	}
	res, err := h.remove("o/R")
	if err != nil {
		t.Fatal(err)
	}
	if res.Left != 1 || !reflect.DeepEqual(res.Removed, []ListRule{{"o/r", "write", SourceConfig}, {"O/R", "read", SourceConfig}}) {
		t.Errorf("remove: %+v", res)
	}
	if code, body := c.get("/repos/o/r/releases"); code != 403 || body != denyPre+"GET /repos/o/r/releases, no github rule matches o/r\n" {
		t.Errorf("after remove: %d %q", code, body)
	}
	if code, _ := c.get("/repos/x/y/releases"); code != 200 {
		t.Errorf("x/y: %d", code)
	}
	h.wantLog(
		"control: remove github o/R",
		"control: github rules 1=x/*:read",
		"ghproxy: allow GET api.github.com /repos/x/y/releases rule=rest-read cfg=1",
	)

	if _, err := h.remove("x/*"); err != nil {
		t.Fatal(err)
	}
	h.wantLog("control: remove github x/*", "control: github rules none")
	for _, tc := range []struct{ path, want string }{
		{"/user", "GET /user, no github rule matches"},
		{"/repos/x/y/releases", "GET /repos/x/y/releases, no github rule matches x/y"},
	} {
		if code, body := c.get(tc.path); code != 403 || body != denyPre+tc.want+"\n" {
			t.Errorf("empty list %s: got %d %q", tc.path, code, body)
		}
	}
	if n, ok := h.p.Kind().Count(); !ok || n != 0 {
		t.Errorf("count: %d %v", n, ok)
	}
	if got := h.list(); !got.Section || len(got.Rules) != 0 {
		t.Errorf("list: %+v", got)
	}
}

// A remove with a match that no rule has changes nothing, also when the
// other matches exist.
func TestLiveRemoveUnknown(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{HasSection: true, Rules: []rules.Rule{
		{Match: "o/r", Permission: rules.PermRead},
	}}))
	_, err := h.remove("o/r", "x/y")
	wantCode(t, err, control.CodeUsage)
	_, err = h.remove("bad")
	wantCode(t, err, control.CodeUsage)
	if got := h.list(); len(got.Rules) != 1 {
		t.Errorf("list: %+v", got)
	}
	h.wantLog("control: fail remove github x/y reason=not-found", "control: fail remove github reason=bad-match")

	// A session with no section has no rule to remove.
	h2 := newHarness(t, withRules(rules.Config{}))
	_, err = h2.remove("o/r")
	wantCode(t, err, control.CodeUsage)
	if got := h2.list(); got.Section {
		t.Errorf("list: %+v", got)
	}
}

func TestLiveBadArgs(t *testing.T) {
	h := newHarness(t, nil)
	k := h.p.Kind()
	for _, raw := range []string{``, `null`, `[]`, `{"match":"o/r"}`, `{"match":"o/r","permissions":"admin"}`,
		`{"match":"o.x/r","permissions":"read"}`, `{"match":"o/r","permissions":"read","x":1}`} {
		_, err := k.Add(context.Background(), json.RawMessage(raw))
		wantCode(t, err, control.CodeUsage)
	}
	for _, raw := range []string{``, `{}`, `{"matches":[]}`, `{"matches":["o/r"],"x":1}`} {
		_, err := k.Remove(context.Background(), json.RawMessage(raw))
		wantCode(t, err, control.CodeUsage)
	}
	if got := h.list(); !reflect.DeepEqual(got.Rules, []ListRule{{"*/*", "read", SourceConfig}}) {
		t.Errorf("list: %+v", got)
	}
	h.wantLog("control: fail add github reason=bad-request", "control: fail add github o/r reason=bad-rule",
		"control: fail remove github reason=bad-request")
}

// A session that stops before the change gets ctx.Err() and no change.
func TestLiveCancelled(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw, _ := json.Marshal(AddArgs{Match: "o/r", Permissions: "write"})
	if _, err := h.p.Kind().Add(ctx, raw); !errors.Is(err, context.Canceled) {
		t.Errorf("add: %v", err)
	}
	raw, _ = json.Marshal(RemoveArgs{Matches: []string{"*/*"}})
	if _, err := h.p.Kind().Remove(ctx, raw); !errors.Is(err, context.Canceled) {
		t.Errorf("remove: %v", err)
	}
	if got := h.list(); len(got.Rules) != 1 {
		t.Errorf("list: %+v", got)
	}
}

// A request that was allowed runs to its end when its rule is removed
// on the way. The next request on the same connection is denied.
func TestLiveLongRequestRunsToEnd(t *testing.T) {
	h := newHarness(t, nil)
	release := make(chan struct{})
	h.up.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/tarball/main") {
			return false
		}
		io.WriteString(w, "first ")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
		io.WriteString(w, "second")
		return true
	}
	c := h.openConn(hostAPI)
	resp := c.start("/repos/o/r/tarball/main")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	buf := make([]byte, len("first "))
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		t.Fatal(err)
	}
	if _, err := h.remove("*/*"); err != nil {
		t.Fatal(err)
	}
	close(release)
	rest, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(buf)+string(rest) != "first second" {
		t.Errorf("body %q %q, %v", buf, rest, err)
	}
	if code, _ := c.get("/repos/o/r/releases"); code != 403 {
		t.Errorf("next request: %d", code)
	}
}

// liveDefaults are the default grants of the tests below.
var liveDefaults = []rules.DefaultGrant{
	{Repo: "me/app", Permission: rules.PermWrite, Remote: "origin"},
	{Repo: "up/app", Permission: rules.PermRead, Remote: "upstream"},
}

// Removing every rule never removes a default grant. The repos behind
// the remotes and the account-level reads stay open on a connection that
// was open before the remove. Other repos are denied.
func TestLiveRemoveKeepsDefault(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{
		HasSection: true,
		Rules: []rules.Rule{
			{Match: "o/r", Permission: rules.PermRead},
			{Match: "up/app", Permission: rules.PermWrite},
		},
		Defaults: liveDefaults,
	}))
	c := h.openConn(hostAPI)
	res, err := h.remove("o/r", "up/app")
	if err != nil {
		t.Fatal(err)
	}
	if res.Left != 0 {
		t.Errorf("remove: %+v", res)
	}
	for _, p := range []string{"/user", "/repos/me/app/releases", "/repos/up/app/releases"} {
		if code, body := c.get(p); code != 200 {
			t.Errorf("%s: got %d %q", p, code, body)
		}
	}
	if code, body := c.get("/repos/o/r/releases"); code != 403 || body != denyPre+"GET /repos/o/r/releases, no github rule matches o/r\n" {
		t.Errorf("o/r: got %d %q", code, body)
	}
	code, body := h.send("POST", "https://api.github.com/repos/me/app/releases", "application/json", "{}")
	if code != 200 {
		t.Errorf("default write: got %d %q", code, body)
	}
	code, body = h.send("POST", "https://api.github.com/repos/up/app/releases", "application/json", "{}")
	if want := denyPre + "POST /repos/up/app/releases needs permission write, the default for remote upstream grants read\n"; code != 403 || body != want {
		t.Errorf("default read: got %d %q", code, body)
	}
	h.wantLog(
		"control: github rules none",
		"ghproxy: allow GET api.github.com /repos/me/app/releases rule=rest-read cfg=default",
		"ghproxy: allow POST api.github.com /repos/me/app/releases rule=rest-write-releases cfg=default",
		"ghproxy: deny GET api.github.com /repos/o/r/releases rule=rest-read cfg=none",
	)
	if got := h.list(); !got.Section || len(got.Rules) != 0 {
		t.Errorf("list: %+v", got)
	}
}

// A rule added at runtime counts as an explicit rule. It wins over the
// default grant of its repo and can lower it. Removing it brings the
// default back. An added rule for another repo leaves the default alone.
func TestLiveAddLowersDefault(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{Defaults: liveDefaults}))
	h.up.setNode("R_1", "Repository", "me/app")
	if code, body := h.send("GET", "https://api.github.com/user", "", ""); code != 200 {
		t.Fatalf("account-level read before: got %d %q", code, body)
	}

	if res := h.add("o/r", "read", false); !res.Started {
		t.Errorf("add o/r: %+v", res)
	}
	if code, body := h.send("POST", "https://api.github.com/repos/me/app/releases", "application/json", "{}"); code != 200 {
		t.Errorf("default write after another add: got %d %q", code, body)
	}

	h.add("ME/*", "read", true)
	code, body := h.send("POST", "https://api.github.com/repos/me/app/releases", "application/json", "{}")
	if want := denyPre + "POST /repos/me/app/releases needs permission write, rule 2 (ME/*) grants read\n"; code != 403 || body != want {
		t.Errorf("lowered write: got %d %q", code, body)
	}
	// The mutation pre-check sees no write grant left, so it denies
	// before the node lookup.
	code, body = h.send("POST", gqlURL, "application/json", mutation("createIssue", "repositoryId", "R_1"))
	if code != 403 || !strings.Contains(body, "no rule grants write") {
		t.Errorf("lowered mutation: got %d %q", code, body)
	}
	if code, body := h.send("GET", "https://api.github.com/repos/me/app/pulls", "", ""); code != 200 {
		t.Errorf("lowered read: got %d %q", code, body)
	}
	h.wantLog("ghproxy: deny POST api.github.com /repos/me/app/releases rule=rest-write-releases need=write cfg=2")

	if _, err := h.remove("me/*"); err != nil {
		t.Fatal(err)
	}
	if code, body := h.send("POST", "https://api.github.com/repos/me/app/releases", "application/json", "{}"); code != 200 {
		t.Errorf("default write after remove: got %d %q", code, body)
	}
	if code, body := h.send("POST", gqlURL, "application/json", mutation("createIssue", "repositoryId", "R_1")); code != 200 {
		t.Errorf("mutation after remove: got %d %q", code, body)
	}
}

// The proxy keeps its own copy of the default grants. A caller that
// changes its slice after the start changes nothing.
func TestLiveDefaultsCopied(t *testing.T) {
	defs := []rules.DefaultGrant{{Repo: "me/app", Permission: rules.PermRead, Remote: "origin"}}
	h := newHarness(t, withRules(rules.Config{Defaults: defs}))
	defs[0].Repo = "x/y"
	if code, body := h.send("GET", "https://api.github.com/repos/me/app/pulls", "", ""); code != 200 {
		t.Errorf("me/app: got %d %q", code, body)
	}
	h.add("o/r", "read", false)
	if code, _ := h.send("GET", "https://api.github.com/repos/x/y/pulls", "", ""); code != 403 {
		t.Errorf("x/y: got %d", code)
	}
}

func defaultCount(h *harness) int {
	return h.p.Kind().(control.Defaulter).DefaultCount()
}

// list and ps show the active default grants. A rule that lowers a default
// does not hide it. A level of no is not shown.
func TestLiveListShowsDefaults(t *testing.T) {
	want := []ListDefault{
		{Repo: "me/app", Permissions: "write", Remote: "origin"},
		{Repo: "up/app", Permissions: "read", Remote: "upstream"},
	}
	// Default grants only, no section.
	h := newHarness(t, withRules(rules.Config{Defaults: liveDefaults}))
	if got := h.list(); got.Section || len(got.Rules) != 0 || !reflect.DeepEqual(got.Defaults, want) {
		t.Errorf("default only: %+v", got)
	}
	if n, ok := h.p.Kind().Count(); ok || n != 0 || defaultCount(h) != 2 {
		t.Errorf("default only count: %d %v %d", n, ok, defaultCount(h))
	}
	// Rules plus defaults, and a rule that lowers a default.
	h.add("me/app", "read", false)
	got := h.list()
	if len(got.Rules) != 1 || got.Rules[0].Match != "me/app" || !reflect.DeepEqual(got.Defaults, want) {
		t.Errorf("rule lowers default: %+v", got)
	}
	if n, ok := h.p.Kind().Count(); !ok || n != 1 || defaultCount(h) != 2 {
		t.Errorf("count: %d %v %d", n, ok, defaultCount(h))
	}
	// Every level no: nothing to show.
	h = newHarness(t, withRules(rules.Config{Defaults: []rules.DefaultGrant{
		{Repo: "me/app", Permission: "no", Remote: "origin"},
	}}))
	if got := h.list(); len(got.Defaults) != 0 || defaultCount(h) != 0 {
		t.Errorf("no: %+v %d", got, defaultCount(h))
	}
}

// A cut remote name of odd bytes keeps its closing quote and marker.
func TestLiveListLongRemote(t *testing.T) {
	name := currentrepo.EscapeName(strings.Repeat("\xff", 70))
	h := newHarness(t, withRules(rules.Config{Defaults: []rules.DefaultGrant{
		{Repo: "me/app", Permission: rules.PermRead, Remote: name},
	}}))
	got := h.list()
	if len(got.Defaults) != 1 || got.Defaults[0].Remote != name {
		t.Fatalf("remote cut: %+v", got.Defaults)
	}
	if r := got.Defaults[0].Remote; !strings.HasSuffix(r, `"...`) || len(r) < 200 {
		t.Errorf("remote %q", r)
	}
}

// The remove result says whether a default grant stays.
func TestLiveRemoveLastRuleDefaults(t *testing.T) {
	for _, tc := range []struct {
		defs []rules.DefaultGrant
		want int
	}{{liveDefaults, 2}, {nil, 0}} {
		h := newHarness(t, withRules(rules.Config{
			HasSection: true,
			Rules:      []rules.Rule{{Match: "o/r", Permission: rules.PermRead}},
			Defaults:   tc.defs,
		}))
		res, err := h.remove("o/r")
		if err != nil || res.Left != 0 || res.Defaults != tc.want {
			t.Errorf("%d defaults: %+v %v", len(tc.defs), res, err)
		}
	}
}

// Placeholder rules added and removed in a session resolve against the
// sets of the start. A remove can widen access. A bad placeholder is a
// usage error.
func TestLivePlaceholders(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{
		HasSection: true,
		Rules:      []rules.Rule{{Match: "@origin", Permission: rules.PermRead}},
		Sets:       map[string][]string{"@origin": {"me/app"}, "@remotes": {"me/app", "up/app"}},
	}))
	release := func(repo string) (int, string) {
		return h.send("POST", "https://api.github.com/repos/"+repo+"/releases", "application/json", "{}")
	}
	if res := h.add("@remotes", "write", true); res.Number != 2 {
		t.Errorf("add: %+v", res)
	}
	if code, body := release("up/app"); code != 200 {
		t.Errorf("up/app: got %d %q", code, body)
	}
	code, body := release("me/app")
	if want := denyPre + "POST /repos/me/app/releases needs permission write, rule 1 (@origin) grants read\n"; code != 403 || body != want {
		t.Errorf("me/app: got %d %q", code, body)
	}
	h.wantLog("control: github rules 1=@origin:read 2=@remotes:write",
		"ghproxy: deny POST api.github.com /repos/me/app/releases rule=rest-write-releases need=write cfg=1")

	if _, err := h.remove("@origin"); err != nil {
		t.Fatal(err)
	}
	if code, body := release("me/app"); code != 200 {
		t.Errorf("me/app after remove: got %d %q", code, body)
	}

	raw, _ := json.Marshal(AddArgs{Match: "@Origin", Permissions: "read"})
	_, err := h.p.Kind().Add(context.Background(), raw)
	wantCode(t, err, control.CodeUsage)
	_, err = h.remove("@upstream")
	wantCode(t, err, control.CodeUsage)
}
