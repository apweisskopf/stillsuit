package gitlab

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/session"
)

// cleanupSetup is a fake with one project and a config whose home holds
// session dirs and token records of other sessions.
func cleanupSetup(t *testing.T) (*fakeGitLab, Config, *syncBuffer, *bytes.Buffer) {
	t.Helper()
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	var log syncBuffer
	var stderr bytes.Buffer
	cfg := f.testConfig(t, &log, rule("**", "read"))
	cfg.Stderr = &stderr
	return f, cfg, &log, &stderr
}

// otherRecord writes the record of another session with an active token
// in the fake.
func otherRecord(t *testing.T, f *fakeGitLab, home, id string, tokenID int64, expires string) {
	t.Helper()
	r := record{Session: id, Host: testHost, Name: tokenName(id, 0), ExpiresAt: expires, ID: tokenID}
	if err := writeRecord(home, r); err != nil {
		t.Fatal(err)
	}
	if tokenID != 0 {
		f.mu.Lock()
		f.tokens = append(f.tokens, fakePAT{ID: tokenID, Name: r.Name, Active: true})
		f.mu.Unlock()
	}
}

// liveSession creates a session dir that holds its lock.
func liveSession(t *testing.T, home string) string {
	t.Helper()
	s, err := session.New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return filepath.Base(s.Dir)
}

