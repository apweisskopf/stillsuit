package gitlab

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/session"
)

func TestSplitStem(t *testing.T) {
	for stem, want := range map[string]struct {
		id string
		n  int
	}{
		"abc":     {"abc", 0},
		"abc-2":   {"abc", 2},
		"abc-17":  {"abc", 17},
		"abc-1":   {"abc-1", 0},
		"abc-0":   {"abc-0", 0},
		"abc-02":  {"abc-02", 0},
		"abc-x":   {"abc-x", 0},
		"abc-2-3": {"abc-2", 3},
		"abc-":    {"abc-", 0},
		"-2":      {"-2", 0},
		"":        {"", 0},
	} {
		id, n := splitStem(stem)
		if id != want.id || n != want.n {
			t.Errorf("splitStem(%q) = %q, %d, want %q, %d", stem, id, n, want.id, want.n)
		}
	}
}

func TestTokenName(t *testing.T) {
	if got := tokenName("s1", 0); got != "stillsuit-s1" {
		t.Errorf("start token: %q", got)
	}
	if got := tokenName("s1", 3); got != "stillsuit-s1-3" {
		t.Errorf("token 3: %q", got)
	}
}

// A record of the start is <id>.json, a later one <id>-<n>.json. Both
// read back with their number.
func TestRecordFileNames(t *testing.T) {
	home := t.TempDir()
	for _, r := range []record{
		{Session: "s1", Host: testHost, Name: "stillsuit-s1", ExpiresAt: "2026-03-12"},
		{Session: "s1", Host: testHost, Name: "stillsuit-s1-2", ExpiresAt: "2026-03-13", ID: 7, n: 2},
		{Session: "s1", Host: testHost, Name: "stillsuit-s1-10", ExpiresAt: "2026-03-13", n: 10},
	} {
		if err := writeRecord(home, r); err != nil {
			t.Fatal(err)
		}
		stem := r.stem()
		fi, err := os.Stat(filepath.Join(RecordsDir(home), stem+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v", stem, fi.Mode())
		}
		got, err := readRecord(recordPath(home, stem), stem)
		if err != nil {
			t.Fatalf("%s: %v", stem, err)
		}
		if got != r {
			t.Errorf("%s: read %+v, want %+v", stem, got, r)
		}
	}
	stems, err := recordStems(home)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(slices.Sorted(slices.Values(stems)), " "); got != "s1 s1-10 s1-2" {
		t.Errorf("stems %q", got)
	}
	// No temp file stays.
	entries, _ := os.ReadDir(RecordsDir(home))
	if len(entries) != 3 {
		t.Errorf("%d files in the records dir, want 3", len(entries))
	}
	// The number is not in the file.
	if b, _ := os.ReadFile(recordPath(home, "s1-2")); strings.Contains(string(b), `"n"`) {
		t.Errorf("record file holds n: %s", b)
	}
}

// The session and the name must match the file name.
func TestReadRecordMismatch(t *testing.T) {
	for name, tc := range map[string]struct {
		stem string
		body string
		want string // part of the error, empty for a valid record
	}{
		"start ok":                  {"s1", `{"session":"s1","host":"h","name":"stillsuit-s1","expires_at":"2026-03-12"}`, ""},
		"later ok":                  {"s1-2", `{"session":"s1","host":"h","name":"stillsuit-s1-2","expires_at":"2026-03-12"}`, ""},
		"start file, later name":    {"s1", `{"session":"s1","host":"h","name":"stillsuit-s1-2","expires_at":"2026-03-12"}`, "name"},
		"later file, start name":    {"s1-2", `{"session":"s1","host":"h","name":"stillsuit-s1","expires_at":"2026-03-12"}`, "name"},
		"later file, other number":  {"s1-2", `{"session":"s1","host":"h","name":"stillsuit-s1-3","expires_at":"2026-03-12"}`, "name"},
		"later file, other name":    {"s1-2", `{"session":"s1","host":"h","name":"stillsuit-x-2","expires_at":"2026-03-12"}`, "name"},
		"later file, other session": {"s1-2", `{"session":"s2","host":"h","name":"stillsuit-s2-2","expires_at":"2026-03-12"}`, "session"},
		"start file, other session": {"s1", `{"session":"s2","host":"h","name":"stillsuit-s2","expires_at":"2026-03-12"}`, "session"},
		"session is the whole stem": {"s1-2", `{"session":"s1-2","host":"h","name":"stillsuit-s1-2","expires_at":"2026-03-12"}`, "session"},
		"number 1 is not a number":  {"s1-1", `{"session":"s1","host":"h","name":"stillsuit-s1-1","expires_at":"2026-03-12"}`, "session"},
		"leading zero":              {"s1-02", `{"session":"s1","host":"h","name":"stillsuit-s1-02","expires_at":"2026-03-12"}`, "session"},
		"no host":                   {"s1", `{"session":"s1","name":"stillsuit-s1","expires_at":"2026-03-12"}`, "no host"},
		"bad date":                  {"s1-2", `{"session":"s1","host":"h","name":"stillsuit-s1-2","expires_at":"soon"}`, "expires_at"},
		"negative id":               {"s1", `{"session":"s1","host":"h","name":"stillsuit-s1","expires_at":"2026-03-12","id":-1}`, "negative"},
		"not json":                  {"s1", `{`, "parse"},
	} {
		p := filepath.Join(t.TempDir(), tc.stem+".json")
		if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readRecord(p, tc.stem)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: error %v, want one with %q", name, err, tc.want)
		}
	}
}

