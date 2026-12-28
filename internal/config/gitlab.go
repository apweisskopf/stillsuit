package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// GitLab is the gitlab section: one host and its ordered access rules.
type GitLab struct {
	// Host is the host name only, a DNS name in lower case. It never holds the
	// context root, that is in Root.
	Host string
	// Root is the context root without a leading or trailing "/". It keeps
	// its case. It is empty when GitLab is served at the top of the host.
	Root string
	// Rules are in file order. The first match wins. The list can be empty.
	Rules []GitLabRule
}

// Loaded returns the host as loaded from the config: "host" or "host/root".
func (g GitLab) Loaded() string {
	if g.Root == "" {
		return g.Host
	}
	return g.Host + "/" + g.Root
}

// GitLabRule is one entry of the gitlab rules.
type GitLabRule struct {
	// Match is a project path. A "*" is a wildcard inside one segment and
	// a "**" segment stands for any number of segments.
	Match string `json:"match"`
	// Permissions is the permission set name, PermRead or PermWrite.
	Permissions string `json:"permissions"`
}

// rawGitLab uses a pointer and a raw message so a missing key can be told
// apart from an empty one.
type rawGitLab struct {
	Host  *string         `json:"host"`
	Rules json.RawMessage `json:"rules"`
}

func parseGitLab(raw json.RawMessage) (*GitLab, error) {
	var obj map[string]json.RawMessage
	if string(raw) == "null" || json.Unmarshal(raw, &obj) != nil {
		return nil, errors.New("gitlab must be an object")
	}
	var r rawGitLab
	if err := decodeStrict(raw, &r); err != nil {
		return nil, fmt.Errorf("gitlab: %w", err)
	}
	if r.Host == nil {
		return nil, errors.New("gitlab: missing host")
	}
	gl, err := ParseGitLabHost(*r.Host)
	if err != nil {
		return nil, err
	}
	host, root := gl.Host, gl.Root
	if r.Rules == nil {
		// A missing rules list counts as an empty list.
		return &GitLab{Host: host, Root: root, Rules: []GitLabRule{}}, nil
	}
	if string(r.Rules) == "null" {
		return nil, errors.New("gitlab: rules must be a list of rules, not null")
	}
	var list []json.RawMessage
	if err := json.Unmarshal(r.Rules, &list); err != nil {
		return nil, fmt.Errorf("gitlab: rules must be a list of rules: %w", err)
	}
	rules := make([]GitLabRule, 0, len(list))
	for i, item := range list {
		rule, err := parseGitLabRule(item)
		if err != nil {
			return nil, fmt.Errorf("gitlab rule %d: %w", i+1, err)
		}
		rules = append(rules, rule)
	}
	return &GitLab{Host: host, Root: root, Rules: rules}, nil
}

// ParseGitLabHost checks the value of gitlab.host, a host name with an
// optional context root. The result has no rules.
func ParseGitLabHost(s string) (GitLab, error) {
	if strings.Contains(s, "://") {
		return GitLab{}, fmt.Errorf("gitlab: host %q has a scheme, want a host name with an optional context root", s)
	}
	host, root, hasRoot := strings.Cut(strings.TrimSuffix(s, "/"), "/")
	if err := checkGitLabHost(host); err != nil {
		return GitLab{}, fmt.Errorf("gitlab: %w", err)
	}
	if hasRoot {
		if err := checkGitLabRoot(root); err != nil {
			return GitLab{}, fmt.Errorf("gitlab: %w", err)
		}
	}
	return GitLab{Host: strings.ToLower(host), Root: root}, nil
}

// checkGitLabHost takes the host name as written, without the context root.
// It accepts a DNS name only, and never a name that would reach GitHub.
func checkGitLabHost(h string) error {
	if err := checkSSHHostName(h); err != nil {
		return err
	}
	allDigits := true
	for _, ch := range h {
		if ch != '.' && (ch < '0' || ch > '9') {
			allDigits = false
		}
	}
	if allDigits {
		return fmt.Errorf("host %q is an IP address, want a DNS name", h)
	}
	if strings.EqualFold(h, "github.com") || hasSuffixFold(h, ".github.com") {
		return fmt.Errorf("host %q is GitHub, the gitlab section is for a GitLab host", h)
	}
	return nil
}

// checkGitLabRoot takes the context root after the host and one trailing "/"
// are cut off. It has one or more segments split by "/". A segment is not
// empty, is not "." or ".." and has letters, digits, "-", "_" and ".".
func checkGitLabRoot(root string) error {
	for _, s := range strings.Split(root, "/") {
		if s == "" {
			return fmt.Errorf("context root %q has an empty segment", root)
		}
		if s == "." || s == ".." {
			return fmt.Errorf("context root %q has the segment %q", root, s)
		}
		for _, ch := range s {
			switch {
			case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9':
			case ch == '-' || ch == '_' || ch == '.':
			default:
				return fmt.Errorf("context root %q has the character %q, only letters, digits, -, _ and . are allowed", root, ch)
			}
		}
	}
	return nil
}

func parseGitLabRule(item json.RawMessage) (GitLabRule, error) {
	var r rawRule
	if string(item) == "null" {
		return GitLabRule{}, errors.New("must be an object, not null")
	}
	if err := decodeStrict(item, &r); err != nil {
		return GitLabRule{}, err
	}
	if r.Match == nil {
		return GitLabRule{}, errors.New("missing match")
	}
	if r.Permissions == nil {
		return GitLabRule{}, errors.New("missing permissions")
	}
	if err := CheckGitLabRule(*r.Match, *r.Permissions); err != nil {
		return GitLabRule{}, err
	}
	return GitLabRule{Match: *r.Match, Permissions: *r.Permissions}, nil
}

// CheckGitLabRule checks one rule of the gitlab section. The commands of a
// running session use it too, so a rule added there follows the same rules
// as one in the config.
func CheckGitLabRule(match, permissions string) error {
	if err := CheckGitLabMatch(match); err != nil {
		return err
	}
	switch permissions {
	case PermRead, PermWrite:
	default:
		return fmt.Errorf("unknown permissions %q, want %q or %q", permissions, PermRead, PermWrite)
	}
	return nil
}

// CheckGitLabMatch accepts a placeholder, "**" alone or at least two
// segments split by "/". A segment is not empty and has letters, digits,
// "-", "_", "." and "*". A segment with "**" must be exactly "**".
func CheckGitLabMatch(m string) error {
	if IsPlaceholder(m) {
		return checkPlaceholder(m)
	}
	if m == "**" {
		return nil
	}
	segs := strings.Split(m, "/")
	if len(segs) < 2 {
		return fmt.Errorf("match %q must have at least two segments split by /, or be **", m)
	}
	for _, s := range segs {
		if s == "" {
			return fmt.Errorf("match %q has an empty segment", m)
		}
		for _, ch := range s {
			switch {
			case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9':
			case ch == '-' || ch == '_' || ch == '.' || ch == '*':
			default:
				return fmt.Errorf("match %q has the character %q, only letters, digits, -, _, . and * are allowed", m, ch)
			}
		}
		if strings.Contains(s, "**") && s != "**" {
			return fmt.Errorf("match %q has a segment %q, ** must be a whole segment", m, s)
		}
	}
	return nil
}

func hasSuffixFold(s, suffix string) bool {
	return len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix)
}
