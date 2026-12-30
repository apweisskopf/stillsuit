// Package config reads the config file. A missing file at the default path
// means defaults. A file given with --config must exist.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// Config holds user defaults. The file is JSON.
type Config struct {
	// Path is the path that Load read, also when the file is missing.
	Path string `json:"-"`
	// AWSProfiles are used when no --aws-profile flag is given.
	AWSProfiles []string `json:"aws_profiles"`
	// SSHHosts are used when no --ssh-host flag is given. They are
	// checked and have no duplicates.
	SSHHosts []SSHHost `json:"-"`
	// TFCTeams are used when no --tfc-team flag is given. They are checked
	// and have no duplicates.
	TFCTeams []TFCTeam `json:"-"`
	// ProxyCAFile is a PEM file with extra CA certificates for the GitHub
	// proxy's upstream TLS. Set it if an HTTP proxy on the way inspects TLS.
	ProxyCAFile string `json:"proxy_ca_file"`
	// GitHub is the ordered list of GitHub access rules. It is only parsed
	// and checked here. The matching lives in the GitHub proxy.
	GitHub []GitHubRule `json:"-"`
	// HasGitHub is true when the file has a github section, even an empty
	// list. A missing section and an empty list are both valid but are
	// reported differently.
	HasGitHub bool `json:"-"`
	// GitLab is the gitlab section. It is nil when the file has none. It is
	// only parsed and checked here. The matching lives in internal/gitlab/rules.
	GitLab *GitLab `json:"-"`
	// MCPServers is the mcp_servers list. It is checked and has no two
	// entries with the same name. Empty means no MCP server.
	MCPServers []MCPServer `json:"-"`
	// Egress is the egress list. It is checked and has no duplicates. The
	// start refuses an empty list only without AutoEgress and EgressOpen.
	Egress []EgressEntry `json:"-"`
	// EgressOpen is true for the list ["*"], which turns the filter off.
	EgressOpen bool `json:"-"`
	// AutoEgress opens the hosts of the configured services. It is true
	// without the key.
	AutoEgress bool `json:"-"`
}

// GitHubRule is one entry of the github section.
type GitHubRule struct {
	// Match is "owner/repo". A "*" is a wildcard inside one name.
	Match string `json:"match"`
	// Permissions is the permission set name, PermRead or PermWrite.
	Permissions string `json:"permissions"`
}

// Permission set names.
const (
	PermRead  = "read"
	PermWrite = "write"
)

// file is the JSON shape of the config file. The github section is kept raw
// so a missing section can be told apart from an empty list.
type file struct {
	AWSProfiles []string        `json:"aws_profiles"`
	SSHHosts    json.RawMessage `json:"ssh_hosts"`
	TFCTeams    []string        `json:"tfc_teams"`
	ProxyCAFile string          `json:"proxy_ca_file"`
	GitHub      json.RawMessage `json:"github"`
	GitLab      json.RawMessage `json:"gitlab"`
	MCPServers  json.RawMessage `json:"mcp_servers"`
	Egress      json.RawMessage `json:"egress"`
	AutoEgress  json.RawMessage `json:"auto_egress"`
}

// rawRule uses pointers so a missing key can be told apart from an empty one.
type rawRule struct {
	Match       *string `json:"match"`
	Permissions *string `json:"permissions"`
}

// Dir returns ~/.config/stillsuit. The CA and the Claude token live here too.
func Dir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "stillsuit"), nil
}

// Path returns the config file path inside dir.
func Path(dir string) string {
	return filepath.Join(dir, "config.json")
}

// Load reads the config file. With required false, a missing file returns
// the defaults. With required true, a missing or unreadable file is an
// error. Unknown fields, empty or duplicate profiles, a bad or duplicate
// ssh_hosts entry, a relative proxy_ca_file, a bad github rule, a bad
// gitlab section, a bad mcp_servers entry or a name in it twice, a bad
// or duplicate egress entry and a bad auto_egress are errors. Errors name
// the file. A leading ~ in proxy_ca_file is expanded.
func Load(path string, required bool) (Config, error) {
	c := Config{Path: path, AutoEgress: true}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && !required {
		return c, nil
	}
	if err != nil {
		// A PathError repeats the path, the prefix below already names it.
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	var f file
	if err := checkDupKeys(b); err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	if err := decodeStrict(b, &f); err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	c.AWSProfiles = f.AWSProfiles
	c.ProxyCAFile = f.ProxyCAFile
	if f.SSHHosts != nil {
		hosts, err := parseSSHHosts(f.SSHHosts)
		if err != nil {
			return Config{}, fmt.Errorf("config %s: %w", path, err)
		}
		c.SSHHosts = hosts
	}
	teams, err := parseTFCTeams(f.TFCTeams)
	if err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	c.TFCTeams = teams
	if f.GitHub != nil {
		c.HasGitHub = true
		rules, err := parseGitHub(f.GitHub)
		if err != nil {
			return Config{}, fmt.Errorf("config %s: %w", path, err)
		}
		c.GitHub = rules
	}
	if f.GitLab != nil {
		gl, err := parseGitLab(f.GitLab)
		if err != nil {
			return Config{}, fmt.Errorf("config %s: %w", path, err)
		}
		c.GitLab = gl
	}
	if f.MCPServers != nil {
		servers, err := parseMCPServers(f.MCPServers)
		if err != nil {
			return Config{}, fmt.Errorf("config %s: %w", path, err)
		}
		c.MCPServers = servers
	}
	if f.Egress != nil {
		entries, open, err := parseEgress(f.Egress)
		if err != nil {
			return Config{}, fmt.Errorf("config %s: %w", path, err)
		}
		c.Egress, c.EgressOpen = entries, open
	}
	// A null must not count as true, that would open hosts in silence.
	c.AutoEgress = string(f.AutoEgress) != "false"
	if c.AutoEgress && f.AutoEgress != nil && string(f.AutoEgress) != "true" {
		return Config{}, fmt.Errorf("config %s: auto_egress must be true or false", path)
	}
	if err := c.normalize(); err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	return c, nil
}

// ExpandPath turns a --config value into an absolute path. A leading ~/ is
// the home dir. A relative path is relative to the current dir.
func ExpandPath(p string) (string, error) {
	if strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("--config %s: %w", p, err)
		}
		return filepath.Join(home, p[2:]), nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("--config %s: %w", p, err)
	}
	return abs, nil
}

