package ghproxy

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"stillsuit/internal/ghproxy/rules"
)

const (
	refsPath  = "/o/r.git/info/refs?service=git-upload-pack"
	fetchPath = "/o/r.git/git-upload-pack"
)

// noRuleConfigs have no rule for o/r. The value is the deny reason.
var noRuleConfigs = []struct {
	name string
	rc   rules.Config
	why  string
}{
	{"no section", rules.Config{}, "no github section in the config"},
	{"empty list", rules.Config{HasSection: true}, "no github rule matches o/r"},
	{"other rule", rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "x/*", Permission: rules.PermWrite}}}, "no github rule matches o/r"},
}

// fetch sends one git request on github.com with credentials of the client.
func (h *harness) fetch(method, path, body string) (*http.Response, string) {
	h.t.Helper()
	req, _ := http.NewRequest(method, "https://github.com"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Basic Y2xpZW50OmNsaWVudA==")
	req.Header.Set("Cookie", "a=b")
	resp, err := h.client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// A clone or fetch with no matching rule goes to GitHub without the token
// and without the credentials of the client. A matching rule keeps the token.
func TestFetchToken(t *testing.T) {
	configs := append(noRuleConfigs[:len(noRuleConfigs):len(noRuleConfigs)], struct {
		name string
		rc   rules.Config
		why  string
	}{name: "rule", rc: readAll})
	for _, c := range configs {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, withRules(c.rc))
			for _, r := range []struct{ method, path, body string }{{"GET", refsPath, ""}, {"POST", fetchPath, "0000"}} {
				if resp, body := h.fetch(r.method, r.path, r.body); resp.StatusCode != 200 || body != "upstream ok github.com" {
					t.Errorf("%s: got %d %q", r.method, resp.StatusCode, body)
				}
			}
			reqs := h.up.requests()
			if len(reqs) != 2 {
				t.Fatalf("upstream saw %d requests", len(reqs))
			}
			for _, r := range reqs {
				var want []string
				if c.why == "" {
					want = []string{"Basic " + basicToken(testToken)}
				}
				if got := r.Header.Values("Authorization"); fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("%s: Authorization = %q, want %q", r.URI, got, want)
				}
				if r.Header.Get("Cookie") != "" || strings.Contains(fmt.Sprint(r), testToken) {
					t.Errorf("%s: credentials in %+v", r.URI, r)
				}
			}
			if string(reqs[1].Body) != "0000" {
				t.Errorf("fetch body = %q", reqs[1].Body)
			}
			fields := " cfg=none token=none"
			if c.why == "" {
				fields = " cfg=1"
			}
			h.wantLog("ghproxy: allow GET github.com /o/r.git/info/refs rule=git-upload-pack-refs"+fields,
				"ghproxy: allow POST github.com /o/r.git/git-upload-pack rule=git-upload-pack"+fields)
		})
	}
}

// answer makes the upstream answer every request with status and counts
// the requests.
func (h *harness) answer(status int) *int {
	n := new(int)
	h.up.hook = func(w http.ResponseWriter, r *http.Request) bool {
		*n++
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		w.Header().Set("Location", "https://github.com/o/new.git")
		w.WriteHeader(status)
		io.WriteString(w, "from GitHub")
		return true
	}
	return n
}

