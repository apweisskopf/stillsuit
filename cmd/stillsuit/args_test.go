package main

import (
	"reflect"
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
	if a.Rebuild || a.RebuildAll {
		t.Error("rebuild set")
	}
}

func TestParseArgsMixed(t *testing.T) {
	a, err := parseArgs([]string{"--resume", "--aws-profile=x", "--rebuild", "--rebuild-all", "--model", "opus", "--", "--rebuild-all"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.AWSProfiles, []string{"x"}) || !a.Rebuild || !a.RebuildAll {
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
	if a.Rebuild || !a.RebuildAll || len(a.ClaudeArgs) != 0 {
		t.Errorf("got %+v", a)
	}
}
