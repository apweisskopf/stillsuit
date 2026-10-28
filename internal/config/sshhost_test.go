package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseSSHHost(t *testing.T) {
	for in, want := range map[string]SSHHost{
		"deploy@build.example.com":       {User: "deploy", Host: "build.example.com"},
		"git@git.example.com:2222":       {User: "git", Host: "git.example.com", Port: 2222},
		"a.b_c-d@h":                      {User: "a.b_c-d", Host: "h"},
		"U9@Host-1.Example.COM":          {User: "U9", Host: "Host-1.Example.COM"},
		"u@10.0.0.1":                     {User: "u", Host: "10.0.0.1"},
		"u@0.0.0.0:1":                    {User: "u", Host: "0.0.0.0", Port: 1},
		"u@255.255.255.255:65535":        {User: "u", Host: "255.255.255.255", Port: 65535},
		"u@1.2.3.a":                      {User: "u", Host: "1.2.3.a"},
		"u@1a.2.3.4":                     {User: "u", Host: "1a.2.3.4"},
		"u@1-2.3.4.5":                    {User: "u", Host: "1-2.3.4.5"},
		"u@1.2.3.4.example":              {User: "u", Host: "1.2.3.4.example"},
		"u@x:22":                         {User: "u", Host: "x", Port: 22},
		"_u@x":                           {User: "_u", Host: "x"},
		".u@x":                           {User: ".u", Host: "x"},
		"u-@x":                           {User: "u-", Host: "x"},
		"u@a.b-c.d":                      {User: "u", Host: "a.b-c.d"},
		"u@123.example.com":              {User: "u", Host: "123.example.com"},
		"u@very-long-name.sub.domain.io": {User: "u", Host: "very-long-name.sub.domain.io"},
	} {
		got, err := ParseSSHHost(in)
		if err != nil || got != want {
			t.Errorf("%s: got %+v, %v, want %+v", in, got, err, want)
		}
		if err == nil && got.String() != in {
			t.Errorf("%s: String() = %q", in, got.String())
		}
	}
}

func TestParseSSHHostRejects(t *testing.T) {
	for in, msg := range map[string]string{
		"":                             "exactly one @",
		"host":                         "exactly one @",
		"a@b@c":                        "exactly one @",
		"@host":                        "empty user",
		"-u@host":                      "starts with -",
		"u u@host":                     "character",
		"u+x@host":                     "character",
		"ü@host":                       "character",
		"u@":                           "empty host",
		"u@:22":                        "empty host",
		"u@host:":                      "empty port",
		"u@host:0":                     "leading zero",
		"u@host:022":                   "leading zero",
		"u@host:65536":                 "above 65535",
		"u@host:99999999999":           "above 65535",
		"u@host:-1":                    "not a number",
		"u@host:2a":                    "not a number",
		"u@host: 22":                   "not a number",
		"u@host.":                      "trailing dot",
		"u@.host":                      "empty label",
		"u@a..b":                       "empty label",
		"u@-a.b":                       "starts or ends with -",
		"u@a-.b":                       "starts or ends with -",
		"u@a.-b":                       "starts or ends with -",
		"u@a_b":                        "character",
		"u@a b":                        "character",
		"u@hö.st":                      "character",
		"u@*.example.com":              "wildcard",
		"u@h?":                         "wildcard",
		"u@!h":                         "wildcard",
		"u@[h]:22":                     "brackets",
		"u@[::1]":                      "brackets",
		"u@::1":                        "IPv6",
		"u@fe80::1":                    "IPv6",
		"u@h:22:22":                    "IPv6",
		"u@256.1.1.1":                  "above 255",
		"u@1.1.1.256":                  "above 255",
		"u@01.2.3.4":                   "leading zero",
		"u@1.2.3.00":                   "leading zero",
		"u@1.2.3":                      "four parts",
		"u@1.2.3.4.5":                  "four parts",
		"u@1234":                       "four parts",
		"u@1.2.3.4.":                   "trailing dot",
		"u@99999999999999999999.1.1.1": "above 255",
	} {
		_, err := ParseSSHHost(in)
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: err = %v, want %q", in, err, msg)
		}
	}
}

func TestDedupSSHHosts(t *testing.T) {
	var in []SSHHost
	for _, s := range []string{"u@h", "u@H", "u@h:22", "U@h", "u@h:2222", "u@h:2222", "v@h", "u@H:2222"} {
		h, err := ParseSSHHost(s)
		if err != nil {
			t.Fatal(err)
		}
		in = append(in, h)
	}
	var got []string
	for _, h := range DedupSSHHosts(in) {
		got = append(got, h.String())
	}
	want := []string{"u@h", "U@h", "u@h:2222", "v@h"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestLoadSSHHosts(t *testing.T) {
	c, err := loadString(t, `{"ssh_hosts":["deploy@build.example.com","git@git.example.com:2222","Deploy@build.example.com"]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []SSHHost{
		{User: "deploy", Host: "build.example.com"},
		{User: "git", Host: "git.example.com", Port: 2222},
		{User: "Deploy", Host: "build.example.com"},
	}
	if !reflect.DeepEqual(c.SSHHosts, want) {
		t.Errorf("got %+v", c.SSHHosts)
	}
	for _, body := range []string{`{}`, `{"ssh_hosts":[]}`} {
		c, err := loadString(t, body)
		if err != nil || len(c.SSHHosts) != 0 {
			t.Errorf("%s: got %+v, %v", body, c, err)
		}
	}
}

func TestLoadSSHHostsRejects(t *testing.T) {
	for name, tc := range map[string]struct{ body, msg string }{
		"null":          {`{"ssh_hosts":null}`, "not null"},
		"not a list":    {`{"ssh_hosts":"u@h"}`, "list of strings"},
		"object":        {`{"ssh_hosts":{"u":"h"}}`, "list of strings"},
		"null entry":    {`{"ssh_hosts":[null]}`, "entry 1"},
		"number entry":  {`{"ssh_hosts":["u@h",1]}`, "entry 2"},
		"list entry":    {`{"ssh_hosts":[["u@h"]]}`, "entry 1"},
		"bad entry":     {`{"ssh_hosts":["u@h","u@h:0"]}`, `"u@h:0"`},
		"empty entry":   {`{"ssh_hosts":[""]}`, "exactly one @"},
		"dup":           {`{"ssh_hosts":["u@h","u@h"]}`, "same"},
		"dup case":      {`{"ssh_hosts":["u@h","u@H"]}`, "same"},
		"dup port":      {`{"ssh_hosts":["u@h","u@h:22"]}`, "same"},
		"dup key case":  {`{"ssh_hosts":["u@h"],"SSH_hosts":["v@h"]}`, "duplicate key"},
		"unknown field": {`{"ssh_host":["u@h"]}`, "ssh_host"},
	} {
		_, err := loadString(t, tc.body)
		if err == nil || !strings.Contains(err.Error(), "config.json") || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: err = %v, want error naming the file and %q", name, err, tc.msg)
		}
	}
}
