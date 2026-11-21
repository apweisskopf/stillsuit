package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// MCPServer is one entry of the mcp_servers list.
type MCPServer struct {
	// Name names the token file, the argument of `stillsuit login mcp` and
	// the server in claude.
	Name string
	// URL is the server URL as written. The token file keeps it, so it is
	// compared as a string.
	URL string
}

// maxMCPName is the longest server name.
const maxMCPName = 40

type rawMCPServer struct {
	Name *string `json:"name"`
	URL  *string `json:"url"`
}

// parseMCPServers reads the mcp_servers list. A duplicate name is an
// error. The same URL twice is allowed, each entry gets its own login.
func parseMCPServers(raw json.RawMessage) ([]MCPServer, error) {
	if string(raw) == "null" {
		return nil, errors.New("mcp_servers must be a list of servers, not null")
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("mcp_servers must be a list of servers: %w", err)
	}
	var out []MCPServer
	seen := map[string]bool{}
	for i, item := range list {
		s, err := parseMCPServer(item)
		if err != nil {
			return nil, fmt.Errorf("mcp_servers entry %d: %w", i+1, err)
		}
		if seen[s.Name] {
			return nil, fmt.Errorf("mcp_servers lists the name %q twice", s.Name)
		}
		seen[s.Name] = true
		out = append(out, s)
	}
	return out, nil
}

func parseMCPServer(item json.RawMessage) (MCPServer, error) {
	if string(item) == "null" {
		return MCPServer{}, errors.New("must be an object, not null")
	}
	var r rawMCPServer
	if err := decodeStrict(item, &r); err != nil {
		return MCPServer{}, err
	}
	if r.Name == nil {
		return MCPServer{}, errors.New("missing name")
	}
	if r.URL == nil {
		return MCPServer{}, errors.New("missing url")
	}
	if err := CheckMCPName(*r.Name); err != nil {
		return MCPServer{}, err
	}
	if err := CheckMCPURL(*r.URL); err != nil {
		return MCPServer{}, err
	}
	return MCPServer{Name: *r.Name, URL: *r.URL}, nil
}

// CheckMCPName accepts 1 to 40 lowercase letters, digits and "-", with a
// letter or digit first. The login command checks its argument with it.
func CheckMCPName(name string) error {
	if name == "" {
		return errors.New("empty name")
	}
	if len(name) > maxMCPName {
		return fmt.Errorf("name %q is longer than %d characters", name, maxMCPName)
	}
	if name[0] == '-' {
		return fmt.Errorf("name %q starts with -", name)
	}
	for _, ch := range name {
		if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
			return fmt.Errorf("name %q has the character %q, only lowercase letters, digits and - are allowed", name, ch)
		}
	}
	return nil
}

// CheckMCPURL accepts an absolute https URL with a host. It has no user
// name or password, no query and no fragment. Its errors never quote the
// URL, as it can hold a secret.
func CheckMCPURL(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return errors.New("url does not parse")
	}
	if u.Scheme != "https" {
		return errors.New("url must start with https://")
	}
	if u.Opaque != "" || u.Hostname() == "" {
		return errors.New("url has no host")
	}
	if u.User != nil {
		return errors.New("url has a user name or password")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return errors.New("url has a query")
	}
	if u.Fragment != "" || strings.Contains(s, "#") {
		return errors.New("url has a fragment")
	}
	return nil
}
