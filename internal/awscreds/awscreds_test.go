package awscreds

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stillsuit/internal/session"
)

const fakeScript = `#!/bin/sh
state="$FAKE_DIR/state"
case "$1 $2" in
"configure export-credentials")
  profile="$4"
  echo x >> "$FAKE_DIR/exports"
  if [ -n "$FAKE_EXPIRED" ] && [ ! -f "$state/logged-in" ]; then
    echo "The SSO session associated with this profile has expired or is not valid." >&2
    exit 255
  fi
  case "$profile" in
  static) echo '{"Version":1,"AccessKeyId":"AKIAstatic","SecretAccessKey":"FAKESECRETstatic"}'; exit 0;;
  noexp) echo '{"Version":1,"AccessKeyId":"AKIAnoexp","SecretAccessKey":"FAKESECRETnoexp","SessionToken":"FAKETOKENnoexp"}'; exit 0;;
  garbage) echo 'not json FAKESECRETgarbage'; exit 0;;
  evil) printf '%s\n' '{"Version":1,"AccessKeyId":"AKIAevil","SecretAccessKey":"FAKESECRET\n[x]","SessionToken":"FAKETOKENevil","Expiration":"2030-01-01T00:00:00Z"}'; exit 0;;
  sso-admin) echo "ExpiredToken: the token for profile sso-admin is expired" >&2; exit 255;;
  esac
  if [ "$profile" = "bad" ]; then echo "The config profile (bad) could not be found" >&2; exit 255; fi
  echo '{"Version":1,"AccessKeyId":"AKIA'$profile'","SecretAccessKey":"secret'$profile'","SessionToken":"tok'$profile'","Expiration":"2030-01-01T00:00:00Z"}'
  ;;
"configure get")
  if [ "$5" = "noregion" ]; then exit 1; fi
  echo "eu-west-1"
  ;;
"sso login")
  echo x >> "$FAKE_DIR/logins"
  if [ -z "$FAKE_LOGIN_USELESS" ]; then mkdir -p "$state"; touch "$state/logged-in"; fi
  ;;
esac
`

func setup(t *testing.T) *session.Session {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "aws")
	if err := os.WriteFile(script, []byte(fakeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_DIR", dir)
	old := awsCmd
	awsCmd = script
	t.Cleanup(func() { awsCmd = old })
	oldErr := stderr
	stderr = io.Discard
	t.Cleanup(func() { stderr = oldErr })
	s, err := session.New(t.TempDir(), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWrite(t *testing.T) {
	s := setup(t)
	c, _, err := Write(context.Background(), s, []string{"default", "dev", "noregion"})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Mounts) != 1 {
		t.Fatalf("mounts: %v", c.Mounts)
	}
	m := c.Mounts[0]
	if m.Host != filepath.Join(s.Dir, "aws") || m.Container != filepath.Join(s.HomeDir, ".aws") || !m.ReadOnly {
		t.Errorf("bad mount %+v", m)
	}
	creds := read(t, filepath.Join(m.Host, "credentials"))
	for _, want := range []string{
		"[default]\naws_access_key_id = AKIAdefault\naws_secret_access_key = secretdefault\naws_session_token = tokdefault\n",
		"[dev]\n",
		"[noregion]\n",
	} {
		if !strings.Contains(creds, want) {
			t.Errorf("credentials missing %q:\n%s", want, creds)
		}
	}
	conf := read(t, filepath.Join(m.Host, "config"))
	want := "[default]\nregion = eu-west-1\n\n[profile dev]\nregion = eu-west-1\n\n[profile noregion]\n\n"
	if conf != want {
		t.Errorf("config:\n%s", conf)
	}
	for _, f := range []string{"credentials", "config"} {
		fi, _ := os.Stat(filepath.Join(m.Host, f))
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", f, fi.Mode())
		}
	}
	di, _ := os.Stat(m.Host)
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v", di.Mode())
	}
}

