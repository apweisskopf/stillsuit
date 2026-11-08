package config

import (
	"encoding/json"
	"errors"
	"fmt"
)

// LevelNo is the current_repo level that grants nothing. The other levels
// are the permission set names PermRead and PermWrite.
const LevelNo = "no"

// CurrentRepo is the current_repo section: the default grant levels per
// forge for the repo in the current dir.
type CurrentRepo struct {
	GitHub ForgeLevels
	// GitLab has no effect without a gitlab section.
	GitLab ForgeLevels
}

// ForgeLevels are the two levels of one forge. Each is LevelNo, PermRead or
// PermWrite. An empty level only comes from a Config not made by Load. It
// counts as PermRead, like a missing key.
type ForgeLevels struct {
	// Origin is the level for the remote named "origin".
	Origin string
	// OtherRemotes is the level for every other remote.
	OtherRemotes string
}

// DefaultCurrentRepo returns PermRead for every level.
func DefaultCurrentRepo() CurrentRepo {
	l := ForgeLevels{Origin: PermRead, OtherRemotes: PermRead}
	return CurrentRepo{GitHub: l, GitLab: l}
}

// parseCurrentRepo reads the current_repo section. Keys are compared
// exactly. Missing parts are PermRead.
func parseCurrentRepo(raw json.RawMessage) (CurrentRepo, error) {
	cr := DefaultCurrentRepo()
	obj, err := exactObject(raw)
	if err != nil {
		return cr, errors.New("current_repo must be an object")
	}
	for k, v := range obj {
		var dst *ForgeLevels
		switch k {
		case "github":
			dst = &cr.GitHub
		case "gitlab":
			dst = &cr.GitLab
		default:
			return cr, fmt.Errorf("current_repo: unknown key %q, want github or gitlab", k)
		}
		if err := parseForgeLevels(v, dst); err != nil {
			return cr, fmt.Errorf("current_repo %s: %w", k, err)
		}
	}
	return cr, nil
}

func parseForgeLevels(raw json.RawMessage, dst *ForgeLevels) error {
	obj, err := exactObject(raw)
	if err != nil {
		return errors.New("must be an object")
	}
	for k, v := range obj {
		var lv *string
		switch k {
		case "origin":
			lv = &dst.Origin
		case "other_remotes":
			lv = &dst.OtherRemotes
		default:
			return fmt.Errorf("unknown key %q, want origin or other_remotes", k)
		}
		var s *string
		if json.Unmarshal(v, &s) != nil || s == nil {
			return fmt.Errorf("%s must be %q, %q or %q", k, LevelNo, PermRead, PermWrite)
		}
		switch *s {
		case LevelNo, PermRead, PermWrite:
		default:
			return fmt.Errorf("%s %q must be %q, %q or %q", k, *s, LevelNo, PermRead, PermWrite)
		}
		*lv = *s
	}
	return nil
}

// exactObject decodes a JSON object into a map. Unlike struct decoding, the
// keys keep their exact spelling, so "Origin" stays an unknown key.
func exactObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("null")
	}
	return obj, nil
}
