package gitlab

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"stillsuit/internal/config"
	"stillsuit/internal/session"
)

const fakeToken = "glpat-fake-session-token"

func newSession(t *testing.T) *session.Session {
	t.Helper()
	s, err := session.New(t.TempDir(), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestWriteToken(t *testing.T) {
	s := newSession(t)
	c, err := WriteToken(s, config.GitLab{Host: "gitlab.example.com"}, fakeToken)
	if err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(s.Dir, "gitlab")
	helper := `!f() { if [ "$1" = get ]; then printf 'username=oauth2\npassword=%s\n' "$(cat /etc/stillsuit/gitlab/token)"; fi; }; f`
	want := session.Contribution{
		Mounts: []session.Mount{{Host: dir, Container: "/etc/stillsuit/gitlab", ReadOnly: true}},
		Env:    map[string]string{"STILLSUIT_GITLAB_HOST": "gitlab.example.com"},
		GitConfig: []session.GitConfigEntry{
			{Key: "credential.https://gitlab.example.com.helper", Value: ""},
			{Key: "credential.https://gitlab.example.com.helper", Value: helper},
			{Key: "http.https://gitlab.example.com/.followRedirects", Value: "false"},
			{Key: "url.https://gitlab.example.com/.insteadOf", Value: "git@gitlab.example.com:"},
			{Key: "url.https://gitlab.example.com/.insteadOf", Value: "ssh://git@gitlab.example.com/"},
		},
	}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("contribution:\n got %+v\nwant %+v", c, want)
	}
	for k, v := range c.Env {
		if strings.Contains(v, fakeToken) {
			t.Errorf("env %s holds the token, it must not go into an env var", k)
		}
	}

	data, err := os.ReadFile(filepath.Join(dir, "token"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != fakeToken {
		t.Errorf("token file %q", data)
	}
	for p, mode := range map[string]os.FileMode{
		dir:                         0o700 | os.ModeDir,
		filepath.Join(dir, "token"): 0o600,
	} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != mode {
			t.Errorf("%s: mode %v, want %v", p, fi.Mode(), mode)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("gitlab dir has %d entries, want 1", len(entries))
	}

	// The file is written once.
	if _, err := WriteToken(s, config.GitLab{Host: "gitlab.example.com"}, "glpat-other"); err == nil {
		t.Error("second write: no error")
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "token")); string(data) != fakeToken {
		t.Errorf("token file changed to %q", data)
	}
}

func TestWriteTokenNarrowsDir(t *testing.T) {
	s := newSession(t)
	// A dir that exists with a wider mode is narrowed.
	if err := os.Mkdir(filepath.Join(s.Dir, "gitlab"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteToken(s, config.GitLab{Host: "gitlab.example.com"}, fakeToken); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(s.Dir, "gitlab"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v", fi.Mode())
	}
}

func TestWriteTokenRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ host, token string }{
		"empty host":  {"", fakeToken},
		"empty token": {"gitlab.example.com", ""},
		"newline":     {"gitlab.example.com", "glpat-a\npassword=b"},
		"space":       {"gitlab.example.com", "glpat-a b"},
		"tab":         {"gitlab.example.com", "glpat-a\tb"},
		"del":         {"gitlab.example.com", "glpat-a\x7f"},
		"non-ascii":   {"gitlab.example.com", "glpat-\xc3\xa4"},
		"high byte":   {"gitlab.example.com", "glpat-a\x80"},
	} {
		s := newSession(t)
		if _, err := WriteToken(s, config.GitLab{Host: tc.host}, tc.token); err == nil {
			t.Errorf("%s: no error", name)
		}
		if _, err := os.Stat(filepath.Join(s.Dir, "gitlab", "token")); !os.IsNotExist(err) {
			t.Errorf("%s: token file written", name)
		}
	}
}

func TestCredentialHelper(t *testing.T) {
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte(fakeToken), 0o600); err != nil {
		t.Fatal(err)
	}
	// Git runs the helper after the "!" through sh with the action appended.
	script := strings.ReplaceAll(strings.TrimPrefix(credentialHelper, "!"), ContainerToken, tok)
	if script == strings.TrimPrefix(credentialHelper, "!") {
		t.Fatal("token path not found in credential helper")
	}
	run := func(action string) string {
		t.Helper()
		out, err := exec.Command("sh", "-c", script+" "+action).Output()
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return string(out)
	}
	if got, want := run("get"), "username=oauth2\npassword="+fakeToken+"\n"; got != want {
		t.Errorf("get = %q, want %q", got, want)
	}
	for _, action := range []string{"store", "erase"} {
		if got := run(action); got != "" {
			t.Errorf("%s = %q, want no output", action, got)
		}
	}
}
