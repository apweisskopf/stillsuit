package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestStartsCommand(t *testing.T) {
	tests := []struct {
		argv []string
		want bool
	}{
		{nil, false},
		{[]string{"ps"}, true},
		{[]string{"exec", "--", "ls"}, true},
		{[]string{"init"}, true},
		{[]string{"prune"}, true},
		{[]string{"--", "prune"}, false},
		{[]string{"-p", "ps"}, false},
		{[]string{"--", "ps"}, false},
		{[]string{"--rebuild-image", "list"}, false},
		{[]string{"psx"}, false},
	}
	for _, tc := range tests {
		if got := startsCommand(tc.argv); got != tc.want {
			t.Errorf("%q: got %v", tc.argv, got)
		}
	}
}

func TestIsCommandWord(t *testing.T) {
	for _, w := range []string{"add", "list", "remove", "exec", "ps", "prune", "login", "init"} {
		if !isCommandWord(w) {
			t.Errorf("%s is not a command word", w)
		}
	}
	// Only the exact words count. Everything else goes to claude.
	for _, w := range []string{"", "--", "-p", "ps2", "PS", "gitlab", "resume", "help", "--resume"} {
		if isCommandWord(w) {
			t.Errorf("%q is a command word", w)
		}
	}
}

func TestParseCommand(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want Command
		// code is the exit code of a parse error, 0 for none.
		code int
		// msg is a part of the error message.
		msg string
	}{
		{name: "ps", args: []string{"ps"}, want: Command{Name: "ps"}},
		{name: "ps argument", args: []string{"ps", "x"}, code: 2, msg: "no arguments"},
		{name: "ps session", args: []string{"ps", "-s", "x"}, code: 2, msg: "unknown flag -s"},
		{name: "ps help", args: []string{"ps", "-h"}, want: Command{Name: "ps", Help: true}},
		{name: "list", args: []string{"list"}, want: Command{Name: "list"}},
		{name: "list kind", args: []string{"list", "aws"}, want: Command{Name: "list", Kind: "aws"}},
		{name: "list session before", args: []string{"list", "-s", "12", "ssh"}, want: Command{Name: "list", Session: "12", Kind: "ssh"}},
		{name: "list session after", args: []string{"list", "ssh", "-s", "12"}, want: Command{Name: "list", Session: "12", Kind: "ssh"}},
		{name: "long session", args: []string{"list", "--session", "12"}, want: Command{Name: "list", Session: "12"}},
		{name: "long session equals", args: []string{"list", "--session=12"}, want: Command{Name: "list", Session: "12"}},
		{name: "short session equals", args: []string{"list", "-s=12"}, want: Command{Name: "list", Session: "12"}},
		{name: "session twice", args: []string{"list", "-s", "1", "-s", "2"}, code: 2, msg: "twice"},
		{name: "session missing", args: []string{"list", "-s"}, code: 2, msg: "needs a session id"},
		{name: "session empty", args: []string{"list", "--session="}, code: 2, msg: "needs a session id"},
		{name: "session flag as value", args: []string{"list", "-s", "-h"}, code: 2, msg: "needs a session id"},
		{name: "list value", args: []string{"list", "aws", "dev"}, code: 2, msg: "only a kind"},
		{name: "list dash", args: []string{"list", "--"}, code: 2, msg: "does not take --"},
		{name: "list unknown flag", args: []string{"list", "-x"}, code: 2, msg: "unknown flag -x"},
		{name: "startup flag config", args: []string{"list", "--config", "x"}, code: 2, msg: "unknown flag --config"},
		{name: "startup flag rebuild", args: []string{"add", "--rebuild-image"}, code: 2, msg: "unknown flag --rebuild-image"},
		{name: "startup flag rebuild old", args: []string{"add", "--rebuild"}, code: 2, msg: "unknown flag --rebuild"},
		{name: "startup flag rebuild all", args: []string{"list", "--rebuild-all"}, code: 2, msg: "unknown flag --rebuild-all"},
		{name: "startup flag rebuild mise", args: []string{"remove", "--rebuild-mise"}, code: 2, msg: "unknown flag --rebuild-mise"},
		{name: "startup flag add-dir", args: []string{"remove", "--add-dir=x"}, code: 2, msg: "unknown flag --add-dir=x"},
		{name: "startup flag aws", args: []string{"exec", "--aws-profile", "x"}, code: 2, msg: "unknown flag --aws-profile"},
		{name: "startup flag ssh", args: []string{"add", "--ssh-host=a@b"}, code: 2, msg: "unknown flag"},
		{name: "add", args: []string{"add"}, want: Command{Name: "add"}},
		{name: "add values", args: []string{"add", "aws", "dev", "prod"}, want: Command{Name: "add", Kind: "aws", Values: []string{"dev", "prod"}}},
		{name: "add ssh", args: []string{"add", "ssh", "u@h:22"}, want: Command{Name: "add", Kind: "ssh", Values: []string{"u@h:22"}}},
		{name: "add github rule", args: []string{"add", "-s", "7", "github", "myorg/app", "write"}, want: Command{Name: "add", Session: "7", Kind: "github", Values: []string{"myorg/app", "write"}}},
		{name: "add github last", args: []string{"add", "github", "--last"}, want: Command{Name: "add", Kind: "github", Last: true}},
		{name: "add github last before kind", args: []string{"add", "--last", "github", "a/b", "read"}, want: Command{Name: "add", Kind: "github", Last: true, Values: []string{"a/b", "read"}}},
		{name: "last with aws", args: []string{"add", "aws", "--last"}, code: 2, msg: "--last belongs to add github and add gitlab"},
		{name: "last without kind", args: []string{"add", "--last"}, code: 2, msg: "--last belongs to add github and add gitlab"},
		{name: "last with remove", args: []string{"remove", "github", "--last"}, code: 2, msg: "--last belongs to add github and add gitlab"},
		{name: "last with list", args: []string{"list", "--last"}, code: 2, msg: "--last belongs to add github and add gitlab"},
		{name: "add dash", args: []string{"add", "aws", "--", "dev"}, code: 2, msg: "does not take --"},
		{name: "remove dash", args: []string{"remove", "--"}, code: 2, msg: "does not take --"},
		{name: "remove", args: []string{"remove"}, want: Command{Name: "remove"}},
		{name: "remove values", args: []string{"remove", "github", "a/b", "c/d"}, want: Command{Name: "remove", Kind: "github", Values: []string{"a/b", "c/d"}}},
		{name: "add gitlab", args: []string{"add", "gitlab"}, want: Command{Name: "add", Kind: "gitlab"}},
		{name: "add gitlab values", args: []string{"add", "gitlab", "team/app", "read"}, want: Command{Name: "add", Kind: "gitlab", Values: []string{"team/app", "read"}}},
		{name: "add gitlab last first", args: []string{"add", "--last", "gitlab", "a/b", "write"}, want: Command{Name: "add", Kind: "gitlab", Values: []string{"a/b", "write"}, Last: true}},
		{name: "add gitlab last at the end", args: []string{"add", "gitlab", "a/b", "write", "--last"}, want: Command{Name: "add", Kind: "gitlab", Values: []string{"a/b", "write"}, Last: true}},
		{name: "add gitlab session equals", args: []string{"add", "gitlab", "--session=7"}, want: Command{Name: "add", Session: "7", Kind: "gitlab"}},
		{name: "last with remove gitlab", args: []string{"remove", "gitlab", "--last"}, code: 2, msg: "--last belongs to add github and add gitlab"},
		{name: "last with add ssh", args: []string{"add", "ssh", "--last"}, code: 2, msg: "--last belongs to add github and add gitlab"},
		{name: "remove gitlab", args: []string{"remove", "gitlab", "a/b", "c/*"}, want: Command{Name: "remove", Kind: "gitlab", Values: []string{"a/b", "c/*"}}},
		{name: "add gitlab dash", args: []string{"add", "gitlab", "--", "a/b"}, code: 2, msg: "does not take --"},
		{name: "remove dir", args: []string{"remove", "dir", "x", "y"}, want: Command{Name: "remove", Kind: "dir", Values: []string{"x", "y"}}},
		{name: "list gitlab", args: []string{"list", "gitlab"}, want: Command{Name: "list", Kind: "gitlab"}},
		{name: "list dir", args: []string{"list", "-s", "3", "dir"}, want: Command{Name: "list", Session: "3", Kind: "dir"}},
		{name: "list unknown kind", args: []string{"list", "foo"}, code: 2, msg: "use aws, tfc, github, gitlab, ssh, dir"},
		{name: "add unknown kind", args: []string{"add", "foo"}, code: 2, msg: "use aws, tfc, github, gitlab, ssh, dir"},
		{name: "add dir", args: []string{"add", "dir", "x"}, want: Command{Name: "add", Kind: "dir", Values: []string{"x"}}},
		{name: "last with add dir", args: []string{"add", "dir", "--last"}, code: 2, msg: "--last belongs to add github and add gitlab"},
		{name: "exec kind", args: []string{"exec", "dir"}, code: 2, msg: "exec takes no arguments before --"},
		{name: "ps kind", args: []string{"ps", "gitlab"}, code: 2, msg: "ps takes no arguments"},
		{name: "unknown kind", args: []string{"add", "foo"}, code: 2, msg: `unknown kind "foo"`},
		{name: "kind after session", args: []string{"add", "-s", "gitlab", "aws"}, want: Command{Name: "add", Session: "gitlab", Kind: "aws"}},
		{name: "exec", args: []string{"exec"}, want: Command{Name: "exec"}},
		{name: "exec session", args: []string{"exec", "-s", "5"}, want: Command{Name: "exec", Session: "5"}},
		{name: "exec root", args: []string{"exec", "--root", "-s", "5", "--", "id"}, want: Command{Name: "exec", Session: "5", Root: true, Exec: []string{"id"}}},
		{name: "root for another command", args: []string{"add", "--root"}, code: 2, msg: "unknown flag --root"},
		{name: "exec command", args: []string{"exec", "--", "ls", "-la"}, want: Command{Name: "exec", Exec: []string{"ls", "-la"}}},
		{name: "exec session and command", args: []string{"exec", "-s", "5", "--", "make", "test"}, want: Command{Name: "exec", Session: "5", Exec: []string{"make", "test"}}},
		{name: "exec nothing is parsed after dash", args: []string{"exec", "--", "-h", "-s", "x", "--", "--last"}, want: Command{Name: "exec", Exec: []string{"-h", "-s", "x", "--", "--last"}}},
		{name: "exec dash alone", args: []string{"exec", "--"}, code: 2, msg: "needs a command"},
		{name: "exec word without dash", args: []string{"exec", "ls"}, code: 2, msg: "write the command after --"},
		{name: "exec help", args: []string{"exec", "-h"}, want: Command{Name: "exec", Help: true}},
		{name: "long help", args: []string{"add", "--help"}, want: Command{Name: "add", Help: true}},
		{name: "help before bad flag", args: []string{"add", "-h", "--bogus"}, want: Command{Name: "add", Help: true}},
		{name: "help after dir", args: []string{"add", "dir", "-h"}, want: Command{Name: "add", Help: true}},
		{name: "bad flag before help", args: []string{"add", "--bogus", "-h"}, code: 2, msg: "unknown flag --bogus"},
		{name: "help after dash", args: []string{"exec", "--", "-h"}, want: Command{Name: "exec", Exec: []string{"-h"}}},
		{name: "init", args: []string{"init"}, code: 2, msg: "init is not available yet"},
		{name: "init help", args: []string{"init", "-h"}, code: 2, msg: "init is not available yet"},
		{name: "init argument", args: []string{"init", "x"}, code: 2, msg: "init is not available yet"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCommand(tc.args)
			if tc.code != 0 {
				ce, ok := err.(*cmdError)
				if !ok {
					t.Fatalf("got %+v, %v, want an error with code %d", got, err, tc.code)
				}
				if ce.code != tc.code || !strings.Contains(ce.msg, tc.msg) {
					t.Errorf("got code %d %q, want %d %q", ce.code, ce.msg, tc.code, tc.msg)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A bad command line shows the usage of the command.
func TestParseCommandErrorHasUsage(t *testing.T) {
	for _, name := range []string{"ps", "list", "add", "remove", "exec"} {
		_, err := parseCommand([]string{name, "--bogus"})
		ce, ok := err.(*cmdError)
		if !ok || ce.usage != commandUsage[name] || !strings.HasPrefix(ce.usage, "Usage: stillsuit "+name) {
			t.Errorf("%s: %+v", name, err)
		}
	}
	// init prints a message only.
	_, err := parseCommand([]string{"init"})
	if ce := err.(*cmdError); ce.usage != "" {
		t.Errorf("usage for init: %q", ce.usage)
	}
}

func TestTopLevelUsageListsCommands(t *testing.T) {
	for _, w := range commandWords {
		if !strings.Contains(usage, "\n  "+w) {
			t.Errorf("usage misses %s", w)
		}
	}
}
