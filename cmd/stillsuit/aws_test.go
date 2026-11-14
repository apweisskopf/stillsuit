package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/awscreds"
	"stillsuit/internal/control"
	"stillsuit/internal/session"
)

// stubAWS is the aws on the PATH of the command. It never contacts AWS.
// The secrets carry the profile name and FAKE_GEN, so a refresh shows.
const stubAWS = `#!/bin/sh
case "$1 $2" in
"configure list-profiles")
  printf 'dev\nprod\nstage\n'
  ;;
"configure export-credentials")
  p="$4"
  echo "$p" >> "$FAKE_DIR/exports"
  if [ -n "$FAKE_EXPIRED" ] && [ ! -f "$FAKE_DIR/logged-in" ]; then
    echo "The SSO session associated with this profile has expired or is not valid." >&2
    exit 255
  fi
  case "$p" in
  bad) echo "The config profile (bad) could not be found" >&2; exit 255;;
  evil) printf '%s\n' '{"Version":1,"AccessKeyId":"AKIAevil","SecretAccessKey":"SECRETevil\n[default]","SessionToken":"TOKENevil","Expiration":"2030-01-01T00:00:00Z"}'; exit 0;;
  esac
  echo '{"Version":1,"AccessKeyId":"AKIA'$p$FAKE_GEN'","SecretAccessKey":"SECRET'$p$FAKE_GEN'","SessionToken":"TOKEN'$p$FAKE_GEN'","Expiration":"2030-01-01T00:00:00Z"}'
  ;;
"sso login")
  echo x >> "$FAKE_DIR/logins"
  touch "$FAKE_DIR/logged-in"
  ;;
esac
`

// awsSession is a live session with the real aws kind.
type awsSession struct {
	Dir    string
	AWSDir string
	Log    *syncBuffer
	fake   string
}

// startAWSSession puts the stub aws on the PATH of the command and starts
// a session with the aws kind and the initial profiles.
func startAWSSession(h *harness, initial ...awscreds.Profile) *awsSession {
	h.t.Helper()
	fake := h.t.TempDir()
	if err := os.WriteFile(filepath.Join(fake, "aws"), []byte(stubAWS), 0o755); err != nil {
		h.t.Fatal(err)
	}
	h.t.Setenv("FAKE_DIR", fake)
	// The host config. prod has no region.
	conf := filepath.Join(fake, "host-config")
	if err := os.WriteFile(conf, []byte("[profile dev]\nregion = eu-west-1\n\n[profile stage]\nregion = eu-west-1\n\n"+
		"[profile default]\nregion = eu-west-1\n\n[profile prod]\noutput = json\n"), 0o600); err != nil {
		h.t.Fatal(err)
	}
	h.t.Setenv("AWS_CONFIG_FILE", conf)
	h.env.Getenv = func(k string) string {
		if k == "PATH" {
			return fake
		}
		return ""
	}

	s, err := session.New(h.t.TempDir(), h.home, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { s.Close() })
	id := filepath.Base(s.Dir)
	if err := control.WriteRecord(s.Dir, control.Record{ID: id, Project: h.t.TempDir(), Started: time.Now(), Version: testVersion}); err != nil {
		h.t.Fatal(err)
	}
	awsDir, err := s.Subdir("aws")
	if err != nil {
		h.t.Fatal(err)
	}
	if err := awscreds.WriteFiles(awsDir, initial); err != nil {
		h.t.Fatal(err)
	}
	log := &syncBuffer{}
	reg := control.NewRegistry()
	if err := reg.Register(control.KindAWS, awscreds.NewLive(awsDir, initial, log)); err != nil {
		h.t.Fatal(err)
	}
	srv, err := control.Start(control.Config{Dir: s.Dir, Version: testVersion, Kinds: reg, Log: log})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { srv.Close() })
	return &awsSession{Dir: s.Dir, AWSDir: awsDir, Log: log, fake: fake}
}

