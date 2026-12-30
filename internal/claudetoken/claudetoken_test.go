package claudetoken

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const tok = "sk-ant-oat01-abcdefghijklmnop"

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func opts(now time.Time, input string, stderr *bytes.Buffer, ran *int) Options {
	return Options{
		Stdin:  strings.NewReader(input),
		Stdout: &bytes.Buffer{},
		Stderr: stderr,
		Now:    func() time.Time { return now },
		RunSetup: func(context.Context) error {
			*ran++
			return nil
		},
		ReadSecret: func() (string, error) { return input, nil },
	}
}

func TestCreateThenRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	ran := 0
	c, err := GetWithOptions(context.Background(), dir, opts(t0, " "+tok+"\n", &errb, &ran))
	if err != nil {
		t.Fatal(err)
	}
	if c.Env[envVar] != tok || ran != 1 {
		t.Fatalf("env=%v ran=%d", c.Env, ran)
	}
	fi, err := os.Stat(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	// Second call reads the file and does not run setup.
	c, err = GetWithOptions(context.Background(), dir, opts(t0.Add(time.Hour), "", &errb, &ran))
	if err != nil {
		t.Fatal(err)
	}
	if c.Env[envVar] != tok || ran != 1 {
		t.Fatalf("env=%v ran=%d", c.Env, ran)
	}
	if errb.Len() != 0 {
		t.Fatalf("unexpected warning: %s", errb.String())
	}
}

func TestCreatesMissingDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	var errb bytes.Buffer
	ran := 0
	if _, err := GetWithOptions(context.Background(), dir, opts(t0, tok, &errb, &ran)); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v, err %v", fi.Mode().Perm(), err)
	}
}

func TestBadTokenNotStored(t *testing.T) {
	dir := t.TempDir()
	var errb bytes.Buffer
	ran := 0
	for _, in := range []string{"", "hello", "sk-ant-oat01 abcdefghijklmnop", "sk-ant-oat01-abc", "sk-ant-oat01-abcdefghijk\x1b[31m", "sk-ant-oat01-abcdefghijk\u00e9"} {
		if _, err := GetWithOptions(context.Background(), dir, opts(t0, in, &errb, &ran)); err == nil {
			t.Fatalf("input %q accepted", in)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, fileName)); !os.IsNotExist(err) {
		t.Fatal("file was written")
	}
}

func TestSetupFails(t *testing.T) {
	o := opts(t0, tok, &bytes.Buffer{}, new(int))
	o.RunSetup = func(context.Context) error { return errors.New("boom") }
	if _, err := GetWithOptions(context.Background(), t.TempDir(), o); err == nil {
		t.Fatal("want error")
	}
}

func TestExpiryWarning(t *testing.T) {
	dir := t.TempDir()
	ran := 0
	if _, err := GetWithOptions(context.Background(), dir, opts(t0, tok, &bytes.Buffer{}, &ran)); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		age  time.Duration
		want string
	}{
		{"fresh", 100 * 24 * time.Hour, ""},
		{"just outside", 335 * 24 * time.Hour, ""},
		{"inside", 340 * 24 * time.Hour, "expires in 25 days"},
		{"expired", 400 * 24 * time.Hour, "expired"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var errb bytes.Buffer
			c, err := GetWithOptions(context.Background(), dir, opts(t0.Add(tc.age), "", &errb, &ran))
			if err != nil || c.Env[envVar] != tok {
				t.Fatalf("err=%v env=%v", err, c.Env)
			}
			if tc.want == "" && errb.Len() != 0 || !strings.Contains(errb.String(), tc.want) {
				t.Fatalf("stderr %q, want %q", errb.String(), tc.want)
			}
			if strings.Contains(errb.String(), tok) {
				t.Fatal("token logged")
			}
		})
	}
}

func TestBrokenFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := GetWithOptions(context.Background(), dir, opts(t0, tok, &bytes.Buffer{}, new(int))); err == nil {
		t.Fatal("want error")
	}
}

