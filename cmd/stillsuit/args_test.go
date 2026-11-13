package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseArgs(t *testing.T) {
	a, err := parseArgs([]string{"--aws-profile", "a", "--aws-profile", "b", "-p", "hi", "--resume"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.AWSProfiles, []string{"a", "b"}) {
		t.Errorf("profiles: %v", a.AWSProfiles)
	}
	if !reflect.DeepEqual(a.ClaudeArgs, []string{"-p", "hi", "--resume"}) {
		t.Errorf("claude args: %v", a.ClaudeArgs)
	}
	if a.RebuildImage || a.RebuildAll {
		t.Error("rebuild set")
	}
}

func TestParseArgsMixed(t *testing.T) {
	a, err := parseArgs([]string{"--resume", "--aws-profile=x", "--rebuild-image", "--rebuild-all", "--model", "opus", "--", "--rebuild-all"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.AWSProfiles, []string{"x"}) || !a.RebuildImage || !a.RebuildAll {
		t.Errorf("got %+v", a)
	}
	want := []string{"--resume", "--model", "opus", "--", "--rebuild-all"}
	if !reflect.DeepEqual(a.ClaudeArgs, want) {
		t.Errorf("claude args: %v", a.ClaudeArgs)
	}
}

func TestParseArgsNone(t *testing.T) {
	a, err := parseArgs(nil)
	if err != nil || len(a.ClaudeArgs) != 0 {
		t.Fatalf("got %+v, %v", a, err)
	}
}

func TestParseArgsMissingValue(t *testing.T) {
	if _, err := parseArgs([]string{"--aws-profile"}); err == nil {
		t.Error("want error")
	}
	if _, err := parseArgs([]string{"--aws-profile="}); err == nil {
		t.Error("want error")
	}
}

func TestParseArgsRebuildAllAlone(t *testing.T) {
	a, err := parseArgs([]string{"--rebuild-all"})
	if err != nil {
		t.Fatal(err)
	}
	if a.RebuildImage || !a.RebuildAll || len(a.ClaudeArgs) != 0 {
		t.Errorf("got %+v", a)
	}
}

func TestParseArgsRebuildFlags(t *testing.T) {
	a, err := parseArgs([]string{"--rebuild-image", "--rebuild-mise"})
	if err != nil {
		t.Fatal(err)
	}
	if !a.RebuildImage || a.RebuildAll || !a.RebuildMise || len(a.ClaudeArgs) != 0 {
		t.Errorf("got %+v", a)
	}
	// Both image flags are kept. The caller lets RebuildAll win.
	a, err = parseArgs([]string{"--rebuild-all", "--rebuild-image"})
	if err != nil || !a.RebuildAll || !a.RebuildImage || a.RebuildMise {
		t.Errorf("got %+v, %v", a, err)
	}
}

func TestParseArgsRebuildRemoved(t *testing.T) {
	for _, in := range [][]string{{"--rebuild"}, {"-p", "--rebuild"}, {"--rebuild=x"}} {
		_, err := parseArgs(in)
		if err == nil {
			t.Errorf("%q accepted", in)
			continue
		}
		for _, w := range []string{"--rebuild-image", "--rebuild-all", "--rebuild-mise"} {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%q: message misses %s: %v", in, w, err)
			}
		}
	}
	// After a bare "--" it is a claude value.
	if _, err := parseArgs([]string{"--", "--rebuild"}); err != nil {
		t.Error(err)
	}
}

func TestParseArgsRebuildWithValue(t *testing.T) {
	for _, in := range []string{"--rebuild-mise=x", "--rebuild-image=1", "--rebuild-all="} {
		_, err := parseArgs([]string{in})
		if err == nil || !strings.Contains(err.Error(), "takes no value") {
			t.Errorf("%q: got %v", in, err)
		}
	}
}

func TestParseArgsRebuildFlagsAfterDoubleDash(t *testing.T) {
	in := []string{"-p", "--", "--rebuild-image", "--rebuild-mise", "--rebuild-mise=x"}
	a, err := parseArgs(in)
	if err != nil || a.RebuildImage || a.RebuildMise || !reflect.DeepEqual(a.ClaudeArgs, in) {
		t.Errorf("got %+v, %v", a, err)
	}
}

func TestUsageHasRebuildFlags(t *testing.T) {
	for _, w := range []string{"--rebuild-image", "--rebuild-all", "--rebuild-mise"} {
		if !strings.Contains(usage, w) {
			t.Errorf("usage misses %s", w)
		}
	}
	if strings.Contains(usage, "--rebuild ") || strings.Contains(usage, "--rebuild\n") {
		t.Error("usage names the removed --rebuild")
	}
}