// The default rule: a profile named default always is the default, one
// profile is the default, two or more mean none. AWS_PROFILE is never set.
func TestDefaultProfile(t *testing.T) {
	cases := map[string]struct {
		profiles  []string
		creds     string
		conf      string
		wantFirst string
	}{
		"none": {nil, "", "", ""},
		"one": {[]string{"dev"},
			"[default]\naws_access_key_id = AKIAdev\naws_secret_access_key = secretdev\naws_session_token = tokdev\n\n" +
				"[dev]\naws_access_key_id = AKIAdev\naws_secret_access_key = secretdev\naws_session_token = tokdev\n\n",
			"[default]\nregion = eu-west-1\n\n[profile dev]\nregion = eu-west-1\n\n", "default"},
		"one without region": {[]string{"noregion"},
			"[default]\naws_access_key_id = AKIAnoregion\naws_secret_access_key = secretnoregion\naws_session_token = toknoregion\n\n" +
				"[noregion]\naws_access_key_id = AKIAnoregion\naws_secret_access_key = secretnoregion\naws_session_token = toknoregion\n\n",
			"[default]\n\n[profile noregion]\n\n", "default"},
		"duplicate": {[]string{"dev", "dev"},
			"[default]\naws_access_key_id = AKIAdev\naws_secret_access_key = secretdev\naws_session_token = tokdev\n\n" +
				"[dev]\naws_access_key_id = AKIAdev\naws_secret_access_key = secretdev\naws_session_token = tokdev\n\n",
			"[default]\nregion = eu-west-1\n\n[profile dev]\nregion = eu-west-1\n\n", "default"},
		"two": {[]string{"dev", "prod"},
			"[dev]\naws_access_key_id = AKIAdev\naws_secret_access_key = secretdev\naws_session_token = tokdev\n\n" +
				"[prod]\naws_access_key_id = AKIAprod\naws_secret_access_key = secretprod\naws_session_token = tokprod\n\n",
			"[profile dev]\nregion = eu-west-1\n\n[profile prod]\nregion = eu-west-1\n\n", "dev"},
		"named default with another": {[]string{"dev", "default"},
			"[dev]\naws_access_key_id = AKIAdev\naws_secret_access_key = secretdev\naws_session_token = tokdev\n\n" +
				"[default]\naws_access_key_id = AKIAdefault\naws_secret_access_key = secretdefault\naws_session_token = tokdefault\n\n",
			"[profile dev]\nregion = eu-west-1\n\n[default]\nregion = eu-west-1\n\n", "dev"},
		"named default alone": {[]string{"default"},
			"[default]\naws_access_key_id = AKIAdefault\naws_secret_access_key = secretdefault\naws_session_token = tokdefault\n\n",
			"[default]\nregion = eu-west-1\n\n", "default"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := setup(t)
			c, _, err := Write(context.Background(), s, tc.profiles)
			if err != nil {
				t.Fatal(err)
			}
			if len(c.Env) != 0 {
				t.Errorf("env %v", c.Env)
			}
			if len(c.Mounts) != 1 || c.Mounts[0].Host != filepath.Join(s.Dir, "aws") || !c.Mounts[0].ReadOnly {
				t.Fatalf("mounts: %+v", c.Mounts)
			}
			creds := read(t, filepath.Join(s.Dir, "aws", "credentials"))
			if creds != tc.creds {
				t.Errorf("credentials:\n%s", creds)
			}
			if conf := read(t, filepath.Join(s.Dir, "aws", "config")); conf != tc.conf {
				t.Errorf("config:\n%s", conf)
			}
			if tc.wantFirst != "" && !strings.HasPrefix(creds, "["+tc.wantFirst+"]\n") {
				t.Errorf("credentials do not start with %s:\n%s", tc.wantFirst, creds)
			}
			if strings.Count(creds, "[default]") > 1 {
				t.Errorf("two default sections:\n%s", creds)
			}
		})
	}
}