func TestLooseModesFixed(t *testing.T) {
	dir := t.TempDir()
	ran := 0
	if _, err := GetWithOptions(context.Background(), dir, opts(t0, tok, &bytes.Buffer{}, &ran)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fileName)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	if _, err := GetWithOptions(context.Background(), dir, opts(t0, "", &errb, &ran)); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{path: 0o600, dir: 0o700} {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s mode %v, want %v (err %v)", p, fi.Mode().Perm(), want, err)
		}
	}
	if strings.Count(errb.String(), "warning") != 2 || strings.Contains(errb.String(), tok) {
		t.Errorf("stderr %q", errb.String())
	}
}

func TestIncompleteFile(t *testing.T) {
	for name, body := range map[string]string{
		"empty token":  `{"token":"","created":"2026-01-01T00:00:00Z"}`,
		"zero created": `{"token":"` + tok + `"}`,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, fileName), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := GetWithOptions(context.Background(), dir, opts(t0, tok, &bytes.Buffer{}, new(int)))
		if err == nil || !strings.Contains(err.Error(), "incomplete") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestStaleTmpFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, fileName+".tmp"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := GetWithOptions(context.Background(), dir, opts(t0, tok, &bytes.Buffer{}, new(int))); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.Name() != fileName && e.Name() != fileName+".tmp" {
			t.Errorf("leftover file %s", e.Name())
		}
	}
}

func TestFailedWriteLeavesNoTmp(t *testing.T) {
	dir := t.TempDir()
	// A directory at the target makes the rename fail.
	if err := os.MkdirAll(filepath.Join(dir, fileName, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := write(filepath.Join(dir, fileName), stored{Token: tok, Created: t0}); err == nil {
		t.Fatal("want error")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("leftover files: %v", ents)
	}
}

func TestWarnBoundaries(t *testing.T) {
	cases := []struct {
		left time.Duration
		want string
	}{
		{warnWindow, ""},
		{warnWindow - time.Hour, "expires in 29 days"},
		{time.Hour, "expires in 0 days"},
		{0, "expired"},
	}
	for _, tc := range cases {
		var b bytes.Buffer
		warnExpiry(&b, t0, t0.Add(lifetime-tc.left))
		if tc.want == "" && b.Len() != 0 || !strings.Contains(b.String(), tc.want) {
			t.Errorf("left %v: %q, want %q", tc.left, b.String(), tc.want)
		}
	}
}

func TestReadSecret(t *testing.T) {
	for in, want := range map[string]string{
		"abc":     "abc",
		"abc\n":   "abc\n",
		"abc\r\n": "abc\r\n",
		"\n":      "\n",
	} {
		got, err := readSecret(strings.NewReader(in))
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	if _, err := readSecret(strings.NewReader("")); err == nil {
		t.Error("empty input: want error")
	}
	if got, _ := validate("  " + tok + "\r\n"); got != tok {
		t.Errorf("CRLF not trimmed: %q", got)
	}
}

func TestContextPassedToSetup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	o := opts(t0, tok, &bytes.Buffer{}, new(int))
	o.RunSetup = func(ctx context.Context) error { return ctx.Err() }
	if _, err := GetWithOptions(ctx, t.TempDir(), o); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestPlan(t *testing.T) {
	// The fake claude fails if the token reaches it or it runs outside home.
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	head := "#!/bin/sh\n[ -z \"${CLAUDE_CODE_OAUTH_TOKEN+x}\" ] && [ \"$*\" = 'auth status' ] && [ \"$(pwd -P)\" = '" + home + "' ] || exit 1\n"
	t.Setenv(envVar, tok)
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct{ body, want string }{
		{`echo '{"email":"a@b.c","subscriptionType":"pro"}'`, "pro"},
		{`echo '{"email":"a@b.c"}'`, ""},
		{`echo 'not json a@b.c'`, ""},
		{`echo '{"subscriptionType":"pro"}'; exit 1`, ""},
		{`sleep 10`, ""},
	} {
		if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(head+tc.body), 0o755); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := t.Context(), context.CancelFunc(func() {})
		slow := strings.HasPrefix(tc.body, "sleep")
		if slow {
			ctx, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
		}
		start := time.Now()
		got, err := Plan(ctx, home)
		cancel()
		if slow && (!errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 4*time.Second) {
			t.Errorf("timeout: %v after %v", err, time.Since(start))
		}
		if got != tc.want || (err == nil) != (tc.want != "") || err != nil && strings.Contains(err.Error(), "a@b.c") {
			t.Errorf("%s: got %q, %v", tc.body, got, err)
		}
	}
}
