package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
)

const (
	mintPath   = "/api/v4/user/personal_access_tokens"
	listPath   = "/api/v4/projects"
	lookupPath = "/api/v4/personal_access_tokens"
)

// liveTest is a Live on the fake GitLab with the token file in a temp
// dir, set up as the app does.
type liveTest struct {
	t   *testing.T
	f   *fakeGitLab
	cfg Config
	l   *Live
	log *syncBuffer
}

// startLive opens a session with the projects team/app (4), team/lib (5)
// and other/x (6) and the rules, and writes the token file like the app.
func startLive(t *testing.T, rs ...ruleArg) *liveTest {
	t.Helper()
	return startLiveSets(t, nil, rs...)
}

// startLiveSets is startLive with placeholder sets.
func startLiveSets(t *testing.T, sets map[string][]string, rs ...ruleArg) *liveTest {
	t.Helper()
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"}, project{5, "team/lib"}, project{6, "other/x"})
	log := &syncBuffer{}
	var crs []config.GitLabRule
	for _, r := range rs {
		crs = append(crs, rule(r[0], r[1]))
	}
	cfg := f.testConfig(t, log, crs...)
	cfg.Sets = sets
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "gitlab"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg.TokenFile = TokenFile(dir)
	l, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if v := l.Value(); v != "" {
		if err := writeOnce(cfg.TokenFile, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	return &liveTest{t: t, f: f, cfg: cfg, l: l, log: log}
}

type ruleArg [2]string

func (lt *liveTest) add(match, perm string, last bool) (AddResult, error) {
	lt.t.Helper()
	raw, _ := json.Marshal(AddArgs{Match: match, Permissions: perm, Last: last})
	return lt.addRaw(context.Background(), raw)
}

func (lt *liveTest) addRaw(ctx context.Context, raw json.RawMessage) (AddResult, error) {
	lt.t.Helper()
	out, err := lt.l.Add(ctx, raw)
	var res AddResult
	if err == nil {
		if err := json.Unmarshal(out, &res); err != nil {
			lt.t.Fatal(err)
		}
	}
	return res, err
}

func (lt *liveTest) remove(matches ...string) (RemoveResult, error) {
	lt.t.Helper()
	return lt.removeCtx(context.Background(), matches...)
}

func (lt *liveTest) removeCtx(ctx context.Context, matches ...string) (RemoveResult, error) {
	lt.t.Helper()
	raw, _ := json.Marshal(RemoveArgs{Matches: matches})
	out, err := lt.l.Remove(ctx, raw)
	var res RemoveResult
	if err == nil {
		if err := json.Unmarshal(out, &res); err != nil {
			lt.t.Fatal(err)
		}
	}
	return res, err
}

// tokenFile returns the token file, "-" when it does not exist.
func (lt *liveTest) tokenFile() string {
	lt.t.Helper()
	b, err := os.ReadFile(lt.cfg.TokenFile)
	if os.IsNotExist(err) {
		return "-"
	}
	if err != nil {
		lt.t.Fatal(err)
	}
	return string(b)
}

func (lt *liveTest) active(id int64) bool {
	tk, ok := lt.f.token(id)
	return ok && tk.Active
}

func (lt *liveTest) rules() []ListRule {
	lt.t.Helper()
	return listOf(lt.t, lt.l).Rules
}

// mintNames returns the token names of the mint requests.
func (lt *liveTest) mintNames() []string {
	var out []string
	for _, r := range lt.f.requestsTo(http.MethodPost, mintPath) {
		var m mintRequest
		json.Unmarshal(r.Body, &m)
		out = append(out, m.Name)
	}
	return out
}

// mintIDs returns the project ids per entry of the last mint.
func (lt *liveTest) lastMintIDs() [][]int64 {
	lt.t.Helper()
	mints := lt.f.requestsTo(http.MethodPost, mintPath)
	var m mintRequest
	if err := json.Unmarshal(mints[len(mints)-1].Body, &m); err != nil {
		lt.t.Fatal(err)
	}
	var out [][]int64
	for _, s := range m.GranularScopes {
		if s.Access != "user" {
			out = append(out, s.ProjectIDs)
		}
	}
	return out
}

// failWith makes the requests with this method and path prefix answer
// status, the first n times, or always with n < 0.
func (lt *liveTest) failWith(method, prefix string, status, n int) {
	var mu sync.Mutex
	lt.f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != method || !strings.HasPrefix(r.URL.Path, prefix) {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		if n == 0 {
			return false
		}
		n--
		writeJSON(w, status, map[string]string{"message": "boom"})
		return true
	})
}

// failCode checks a failed change: exit code 1 and the fail line.
func (lt *liveTest) failCode(err error, line string) *control.Error {
	lt.t.Helper()
	var ce *control.Error
	if !errors.As(err, &ce) || ce.Code != control.CodeFailed {
		lt.t.Fatalf("got %v, want a failed change", err)
	}
	if !strings.Contains(lt.log.String(), line+"\n") {
		lt.t.Errorf("no %q in log:\n%s", line, lt.log.String())
	}
	return ce
}

// noSecrets checks that the log and the texts hold no token.
func (lt *liveTest) noSecrets(texts ...string) {
	lt.t.Helper()
	all := append([]string{lt.log.String()}, texts...)
	for _, s := range all {
		if strings.Contains(s, "glpat-") {
			lt.t.Errorf("token in %q", s)
		}
	}
}

func TestAddSwapsToken(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	res, err := lt.add("Team/Lib", "write", false)
	if err != nil {
		t.Fatal(err)
	}
	want := AddResult{Number: 1, Rule: ListRule{"Team/Lib", "write", SourceAdded}, Read: 1, Write: 1}
	if !reflect.DeepEqual(res, want) {
		t.Errorf("result %+v", res)
	}
	if got := lt.rules(); !reflect.DeepEqual(got, []ListRule{{"Team/Lib", "write", "added"}, {"team/app", "read", "config"}}) {
		t.Errorf("rules %+v", got)
	}
	// The add lists the projects again and mints token 2.
	if n := len(lt.f.requestsTo(http.MethodGet, listPath)); n != 2 {
		t.Errorf("%d project lists", n)
	}
	if got := lt.mintNames(); !reflect.DeepEqual(got, []string{"stillsuit-s1", "stillsuit-s1-2"}) {
		t.Errorf("mints %v", got)
	}
	if got := lt.lastMintIDs(); !reflect.DeepEqual(got, [][]int64{{4}, {5}}) {
		t.Errorf("mint ids %v", got)
	}
	if lt.tokenFile() != sessionTokenFor(902) || lt.l.Value() != sessionTokenFor(902) {
		t.Errorf("token file %q", lt.tokenFile())
	}
	if lt.active(901) || !lt.active(902) {
		t.Error("old token not revoked or new one not active")
	}
	if recordExists(lt.cfg.Home, "s1") {
		t.Error("old record kept")
	}
	if r := readRecordFile(t, lt.cfg.Home, "s1-2"); r.ID != 902 || r.Name != "stillsuit-s1-2" || r.Session != "s1" || r.ExpiresAt != "2026-03-12" {
		t.Errorf("record %+v", r)
	}
	// The change first, then its mint and revoke lines.
	log := lt.log.String()
	tail := log[strings.Index(log, "control: add gitlab"):]
	wantTail := "control: add gitlab 1=Team/Lib:write\n" +
		"control: gitlab rules 1=Team/Lib:write 2=team/app:read\n" +
		"gitlab: read team/app\n" +
		"gitlab: write team/lib\n" +
		"gitlab: token minted id=902 name=stillsuit-s1-2 expires=2026-03-12 read=1 write=1\n" +
		"gitlab: revoke name=stillsuit-s1 id=901 revoked\n"
	if tail != wantTail {
		t.Errorf("log tail:\n%s", tail)
	}
	lt.noSecrets()
	// Close revokes the current token.
	if err := lt.l.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if lt.active(902) || recordExists(lt.cfg.Home, "s1-2") {
		t.Error("current token not revoked at exit")
	}
}

func TestAddLastAndReplace(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"}, ruleArg{"other/*", "read"})
	res, err := lt.add("TEAM/APP", "write", true)
	if err != nil {
		t.Fatal(err)
	}
	want := AddResult{Number: 2, Rule: ListRule{"TEAM/APP", "write", SourceAdded},
		Replaced: []ListRule{{"team/app", "read", "config"}}, Read: 1, Write: 1}
	if !reflect.DeepEqual(res, want) {
		t.Errorf("result %+v", res)
	}
	if got := lt.rules(); !reflect.DeepEqual(got, []ListRule{{"other/*", "read", "config"}, {"TEAM/APP", "write", "added"}}) {
		t.Errorf("rules %+v", got)
	}
	if !strings.Contains(lt.log.String(), "control: add gitlab 2=TEAM/APP:write\ncontrol: gitlab rules 1=other/*:read 2=TEAM/APP:write\n") {
		t.Errorf("log:\n%s", lt.log.String())
	}
}

func TestAddNoProject(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	_, err := lt.add("nobody/here", "write", false)
	ce := lt.failCode(err, "control: fail add gitlab nobody/here reason=no-project")
	if !strings.Contains(ce.Message, "nobody/here matches no project") {
		t.Errorf("message %q", ce.Message)
	}
	// Nothing changes: rules, token, no mint.
	if got := lt.rules(); len(got) != 1 {
		t.Errorf("rules %+v", got)
	}
	if len(lt.mintNames()) != 1 || lt.tokenFile() != sessionTokenFor(901) || !lt.active(901) {
		t.Error("token changed")
	}
	if strings.Contains(lt.log.String(), "control: add gitlab") || strings.Contains(lt.log.String(), "control: gitlab rules") {
		t.Error("a failed add has no add and rules lines")
	}
	// A rule at the end behind a wider rule matches no project too.
	if _, err := lt.add("team/*", "write", false); err != nil {
		t.Fatal(err)
	}
	_, err = lt.add("team/lib", "read", true)
	ce = lt.failCode(err, "control: fail add gitlab team/lib reason=no-project")
	if ce.Message != "the rule team/lib matches no project that an earlier rule does not take" {
		t.Errorf("message %q", ce.Message)
	}
}

func TestAddListFails(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	lt.failWith(http.MethodGet, listPath, 500, -1)
	_, err := lt.add("team/lib", "write", false)
	ce := lt.failCode(err, "control: fail add gitlab team/lib reason=gitlab-api")
	if !strings.Contains(ce.Message, "GET /api/v4/projects: 500") {
		t.Errorf("message %q", ce.Message)
	}
	if len(lt.rules()) != 1 || lt.tokenFile() != sessionTokenFor(901) || !lt.active(901) || len(lt.mintNames()) != 1 {
		t.Error("add not undone")
	}
}

func TestAddMintFails(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	lt.failWith(http.MethodPost, mintPath, 500, 1)
	_, err := lt.add("team/lib", "write", false)
	ce := lt.failCode(err, "control: fail add gitlab team/lib reason=gitlab-api")
	if !strings.Contains(ce.Message, "POST /api/v4/user/personal_access_tokens: 500") {
		t.Errorf("message %q", ce.Message)
	}
	if len(lt.rules()) != 1 || lt.tokenFile() != sessionTokenFor(901) || !lt.active(901) {
		t.Error("add not undone")
	}
	// The pending record is looked up by its exact name. No token has it,
	// so the record stays until it expires.
	if n := len(lt.f.requestsTo(http.MethodGet, lookupPath)); n != 1 {
		t.Errorf("%d lookups", n)
	}
	if !recordExists(lt.cfg.Home, "s1-2") {
		t.Error("pending record gone")
	}
	// Number 2 is used up. The next add mints 3.
	if _, err := lt.add("team/lib", "write", false); err != nil {
		t.Fatal(err)
	}
	if got := lt.mintNames(); !reflect.DeepEqual(got, []string{"stillsuit-s1", "stillsuit-s1-2", "stillsuit-s1-3"}) {
		t.Errorf("mints %v", got)
	}
	lt.noSecrets(ce.Message)
}

// A mint that GitLab created but that never answered is found by name and
// revoked.
func TestAddMintMaybeMinted(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	old := callTimeout
	callTimeout = 300 * time.Millisecond
	t.Cleanup(func() { callTimeout = old })
	lt.f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		var m mintRequest
		json.NewDecoder(r.Body).Decode(&m)
		lt.f.mu.Lock()
		lt.f.nextID++
		lt.f.tokens = append(lt.f.tokens, fakePAT{ID: lt.f.nextID, Name: m.Name, Active: true})
		lt.f.mu.Unlock()
		<-r.Context().Done()
		return true
	})
	_, err := lt.add("team/lib", "write", false)
	lt.failCode(err, "control: fail add gitlab team/lib reason=gitlab-api")
	if lt.active(902) || recordExists(lt.cfg.Home, "s1-2") {
		t.Error("new token not revoked by name")
	}
	if !lt.active(901) || lt.tokenFile() != sessionTokenFor(901) {
		t.Error("old token changed")
	}
}

func TestAddTokenFileFails(t *testing.T) {
	boom := errors.New("disk full")
	t.Run("old token written back", func(t *testing.T) {
		lt := startLive(t, ruleArg{"team/app", "read"})
		calls := 0
		lt.l.writeFile = func(path, tok string) error {
			calls++
			if calls == 1 {
				os.WriteFile(path, []byte("cut"), 0o600)
				return boom
			}
			return writeTokenFile(path, tok)
		}
		_, err := lt.add("team/lib", "write", false)
		ce := lt.failCode(err, "control: fail add gitlab team/lib reason=token-file")
		if !strings.Contains(ce.Message, "disk full") || strings.Contains(ce.Message, "no GitLab token") {
			t.Errorf("message %q", ce.Message)
		}
		if lt.tokenFile() != sessionTokenFor(901) || !lt.active(901) || lt.active(902) {
			t.Error("old token not back or new token not revoked")
		}
		if recordExists(lt.cfg.Home, "s1-2") || !recordExists(lt.cfg.Home, "s1") || len(lt.rules()) != 1 {
			t.Error("add not undone")
		}
	})
	t.Run("write back fails", func(t *testing.T) {
		lt := startLive(t, ruleArg{"team/app", "read"})
		lt.l.writeFile = func(path, tok string) error {
			os.WriteFile(path, []byte("cut"), 0o600)
			return boom
		}
		_, err := lt.add("team/lib", "write", false)
		ce := lt.failCode(err, "control: fail add gitlab team/lib reason=token-file")
		if !strings.Contains(ce.Message, "no GitLab token in the container until the next change") {
			t.Errorf("message %q", ce.Message)
		}
		if lt.tokenFile() != "-" || lt.active(902) || !lt.active(901) {
			t.Error("cut file left or new token active")
		}
	})
	t.Run("no old token", func(t *testing.T) {
		lt := startLive(t)
		lt.l.writeFile = func(path, tok string) error {
			os.WriteFile(path, []byte("cut"), 0o600)
			return boom
		}
		_, err := lt.add("team/lib", "write", false)
		lt.failCode(err, "control: fail add gitlab team/lib reason=token-file")
		if lt.tokenFile() != "-" || lt.active(901) {
			t.Error("cut file left or new token active")
		}
	})
}

// A failed revoke of the old token keeps the add, warns and keeps the
// record. The next change retries it first, and so does Close.
func TestAddRevokeOldFails(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	lt.failWith(http.MethodDelete, lookupPath+"/901", 500, 2)
	res, err := lt.add("team/lib", "write", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "gitlab: revoke name=stillsuit-s1 id=901 failed, the record stays for the next change or the stop step: ") {
		t.Errorf("warnings %q", res.Warnings)
	}
	if lt.tokenFile() != sessionTokenFor(902) || !lt.active(901) || !recordExists(lt.cfg.Home, "s1") {
		t.Error("add not kept or old record gone")
	}
	if !strings.Contains(lt.log.String(), res.Warnings[0]+"\n") {
		t.Error("warning not in the log")
	}
	// The next change retries first. The retry fails again: one warning,
	// the change goes on.
	res, err = lt.add("other/x", "read", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "name=stillsuit-s1 id=901 failed") {
		t.Errorf("warnings %q", res.Warnings)
	}
	// The third change retries and works.
	if _, err := lt.remove("other/x"); err != nil {
		t.Fatal(err)
	}
	if lt.active(901) || recordExists(lt.cfg.Home, "s1") {
		t.Error("retry did not revoke")
	}
	dels := lt.f.requestsTo(http.MethodDelete, lookupPath+"/901")
	if len(dels) != 3 {
		t.Errorf("%d deletes of 901", len(dels))
	}
	lt.noSecrets()
}

// Close revokes the kept old records first, then the current token.
func TestCloseKeptRecordsFirst(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	lt.failWith(http.MethodDelete, lookupPath+"/901", 500, 1)
	if _, err := lt.add("team/lib", "write", false); err != nil {
		t.Fatal(err)
	}
	lt.f.setOverride(nil)
	before := len(lt.f.requests())
	if err := lt.l.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range lt.f.requests()[before:] {
		paths = append(paths, r.Method+" "+r.Path)
	}
	want := []string{"DELETE /api/v4/personal_access_tokens/901", "DELETE /api/v4/personal_access_tokens/902"}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("requests %v", paths)
	}
	if recordExists(lt.cfg.Home, "s1") || recordExists(lt.cfg.Home, "s1-2") {
		t.Error("records left")
	}
	// No change after Close. The command learns that the session is
	// ending.
	_, err := lt.add("other/x", "read", false)
	var ce *control.Error
	if !errors.As(err, &ce) || ce.Code != control.CodeEnding {
		t.Errorf("add after Close: %v", err)
	}
	if _, err := lt.remove("team/lib"); !errors.As(err, &ce) || ce.Code != control.CodeEnding {
		t.Errorf("remove after Close: %v", err)
	}
}

// Close returns one line per failed record and keeps them.
func TestCloseFailuresOneLineEach(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	lt.failWith(http.MethodDelete, lookupPath+"/901", 500, 1)
	if _, err := lt.add("team/lib", "write", false); err != nil {
		t.Fatal(err)
	}
	lt.failWith(http.MethodDelete, lookupPath, 500, -1)
	err := lt.l.Close(context.Background())
	if err == nil {
		t.Fatal("want an error")
	}
	lines := strings.Split(err.Error(), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "gitlab: revoke name=stillsuit-s1 id=901 failed, the record stays for the next start") ||
		!strings.HasPrefix(lines[1], "gitlab: revoke name=stillsuit-s1-2 id=902 failed") {
		t.Errorf("error %q", err)
	}
	if !recordExists(lt.cfg.Home, "s1") || !recordExists(lt.cfg.Home, "s1-2") {
		t.Error("records must stay")
	}
}

func setBudget(t *testing.T, d time.Duration) {
	old := changeBudget
	changeBudget = d
	t.Cleanup(func() { changeBudget = old })
}

// hold makes the requests with this method and path prefix wait until
// the client gives up.
func (lt *liveTest) hold(method, prefix string) {
	lt.f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != method || !strings.HasPrefix(r.URL.Path, prefix) {
			return false
		}
		<-r.Context().Done()
		return true
	})
}

func TestAddBudget(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	setBudget(t, 200*time.Millisecond)
	lt.hold(http.MethodGet, listPath)
	start := time.Now()
	_, err := lt.add("team/lib", "write", false)
	if time.Since(start) > 5*time.Second {
		t.Error("budget did not end the add")
	}
	ce := lt.failCode(err, "control: fail add gitlab team/lib reason=gitlab-api")
	if !strings.Contains(ce.Message, "time budget") {
		t.Errorf("message %q", ce.Message)
	}
	if len(lt.rules()) != 1 || lt.tokenFile() != sessionTokenFor(901) || !lt.active(901) {
		t.Error("add not undone")
	}
}

// The budget ends a mint. The undo has its own time and revokes the new
// token by name.
func TestAddBudgetInMint(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	setBudget(t, 300*time.Millisecond)
	lt.f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		var m mintRequest
		json.NewDecoder(r.Body).Decode(&m)
		lt.f.mu.Lock()
		lt.f.nextID++
		lt.f.tokens = append(lt.f.tokens, fakePAT{ID: lt.f.nextID, Name: m.Name, Active: true})
		lt.f.mu.Unlock()
		<-r.Context().Done()
		return true
	})
	_, err := lt.add("team/lib", "write", false)
	ce := lt.failCode(err, "control: fail add gitlab team/lib reason=gitlab-api")
	if !strings.Contains(ce.Message, "time budget") {
		t.Errorf("message %q", ce.Message)
	}
	if lt.active(902) || recordExists(lt.cfg.Home, "s1-2") {
		t.Error("new token not revoked")
	}
}

// A budget that runs out in the revoke of the old token keeps the add.
func TestAddBudgetInRevoke(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	setBudget(t, 500*time.Millisecond)
	lt.hold(http.MethodDelete, lookupPath)
	res, err := lt.add("team/lib", "write", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "name=stillsuit-s1 id=901 failed") {
		t.Errorf("warnings %q", res.Warnings)
	}
	if lt.tokenFile() != sessionTokenFor(902) || !recordExists(lt.cfg.Home, "s1") {
		t.Error("add not kept or record gone")
	}
}

func TestRemoveSwapsToken(t *testing.T) {
	lt := startLive(t, ruleArg{"team/lib", "write"}, ruleArg{"team/*", "read"})
	before := len(lt.f.requests())
	res, err := lt.remove("TEAM/LIB")
	if err != nil {
		t.Fatal(err)
	}
	want := RemoveResult{Removed: []ListRule{{"team/lib", "write", "config"}}, Read: 2}
	if !reflect.DeepEqual(res, want) {
		t.Errorf("result %+v", res)
	}
	// No project list. The old token goes before the mint.
	var paths []string
	for _, r := range lt.f.requests()[before:] {
		paths = append(paths, r.Method+" "+r.Path)
	}
	wantPaths := []string{"DELETE /api/v4/personal_access_tokens/901", "POST " + mintPath}
	if !reflect.DeepEqual(paths, wantPaths) {
		t.Errorf("requests %v", paths)
	}
	if got := lt.lastMintIDs(); !reflect.DeepEqual(got, [][]int64{{4, 5}}) {
		t.Errorf("mint ids %v", got)
	}
	if lt.tokenFile() != sessionTokenFor(902) || lt.active(901) || recordExists(lt.cfg.Home, "s1") {
		t.Error("token not swapped")
	}
	log := lt.log.String()
	tail := log[strings.Index(log, "control: remove gitlab"):]
	wantTail := "control: remove gitlab TEAM/LIB\n" +
		"control: gitlab rules 1=team/*:read\n" +
		"gitlab: revoke name=stillsuit-s1 id=901 revoked\n" +
		"gitlab: read team/app\n" +
		"gitlab: read team/lib\n" +
		"gitlab: token minted id=902 name=stillsuit-s1-2 expires=2026-03-12 read=2 write=0\n"
	if tail != wantTail {
		t.Errorf("log tail:\n%s", tail)
	}
	lt.noSecrets()
}

// A remove uses the project list of the start or of the last kept add.
func TestRemoveKeepsProjectList(t *testing.T) {
	lt := startLive(t, ruleArg{"team/lib", "write"}, ruleArg{"team/*", "read"})
	// A project created after the start is not covered by the remove.
	lt.f.addNamed(project{7, "team/new"})
	if _, err := lt.remove("team/lib"); err != nil {
		t.Fatal(err)
	}
	if got := lt.lastMintIDs(); !reflect.DeepEqual(got, [][]int64{{4, 5}}) {
		t.Errorf("mint ids %v", got)
	}
	// An add lists again and keeps the new list for the next remove.
	if _, err := lt.add("other/x", "write", false); err != nil {
		t.Fatal(err)
	}
	if got := lt.lastMintIDs(); !reflect.DeepEqual(got, [][]int64{{4, 5, 7}, {6}}) {
		t.Errorf("mint ids %v", got)
	}
	lt.f.addNamed(project{8, "team/newer"})
	if _, err := lt.remove("other/x"); err != nil {
		t.Fatal(err)
	}
	if got := lt.lastMintIDs(); !reflect.DeepEqual(got, [][]int64{{4, 5, 7}}) {
		t.Errorf("mint ids %v", got)
	}
}

func TestRemoveNoProjectLeft(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	res, err := lt.remove("team/app")
	if err != nil {
		t.Fatal(err)
	}
	if !res.NoProject || res.Read != 0 {
		t.Errorf("result %+v", res)
	}
	if lt.tokenFile() != "-" || lt.active(901) || len(lt.mintNames()) != 1 || lt.l.Value() != "" {
		t.Error("token left or minted")
	}
	if !strings.Contains(lt.log.String(), "control: gitlab rules none\n") {
		t.Error("no rules line")
	}
	// A later add mints again, with the next number.
	if _, err := lt.add("team/app", "read", false); err != nil {
		t.Fatal(err)
	}
	if lt.tokenFile() != sessionTokenFor(902) || lt.mintNames()[1] != "stillsuit-s1-2" {
		t.Errorf("token %q mints %v", lt.tokenFile(), lt.mintNames())
	}
}

func TestRemoveRevokeFails(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"}, ruleArg{"team/lib", "read"})
	lt.failWith(http.MethodDelete, lookupPath+"/901", 500, 1)
	_, err := lt.remove("team/lib")
	ce := lt.failCode(err, "control: fail remove gitlab team/lib reason=revoke")
	if !strings.Contains(ce.Message, "name=stillsuit-s1 id=901 failed") || !strings.HasSuffix(ce.Message, ". "+noteNoToken) {
		t.Errorf("message %q", ce.Message)
	}
	// The failed revoke is the error, so it is no warning. It is in the log.
	if len(ce.Warnings) != 0 {
		t.Errorf("warnings %q", ce.Warnings)
	}
	if !strings.Contains(lt.log.String(), "gitlab: revoke name=stillsuit-s1 id=901 failed") {
		t.Errorf("no revoke line in log:\n%s", lt.log.String())
	}
	// Fail closed: no mint, no file, the rules stay changed, the record
	// stays.
	if len(lt.mintNames()) != 1 || lt.tokenFile() != "-" || len(lt.rules()) != 1 || !recordExists(lt.cfg.Home, "s1") {
		t.Error("remove not fail closed")
	}
	// The rules line comes before the fail line.
	log := lt.log.String()
	if i, j := strings.Index(log, "control: gitlab rules 1=team/app:read"), strings.Index(log, "control: fail remove"); i < 0 || i > j {
		t.Errorf("log:\n%s", log)
	}
	// Close retries the kept record.
	if err := lt.l.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if lt.active(901) || recordExists(lt.cfg.Home, "s1") {
		t.Error("kept record not revoked at exit")
	}
}

func TestRemoveDeleteFails(t *testing.T) {
	boom := errors.New("busy")
	for _, tc := range []struct {
		name          string
		failTwice     bool
		truncateFails bool
		revoke        bool
		reason        string
		// file is the token file after the remove, "-" when deleted.
		file string
		note string
	}{
		{"second delete works", false, false, false, "token-file", "-", noteNoToken},
		{"both deletes fail", true, false, false, "token-file", "", noteNoToken},
		{"truncate fails too", true, true, false, "token-file", sessionTokenFor(901), noteOldToken},
		{"revoke fails too", false, false, true, "revoke", "-", noteNoToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lt := startLive(t, ruleArg{"team/app", "read"}, ruleArg{"team/lib", "read"})
			calls := 0
			lt.l.removeFile = func(path string) error {
				calls++
				if calls == 1 || tc.failTwice {
					return boom
				}
				return removeTokenFile(path)
			}
			lt.l.truncateFile = func(path string) error {
				if tc.truncateFails {
					return errors.New("read-only")
				}
				return truncateTokenFile(path)
			}
			if tc.revoke {
				lt.failWith(http.MethodDelete, lookupPath, 500, 1)
			}
			_, err := lt.remove("team/lib")
			ce := lt.failCode(err, "control: fail remove gitlab team/lib reason="+tc.reason)
			if !strings.Contains(ce.Message, "busy") || !strings.HasSuffix(ce.Message, ". "+tc.note) {
				t.Errorf("message %q", ce.Message)
			}
			if calls != 2 {
				t.Errorf("%d deletes", calls)
			}
			// The old token is revoked anyway, unless that failed. No mint.
			if lt.active(901) == !tc.revoke || len(lt.mintNames()) != 1 {
				t.Error("old token not revoked or new one minted")
			}
			if got := lt.tokenFile(); got != tc.file {
				t.Errorf("token file %q, want %q", got, tc.file)
			}
		})
	}
}

func TestRemoveMintFails(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"}, ruleArg{"team/lib", "read"})
	lt.failWith(http.MethodPost, mintPath, 500, 1)
	_, err := lt.remove("team/lib")
	ce := lt.failCode(err, "control: fail remove gitlab team/lib reason=gitlab-api")
	if !strings.HasSuffix(ce.Message, ". "+noteNoToken) {
		t.Errorf("message %q", ce.Message)
	}
	if lt.tokenFile() != "-" || lt.active(901) || len(lt.rules()) != 1 || lt.l.Value() != "" {
		t.Error("remove not fail closed")
	}
	// The pending record was looked up by name.
	if n := len(lt.f.requestsTo(http.MethodGet, lookupPath)); n != 1 {
		t.Errorf("%d lookups", n)
	}
}

func TestRemoveWriteFails(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"}, ruleArg{"team/lib", "read"})
	lt.l.writeFile = func(path, tok string) error {
		os.WriteFile(path, []byte("cut"), 0o600)
		return errors.New("disk full")
	}
	_, err := lt.remove("team/lib")
	ce := lt.failCode(err, "control: fail remove gitlab team/lib reason=token-file")
	if !strings.HasSuffix(ce.Message, ". "+noteNoToken) {
		t.Errorf("message %q", ce.Message)
	}
	if lt.tokenFile() != "-" || lt.active(901) || lt.active(902) || recordExists(lt.cfg.Home, "s1-2") {
		t.Error("remove not fail closed")
	}
}

func TestRemoveBudget(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"}, ruleArg{"team/lib", "read"})
	setBudget(t, 200*time.Millisecond)
	lt.hold(http.MethodDelete, lookupPath)
	_, err := lt.remove("team/lib")
	ce := lt.failCode(err, "control: fail remove gitlab team/lib reason=revoke")
	if !strings.Contains(ce.Message, "time budget") || !strings.Contains(ce.Message, "id=901") {
		t.Errorf("message %q", ce.Message)
	}
	if lt.tokenFile() != "-" || len(lt.mintNames()) != 1 || !recordExists(lt.cfg.Home, "s1") {
		t.Error("remove not fail closed")
	}
}

func TestChangeBadRequests(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	before := len(lt.f.requests())
	for _, tc := range []struct {
		op, raw, line string
	}{
		{"add", `{"match":"team/app"`, "control: fail add gitlab reason=bad-request"},
		{"add", `{"match":"team/app","permissions":"read","x":1}`, "control: fail add gitlab reason=bad-request"},
		{"add", `{"match":"team","permissions":"read"}`, "control: fail add gitlab team reason=bad-rule"},
		{"add", `{"match":"team/app","permissions":"admin"}`, "control: fail add gitlab team/app reason=bad-rule"},
		{"remove", `{"matches":[]}`, "control: fail remove gitlab reason=bad-request"},
		{"remove", `{"matches":["a b/c"]}`, "control: fail remove gitlab reason=bad-match"},
		{"remove", `{"matches":["team/app","x/y"]}`, "control: fail remove gitlab x/y reason=not-found"},
	} {
		var err error
		if tc.op == "add" {
			_, err = lt.l.Add(context.Background(), json.RawMessage(tc.raw))
		} else {
			_, err = lt.l.Remove(context.Background(), json.RawMessage(tc.raw))
		}
		var ce *control.Error
		if !errors.As(err, &ce) || ce.Code != control.CodeUsage {
			t.Errorf("%s: got %v", tc.raw, err)
		}
		if !strings.Contains(lt.log.String(), tc.line+"\n") {
			t.Errorf("%s: no %q in log", tc.raw, tc.line)
		}
	}
	if len(lt.f.requests()) != before || len(lt.rules()) != 1 || lt.tokenFile() != sessionTokenFor(901) {
		t.Error("a bad request changed something")
	}
}

// n starts at 2 also when the start minted nothing, and is never used
// twice, also after a failed mint.
func TestNumbersNeverReused(t *testing.T) {
	lt := startLive(t)
	if lt.l.Value() != "" || len(lt.f.requests()) != 0 {
		t.Fatal("start minted or listed")
	}
	if _, err := lt.add("team/app", "read", false); err != nil {
		t.Fatal(err)
	}
	lt.failWith(http.MethodPost, mintPath, 500, 1)
	if _, err := lt.add("team/lib", "read", false); err == nil {
		t.Fatal("want a failed mint")
	}
	lt.failWith(http.MethodGet, listPath, 500, 1)
	if _, err := lt.add("team/lib", "read", false); err == nil {
		t.Fatal("want a failed list")
	}
	if _, err := lt.add("team/lib", "read", false); err != nil {
		t.Fatal(err)
	}
	if _, err := lt.remove("team/lib"); err != nil {
		t.Fatal(err)
	}
	want := []string{"stillsuit-s1-2", "stillsuit-s1-3", "stillsuit-s1-4", "stillsuit-s1-5"}
	if got := lt.mintNames(); !reflect.DeepEqual(got, want) {
		t.Errorf("mints %v", got)
	}
	if !recordExists(lt.cfg.Home, "s1-5") || recordExists(lt.cfg.Home, "s1-4") || recordExists(lt.cfg.Home, "s1-2") {
		t.Error("records")
	}
}

// The stop step cancels the change. A held mint is cut off at once, the
// add is undone and the pending record stays for Close, which revokes
// the token GitLab created by its name.
func TestAddStoppedDuringMint(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	ctx, cancel := context.WithCancel(context.Background())
	lt.f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		var m mintRequest
		json.NewDecoder(r.Body).Decode(&m)
		lt.f.mu.Lock()
		lt.f.nextID++
		lt.f.tokens = append(lt.f.tokens, fakePAT{ID: lt.f.nextID, Name: m.Name, Active: true})
		lt.f.mu.Unlock()
		cancel()
		<-r.Context().Done()
		return true
	})
	start := time.Now()
	_, err := lt.addRaw(ctx, json.RawMessage(`{"match":"team/lib","permissions":"write"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("stop did not cut the mint")
	}
	if !strings.Contains(lt.log.String(), "control: fail add gitlab team/lib reason=ending\n") {
		t.Errorf("log:\n%s", lt.log.String())
	}
	if len(lt.rules()) != 1 || lt.tokenFile() != sessionTokenFor(901) || !recordExists(lt.cfg.Home, "s1-2") {
		t.Error("add not undone or pending record gone")
	}
	lt.f.setOverride(nil)
	if err := lt.l.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if lt.active(901) || lt.active(902) || recordExists(lt.cfg.Home, "s1-2") || recordExists(lt.cfg.Home, "s1") {
		t.Error("Close left a token")
	}
}

// A remove cut off by the stop step fails closed: the file is gone, the
// old record stays for Close.
func TestRemoveStoppedDuringRevoke(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"}, ruleArg{"team/lib", "read"})
	ctx, cancel := context.WithCancel(context.Background())
	lt.f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodDelete {
			return false
		}
		cancel()
		<-r.Context().Done()
		return true
	})
	_, err := lt.removeCtx(ctx, "team/lib")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	var ce *control.Error
	if errors.As(err, &ce) {
		t.Errorf("a stopped change answers ending, got %+v", ce)
	}
	if lt.tokenFile() != "-" || len(lt.mintNames()) != 1 || len(lt.rules()) != 1 {
		t.Error("remove not fail closed")
	}
	if !strings.Contains(lt.log.String(), "control: fail remove gitlab team/lib reason=ending\n") {
		t.Errorf("log:\n%s", lt.log.String())
	}
	lt.f.setOverride(nil)
	if err := lt.l.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if lt.active(901) || recordExists(lt.cfg.Home, "s1") {
		t.Error("Close left the old token")
	}
}

// A 401 during a change reads the host token from glab again, once, and
// keeps it for later calls.
func TestChange401Reread(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	dir := fakeGlab(t, `echo glpat-fake-reread`)
	lt.f.mu.Lock()
	lt.f.hostToken = "glpat-fake-reread"
	lt.f.mu.Unlock()
	res, err := lt.add("team/lib", "write", false)
	if err != nil {
		t.Fatal(err)
	}
	if glabRuns(t, dir) != 1 || len(res.Warnings) != 0 || lt.active(901) {
		t.Errorf("glab ran %d times, warnings %q", glabRuns(t, dir), res.Warnings)
	}
	// The next change uses the new host token without glab.
	if _, err := lt.remove("team/lib"); err != nil {
		t.Fatal(err)
	}
	if glabRuns(t, dir) != 1 {
		t.Errorf("glab ran %d times", glabRuns(t, dir))
	}
	lt.cfg.Log.Write([]byte("line glpat-fake-reread\n"))
	lt.noSecrets()
}

// glab runs at most once per change. Its stderr goes into the error.
func TestChange401GlabFails(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	dir := fakeGlab(t, `echo "keyring locked" >&2; exit 1`)
	lt.f.mu.Lock()
	lt.f.hostToken = "glpat-fake-other"
	lt.f.mu.Unlock()
	_, err := lt.add("team/lib", "write", false)
	ce := lt.failCode(err, "control: fail add gitlab team/lib reason=gitlab-api")
	if !strings.Contains(ce.Message, "keyring locked") || !strings.Contains(ce.Message, "401") {
		t.Errorf("message %q", ce.Message)
	}
	if glabRuns(t, dir) != 1 {
		t.Errorf("glab ran %d times", glabRuns(t, dir))
	}
	// A remove gets its own read.
	_, err = lt.remove("team/app")
	lt.failCode(err, "control: fail remove gitlab team/app reason=revoke")
	if glabRuns(t, dir) != 2 {
		t.Errorf("glab ran %d times", glabRuns(t, dir))
	}
}

// The default grants of the start apply to every change. A rule wins over
// a default grant, and a remove brings it back.
func TestChangeDefaults(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"}, project{5, "team/lib"})
	log := &syncBuffer{}
	cfg := f.testConfig(t, log)
	cfg.Defaults = []DefaultGrant{{Path: "team/app", Level: "write", Remote: "origin"}, {Path: "gone/x", Level: "read", Remote: "up"}}
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "gitlab"), 0o700)
	cfg.TokenFile = TokenFile(dir)
	l, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	lt := &liveTest{t: t, f: f, cfg: cfg, l: l, log: log}
	res, err := lt.add("team/*", "read", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Read != 2 || res.Write != 0 {
		t.Errorf("result %+v", res)
	}
	if len(res.Warnings) != 1 || res.Warnings[0] != "gitlab: default not in project list for gone/x (remote up)" {
		t.Errorf("warnings %q", res.Warnings)
	}
	rr, err := lt.remove("team/*")
	if err != nil {
		t.Fatal(err)
	}
	if rr.Write != 1 || rr.Read != 0 || rr.NoProject {
		t.Errorf("result %+v", rr)
	}
	if got := listOf(t, l).Defaults; len(got) != 1 || got[0].Path != "team/app" {
		t.Errorf("defaults %+v", got)
	}
	if l.DefaultCount() != 1 {
		t.Error("default count")
	}
}

// A real control server closes while a GitLab call of a change hangs. The
// close does not wait for the call, the command learns that the session
// is ending, and Close revokes by the records.
func TestServerClosesDuringChange(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	held := make(chan struct{})
	var once sync.Once
	lt.f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != listPath {
			return false
		}
		once.Do(func() { close(held) })
		<-r.Context().Done()
		return true
	})
	dir, err := os.MkdirTemp("", "gl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	kinds := control.NewRegistry()
	if err := kinds.Register(control.KindGitLab, lt.l); err != nil {
		t.Fatal(err)
	}
	srv, err := control.Start(control.Config{Dir: dir, Version: "test", Kinds: kinds})
	if err != nil {
		t.Fatal(err)
	}
	cl := &control.Client{Version: "test", Timeout: time.Minute}
	done := make(chan error, 1)
	go func() {
		_, err := cl.Add(context.Background(), dir, control.KindGitLab, AddArgs{Match: "team/lib", Permissions: "write"})
		done <- err
	}()
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the list call never came")
	}
	start := time.Now()
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("Close waited for the GitLab call")
	}
	if err := <-done; !errors.Is(err, control.ErrEnding) {
		t.Errorf("command got %v", err)
	}
	if len(lt.rules()) != 1 || lt.tokenFile() != sessionTokenFor(901) {
		t.Error("add not undone")
	}
	lt.f.setOverride(nil)
	if err := lt.l.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if lt.active(901) {
		t.Error("token left")
	}
}

// blockRecord puts an empty dir where the record with this stem goes, so
// its write fails.
func (lt *liveTest) blockRecord(stem string) {
	lt.t.Helper()
	p := recordPath(lt.cfg.Home, stem)
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		lt.t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o700); err != nil {
		lt.t.Fatal(err)
	}
}

// A pending record that cannot be written ends the add before the mint.
func TestAddPendingRecordFails(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	lt.blockRecord("s1-2")
	_, err := lt.add("team/lib", "write", false)
	ce := lt.failCode(err, "control: fail add gitlab team/lib reason=record")
	if !strings.Contains(ce.Message, "write token record") {
		t.Errorf("message %q", ce.Message)
	}
	if len(lt.mintNames()) != 1 || len(lt.rules()) != 1 || lt.tokenFile() != sessionTokenFor(901) || !lt.active(901) {
		t.Error("add not undone")
	}
}

// A record that cannot be written after the mint revokes the new token by
// its id.
func TestChangeRecordFailsAfterMint(t *testing.T) {
	for _, op := range []string{"add", "remove"} {
		t.Run(op, func(t *testing.T) {
			lt := startLive(t, ruleArg{"team/app", "read"}, ruleArg{"team/lib", "read"})
			lt.f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPost {
					lt.blockRecord("s1-2")
				}
				return false
			})
			var err error
			if op == "add" {
				_, err = lt.add("other/x", "write", false)
			} else {
				_, err = lt.remove("team/lib")
			}
			ce := lt.failCode(err, "control: fail "+op+" gitlab "+map[string]string{"add": "other/x", "remove": "team/lib"}[op]+" reason=record")
			if !strings.Contains(ce.Message, "write token record") {
				t.Errorf("message %q", ce.Message)
			}
			if lt.active(902) || len(lt.f.requestsTo(http.MethodDelete, lookupPath+"/902")) != 1 {
				t.Error("new token not revoked by id")
			}
			if n := len(lt.f.requestsTo(http.MethodGet, lookupPath)); n != 0 {
				t.Errorf("%d lookups by name", n)
			}
			if recordExists(lt.cfg.Home, "s1-2") {
				t.Error("record left")
			}
			if op == "add" && (lt.tokenFile() != sessionTokenFor(901) || !lt.active(901)) {
				t.Error("add not undone")
			}
			if op == "remove" && (lt.tokenFile() != "-" || lt.active(901)) {
				t.Error("remove not fail closed")
			}
		})
	}
}

// A failed undo keeps the record of the new token for Close and tells the
// command its name and id, through the control channel.
func TestAddUndoFails(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	calls := 0
	lt.l.writeFile = func(path, tok string) error {
		calls++
		if calls == 1 {
			return errors.New("disk full")
		}
		return writeTokenFile(path, tok)
	}
	lt.failWith(http.MethodDelete, lookupPath+"/902", 500, -1)
	dir, err := os.MkdirTemp("", "gl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	kinds := control.NewRegistry()
	if err := kinds.Register(control.KindGitLab, lt.l); err != nil {
		t.Fatal(err)
	}
	srv, err := control.Start(control.Config{Dir: dir, Version: "test", Kinds: kinds})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	cl := &control.Client{Version: "test", Timeout: time.Minute}
	_, err = cl.Add(context.Background(), dir, control.KindGitLab, AddArgs{Match: "team/lib", Permissions: "write"})
	ce := lt.failCode(err, "control: fail add gitlab team/lib reason=token-file")
	if len(ce.Warnings) != 1 || !strings.HasPrefix(ce.Warnings[0], "gitlab: revoke name=stillsuit-s1-2 id=902 failed") {
		t.Errorf("warnings %q", ce.Warnings)
	}
	lt.noSecrets(append(ce.Warnings, ce.Message)...)
	if !lt.active(902) || !recordExists(lt.cfg.Home, "s1-2") || lt.tokenFile() != sessionTokenFor(901) {
		t.Error("record of the new token not kept or old token not back")
	}
	lt.f.setOverride(nil)
	if err := lt.l.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if lt.active(902) || lt.active(901) || recordExists(lt.cfg.Home, "s1-2") {
		t.Error("Close left a token")
	}
}

// A remove cut off in the mint fails closed. The pending record stays,
// and Close revokes the token GitLab created by its name.
func TestRemoveStoppedDuringMint(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"}, ruleArg{"team/lib", "read"})
	ctx, cancel := context.WithCancel(context.Background())
	lt.f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		var m mintRequest
		json.NewDecoder(r.Body).Decode(&m)
		lt.f.mu.Lock()
		lt.f.nextID++
		lt.f.tokens = append(lt.f.tokens, fakePAT{ID: lt.f.nextID, Name: m.Name, Active: true})
		lt.f.mu.Unlock()
		cancel()
		<-r.Context().Done()
		return true
	})
	_, err := lt.removeCtx(ctx, "team/lib")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(lt.log.String(), "control: fail remove gitlab team/lib reason=ending\n") {
		t.Errorf("log:\n%s", lt.log.String())
	}
	if lt.tokenFile() != "-" || lt.active(901) || len(lt.rules()) != 1 || !recordExists(lt.cfg.Home, "s1-2") {
		t.Error("remove not fail closed or pending record gone")
	}
	lt.f.setOverride(nil)
	if err := lt.l.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if lt.active(902) || recordExists(lt.cfg.Home, "s1-2") {
		t.Error("Close left the new token")
	}
}

// The retry of kept records has its own cap inside the budget. A retry
// cut off by it warns, keeps the record, and the change goes on.
func TestRetryLimit(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"})
	lt.failWith(http.MethodDelete, lookupPath+"/901", 500, 1)
	if _, err := lt.add("team/lib", "write", false); err != nil {
		t.Fatal(err)
	}
	old := retryLimit
	retryLimit = 200 * time.Millisecond
	t.Cleanup(func() { retryLimit = old })
	lt.hold(http.MethodDelete, lookupPath+"/901")
	start := time.Now()
	res, err := lt.add("other/x", "read", false)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("the cap did not cut the retry")
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "name=stillsuit-s1 id=901 failed") {
		t.Errorf("warnings %q", res.Warnings)
	}
	if !recordExists(lt.cfg.Home, "s1") || lt.tokenFile() != sessionTokenFor(903) {
		t.Errorf("record gone or add not kept, token file %q", lt.tokenFile())
	}
}

// A failed change sends its warnings with the error, in order.
func TestFailedChangeWarnings(t *testing.T) {
	lt := startLive(t, ruleArg{"team/app", "read"}, ruleArg{"nobody/*", "read"})
	lt.failWith(http.MethodDelete, lookupPath+"/901", 500, 1)
	if _, err := lt.add("team/lib", "write", false); err != nil {
		t.Fatal(err)
	}
	// From here the retry of 901 and every mint fail.
	lt.f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodDelete && r.URL.Path == lookupPath+"/901" || r.Method == http.MethodPost {
			writeJSON(w, 500, map[string]string{"message": "boom"})
			return true
		}
		return false
	})
	_, err := lt.add("other/x", "write", false)
	ce := lt.failCode(err, "control: fail add gitlab other/x reason=gitlab-api")
	if len(ce.Warnings) != 2 || !strings.HasPrefix(ce.Warnings[0], "gitlab: revoke name=stillsuit-s1 id=901 failed") ||
		ce.Warnings[1] != "gitlab: rule 4 (nobody/*) matches no project" {
		t.Errorf("warnings %q", ce.Warnings)
	}
	_, err = lt.remove("team/lib")
	ce = lt.failCode(err, "control: fail remove gitlab team/lib reason=gitlab-api")
	if len(ce.Warnings) != 2 || !strings.Contains(ce.Warnings[0], "id=901 failed") ||
		ce.Warnings[1] != "gitlab: rule 2 (nobody/*) matches no project" {
		t.Errorf("warnings %q", ce.Warnings)
	}
	lt.noSecrets(ce.Warnings...)
}
