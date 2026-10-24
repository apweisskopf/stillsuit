package main

import (
	"reflect"
	"testing"
)

func TestParseArgsAfterDoubleDash(t *testing.T) {
	in := []string{"-p", "--", "--rebuild", "--aws-profile", "x", "--bare", "-h"}
	a, err := parseArgs(in)
	if err != nil {
		t.Fatal(err)
	}
	if a.Rebuild || a.Help || len(a.AWSProfiles) != 0 {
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