// otherRecordN writes record n of another session with an active token in
// the fake. n is 0 for the token of the start.
func otherRecordN(t *testing.T, f *fakeGitLab, home, id string, n int, tokenID int64, expires string) {
	t.Helper()
	r := record{Session: id, Host: testHost, Name: tokenName(id, n), ExpiresAt: expires, ID: tokenID, n: n}
	if err := writeRecord(home, r); err != nil {
		t.Fatal(err)
	}
	if tokenID != 0 {
		f.mu.Lock()
		f.tokens = append(f.tokens, fakePAT{ID: tokenID, Name: r.Name, Active: true})
		f.mu.Unlock()
	}
}

// Every record of a dead session is revoked, every record of a live session
// is skipped, and each record is judged alone for its expiry. The records
// of the own session are skipped too.
func TestCleanupPerRecord(t *testing.T) {
	f, cfg, log, stderr := cleanupSetup(t)
	live := liveSession(t, cfg.Home)
	otherRecordN(t, f, cfg.Home, live, 0, 10, "2026-03-12")
	otherRecordN(t, f, cfg.Home, live, 2, 11, "2026-03-12")
	otherRecordN(t, f, cfg.Home, live, 3, 0, "2026-03-12")

	otherRecordN(t, f, cfg.Home, "dead", 0, 20, "2026-03-12")
	otherRecordN(t, f, cfg.Home, "dead", 2, 21, "2026-03-12")
	otherRecordN(t, f, cfg.Home, "dead", 3, 22, "2026-03-12")
	// Pending, revoked by its exact name.
	otherRecordN(t, f, cfg.Home, "dead", 4, 0, "2026-03-12")
	f.mu.Lock()
	f.tokens = append(f.tokens, fakePAT{ID: 23, Name: "stillsuit-dead-4", Active: true}, fakePAT{ID: 24, Name: "stillsuit-dead-40", Active: true})
	f.mu.Unlock()
	// Expired, no call whatever the session state.
	otherRecordN(t, f, cfg.Home, "dead", 5, 25, "2026-03-10")
	otherRecordN(t, f, cfg.Home, live, 4, 12, "2026-03-10")

	// The own session, left from an earlier run of the same id.
	otherRecordN(t, f, cfg.Home, cfg.SessionID, 2, 30, "2026-03-12")

	startAndClose(t, cfg)

	for id, want := range map[int64]bool{10: true, 11: true, 12: true, 20: false, 21: false, 22: false, 23: false, 24: true, 25: true, 30: true} {
		if got := activeToken(f, id); got != want {
			t.Errorf("token %d active %v, want %v", id, got, want)
		}
	}
	for stem, want := range map[string]bool{
		live: true, live + "-2": true, live + "-3": true, live + "-4": false,
		"dead": false, "dead-2": false, "dead-3": false, "dead-4": false, "dead-5": false,
		cfg.SessionID + "-2": true,
	} {
		if got := recordExists(cfg.Home, stem); got != want {
			t.Errorf("record %s exists %v, want %v", stem, got, want)
		}
	}
	for _, line := range []string{
		"gitlab: cleanup name=stillsuit-dead-2 id=21 revoked\n",
		"gitlab: cleanup name=stillsuit-dead-3 id=22 revoked\n",
		"gitlab: cleanup name=stillsuit-dead-4 id=23 revoked\n",
		"gitlab: cleanup name=stillsuit-dead-5 id=25 expired 2026-03-10, record deleted\n",
	} {
		if !strings.Contains(log.String(), line) {
			t.Errorf("log lacks %q:\n%s", line, log.String())
		}
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr:\n%s", stderr.String())
	}
}

