package awscreds

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stillsuit/internal/control"
)

// prof returns a profile whose secrets carry tag, so a test can look for
// them.
func prof(name, tag string) Profile {
	return Profile{
		Name:            name,
		AccessKeyID:     "AKIA" + tag,
		SecretAccessKey: "SECRET" + tag,
		SessionToken:    "TOKEN" + tag,
		Expiration:      "2030-01-01T00:00:00Z",
		Region:          "eu-west-1",
	}
}

func newLive(t *testing.T, profiles ...Profile) (*Live, string, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	if err := WriteFiles(dir, profiles); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	return NewLive(dir, profiles, &log), dir, &log
}

func addArgs(t *testing.T, ps ...Profile) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(AddRequest{Profiles: ps})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func removeArgs(t *testing.T, names ...string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(RemoveRequest{Names: names})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// files returns credentials and config of dir.
func files(t *testing.T, dir string) string {
	t.Helper()
	return read(t, filepath.Join(dir, "credentials")) + "--\n" + read(t, filepath.Join(dir, "config"))
}

func errCode(err error) string {
	var e *control.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func noSecrets(t *testing.T, what, s string) {
	t.Helper()
	for _, m := range []string{"AKIA", "SECRET", "TOKEN"} {
		if strings.Contains(s, m) {
			t.Errorf("%s holds %s: %q", what, m, s)
		}
	}
}

func TestLiveAddRefresh(t *testing.T) {
	l, dir, log := newLive(t, prof("dev", "old"), prof("prod", "p"))
	res, err := l.Add(context.Background(), addArgs(t, prof("dev", "new")))
	if err != nil {
		t.Fatal(err)
	}
	f := files(t, dir)
	if strings.Contains(f, "SECRETold") || !strings.Contains(f, "[dev]\naws_access_key_id = AKIAnew\naws_secret_access_key = SECRETnew\naws_session_token = TOKENnew\n") {
		t.Errorf("files:\n%s", f)
	}
	// The section keeps its place.
	if strings.Index(f, "[dev]") > strings.Index(f, "[prod]") {
		t.Errorf("order:\n%s", f)
	}
	var r ChangeResult
	json.Unmarshal(res, &r)
	if strings.Join(r.Names, ",") != "dev" || strings.Join(r.Refreshed, ",") != "dev" || r.Default != "" || r.Count != 2 {
		t.Errorf("result %+v", r)
	}
	if log.String() != "control: add aws dev expires=2030-01-01T00:00:00Z\n" {
		t.Errorf("log %q", log.String())
	}
}

// The default follows every add and remove: one profile is the default,
// two mean none, a profile named default always is.
func TestLiveDefaultFollows(t *testing.T) {
	l, dir, log := newLive(t)
	ctx := context.Background()
	defaults := func(want int, from string) {
		t.Helper()
		f := files(t, dir)
		if n := strings.Count(f, "[default]"); n != want {
			t.Fatalf("%d [default] sections, want %d:\n%s", n, want, f)
		}
		if want > 0 && !strings.Contains(f, "[default]\naws_access_key_id = AKIA"+from+"\n") {
			t.Fatalf("default not from %s:\n%s", from, f)
		}
	}
	check := func(res json.RawMessage, err error, def string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var r ChangeResult
		json.Unmarshal(res, &r)
		if r.Default != def {
			t.Fatalf("default %q, want %q", r.Default, def)
		}
	}

	res, err := l.Add(ctx, addArgs(t, prof("dev", "dev")))
	check(res, err, "dev")
	defaults(2, "dev")
	res, err = l.Add(ctx, addArgs(t, prof("prod", "prod")))
	check(res, err, "")
	defaults(0, "")
	// Two to one creates a default.
	res, err = l.Remove(ctx, removeArgs(t, "prod"))
	check(res, err, "dev")
	defaults(2, "dev")
	// A profile named default is the default, with one section.
	res, err = l.Add(ctx, addArgs(t, prof("default", "def")))
	check(res, err, "default")
	defaults(2, "def")
	if n := strings.Count(read(t, filepath.Join(dir, "config")), "[default]"); n != 1 {
		t.Errorf("%d [default] in config", n)
	}
	res, err = l.Remove(ctx, removeArgs(t, "default", "dev"))
	check(res, err, "")
	if f := files(t, dir); f != "--\n" {
		t.Errorf("files not empty: %q", f)
	}
	noSecrets(t, "log", log.String())
}

// A value that could add a line or a section is refused, and nothing
// changes.
func TestLiveRefusesValues(t *testing.T) {
	cases := map[string]func(*Profile){
		"name with ]":            func(p *Profile) { p.Name = "a]\n[evil" },
		"name with control":      func(p *Profile) { p.Name = "a\x00b" },
		"name with line sep":     func(p *Profile) { p.Name = "a\u2028b" },
		"name empty":             func(p *Profile) { p.Name = "" },
		"name leading dash":      func(p *Profile) { p.Name = "-x" },
		"name edge space":        func(p *Profile) { p.Name = "x " },
		"key with newline":       func(p *Profile) { p.AccessKeyID = "AKIA\n[evil]" },
		"secret with cr":         func(p *Profile) { p.SecretAccessKey = "SECRET\r[evil]" },
		"token with [":           func(p *Profile) { p.SessionToken = "TOKEN[evil" },
		"region with newline":    func(p *Profile) { p.Region = "eu\n[default]" },
		"region with nel":        func(p *Profile) { p.Region = "eu\u0085x" },
		"region with c1":         func(p *Profile) { p.Region = "eu\u009fx" },
		"region with c1 start":   func(p *Profile) { p.Region = "eu\u0080x" },
		"name with c1":           func(p *Profile) { p.Name = "a\u0090b" },
		"expiration with tab":    func(p *Profile) { p.Expiration = "2030-01-01T00:00:00Z\t" },
		"expiration not a time":  func(p *Profile) { p.Expiration = "soon" },
		"no token":               func(p *Profile) { p.SessionToken = "" },
		"no expiration":          func(p *Profile) { p.Expiration = "" },
		"no secret":              func(p *Profile) { p.SecretAccessKey = "" },
		"no key":                 func(p *Profile) { p.AccessKeyID = "" },
		"expiration with offset": nil,
	}
	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			l, dir, log := newLive(t, prof("dev", "dev"))
			before := files(t, dir)
			p := prof("new", "new")
			if mod == nil {
				// A good one, as a control.
				p.Expiration = "2030-01-01T10:00:00+01:00"
				if _, err := l.Add(context.Background(), addArgs(t, p)); err != nil {
					t.Fatal(err)
				}
				return
			}
			mod(&p)
			// Together with a good profile, so nothing of it lands either.
			_, err := l.Add(context.Background(), addArgs(t, prof("ok", "ok"), p))
			if errCode(err) != control.CodeFailed {
				t.Fatalf("err %v, want a failed error", err)
			}
			if after := files(t, dir); after != before {
				t.Errorf("files changed:\n%s", after)
			}
			items, _ := l.List()
			if strings.Contains(string(items), "ok") || strings.Contains(string(items), "new") {
				t.Errorf("list %s", items)
			}
			if log.String() != "control: fail add aws reason=bad-value\n" {
				t.Errorf("log %q", log.String())
			}
			noSecrets(t, "error", err.Error())
			if strings.Contains(err.Error(), "evil") {
				t.Errorf("error shows the value: %v", err)
			}
		})
	}
}