// Render is pure. Default follows the same rule.
func TestRender(t *testing.T) {
	p := func(n string) Profile {
		return Profile{Name: n, AccessKeyID: "A" + n, SecretAccessKey: "S" + n, SessionToken: "T" + n, Region: "r-" + n}
	}
	if c, f := Render(nil); len(c) != 0 || len(f) != 0 {
		t.Errorf("no profiles: %q %q", c, f)
	}
	for _, tc := range []struct {
		in   []Profile
		want string
	}{
		{nil, ""},
		{[]Profile{p("a")}, "a"},
		{[]Profile{p("a"), p("a")}, "a"},
		{[]Profile{p("a"), p("b")}, ""},
		{[]Profile{p("a"), p("default"), p("b")}, "default"},
	} {
		if got := Default(tc.in); got != tc.want {
			t.Errorf("Default(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
	creds, conf := Render([]Profile{p("a")})
	if string(conf) != "[default]\nregion = r-a\n\n[profile a]\nregion = r-a\n\n" {
		t.Errorf("config:\n%s", conf)
	}
	if !strings.HasPrefix(string(creds), "[default]\naws_access_key_id = Aa\naws_secret_access_key = Sa\naws_session_token = Ta\n\n[a]\n") {
		t.Errorf("credentials:\n%s", creds)
	}
}

func TestWriteInPlace(t *testing.T) {
	s := setup(t)
	if _, _, err := Write(context.Background(), s, []string{"dev"}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(s.Dir, "aws", "credentials")
	before, _ := os.Stat(p)
	if _, _, err := Write(context.Background(), s, []string{"dev"}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(p)
	if !os.SameFile(before, after) {
		t.Error("file was replaced, not written in place")
	}
}

func TestSSORetry(t *testing.T) {
	s := setup(t)
	t.Setenv("FAKE_EXPIRED", "1")
	if _, _, err := Write(context.Background(), s, []string{"dev"}); err != nil {
		t.Fatal(err)
	}
	logins := read(t, filepath.Join(os.Getenv("FAKE_DIR"), "logins"))
	if logins != "x\n" {
		t.Errorf("logins: %q", logins)
	}
	creds := read(t, filepath.Join(s.Dir, "aws", "credentials"))
	if !strings.Contains(creds, "aws_access_key_id = AKIAdev\n") || !strings.Contains(creds, "aws_session_token = tokdev\n") {
		t.Errorf("credentials after retry:\n%s", creds)
	}
}

func TestSSOLoginDoesNotHelp(t *testing.T) {
	s := setup(t)
	t.Setenv("FAKE_EXPIRED", "1")
	t.Setenv("FAKE_LOGIN_USELESS", "1")
	_, _, err := Write(context.Background(), s, []string{"dev"})
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "SSO session") {
		t.Errorf("error lost the export stderr: %v", err)
	}
	d := os.Getenv("FAKE_DIR")
	if got := read(t, filepath.Join(d, "logins")); got != "x\n" {
		t.Errorf("logins: %q", got)
	}
	if got := read(t, filepath.Join(d, "exports")); got != "x\nx\n" {
		t.Errorf("exports: %q", got)
	}
}

func TestRefusesLongLived(t *testing.T) {
	for _, name := range []string{"static", "noexp", "garbage", "evil"} {
		s := setup(t)
		_, _, err := Write(context.Background(), s, []string{name})
		if err == nil {
			t.Errorf("%s: want error", name)
			continue
		}
		if !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "FAKE") {
			t.Errorf("%s: error %q", name, err)
		}
		// Nothing under the session dir may hold the key material.
		filepath.WalkDir(s.Dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if b, err := os.ReadFile(p); err == nil && bytes.Contains(b, []byte("FAKE")) {
				t.Errorf("%s: key material written to %s", name, p)
			}
			return nil
		})
	}
}

// Without Login, an expired SSO session fails and no login runs.
func TestExportNoLogin(t *testing.T) {
	setup(t)
	t.Setenv("FAKE_EXPIRED", "1")
	var b bytes.Buffer
	x := Exporter{Aws: awsCmd, Stdin: strings.NewReader(""), Stdout: &b, Stderr: &b}
	_, err := x.Export(context.Background(), "dev")
	if err == nil || !strings.Contains(err.Error(), "aws sso login --profile dev") {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("FAKE_DIR"), "logins")); err == nil {
		t.Error("login ran without a terminal")
	}
}

func TestStderrLines(t *testing.T) {
	s := setup(t)
	var b bytes.Buffer
	old := stderr
	stderr = &b
	t.Cleanup(func() { stderr = old })
	t.Setenv("FAKE_EXPIRED", "1")
	if _, _, err := Write(context.Background(), s, []string{"dev"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"profile dev expired, running aws sso login", "profile dev valid until 20"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("stderr missing %q:\n%s", want, b.String())
		}
	}
}

func TestProfileNameDoesNotTriggerLogin(t *testing.T) {
	s := setup(t)
	if _, _, err := Write(context.Background(), s, []string{"sso-admin"}); err == nil {
		t.Fatal("want error")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("FAKE_DIR"), "logins")); err == nil {
		t.Error("login ran because of the profile name")
	}
}

func TestOtherErrorNoLogin(t *testing.T) {
	s := setup(t)
	if _, _, err := Write(context.Background(), s, []string{"bad"}); err == nil {
		t.Fatal("want error")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("FAKE_DIR"), "logins")); err == nil {
		t.Error("login ran for non-SSO error")
	}
}

func TestSSOExpired(t *testing.T) {
	yes := []string{
		"Error when retrieving token from sso: Token has expired and refresh failed",
		"The SSO session associated with this profile has expired or is not valid.",
		"Error loading SSO Token: Token for https://x does not exist",
		"The SSO access token has either expired or is otherwise invalid.",
		"run aws sso login --profile dev",
	}
	no := []string{"", "The config profile (x) could not be found", "Unable to locate credentials", "ExpiredToken for sso-dev"}
	for _, e := range yes {
		if !ssoExpired(e, "dev") {
			t.Errorf("want expired: %q", e)
		}
	}
	for _, e := range no {
		if ssoExpired(e, "sso-dev") {
			t.Errorf("want not expired: %q", e)
		}
	}
}

func TestInvalidName(t *testing.T) {
	s := setup(t)
	for _, name := range []string{"a]\n[x", "", " a", "a ", "--debug", "-x", "a\x01", "a\u2028"} {
		if _, _, err := Write(context.Background(), s, []string{name}); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
}