func startAndClose(t *testing.T, cfg Config) {
	t.Helper()
	tok, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := tok.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func activeToken(f *fakeGitLab, id int64) bool {
	tk, _ := f.token(id)
	return tk.Active
}

func TestCleanupLiveness(t *testing.T) {
	f, cfg, log, _ := cleanupSetup(t)
	base := session.SessionsDir(cfg.Home)

	live := liveSession(t, cfg.Home)
	otherRecord(t, f, cfg.Home, live, 10, "2026-03-12")

	// The dir is gone.
	otherRecord(t, f, cfg.Home, "gone", 11, "2026-03-12")

	// The lock file is there, but nobody holds the lock.
	os.MkdirAll(filepath.Join(base, "free"), 0o700)
	os.WriteFile(filepath.Join(base, "free", ".lock"), nil, 0o600)
	otherRecord(t, f, cfg.Home, "free", 12, "2026-03-12")

	// No lock file, younger than 1 minute.
	os.MkdirAll(filepath.Join(base, "young"), 0o700)
	otherRecord(t, f, cfg.Home, "young", 13, "2026-03-12")

	// No lock file, older than 1 minute.
	old := filepath.Join(base, "old")
	os.MkdirAll(old, 0o700)
	past := time.Now().Add(-2 * time.Minute)
	os.Chtimes(old, past, past)
	otherRecord(t, f, cfg.Home, "old", 14, "2026-03-12")

	startAndClose(t, cfg)

	for id, wantActive := range map[int64]bool{10: true, 11: false, 12: false, 13: true, 14: false} {
		if got := activeToken(f, id); got != wantActive {
			t.Errorf("token %d active %v, want %v", id, got, wantActive)
		}
	}
	for id, wantRecord := range map[string]bool{live: true, "gone": false, "free": false, "young": true, "old": false} {
		if got := recordExists(cfg.Home, id); got != wantRecord {
			t.Errorf("record %s exists %v, want %v", id, got, wantRecord)
		}
	}
	if !strings.Contains(log.String(), "gitlab: cleanup name=stillsuit-gone id=11 revoked\n") {
		t.Errorf("log:\n%s", log.String())
	}
	// The cleanup runs before the mint.
	var order []string
	for _, r := range f.requests() {
		order = append(order, r.Method)
	}
	if got := strings.Join(order, " "); !strings.HasPrefix(got, "DELETE DELETE DELETE GET POST") {
		t.Errorf("order %s", got)
	}
}

// A pending record of a dead session is revoked by its exact name. One
// with no match stays.
func TestCleanupPending(t *testing.T) {
	f, cfg, _, _ := cleanupSetup(t)
	otherRecord(t, f, cfg.Home, "pend", 0, "2026-03-12")
	f.tokens = append(f.tokens, fakePAT{ID: 20, Name: "stillsuit-pend", Active: true}, fakePAT{ID: 21, Name: "stillsuit-pending", Active: true})
	otherRecord(t, f, cfg.Home, "nomatch", 0, "2026-03-12")
	startAndClose(t, cfg)
	if activeToken(f, 20) || !activeToken(f, 21) {
		t.Error("want only the exact name revoked")
	}
	if recordExists(cfg.Home, "pend") || !recordExists(cfg.Home, "nomatch") {
		t.Error("want the record without a match kept")
	}
}

// Passed means today in UTC is on or after expires_at. The record goes
// without a call, also for a live session or another host.
func TestCleanupExpired(t *testing.T) {
	f, cfg, log, _ := cleanupSetup(t)
	live := liveSession(t, cfg.Home)
	otherRecord(t, f, cfg.Home, live, 10, "2026-03-10")
	otherRecord(t, f, cfg.Home, "past", 11, "2026-01-01")
	writeRecord(cfg.Home, record{Session: "otherhost", Host: "other.test", Name: "stillsuit-otherhost", ExpiresAt: "2026-03-10"})
	// Tomorrow in UTC, and today in the zone of testNow.
	otherRecord(t, f, cfg.Home, "tomorrow", 12, "2026-03-11")
	startAndClose(t, cfg)
	for _, id := range []string{live, "past", "otherhost"} {
		if recordExists(cfg.Home, id) {
			t.Errorf("expired record %s kept", id)
		}
	}
	if n := len(f.requestsTo(http.MethodDelete, "/api/v4/personal_access_tokens/10")) +
		len(f.requestsTo(http.MethodDelete, "/api/v4/personal_access_tokens/11")); n != 0 {
		t.Errorf("%d calls for expired records", n)
	}
	if activeToken(f, 12) || recordExists(cfg.Home, "tomorrow") {
		t.Error("the record that has not expired must be revoked")
	}
	if !strings.Contains(log.String(), "gitlab: cleanup name=stillsuit-past id=11 expired 2026-01-01, record deleted\n") {
		t.Errorf("log:\n%s", log.String())
	}
}

func TestCleanupOtherHost(t *testing.T) {
	f, cfg, _, _ := cleanupSetup(t)
	writeRecord(cfg.Home, record{Session: "otherhost", Host: "other.test", Name: "stillsuit-otherhost", ExpiresAt: "2026-03-12", ID: 30})
	startAndClose(t, cfg)
	if !recordExists(cfg.Home, "otherhost") {
		t.Error("record of another host must stay")
	}
	if n := len(f.requestsTo(http.MethodDelete, "/api/v4/personal_access_tokens/30")); n != 0 {
		t.Error("record of another host revoked")
	}
}

func TestCleanupUnreadable(t *testing.T) {
	f, cfg, log, stderr := cleanupSetup(t)
	dir := RecordsDir(cfg.Home)
	session.EnsurePrivateDir(dir)
	for name, body := range map[string]string{
		"garbage.json":  "{not json",
		"mismatch.json": `{"session":"other","host":"gitlab.test","name":"stillsuit-other","expires_at":"2026-03-12","id":1}`,
		"badname.json":  `{"session":"badname","host":"gitlab.test","name":"stillsuit-","expires_at":"2026-03-12"}`,
		"baddate.json":  `{"session":"baddate","host":"gitlab.test","name":"stillsuit-baddate","expires_at":"soon"}`,
	} {
		os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600)
	}
	// A temp file of a write in progress is not a record.
	os.WriteFile(filepath.Join(dir, ".x.tmp-123"), []byte("{"), 0o600)
	startAndClose(t, cfg)
	for _, id := range []string{"garbage", "mismatch", "badname", "baddate"} {
		if !recordExists(cfg.Home, id) {
			t.Errorf("record %s deleted", id)
		}
		if want := "stillsuit: warning: gitlab: cleanup: token record " + id + ".json kept, cannot read it: "; !strings.Contains(stderr.String(), want) {
			t.Errorf("no warning for %s:\n%s", id, stderr.String())
		}
	}
	if n := strings.Count(stderr.String(), "\n"); n != 4 {
		t.Errorf("%d warning lines:\n%s", n, stderr.String())
	}
	if !strings.Contains(log.String(), "gitlab: cleanup: token record garbage.json kept") {
		t.Errorf("log:\n%s", log.String())
	}
	if len(f.requestsTo(http.MethodDelete, "/api/v4/personal_access_tokens/1")) != 0 {
		t.Error("an unreadable record was revoked")
	}
}