func TestLiveRefusesBadRequest(t *testing.T) {
	l, dir, _ := newLive(t, prof("dev", "dev"))
	before := files(t, dir)
	for _, args := range []string{`not json`, `{}`, `{"profiles":[]}`} {
		if _, err := l.Add(context.Background(), json.RawMessage(args)); errCode(err) != control.CodeFailed {
			t.Errorf("%s: err %v", args, err)
		}
	}
	if files(t, dir) != before {
		t.Error("files changed")
	}
}

// A failed write of the second file puts the first one back.
func TestLiveWriteFailureChangesNothing(t *testing.T) {
	l, dir, log := newLive(t, prof("dev", "dev"))
	before := read(t, filepath.Join(dir, "credentials"))
	conf := filepath.Join(dir, "config")
	os.Remove(conf)
	if err := os.Mkdir(conf, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := l.Add(context.Background(), addArgs(t, prof("prod", "prod")))
	if errCode(err) != control.CodeFailed {
		t.Fatalf("err %v", err)
	}
	if got := read(t, filepath.Join(dir, "credentials")); got != before {
		t.Errorf("credentials changed:\n%s", got)
	}
	if n, _ := l.Count(); n != 1 {
		t.Errorf("count %d", n)
	}
	if log.String() != "control: fail add aws prod reason=write\n" {
		t.Errorf("log %q", log.String())
	}
}

func TestLiveKeepsInodes(t *testing.T) {
	l, dir, _ := newLive(t, prof("dev", "dev"))
	inodes := func() []os.FileInfo {
		var out []os.FileInfo
		for _, n := range []string{"credentials", "config"} {
			fi, err := os.Stat(filepath.Join(dir, n))
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, fi)
		}
		return out
	}
	before := inodes()
	if _, err := l.Add(context.Background(), addArgs(t, prof("new", "new"))); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Remove(context.Background(), removeArgs(t, "dev")); err != nil {
		t.Fatal(err)
	}
	for i, fi := range inodes() {
		if !os.SameFile(before[i], fi) {
			t.Errorf("file %d got a new inode", i)
		}
	}
}