// A refusal of GitHub becomes a deny. Nothing of GitHub's answer passes and
// there is no second try with the token.
func TestFetchRefused(t *testing.T) {
	for _, c := range noRuleConfigs {
		for _, status := range []int{401, 403, 404, 429} {
			t.Run(fmt.Sprint(c.name, " ", status), func(t *testing.T) {
				g := &ghLogin{tok: "gho_second"}
				h := newHarness(t, func(cfg *Config) {
					cfg.Rules = c.rc
					cfg.ReadToken = g.read
				})
				n := h.answer(status)
				answer := h.up.hook
				h.up.hook = func(w http.ResponseWriter, r *http.Request) bool {
					if got := r.Header.Get("Authorization"); got != "" {
						t.Errorf("%s: Authorization = %q", r.RequestURI, got)
					}
					return answer(w, r)
				}
				for _, r := range []struct{ method, path string }{{"GET", refsPath}, {"POST", fetchPath}} {
					resp, body := h.fetch(r.method, r.path, "")
					path, _, _ := strings.Cut(r.path, "?")
					want := denyPre + r.method + " " + path + ", " + c.why + ", and GitHub refused it without a token\n"
					if resp.StatusCode != 403 || body != want {
						t.Errorf("got %d %q, want %q", resp.StatusCode, body, want)
					}
					if ct := resp.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
						t.Errorf("Content-Type = %q", ct)
					}
					if resp.Header.Get("WWW-Authenticate") != "" || resp.Header.Get("Location") != "" {
						t.Errorf("headers of GitHub passed: %v", resp.Header)
					}
				}
				if *n != 2 || g.count() != 0 {
					t.Errorf("upstream saw %d requests, want 2, after %d token reads, want 0", *n, g.count())
				}
				h.wantLog("ghproxy: allow GET github.com /o/r.git/info/refs rule=git-upload-pack-refs cfg=none token=none",
					fmt.Sprintf("ghproxy: deny GET github.com /o/r.git/info/refs rule=git-upload-pack-refs cfg=none token=none status=%d", status))
			})
		}
	}
}

// Answers that are no refusal pass as for a fetch with a rule. With a rule,
// a refusal passes too and is not tried again without the token.
func TestFetchOtherAnswers(t *testing.T) {
	for _, c := range []struct {
		rc     rules.Config
		status int
	}{{rules.Config{}, 301}, {rules.Config{}, 500}, {rules.Config{}, 503}, {readAll, 401}, {readAll, 404}} {
		h := newHarness(t, withRules(c.rc))
		n := h.answer(c.status)
		resp, body := h.fetch("GET", refsPath, "")
		if resp.StatusCode != c.status || body != "from GitHub" || resp.Header.Get("Location") == "" || *n != 1 {
			t.Errorf("%d: got %d %q %v after %d requests", c.status, resp.StatusCode, body, resp.Header, *n)
		}
	}
}

// Everything but clone and fetch still needs a rule. GitHub is not contacted.
func TestNoRuleStillDenied(t *testing.T) {
	for _, c := range noRuleConfigs {
		h := newHarness(t, withRules(c.rc))
		for _, r := range []struct{ method, url, body string }{
			{"GET", "https://github.com/o/r.git/info/refs?service=git-receive-pack", ""},
			{"POST", "https://github.com/o/r.git/git-receive-pack", pushBody(oidA + " " + oidA + " refs/heads/x")},
			{"GET", "https://github.com/o/r.git/info/refs", ""},
			{"GET", "https://github.com/o/r.git/info/refs?service=git-upload-pack&x=1", ""},
			{"POST", "https://github.com/o/r.git/git-upload-pack?x=1", ""},
			{"POST", "https://github.com/o/r.git/info/lfs/objects/batch", "{}"},
			{"GET", "https://github.com/o/r", ""},
			{"GET", "https://api.github.com/repos/o/r", ""},
			{"GET", "https://api.github.com/search/issues?q=repo:o/r", ""},
			{"POST", gqlURL, `{"query":"query { repository(owner: \"o\", name: \"r\") { name } }"}`},
		} {
			if code, body := h.send(r.method, r.url, "application/json", r.body); code != 403 || !strings.Contains(body, denyPre) || strings.Contains(body, "refused") {
				t.Errorf("%s: %s %s: got %d %q", c.name, r.method, r.url, code, body)
			}
		}
		if n := len(h.up.requests()); n != 0 || strings.Contains(h.log.String(), "allow") {
			t.Errorf("%s: upstream saw %d requests, log:\n%s", c.name, n, h.log.String())
		}
	}
}

// A rule change during the session changes how the next fetch is sent, also
// on an open connection.
func TestLiveFetchToken(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{}))
	c := h.openConn(hostGit)
	fetch := func(want string) {
		t.Helper()
		if code, body := c.get(refsPath); code != 200 {
			t.Fatalf("got %d %q", code, body)
		}
		reqs := h.up.requests()
		if got := reqs[len(reqs)-1].Header.Get("Authorization"); got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
	}
	fetch("")
	h.add("o/r", "read", false)
	fetch("Basic " + basicToken(testToken))
	if _, err := h.remove("o/r"); err != nil {
		t.Fatal(err)
	}
	fetch("")
}