func (s *awsSession) files(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	for _, f := range []string{"credentials", "config"} {
		data, err := os.ReadFile(filepath.Join(s.AWSDir, f))
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
		b.WriteString("--\n")
	}
	return b.String()
}

// fakeFile returns a file the stub wrote, "" when it does not exist.
func (s *awsSession) fakeFile(name string) string {
	b, _ := os.ReadFile(filepath.Join(s.fake, name))
	return string(b)
}

func profile(name, tag string) awscreds.Profile {
	return awscreds.Profile{
		Name:            name,
		AccessKeyID:     "AKIA" + tag,
		SecretAccessKey: "SECRET" + tag,
		SessionToken:    "TOKEN" + tag,
		Expiration:      "2030-01-01T00:00:00Z",
		Region:          "eu-west-1",
	}
}

func noSecrets(t *testing.T, what, s string) {
	t.Helper()
	for _, m := range []string{"AKIA", "SECRET", "TOKEN"} {
		if strings.Contains(s, m) {
			t.Errorf("%s holds %s: %q", what, m, s)
		}
	}
}

func TestAddAWSRefresh(t *testing.T) {
	h := newHarness(t)
	s := startAWSSession(h, profile("dev", "dev0"))
	t.Setenv("FAKE_GEN", "1")
	if code := h.run("", "add", "aws", "dev"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	f := s.files(t)
	if strings.Contains(f, "dev0") || !strings.Contains(f, "[dev]\naws_access_key_id = AKIAdev1\naws_secret_access_key = SECRETdev1\naws_session_token = TOKENdev1\n") {
		t.Errorf("files:\n%s", f)
	}
	e := h.errb.String()
	for _, want := range []string{"stillsuit: aws profile dev valid until ", "Refreshed aws dev\n", "aws default profile: dev\n"} {
		if !strings.Contains(e, want) {
			t.Errorf("stderr misses %q:\n%s", want, e)
		}
	}
	if h.out.Len() != 0 {
		t.Errorf("stdout %q", h.out.String())
	}
	if !strings.Contains(s.Log.String(), "control: add aws dev expires=2030-01-01T00:00:00Z\n") {
		t.Errorf("log %q", s.Log.String())
	}
	noSecrets(t, "stderr", e)
	noSecrets(t, "log", s.Log.String())
}

// The default follows every add and remove.
func TestAWSDefaultFollows(t *testing.T) {
	h := newHarness(t)
	s := startAWSSession(h)
	defaults := func(want int, from string) {
		t.Helper()
		f := s.files(t)
		if n := strings.Count(f, "[default]"); n != want {
			t.Fatalf("%d [default] sections, want %d:\n%s", n, want, f)
		}
		if want > 0 && !strings.Contains(f, "[default]\naws_access_key_id = AKIA"+from+"\n") {
			t.Fatalf("default not from %s:\n%s", from, f)
		}
	}
	run := func(wantErr string, args ...string) {
		t.Helper()
		if code := h.run("", args...); code != 0 {
			t.Fatalf("%v: code %d, %s", args, code, h.errb.String())
		}
		if !strings.Contains(h.errb.String(), wantErr) {
			t.Fatalf("%v: stderr misses %q:\n%s", args, wantErr, h.errb.String())
		}
		noSecrets(t, "stderr", h.errb.String())
	}

	run("aws default profile: dev\n", "add", "aws", "dev")
	defaults(2, "dev")
	run("aws default profile: none", "add", "aws", "stage")
	defaults(0, "")
	// Two to one creates a default.
	run("Removed aws stage\naws default profile: dev\n", "remove", "aws", "stage")
	defaults(2, "dev")
	// A profile named default is the default, with one section.
	run("aws default profile: default\n", "add", "aws", "default")
	defaults(2, "default")
	if n := strings.Count(s.files(t), "[default]\nregion"); n != 1 {
		t.Errorf("%d [default] in config", n)
	}
	noSecrets(t, "log", s.Log.String())
}

// One failed export sends nothing, so the session does not change.
func TestAddAWSPartialExportFailure(t *testing.T) {
	h := newHarness(t)
	s := startAWSSession(h, profile("dev", "dev"))
	before := s.files(t)
	if code := h.run("", "add", "aws", "stage", "bad"); code != 1 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if !strings.Contains(h.errb.String(), "could not be found") {
		t.Errorf("stderr %q", h.errb.String())
	}
	if s.fakeFile("exports") != "stage\nbad\n" {
		t.Errorf("exports %q", s.fakeFile("exports"))
	}
	if s.files(t) != before {
		t.Errorf("files changed:\n%s", s.files(t))
	}
	if s.Log.String() != "" {
		t.Errorf("the session got a request: %q", s.Log.String())
	}
}

// A value that could add a line is refused before the send.
func TestAddAWSRefusesValue(t *testing.T) {
	h := newHarness(t)
	s := startAWSSession(h, profile("dev", "dev"))
	before := s.files(t)
	if code := h.run("", "add", "aws", "evil"); code != 1 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if s.files(t) != before || s.Log.String() != "" {
		t.Errorf("session changed: %q\n%s", s.Log.String(), s.files(t))
	}
	noSecrets(t, "stderr", h.errb.String())
}

func TestAddAWSBadNameBeforeExport(t *testing.T) {
	h := newHarness(t)
	s := startAWSSession(h)
	for _, name := range []string{"a]b", "a\nb", " a"} {
		if code := h.run("", "add", "aws", "dev", name); code != 2 {
			t.Errorf("%q: code %d, %s", name, code, h.errb.String())
		}
	}
	if code := h.run("", "remove", "aws", "a[b"); code != 2 {
		t.Errorf("remove: code %d", code)
	}
	if s.fakeFile("exports") != "" {
		t.Errorf("exports ran: %q", s.fakeFile("exports"))
	}
}

func TestAddAWSNotOnPath(t *testing.T) {
	h := newHarness(t)
	startAWSSession(h)
	empty := t.TempDir()
	h.env.Getenv = func(k string) string {
		if k == "PATH" {
			return "relative:" + empty
		}
		return ""
	}
	if code := h.run("", "add", "aws", "dev"); code != 1 || !strings.Contains(h.errb.String(), "aws is not on the PATH") {
		t.Errorf("code %d, %s", code, h.errb.String())
	}
}

func TestAddAWSNoTerminal(t *testing.T) {
	h := newHarness(t)
	s := startAWSSession(h)
	if code := h.run("", "add", "aws"); code != 2 || !strings.Contains(h.errb.String(), "PROFILE") {
		t.Errorf("code %d, %s", code, h.errb.String())
	}
	if s.fakeFile("exports") != "" {
		t.Error("export ran")
	}
}

// The menu lists the host profiles and marks those the session has.
func TestAddAWSMenu(t *testing.T) {
	h := newHarness(t)
	h.env.Interactive = true
	s := startAWSSession(h, profile("dev", "dev"))
	if code := h.run("2\n", "add", "aws"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if !strings.Contains(h.errb.String(), "Add which AWS profile?\n1  dev (refresh)\n2  prod\n3  stage\n") {
		t.Errorf("menu:\n%s", h.errb.String())
	}
	if s.fakeFile("exports") != "prod\n" {
		t.Errorf("exports %q", s.fakeFile("exports"))
	}
	// prod has no host region, so its config section is empty.
	if !strings.Contains(s.files(t), "[profile prod]\n\n") {
		t.Errorf("files:\n%s", s.files(t))
	}
}

// aws sso login runs only with a terminal.
func TestAddAWSLoginNeedsTerminal(t *testing.T) {
	h := newHarness(t)
	s := startAWSSession(h)
	t.Setenv("FAKE_EXPIRED", "1")
	if code := h.run("", "add", "aws", "dev"); code != 1 || !strings.Contains(h.errb.String(), "aws sso login --profile dev") {
		t.Errorf("code %d, %s", code, h.errb.String())
	}
	if s.fakeFile("logins") != "" {
		t.Error("login ran without a terminal")
	}
	h.env.Interactive = true
	if code := h.run("", "add", "aws", "dev"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if s.fakeFile("logins") != "x\n" || !strings.Contains(h.errb.String(), "running aws sso login") {
		t.Errorf("logins %q, stderr %s", s.fakeFile("logins"), h.errb.String())
	}
}

func TestRemoveAWSMissing(t *testing.T) {
	h := newHarness(t)
	s := startAWSSession(h, profile("dev", "dev"), profile("prod", "prod"))
	before := s.files(t)
	if code := h.run("", "remove", "aws", "prod", "stage"); code != 2 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if s.files(t) != before {
		t.Error("files changed")
	}
}

func TestRemoveAWSMenu(t *testing.T) {
	h := newHarness(t)
	h.env.Interactive = true
	s := startAWSSession(h, profile("dev", "dev"), profile("prod", "prod"))
	if code := h.run("2\n", "remove", "aws"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if !strings.Contains(h.errb.String(), "1  dev\n2  prod\n") || strings.Contains(s.files(t), "prod") {
		t.Errorf("stderr %s\nfiles %s", h.errb.String(), s.files(t))
	}
}

func TestListAWS(t *testing.T) {
	old := awsNow
	now := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
	awsNow = func() time.Time { return now }
	t.Cleanup(func() { awsNow = old })

	h := newHarness(t)
	soon := profile("dev", "dev")
	soon.Expiration = "2030-01-01T18:12:00Z"
	gone := profile("prod", "prod")
	gone.Expiration = "2030-01-01T09:00:00Z"
	gone.Region = ""
	later := profile("stage", "stage")
	later.Expiration = "2030-01-02T01:00:00Z"
	s := startAWSSession(h, soon, gone, later)
	if code := h.run("", "list", "aws"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	want := "aws\n" +
		"  dev    expires 18:12             eu-west-1\n" +
		"  prod   expired 09:00             -\n" +
		"  stage  expires 2030-01-02 01:00  eu-west-1\n"
	if h.out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", h.out.String(), want)
	}
	noSecrets(t, "list", h.out.String())

	if code := h.run("", "remove", "aws", "prod", "stage"); code != 0 {
		t.Fatal(h.errb.String())
	}
	if code := h.run("", "list"); code != 0 {
		t.Fatal(h.errb.String())
	}
	if h.out.String() != "aws\n  dev  expires 18:12  eu-west-1  default\n" {
		t.Errorf("got %q", h.out.String())
	}
	if code := h.run("", "remove", "aws", "dev"); code != 0 {
		t.Fatal(h.errb.String())
	}
	if code := h.run("", "list", "aws"); code != 0 || h.out.String() != "aws\n  none\n" {
		t.Errorf("code %d, %q", code, h.out.String())
	}
	noSecrets(t, "log", s.Log.String())
}

// Done prints one exact line per name.
func TestAWSDone(t *testing.T) {
	for _, c := range []struct{ op, result, want string }{
		{control.OpAdd, `{"names":["dev"],"default":"dev","count":1}`, "Added aws dev\naws default profile: dev\n"},
		{control.OpAdd, `{"names":["dev"],"refreshed":["dev"],"default":"dev","count":1}`, "Refreshed aws dev\naws default profile: dev\n"},
		{control.OpRemove, `{"names":["dev"],"count":0}`, "Removed aws dev\n"},
	} {
		var b strings.Builder
		if err := (awsCmd{}).Done(&b, c.op, json.RawMessage(c.result)); err != nil {
			t.Fatal(err)
		}
		if b.String() != c.want {
			t.Errorf("%s %s: got %q, want %q", c.op, c.result, b.String(), c.want)
		}
	}
}