// A failed revoke in the cleanup gets one warning line, keeps the record
// and does not stop the start.
func TestCleanupRevokeFails(t *testing.T) {
	f, cfg, _, stderr := cleanupSetup(t)
	otherRecord(t, f, cfg.Home, "dead", 40, "2026-03-12")
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodDelete && r.URL.Path == "/api/v4/personal_access_tokens/40" {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "boom"})
			return true
		}
		return false
	})
	startAndClose(t, cfg)
	want := "stillsuit: warning: gitlab: cleanup name=stillsuit-dead id=40 failed, the record stays for the next start: gitlab: DELETE /api/v4/personal_access_tokens/40: 500 Internal Server Error: boom\n"
	if stderr.String() != want {
		t.Errorf("stderr %q", stderr.String())
	}
	if !recordExists(cfg.Home, "dead") {
		t.Error("record must stay")
	}
}

// Without file locks every session looks live. Only expired records go.
func TestCleanupNoFileLocks(t *testing.T) {
	old := orphaned
	orphaned = func(home, id string) bool { return false }
	t.Cleanup(func() { orphaned = old })
	f, cfg, _, _ := cleanupSetup(t)
	otherRecord(t, f, cfg.Home, "gone", 11, "2026-03-12")
	otherRecord(t, f, cfg.Home, "expired", 12, "2026-03-10")
	startAndClose(t, cfg)
	if !recordExists(cfg.Home, "gone") || !activeToken(f, 11) {
		t.Error("nothing may be revoked without file locks")
	}
	if recordExists(cfg.Home, "expired") {
		t.Error("expired record kept")
	}
}

func TestCleanupStaleTemps(t *testing.T) {
	_, cfg, _, stderr := cleanupSetup(t)
	dir := RecordsDir(cfg.Home)
	session.EnsurePrivateDir(dir)
	now := time.Now()
	cfg.now = func() time.Time { return now }
	files := map[string]time.Duration{
		".old.tmp-1":   2 * time.Minute,
		".young.tmp-2": 30 * time.Second,
		".other":       2 * time.Minute,
	}
	for name, age := range files {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("{"), 0o600)
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	startAndClose(t, cfg)
	for name, want := range map[string]bool{".old.tmp-1": false, ".young.tmp-2": true, ".other": true} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
			t.Errorf("%s: exists %v, want %v", name, err == nil, want)
		}
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr:\n%s", stderr.String())
	}
}

func TestCleanupRecordGoneBeforeRead(t *testing.T) {
	_, cfg, log, stderr := cleanupSetup(t)
	dir := RecordsDir(cfg.Home)
	session.EnsurePrivateDir(dir)
	// A dangling link is listed but cannot be read, as a record that a
	// parallel start deletes between the listing and the read.
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "gone.json")); err != nil {
		t.Fatal(err)
	}
	startAndClose(t, cfg)
	if stderr.Len() != 0 {
		t.Errorf("stderr:\n%s", stderr.String())
	}
	if strings.Contains(log.String(), "gone") {
		t.Errorf("log:\n%s", log.String())
	}
}

func TestRemoveRecordGone(t *testing.T) {
	if err := removeRecord(t.TempDir(), "nothing"); err != nil {
		t.Error(err)
	}
}

func TestExpired(t *testing.T) {
	r := record{ExpiresAt: "2026-03-10"}
	for now, want := range map[time.Time]bool{
		time.Date(2026, 3, 9, 23, 59, 59, 0, time.UTC):                      false,
		time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC):                        true,
		time.Date(2026, 3, 11, 0, 0, 0, 0, time.UTC):                        true,
		time.Date(2026, 3, 10, 0, 30, 0, 0, time.FixedZone("UTC+1", 3600)):  false,
		time.Date(2026, 3, 9, 23, 30, 0, 0, time.FixedZone("UTC-1", -3600)): true,
	} {
		if got := r.expired(now); got != want {
			t.Errorf("expired at %s = %v, want %v", now, got, want)
		}
	}
}
