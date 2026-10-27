package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseArgsAfterDoubleDash(t *testing.T) {
	in := []string{"-p", "--", "--rebuild", "--rebuild-all", "--aws-profile", "x", "--bare", "-h"}
	a, err := parseArgs(in)
	if err != nil {
		t.Fatal(err)
	}
	if a.Rebuild || a.RebuildAll || a.Help || len(a.AWSProfiles) != 0 {
		t.Errorf("got %+v", a)
	}
	if !reflect.DeepEqual(a.ClaudeArgs, in) {
		t.Errorf("claude args: %v", a.ClaudeArgs)
	}
}

func TestParseArgsBadProfile(t *testing.T) {
	for _, args := range [][]string{
		{"--aws-profile", ""},
		{"--aws-profile", "--rebuild"},
		{"--aws-profile=-x"},
		{"--aws-profile="},
	} {
		if _, err := parseArgs(args); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
}

func TestParseArgsBare(t *testing.T) {
	if _, err := parseArgs([]string{"--resume", "--bare"}); err == nil {
		t.Error("--bare accepted")
	}
}

func TestParseArgsHelp(t *testing.T) {
	for _, h := range []string{"-h", "--help"} {
		a, err := parseArgs([]string{"--rebuild", h})
		if err != nil || !a.Help {
			t.Errorf("%s: %+v %v", h, a, err)
		}
	}
}

func TestResolveProfiles(t *testing.T) {
	cfg := []string{"a"}
	if got := resolveProfiles(cfg, nil); !reflect.DeepEqual(got, cfg) {
		t.Errorf("got %v", got)
	}
	if got := resolveProfiles(cfg, []string{"b", "c"}); !reflect.DeepEqual(got, []string{"b", "c"}) {
		t.Errorf("got %v", got)
	}
}

func TestParseArgsConfig(t *testing.T) {
	for _, args := range [][]string{
		{"--config", "c.json", "-p"},
		{"-p", "--config=c.json"},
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
	a, err := parseArgs([]string{"--add-dir", "../a", "-p", "--add-dir=~/b", "c", "--", "--add-dir", "d"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.AddDirs, []string{"../a", "~/b"}) {
		t.Errorf("add dirs: %v", a.AddDirs)
	}
	// One value only, so "c" goes to claude. After "--" nothing is parsed.
	want := []string{"-p", "c", "--", "--add-dir", "d"}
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
		{"--add-dir", "--rebuild"},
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