func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("extra data after the JSON value")
	}
	return nil
}

// foldKey folds a key the way encoding/json matches field names: each rune
// becomes the smallest rune of its simple case folding orbit.
func foldKey(k string) string {
	var b strings.Builder
	for _, r := range k {
		for {
			r2 := unicode.SimpleFold(r)
			if r2 <= r {
				r = r2
				break
			}
			r = r2
		}
		b.WriteRune(r)
	}
	return b.String()
}

// checkDupKeys refuses a key that appears twice in one object, compared
// without case. encoding/json would keep the last one and also matches
// field names without case.
func checkDupKeys(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch tok {
		case json.Delim('{'):
			seen := map[string]bool{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return err
				}
				k := foldKey(kt.(string))
				if seen[k] {
					return fmt.Errorf("duplicate key %q", kt)
				}
				seen[k] = true
				if err := walk(); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		case json.Delim('['):
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		}
		return nil
	}
	return walk()
}

func parseGitHub(raw json.RawMessage) ([]GitHubRule, error) {
	if string(raw) == "null" {
		return nil, errors.New("github must be a list of rules, not null")
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("github must be a list of rules: %w", err)
	}
	rules := make([]GitHubRule, 0, len(list))
	for i, item := range list {
		r, err := parseRule(item)
		if err != nil {
			return nil, fmt.Errorf("github rule %d: %w", i+1, err)
		}
		rules = append(rules, r)
	}
	return rules, nil
}

func parseRule(item json.RawMessage) (GitHubRule, error) {
	var r rawRule
	if string(item) == "null" {
		return GitHubRule{}, errors.New("must be an object, not null")
	}
	if err := decodeStrict(item, &r); err != nil {
		return GitHubRule{}, err
	}
	if r.Match == nil {
		return GitHubRule{}, errors.New("missing match")
	}
	if r.Permissions == nil {
		return GitHubRule{}, errors.New("missing permissions")
	}
	if err := CheckGitHubRule(*r.Match, *r.Permissions); err != nil {
		return GitHubRule{}, err
	}
	return GitHubRule{Match: *r.Match, Permissions: *r.Permissions}, nil
}

// CheckGitHubRule checks one rule of the github section. The commands of
// a running session use it too, so a rule added there follows the same
// rules as one in the config.
func CheckGitHubRule(match, permissions string) error {
	if err := CheckGitHubMatch(match); err != nil {
		return err
	}
	switch permissions {
	case PermRead, PermWrite:
	default:
		return fmt.Errorf("unknown permissions %q, want %q or %q", permissions, PermRead, PermWrite)
	}
	return nil
}

// CheckGitHubMatch checks the match of a github rule: a placeholder, or
// see checkMatch.
func CheckGitHubMatch(match string) error {
	if IsPlaceholder(match) {
		return checkPlaceholder(match)
	}
	return checkMatch(match)
}

// checkMatch accepts "owner/repo" with two non-empty parts made of letters,
// digits, "-", "_", "." and "*". The owner part has no ".", because GitHub
// owner names never contain one. Such a rule would match nothing.
func checkMatch(m string) error {
	owner, repo, ok := strings.Cut(m, "/")
	if !ok || strings.Contains(repo, "/") {
		return fmt.Errorf("match %q must be owner/repo", m)
	}
	if owner == "" || repo == "" {
		return fmt.Errorf("match %q has an empty part", m)
	}
	if strings.Contains(owner, ".") {
		return fmt.Errorf("match %q has a . in the owner part, owner names have no dots", m)
	}
	for _, ch := range owner + repo {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9':
		case ch == '-' || ch == '_' || ch == '.' || ch == '*':
		default:
			return fmt.Errorf("match %q has the character %q, only letters, digits, -, _, . and * are allowed", m, ch)
		}
	}
	return nil
}

func (c *Config) normalize() error {
	seen := map[string]bool{}
	for _, p := range c.AWSProfiles {
		if p == "" {
			return errors.New("aws_profiles has an empty name")
		}
		if seen[p] {
			return fmt.Errorf("aws_profiles lists %q twice", p)
		}
		seen[p] = true
	}
	if c.ProxyCAFile == "" {
		return nil
	}
	if c.ProxyCAFile == "~" || strings.HasPrefix(c.ProxyCAFile, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("proxy_ca_file: %w", err)
		}
		c.ProxyCAFile = filepath.Join(home, c.ProxyCAFile[1:])
	}
	if !filepath.IsAbs(c.ProxyCAFile) {
		return fmt.Errorf("proxy_ca_file %q must be an absolute path", c.ProxyCAFile)
	}
	return nil
}
