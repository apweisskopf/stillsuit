package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"stillsuit/internal/config"
)

func TestParseArgsAfterDoubleDash(t *testing.T) {
	in := []string{"--", "-p", "--rebuild-image", "--rebuild-all", "--aws-profile", "x", "-h"}
	a, err := parseArgs(in)
	if err != nil {
		t.Fatal(err)
	}
	if a.RebuildImage || a.RebuildAll || a.Help || len(a.AWSProfiles) != 0 {
		t.Errorf("got %+v", a)
	}
	if !reflect.DeepEqual(a.ClaudeArgs, in[1:]) {
		t.Errorf("claude args: %v", a.ClaudeArgs)
	}
}

func TestParseArgsBadProfile(t *testing.T) {
	for _, args := range [][]string{
		{"--aws-profile", ""},
		{"--aws-profile", "--rebuild-image"},
		{"--aws-profile=-x"},
		{"--aws-profile="},
	} {
		if _, err := parseArgs(args); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
}

func TestParseArgsHelp(t *testing.T) {
	for _, h := range []string{"-h", "--help"} {
		a, err := parseArgs([]string{"--rebuild-image", h})
		if err != nil || !a.Help {
			t.Errorf("%s: %+v %v", h, a, err)
		}
	}
}

func TestResolveProfiles(t *testing.T) {
	cfg := []string{"a"}
	if got := resolve(cfg, nil); !reflect.DeepEqual(got, cfg) {
		t.Errorf("got %v", got)
	}
	if got := resolve(cfg, []string{"b", "c"}); !reflect.DeepEqual(got, []string{"b", "c"}) {
		t.Errorf("got %v", got)
	}
	if got := resolve(cfg, []string{"b", "c", "b"}); !reflect.DeepEqual(got, []string{"b", "c"}) {
		t.Errorf("duplicate: got %v", got)
	}
}

func TestParseArgsConfig(t *testing.T) {
	for _, args := range [][]string{
		{"--config", "c.json", "--", "-p"},
		{"--config=c.json", "--", "-p"},
	} {
		a, err := parseArgs(args)
		if err != nil || a.Config != "c.json" || !reflect.DeepEqual(a.ClaudeArgs, []string{"-p"}) {
			t.Errorf("%q: got %+v, %v", args, a, err)
		}
	}
	a, err := parseArgs([]string{"--", "--config", "c.json"})
	if err != nil || a.Config != "" {
		t.Errorf("after --: got %+v, %v", a, err)
	}
}

func TestParseArgsBadConfig(t *testing.T) {
	for _, args := range [][]string{
		{"--config"},
		{"--config", ""},
		{"--config="},
		{"--config", "a", "--config=b"},
	} {
		if _, err := parseArgs(args); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
}

func TestRunConfigErrors(t *testing.T) {
	if code := run([]string{"--config="}); code != 2 {
		t.Errorf("empty --config: code %d, want 2", code)
	}
	missing := filepath.Join(t.TempDir(), "nope.json")
	if code := run([]string{"--config", missing}); code != 1 {
		t.Errorf("missing --config: code %d, want 1", code)
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	// The default file may be missing.
	c, err := loadConfig(dir, "")
	if err != nil || c.HasGitHub {
		t.Fatalf("default missing: got %+v, %v", c, err)
	}
	// An explicit file may not.
	missing := filepath.Join(dir, "nope.json")
	if _, err := loadConfig(dir, missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("explicit missing: err = %v", err)
	}
	other := filepath.Join(dir, "other.json")
	if err := os.WriteFile(other, []byte(`{"github":[{"match":"a/b","permissions":"write"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = loadConfig(dir, other)
	if err != nil || len(c.GitHub) != 1 {
		t.Fatalf("explicit: got %+v, %v", c, err)
	}
	// A relative path is relative to the current dir.
	t.Chdir(dir)
	c, err = loadConfig(t.TempDir(), "other.json")
	if err != nil || len(c.GitHub) != 1 {
		t.Fatalf("relative: got %+v, %v", c, err)
	}
	// The default file is read when it exists.
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"github":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = loadConfig(dir, "")
	if err != nil || !c.HasGitHub {
		t.Fatalf("default: got %+v, %v", c, err)
	}
}

func TestUsageHasConfig(t *testing.T) {
	if !strings.Contains(usage, "--config PATH") {
		t.Error("usage misses --config")
	}
}

func TestUsageHasRebuildAll(t *testing.T) {
	if !strings.Contains(usage, "--rebuild-all") {
		t.Error("usage misses --rebuild-all")
	}
}

func TestParseArgsAddDir(t *testing.T) {
	a, err := parseArgs([]string{"--add-dir", "../a", "--add-dir=~/b", "--", "c", "-p", "--add-dir", "d"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.AddDirs, []string{"../a", "~/b"}) {
		t.Errorf("add dirs: %v", a.AddDirs)
	}
	// After "--" nothing is parsed.
	want := []string{"c", "-p", "--add-dir", "d"}
	if !reflect.DeepEqual(a.ClaudeArgs, want) {
		t.Errorf("claude args: %v", a.ClaudeArgs)
	}
	a, err = parseArgs([]string{"--add-dir", "./-x"})
	if err != nil || !reflect.DeepEqual(a.AddDirs, []string{"./-x"}) {
		t.Errorf("./-x: got %+v, %v", a, err)
	}
}

func TestParseArgsBadAddDir(t *testing.T) {
	for _, args := range [][]string{
		{"--add-dir"},
		{"--add-dir", ""},
		{"--add-dir="},
		{"--add-dir", "--rebuild-image"},
		{"--add-dir=-x"},
	} {
		if _, err := parseArgs(args); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
	if code := run([]string{"--add-dir="}); code != 2 {
		t.Errorf("empty --add-dir: code %d, want 2", code)
	}
}

func TestUsageHasAddDir(t *testing.T) {
	if !strings.Contains(usage, "--add-dir PATH") {
		t.Error("usage misses --add-dir")
	}
}

func TestParseArgsSSHHost(t *testing.T) {
	a, err := parseArgs([]string{"--ssh-host", "u@h", "--ssh-host=git@g.example.com:2222", "--", "-p", "x", "--ssh-host", "v@h"})
	if err != nil {
		t.Fatal(err)
	}
	want := []config.SSHHost{{User: "u", Host: "h"}, {User: "git", Host: "g.example.com", Port: 2222}}
	if !reflect.DeepEqual(a.SSHHosts, want) {
		t.Errorf("ssh hosts: %+v", a.SSHHosts)
	}
	if !reflect.DeepEqual(a.ClaudeArgs, []string{"-p", "x", "--ssh-host", "v@h"}) {
		t.Errorf("claude args: %v", a.ClaudeArgs)
	}
}

func TestParseArgsBadSSHHost(t *testing.T) {
	for _, tc := range []struct {
		args []string
		msg  string
	}{
		{[]string{"--ssh-host"}, "needs a value"},
		{[]string{"--ssh-host", ""}, "needs USER@HOST"},
		{[]string{"--ssh-host="}, "needs USER@HOST"},
		{[]string{"--ssh-host", "--rebuild-image"}, "needs USER@HOST"},
		{[]string{"--ssh-host=-u@h"}, "needs USER@HOST"},
		{[]string{"--ssh-host", "h"}, "exactly one @"},
		{[]string{"--ssh-host=u@h:0"}, "leading zero"},
		{[]string{"--ssh-host", "u@1.2.3"}, "four parts"},
		{[]string{"--ssh-host", "u@*.example.com"}, "wildcard"},
		{[]string{"--ssh-host", "u@[::1]:22"}, "brackets"},
		{[]string{"--ssh-host", "u@h", "--ssh-host", "u@h."}, `"u@h."`},
	} {
		_, err := parseArgs(tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.msg) || !strings.Contains(err.Error(), "--ssh-host") {
			t.Errorf("%q: err = %v, want %q", tc.args, err, tc.msg)
		}
	}
	if code := run([]string{"--ssh-host=u@"}); code != 2 {
		t.Errorf("bad --ssh-host: code %d, want 2", code)
	}
}

func TestResolveSSHHosts(t *testing.T) {
	cfg := []config.SSHHost{{User: "a", Host: "h"}}
	if got := resolveSSHHosts(cfg, nil); !reflect.DeepEqual(got, cfg) {
		t.Errorf("got %+v", got)
	}
	flags := []config.SSHHost{
		{User: "b", Host: "h"},
		{User: "b", Host: "H", Port: 22},
		{User: "c", Host: "h", Port: 2222},
		{User: "b", Host: "h"},
	}
	want := []config.SSHHost{{User: "b", Host: "h"}, {User: "c", Host: "h", Port: 2222}}
	if got := resolveSSHHosts(cfg, flags); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestUsageHasSSHHost(t *testing.T) {
	if !strings.Contains(usage, "--ssh-host USER@HOST") {
		t.Error("usage misses --ssh-host")
	}
}

func TestParseArgsStrayArg(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		stray string
	}{
		{[]string{"--version"}, "--version"},
		{[]string{"help"}, "help"},
		{[]string{"--rebuild-image", "-p", "fix it"}, "-p"},
		{[]string{"--add-dir", "../a", "--config=c.json", "fix it"}, "fix it"},
	} {
		_, err := parseArgs(tc.args)
		if err == nil {
			t.Errorf("%q accepted", tc.args)
			continue
		}
		if !strings.Contains(err.Error(), `"`+tc.stray+`"`) || !strings.Contains(err.Error(), "after --") ||
			!strings.Contains(err.Error(), "Only args after -- go to claude") {
			t.Errorf("%q: bad message: %v", tc.args, err)
		}
	}
	if code := run([]string{"--version"}); code != 2 {
		t.Errorf("run --version: code %d, want 2", code)
	}
}

func TestParseArgsAfterDashes(t *testing.T) {
	for _, tc := range []struct {
		in, want []string
	}{
		{[]string{"--", "-p", "fix it"}, []string{"-p", "fix it"}},
		{[]string{"--", "--version"}, []string{"--version"}},
		{[]string{"--rebuild-image", "--", "help"}, []string{"help"}},
		{[]string{"--", "-p", "--", "help"}, []string{"-p", "--", "help"}},
	} {
		a, err := parseArgs(tc.in)
		if err != nil || !reflect.DeepEqual(a.ClaudeArgs, tc.want) {
			t.Errorf("%q: got %v, %v", tc.in, a.ClaudeArgs, err)
		}
	}
}

func TestParseArgsAddDirExtraValueHint(t *testing.T) {
	for _, in := range [][]string{
		{"--add-dir", "a", "b"},
		{"--add-dir=a", "b"},
	} {
		_, err := parseArgs(in)
		if err == nil || !strings.Contains(err.Error(), `Unknown argument "b"`) || !strings.Contains(err.Error(), "repeat the flag") {
			t.Errorf("%q: got %v", in, err)
		}
	}
	for _, in := range [][]string{
		{"--rebuild-image", "b"},
		{"b"},
		{""},
	} {
		_, err := parseArgs(in)
		if err == nil || strings.Contains(err.Error(), "repeat the flag") {
			t.Errorf("%q: no hint expected, got %v", in, err)
		}
	}
}

func TestParseArgsTFCTeam(t *testing.T) {
	a, err := parseArgs([]string{"--tfc-team", "o/a", "--tfc-team=o/b", "--tfc-team=o/a", "--", "--tfc-team", "bad"})
	if want := []config.TFCTeam{{Org: "o", Name: "a"}, {Org: "o", Name: "b"}}; err != nil || !reflect.DeepEqual(a.TFCTeams, want) {
		t.Errorf("got %+v, %v", a.TFCTeams, err)
	}
	for _, args := range [][]string{{"--tfc-team"}, {"--tfc-team=o"}} {
		if _, err := parseArgs(args); err == nil || !strings.Contains(err.Error(), "--tfc-team") {
			t.Errorf("%q: err = %v", args, err)
		}
	}
}