// A failed revoke keeps that record only. The other records of the session
// are revoked.
func TestCleanupPerRecordRevokeFails(t *testing.T) {
	f, cfg, _, stderr := cleanupSetup(t)
	otherRecordN(t, f, cfg.Home, "dead", 0, 20, "2026-03-12")
	otherRecordN(t, f, cfg.Home, "dead", 2, 21, "2026-03-12")
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodDelete && r.URL.Path == "/api/v4/personal_access_tokens/21" {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "boom"})
			return true
		}
		return false
	})
	startAndClose(t, cfg)
	if recordExists(cfg.Home, "dead") || !recordExists(cfg.Home, "dead-2") {
		t.Errorf("records: dead %v, dead-2 %v", recordExists(cfg.Home, "dead"), recordExists(cfg.Home, "dead-2"))
	}
	if !strings.Contains(stderr.String(), "stillsuit-dead-2") {
		t.Errorf("stderr:\n%s", stderr.String())
	}
}

// A record whose name or session does not match its file name is kept with
// a warning and never revoked.
func TestCleanupMismatchedRecordKept(t *testing.T) {
	f, cfg, _, stderr := cleanupSetup(t)
	dir := RecordsDir(cfg.Home)
	session.EnsurePrivateDir(dir)
	f.mu.Lock()
	f.tokens = append(f.tokens, fakePAT{ID: 50, Name: "stillsuit-dead", Active: true})
	f.mu.Unlock()
	body := `{"session":"dead","host":"` + testHost + `","name":"stillsuit-dead","expires_at":"2026-03-12","id":50}`
	if err := os.WriteFile(filepath.Join(dir, "dead-2.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	startAndClose(t, cfg)
	if !recordExists(cfg.Home, "dead-2") || !activeToken(f, 50) {
		t.Error("want the record kept and the token active")
	}
	if !strings.Contains(stderr.String(), "dead-2.json kept") {
		t.Errorf("stderr:\n%s", stderr.String())
	}
}

// Temp files of record writes of both name forms, .<id>.tmp-* and
// .<id>-<n>.tmp-*, go when older than 1 minute.
func TestCleanupStaleTempsBothForms(t *testing.T) {
	_, cfg, _, stderr := cleanupSetup(t)
	dir := RecordsDir(cfg.Home)
	session.EnsurePrivateDir(dir)
	now := time.Now()
	cfg.now = func() time.Time { return now }
	files := map[string]time.Duration{
		".dead.tmp-1":     2 * time.Minute,
		".dead-2.tmp-2":   2 * time.Minute,
		".dead.tmp-3":     30 * time.Second,
		".dead-2.tmp-4":   30 * time.Second,
		".dead-2.other-5": 2 * time.Minute,
	}
	for name, age := range files {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("{"), 0o600)
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	startAndClose(t, cfg)
	for name, want := range map[string]bool{
		".dead.tmp-1": false, ".dead-2.tmp-2": false,
		".dead.tmp-3": true, ".dead-2.tmp-4": true, ".dead-2.other-5": true,
	} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
			t.Errorf("%s: exists %v, want %v", name, err == nil, want)
		}
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr:\n%s", stderr.String())
	}
}

// A write that fails at the rename leaves no temp file behind.
func TestWriteRecordRenameFailsLeavesNoTemp(t *testing.T) {
	home := t.TempDir()
	dir := RecordsDir(home)
	session.EnsurePrivateDir(dir)
	// A non-empty dir at the record path makes the rename fail.
	if err := os.MkdirAll(filepath.Join(dir, "s1-2.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "s1-2.json", "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := writeRecord(home, record{Session: "s1", Host: testHost, Name: "stillsuit-s1-2", ExpiresAt: "2026-03-12", n: 2})
	if err == nil {
		t.Fatal("no error")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("temp file %s left", e.Name())
		}
	}
}
