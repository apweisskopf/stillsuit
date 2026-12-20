package tfc

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const personal = "personal-token-for-tests"

var (
	teamA = Team{"example-org", "team-a"}
	teamB = Team{"example-org", "team-b"}
	// expires is the expired-at of every mint answer of the fake.
	expires = time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)
)

type request struct {
	method, path, query string
	header              http.Header
	body                []byte
}

// fake is TFC on a TLS test server. Error answers quote the
// token that was sent.
type fake struct {
	mu   sync.Mutex
	reqs []request
	// fail maps "METHOD /api/v2/path" to the status of the answer. -1
	// waits until the request is cancelled.
	fail    map[string]int
	service bool
	n       int
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.reqs = append(f.reqs, request{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), body})
	status, failed := f.fail[r.Method+" "+r.URL.Path]
	f.n++
	n := f.n
	f.mu.Unlock()
	sent := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	answer := func(status int, v any) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	fail := func(status int) {
		answer(status, map[string]any{"errors": []map[string]string{{"title": "failed", "detail": "rejected token " + sent}}})
	}
	switch {
	case status == -1:
		<-r.Context().Done()
	case failed:
		fail(status)
	case sent != personal:
		fail(http.StatusUnauthorized)
	case r.URL.Path == "/api/v2/account/details":
		answer(200, map[string]any{"data": map[string]any{"attributes": map[string]any{"username": "example-user", "is-service-account": f.service}}})
	case r.URL.Path == "/api/v2/organizations/example-org/teams":
		var data []map[string]any
		for _, name := range []string{"team-a-x", "team-a", "team-b"} {
			data = append(data, map[string]any{"id": "id-" + name, "attributes": map[string]string{"name": name}})
		}
		answer(200, map[string]any{"data": data})
	case r.Method == http.MethodPost:
		answer(201, map[string]any{"data": map[string]any{"id": "at-" + strconv.Itoa(n), "attributes": map[string]string{
			"token": "team-token-" + strconv.Itoa(n), "expired-at": "2026-12-20T20:00:00Z"}}})
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		fail(http.StatusNotFound)
	}
}

func (f *fake) requests() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.reqs...)
}

type env struct {
	f         *fake
	s         *Session
	home, dir string
	log       bytes.Buffer
	secrets   []string
}

// setup starts the fake and a session whose home holds the personal
// token file with content creds.
func setup(t *testing.T, creds string) *env {
	t.Helper()
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
	e := &env{f: &fake{fail: map[string]int{}}, home: t.TempDir()}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(e.f.serve))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	setVar(t, &apiHost, srv.Listener.Addr().String())
	setVar(t, &now, func() time.Time { return time.Date(2026, 12, 20, 9, 40, 0, 0, time.UTC) })
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	if creds != "" {
		os.Mkdir(filepath.Join(e.home, ".terraform.d"), 0o700)
		if err := os.WriteFile(filepath.Join(e.home, ".terraform.d", "credentials.tfrc.json"), []byte(creds), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e.dir = filepath.Join(t.TempDir(), "tfc")
	var err error
	e.s, err = New(Config{
		Home: e.home, Dir: e.dir, SessionID: "4182736451", Log: &e.log,
		OnSecret: func(s string) { e.secrets = append(e.secrets, s) },
		roots:    roots,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e.check(t, e.log.String())
		entries, _ := os.ReadDir(e.dir)
		for _, d := range entries {
			e.check(t, d.Name())
		}
	})
	return e
}

// setVar sets *p to v until the end of the test.
func setVar[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func credsFor(tok string) string {
	return `{"credentials": {"app.terraform.io": {"token": "` + tok + `"}}, "other": 1}`
}

// check fails when a text holds the personal token.
func (e *env) check(t *testing.T, texts ...string) {
	t.Helper()
	for _, s := range texts {
		if strings.Contains(s, personal) {
			t.Errorf("personal token in %q", s)
		}
	}
}

func (e *env) file(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(e.dir, name)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Errorf("%s mode %v", name, fi.Mode().Perm())
	}
	return string(b)
}

func wantErr(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want %q", err, want)
	}
}