func TestLiveRemoveMissing(t *testing.T) {
	l, dir, log := newLive(t, prof("dev", "dev"), prof("prod", "prod"))
	before := files(t, dir)
	_, err := l.Remove(context.Background(), removeArgs(t, "prod", "stage"))
	if errCode(err) != control.CodeUsage {
		t.Fatalf("err %v", err)
	}
	if files(t, dir) != before {
		t.Error("files changed")
	}
	if n, _ := l.Count(); n != 2 {
		t.Errorf("count %d", n)
	}
	if log.String() != "control: fail remove aws reason=not-found\n" {
		t.Errorf("log %q", log.String())
	}
}

// A stop before the write leaves everything as it was.
func TestLiveCancelled(t *testing.T) {
	l, dir, _ := newLive(t, prof("dev", "dev"))
	before := files(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.Add(ctx, addArgs(t, prof("prod", "prod"))); !errors.Is(err, context.Canceled) {
		t.Errorf("add: %v", err)
	}
	if _, err := l.Remove(ctx, removeArgs(t, "dev")); !errors.Is(err, context.Canceled) {
		t.Errorf("remove: %v", err)
	}
	if files(t, dir) != before {
		t.Error("files changed")
	}
}

func TestLiveListAndCount(t *testing.T) {
	l, _, _ := newLive(t)
	if n, ok := l.Count(); n != 0 || ok {
		t.Errorf("count %d %v", n, ok)
	}
	if b, _ := l.List(); string(b) != "[]" {
		t.Errorf("empty list %s", b)
	}
	p := prof("prod", "prod")
	p.Region = ""
	l, _, _ = newLive(t, prof("dev", "dev"), p, prof("dev", "dup"))
	b, err := l.List()
	if err != nil {
		t.Fatal(err)
	}
	noSecrets(t, "list", string(b))
	want := `[{"name":"dev","expiration":"2030-01-01T00:00:00Z","region":"eu-west-1"},{"name":"prod","expiration":"2030-01-01T00:00:00Z"}]`
	if string(b) != want {
		t.Errorf("list %s", b)
	}
	if n, ok := l.Count(); n != 2 || !ok {
		t.Errorf("count %d %v", n, ok)
	}
	l, _, _ = newLive(t, prof("dev", "dev"))
	if b, _ := l.List(); !strings.Contains(string(b), `"default":true`) {
		t.Errorf("one profile, no default: %s", b)
	}
}

// A name with a space or = is quoted in the log, so it adds no field.
func TestLiveLogQuotesNames(t *testing.T) {
	l, _, log := newLive(t)
	if _, err := l.Add(context.Background(), addArgs(t, prof("a b=c", "x"))); err != nil {
		t.Fatal(err)
	}
	if log.String() != "control: add aws \"a b=c\" expires=2030-01-01T00:00:00Z\n" {
		t.Errorf("log %q", log.String())
	}
}
