package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseTFCTeam(t *testing.T) {
	for in, want := range map[string]TFCTeam{
		"example-org/team-a": {"example-org", "team-a"},
		"Org_1/T_2":          {"Org_1", "T_2"},
		"o/t":                {"o", "t"},
	} {
		if got, err := ParseTFCTeam(in); err != nil || got != want {
			t.Errorf("%q: got %+v, %v", in, got, err)
		}
	}
	for in, msg := range map[string]string{
		"":           "exactly one /",
		"team":       "exactly one /",
		"a/b/c":      "exactly one /",
		"/team":      "empty",
		"org/":       "empty",
		"/":          "empty",
		"org/te.am":  "'.'",
		"or.g/team":  "'.'",
		"-org/team":  "starts with -",
		"team-AbC12": "exactly one /", // a team ID
		"o/t m":      "' '",
	} {
		_, err := ParseTFCTeam(in)
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: err = %v, want %q", in, err, msg)
		}
	}
}

func TestLoadTFCTeams(t *testing.T) {
	c, err := loadString(t, `{"tfc_teams":["o/a","o/b"]}`)
	if want := []TFCTeam{{"o", "a"}, {"o", "b"}}; err != nil || !reflect.DeepEqual(c.TFCTeams, want) {
		t.Errorf("got %+v, %v", c.TFCTeams, err)
	}
	for name, tc := range map[string]struct{ body, msg string }{
		"bad entry": {`{"tfc_teams":["o/a","o"]}`, `"o"`},
		"dup":       {`{"tfc_teams":["o/a","o/a"]}`, "twice"},
		"not list":  {`{"tfc_teams":"o/a"}`, "tfc_teams"},
	} {
		_, err := loadString(t, tc.body)
		if err == nil || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