func TestNoLogin(t *testing.T) {
	for name, creds := range map[string]string{
		"missing":  "",
		"bad json": `{"credentials": "` + personal,
		"no entry": `{"credentials": {"app.eu.terraform.io": {"token": "` + personal + `"}}}`,
		"space":    credsFor(personal + " x"),
	} {
		e := setup(t, creds)
		_, err := e.s.Add(context.Background(), teamA)
		if err == nil || err.Error() != "tfc: no TFC login on this host. Run terraform login" {
			t.Errorf("%s: got %v", name, err)
		}
		if n := len(e.f.requests()); n != 0 {
			t.Errorf("%s: %d requests", name, n)
		}
	}
}

func TestAccountCheck(t *testing.T) {
	e := setup(t, credsFor("other-token"))
	_, err := e.s.Add(context.Background(), teamA)
	wantErr(t, err, "HCP Terraform rejected your login (401). Run terraform login")

	e = setup(t, credsFor(personal))
	e.f.service = true
	_, err = e.s.Add(context.Background(), teamA)
	wantErr(t, err, "is not a user token")
}

// Lookup by exact name, mint with the plural path and the verbatim body,
// the files and the header of every request.
func TestAdd(t *testing.T) {
	e := setup(t, credsFor(personal))
	got, err := e.s.Add(context.Background(), teamA)
	if err != nil {
		t.Fatal(err)
	}
	// The expiry of the answer, not the one asked for.
	if !got.Equal(expires) {
		t.Errorf("expires %v", got)
	}
	reqs := e.f.requests()
	if len(reqs) != 3 {
		t.Fatalf("%d requests", len(reqs))
	}
	if r := reqs[1]; r.path != "/api/v2/organizations/example-org/teams" || r.query != "filter%5Bnames%5D=team-a" {
		t.Errorf("lookup %s?%s", r.path, r.query)
	}
	mint := reqs[2]
	if mint.method != http.MethodPost || mint.path != "/api/v2/teams/id-team-a/authentication-tokens" ||
		mint.header.Get("Content-Type") != "application/vnd.api+json" {
		t.Errorf("mint %s %s %v", mint.method, mint.path, mint.header)
	}
	var body struct {
		Data struct {
			Type       string            `json:"type"`
			Attributes map[string]string `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(mint.body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.Type != "authentication-tokens" || len(body.Data.Attributes) != 2 ||
		body.Data.Attributes["description"] != "stillsuit example-user 4182736451" ||
		body.Data.Attributes["expired-at"] != "2026-12-20T21:40:00Z" {
		t.Errorf("mint body %s", mint.body)
	}
	for _, r := range reqs {
		for k, v := range r.header {
			if strings.Contains(strings.Join(v, " "), personal) && k != "Authorization" {
				t.Errorf("token in header %s", k)
			}
		}
		if r.header.Get("Authorization") != "Bearer "+personal || strings.Contains(r.query, personal) {
			t.Errorf("%s %s: bad auth", r.method, r.path)
		}
	}
	team := `{"credentials":{"app.terraform.io":{"token":"team-token-3"}}}` + "\n"
	if got := e.file(t, "example-org.team-a.tfrc.json"); got != team {
		t.Errorf("team file %q", got)
	}
	if got := e.file(t, "default.tfrc.json"); got != team {
		t.Errorf("default file %q", got)
	}
	if want := `tfc: token minted team=example-org/team-a id=at-3 description="stillsuit example-user 4182736451" expires=2026-12-20T20:00:00Z`; !strings.Contains(e.log.String(), want) {
		t.Errorf("log %q", e.log.String())
	}
	if strings.Join(e.secrets, " ") != personal+" team-token-3" {
		t.Errorf("secrets %q", e.secrets)
	}
}

func TestMintErrors(t *testing.T) {
	for _, tc := range []struct {
		team   Team
		status int
		want   string
	}{
		{Team{"example-org", "team-c"}, 0, "tfc: team example-org/team-c not found. Check the name and that you are a member"},
		{Team{"other-org", "team-a"}, 0, "tfc: organization other-org not found, or you cannot see it"},
		{teamA, 403, `you may not create tokens for team example-org/team-a (403). You must be a member, and the team needs "Allow member token management"`},
		{teamA, 422, "tfc: team example-org/team-a: POST /api/v2/teams/id-team-a/authentication-tokens: 422 Unprocessable Entity: rejected token [token]"},
	} {
		e := setup(t, credsFor(personal))
		if tc.status != 0 {
			e.f.fail["POST /api/v2/teams/id-team-a/authentication-tokens"] = tc.status
		}
		_, err := e.s.Add(context.Background(), tc.team)
		wantErr(t, err, tc.want)
		e.check(t, err.Error())
	}
}

func TestDefaultRule(t *testing.T) {
	e := setup(t, credsFor(personal))
	if fi, err := os.Stat(e.dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v %v", fi, err)
	}
	if got := e.file(t, "default.tfrc.json"); got != "{}\n" {
		t.Errorf("no team: %q", got)
	}
	ctx := context.Background()
	for _, team := range []Team{teamA, teamB} {
		if _, err := e.s.Add(ctx, team); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.file(t, "default.tfrc.json"); got != "{}\n" {
		t.Errorf("two teams: %q", got)
	}
	if err := e.s.Remove(ctx, teamA); err != nil {
		t.Fatal(err)
	}
	if got, want := e.file(t, "default.tfrc.json"), e.file(t, "example-org.team-b.tfrc.json"); got != want {
		t.Errorf("one team left: %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "example-org.team-a.tfrc.json")); !os.IsNotExist(err) {
		t.Errorf("team file stays: %v", err)
	}
	if !strings.Contains(e.log.String(), "tfc: token deleted team=example-org/team-a id=at-3\n") {
		t.Errorf("log %q", e.log.String())
	}
}

func TestDuplicateAdd(t *testing.T) {
	e := setup(t, credsFor(personal))
	ctx := context.Background()
	if _, err := e.s.Add(ctx, teamA); err != nil {
		t.Fatal(err)
	}
	n := len(e.f.requests())
	_, err := e.s.Add(ctx, teamA)
	wantErr(t, err, "tfc: team example-org/team-a is already in this session. Run stillsuit remove tfc example-org/team-a first")
	if len(e.f.requests()) != n {
		t.Error("a call was made")
	}
}

// A failed write after the mint runs the remove path.
func TestWriteFailure(t *testing.T) {
	e := setup(t, credsFor(personal))
	teamFile := filepath.Join(e.dir, "example-org.team-a.tfrc.json")
	if err := os.Mkdir(teamFile, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Add(context.Background(), teamA); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(teamFile); !os.IsNotExist(err) {
		t.Errorf("team file stays: %v", err)
	}
	if got := e.file(t, "default.tfrc.json"); got != "{}\n" {
		t.Errorf("default %q", got)
	}
	reqs := e.f.requests()
	if last := reqs[len(reqs)-1]; last.method != http.MethodDelete || last.path != "/api/v2/authentication-tokens/at-3" {
		t.Errorf("last request %s %s", last.method, last.path)
	}
}

func TestDelete(t *testing.T) {
	for _, status := range []int{404, 500} {
		e := setup(t, credsFor(personal))
		ctx := context.Background()
		if _, err := e.s.Add(ctx, teamA); err != nil {
			t.Fatal(err)
		}
		e.f.fail["DELETE /api/v2/authentication-tokens/at-3"] = status
		err := e.s.Remove(ctx, teamA)
		if status == 404 {
			if err != nil {
				t.Errorf("404: %v", err)
			}
			continue
		}
		wantErr(t, err, "tfc: team example-org/team-a: delete of token at-3 failed, it stays valid until "+
			Clock(expires)+": DELETE /api/v2/authentication-tokens/at-3: 500")
		e.check(t, err.Error())
		if !strings.Contains(e.log.String(), "tfc: token delete failed team=example-org/team-a id=at-3 err=") {
			t.Errorf("log %q", e.log.String())
		}
	}
}

func TestDeleteAllBudget(t *testing.T) {
	setVar(t, &deleteBudget, 200*time.Millisecond)
	e := setup(t, credsFor(personal))
	for _, team := range []Team{teamA, teamB} {
		if _, err := e.s.Add(context.Background(), team); err != nil {
			t.Fatal(err)
		}
	}
	e.f.fail["DELETE /api/v2/authentication-tokens/at-3"] = -1
	e.f.fail["DELETE /api/v2/authentication-tokens/at-6"] = -1
	var stderr bytes.Buffer
	start := time.Now()
	e.s.DeleteAll(context.Background(), &stderr)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %s", d)
	}
	if lines := strings.Count(stderr.String(), "stays valid until"); lines != 2 {
		t.Errorf("stderr %q", stderr.String())
	}
	e.check(t, stderr.String())
}
