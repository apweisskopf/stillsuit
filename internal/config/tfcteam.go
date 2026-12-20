package config

import (
	"errors"
	"fmt"
	"strings"
)

// TFCTeam is one tfc_teams entry or --tfc-team value, ORG/TEAM.
type TFCTeam struct{ Org, Name string }

func (t TFCTeam) String() string { return t.Org + "/" + t.Name }

// ParseTFCTeam parses "ORG/TEAM". Each part is not empty and holds letters,
// digits, "-" and "_". The value does not start with "-". The error does not
// name the whole value, the caller adds it with the config key or the flag.
func ParseTFCTeam(s string) (TFCTeam, error) {
	org, name, ok := strings.Cut(s, "/")
	if !ok || strings.Contains(name, "/") {
		return TFCTeam{}, errors.New("want ORG/TEAM with exactly one /")
	}
	if strings.HasPrefix(s, "-") {
		return TFCTeam{}, errors.New("starts with -")
	}
	for _, part := range []string{org, name} {
		if part == "" {
			return TFCTeam{}, errors.New("empty org or team")
		}
		for _, ch := range part {
			if !isAlnum(ch) && ch != '-' && ch != '_' {
				return TFCTeam{}, fmt.Errorf("has the character %q, only letters, digits, - and _ are allowed", ch)
			}
		}
	}
	return TFCTeam{Org: org, Name: name}, nil
}

// parseTFCTeams reads the tfc_teams list. A duplicate is an error here,
// unlike for flags.
func parseTFCTeams(list []string) ([]TFCTeam, error) {
	var teams []TFCTeam
	seen := map[TFCTeam]bool{}
	for _, s := range list {
		t, err := ParseTFCTeam(s)
		if err != nil {
			return nil, fmt.Errorf("tfc_teams entry %q: %w", s, err)
		}
		if seen[t] {
			return nil, fmt.Errorf("tfc_teams lists %q twice", s)
		}
		seen[t] = true
		teams = append(teams, t)
	}
	return teams, nil
}
