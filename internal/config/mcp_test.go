package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestLoadMCPServers(t *testing.T) {
	c, err := loadString(t, `{"mcp_servers":[
		{"name":"atlassian","url":"https://mcp.example.com/v2/mcp"},
		{"name":"other","url":"https://mcp.example.com/v2/mcp"},
		{"name":"a","url":"https://h:8443"}
	]}`)
	want := []MCPServer{
		{Name: "atlassian", URL: "https://mcp.example.com/v2/mcp"},
		{Name: "other", URL: "https://mcp.example.com/v2/mcp"},
		{Name: "a", URL: "https://h:8443"},
	}
	if err != nil || !reflect.DeepEqual(c.MCPServers, want) {
		t.Fatalf("got %+v, %v", c.MCPServers, err)
	}
}

func TestLoadMCPServersEmpty(t *testing.T) {
	for _, body := range []string{`{}`, `{"mcp_servers":[]}`} {
		c, err := loadString(t, body)
		if err != nil || len(c.MCPServers) != 0 {
			t.Errorf("%s: got %+v, %v", body, c.MCPServers, err)
		}
	}
}

func TestLoadMCPServersRejects(t *testing.T) {
	for body, msg := range map[string]string{
		`{"mcp_servers":null}`:                                                            "not null",
		`{"mcp_servers":{}}`:                                                              "must be a list",
		`{"mcp_servers":"a"}`:                                                             "must be a list",
		`{"mcp_servers":[null]}`:                                                          "entry 1: must be an object",
		`{"mcp_servers":["a"]}`:                                                           "entry 1:",
		`{"mcp_servers":[{"url":"https://h"}]}`:                                           "missing name",
		`{"mcp_servers":[{"name":"a"}]}`:                                                  "missing url",
		`{"mcp_servers":[{"name":"a","url":"https://h","x":1}]}`:                          `unknown field "x"`,
		`{"mcp_servers":[{"name":"a","url":"https://h","url":"https://g"}]}`:              `duplicate key "url"`,
		`{"mcp_servers":[{"name":"a","url":"https://h"}],"mcp_servers":[]}`:               `duplicate key "mcp_servers"`,
		`{"mcp_servers":[{"name":"a","url":"https://h"},{"name":"a","url":"https://g"}]}`: `the name "a" twice`,
		`{"mcp_servers":[{"name":"a","url":"https://h"},{"name":"B","url":"https://g"}]}`: "entry 2: name",
		`{"mcp_servers":[{"name":1,"url":"https://h"}]}`:                                  "entry 1:",
		`{"mcp_servers":[{"name":"a","url":"http://h"}]}`:                                 "https://",
	} {
		_, err := loadString(t, body)
		if err == nil || !strings.Contains(err.Error(), "config.json") || !strings.Contains(err.Error(), msg) {
			t.Errorf("%s: err = %v, want %q and the file", body, err, msg)
		}
	}
}

func TestCheckMCPName(t *testing.T) {
	for _, ok := range []string{"a", "0", "atlassian", "my-server-2", "9-a", "a-", strings.Repeat("a", 40)} {
		if err := CheckMCPName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for in, msg := range map[string]string{
		"":                      "empty name",
		strings.Repeat("a", 41): "longer than 40",
		"-a":                    "starts with -",
		"A":                     "character 'A'",
		"atlassian_2":           "character '_'",
		"a.b":                   "character '.'",
		"a b":                   "character ' '",
		"a/b":                   "character '/'",
		"ä":                     "character 'ä'",
	} {
		if err := CheckMCPName(in); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: err = %v, want %q", in, err, msg)
		}
	}
}

func TestCheckMCPURL(t *testing.T) {
	for _, ok := range []string{
		"https://mcp.example.com/v2/mcp",
		"https://h",
		"https://h/",
		"https://h:8443/a/b",
		"https://10.0.0.1/mcp",
		"https://[::1]:8443/mcp",
	} {
		if err := CheckMCPURL(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for in, msg := range map[string]string{
		"":                    "https://",
		"mcp.example.com/mcp": "https://",
		"/mcp":                "https://",
		"http://h/mcp":        "https://",
		"wss://h/mcp":         "https://",
		"https:h/mcp":         "no host",
		"https:///mcp":        "no host",
		"https://:443/mcp":    "no host",
		"https://u@h/mcp":     "user name or password",
		"https://u:p@h/mcp":   "user name or password",
		"https://h/mcp?a=b":   "query",
		"https://h/mcp?":      "query",
		"https://h/mcp#x":     "fragment",
		"https://h/mcp#":      "fragment",
		"https://h/%zz":       "does not parse",
		"https://h:x/mcp":     "does not parse",
	} {
		err := CheckMCPURL(in)
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: err = %v, want %q", in, err, msg)
		}
		if err != nil && in != "" && strings.Contains(err.Error(), in) {
			t.Errorf("%q: error contains the url: %v", in, err)
		}
	}
}
