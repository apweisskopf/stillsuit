package main

import (
	"fmt"
	"slices"
	"strings"

	"stillsuit/internal/control"
)

// commandWords are the reserved words. They count only as the first
// argument, see docs/spec/control.md.
var commandWords = []string{"add", "list", "remove", "exec", "ps", "prune", "login", "init"}

func isCommandWord(s string) bool {
	for _, w := range commandWords {
		if s == w {
			return true
		}
	}
	return false
}

// kindWords are the kinds add and remove can name, in menu order.
var kindWords = []string{control.KindAWS, control.KindTFC, control.KindGitHub, control.KindGitLab, control.KindSSH, control.KindDir, control.KindEgress}

// psKinds are the kinds with a ps column, in order. tfc and egress have none.
var psKinds = slices.DeleteFunc(slices.Clone(kindWords), func(k string) bool { return k == control.KindTFC || k == control.KindEgress })

// Command is a parsed command line, from the command word on.
type Command struct {
	// Name is the command word: add, list, remove, exec, ps, prune, login
	// or init.
	Name string
	// Session is the -s value as given.
	Session string
	// Kind is the first argument that is not a flag. Empty means none.
	Kind string
	// Values are the arguments after the kind.
	Values []string
	// Last is --last of add github and add gitlab.
	Last bool
	// Help is -h or --help. Nothing else is checked then.
	Help bool
	// Exec are the words after a bare "--" of exec.
	Exec []string
	// Root is --root of exec.
	Root bool
	// Config is --config of login as given. Empty means the default path.
	Config string
}

// cmdError is an error that picks the exit code. An empty msg prints
// nothing, usage is printed after the message.
type cmdError struct {
	code  int
	msg   string
	usage string
}

func (e *cmdError) Error() string { return e.msg }

// failf is an error with exit code 1.
func failf(format string, args ...any) error {
	return &cmdError{code: 1, msg: fmt.Sprintf(format, args...)}
}

// usagef is an error with exit code 2.
func usagef(format string, args ...any) error {
	return &cmdError{code: 2, msg: fmt.Sprintf(format, args...)}
}

// parseCommand parses argv, which starts with a command word. A flag can
// stand anywhere before a bare "--". Only exec takes a bare "--", and
// nothing after it is parsed.
func parseCommand(argv []string) (Command, error) {
	c := Command{Name: argv[0]}
	bad := func(format string, args ...any) error {
		return &cmdError{code: 2, msg: fmt.Sprintf(format, args...), usage: commandUsage[c.Name]}
	}
	setConfig := func(v string) error {
		if v == "" {
			return bad("--config needs a file path")
		}
		if c.Config != "" {
			return bad("--config given twice")
		}
		c.Config = v
		return nil
	}
	setSession := func(v string) error {
		if v == "" || strings.HasPrefix(v, "-") {
			return bad("-s needs a session id, got %q", v)
		}
		if c.Session != "" {
			return bad("-s given twice")
		}
		c.Session = v
		return nil
	}

	args := argv[1:]
	var pos []string
loop:
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			if c.Name != "exec" {
				return c, bad("%s does not take --", c.Name)
			}
			c.Exec = args[i+1:]
			if len(c.Exec) == 0 {
				return c, bad("exec -- needs a command")
			}
			break loop
		case arg == "-h" || arg == "--help":
			c.Help = true
			return c, nil
		case !noSession(c.Name) && (arg == "-s" || arg == "--session"):
			if i+1 >= len(args) {
				return c, bad("%s needs a session id", arg)
			}
			i++
			if err := setSession(args[i]); err != nil {
				return c, err
			}
		case !noSession(c.Name) && strings.HasPrefix(arg, "--session="):
			if err := setSession(strings.TrimPrefix(arg, "--session=")); err != nil {
				return c, err
			}
		case !noSession(c.Name) && strings.HasPrefix(arg, "-s="):
			if err := setSession(strings.TrimPrefix(arg, "-s=")); err != nil {
				return c, err
			}
		case c.Name == "login" && arg == "--config":
			if i+1 >= len(args) {
				return c, bad("--config needs a value")
			}
			i++
			if err := setConfig(args[i]); err != nil {
				return c, err
			}
		case c.Name == "login" && strings.HasPrefix(arg, "--config="):
			if err := setConfig(strings.TrimPrefix(arg, "--config=")); err != nil {
				return c, err
			}
		case c.Name == "exec" && arg == "--root":
			c.Root = true
		case arg == "--last":
			c.Last = true
		case strings.HasPrefix(arg, "-") && arg != "-":
			return c, bad("unknown flag %s", arg)
		default:
			pos = append(pos, arg)
		}
	}

	switch c.Name {
	case "ps", "prune", "init":
		if len(pos) > 0 {
			return c, bad("%s takes no arguments", c.Name)
		}
	case "exec":
		if len(pos) > 0 {
			return c, bad("exec takes no arguments before --, write the command after --")
		}
	case "list":
		if len(pos) > 1 {
			return c, bad("list takes only a kind")
		}
	case "login":
		if len(pos) > 0 && pos[0] != loginKind {
			return c, bad("unknown kind %q for login, use %s", pos[0], loginKind)
		}
		if len(pos) > 2 {
			return c, bad("login takes one server name")
		}
	}
	if len(pos) > 0 {
		c.Kind = pos[0]
		if len(pos) > 1 {
			c.Values = pos[1:]
		}
	}
	if c.Kind != "" && c.Name != "login" {
		if !slices.Contains(kindWords, c.Kind) {
			return c, bad("unknown kind %q, use %s", c.Kind, strings.Join(kindWords, ", "))
		}
	}
	if c.Last && (c.Name != "add" || (c.Kind != control.KindGitHub && c.Kind != control.KindGitLab)) {
		return c, bad("--last belongs to add github and add gitlab")
	}
	return c, nil
}

// noSession reports whether the command acts on no session, so it takes
// no -s.
func noSession(name string) bool {
	return name == "ps" || name == "prune" || name == "login" || name == "init"
}

// commandUsage is the text of -h per command, and of a bad command line.
var commandUsage = map[string]string{
	"init": `Usage: stillsuit init

Asks a few questions and creates ~/.config/stillsuit/config.json. Needs a
terminal. An existing file is never changed.
`,
	"ps": `Usage: stillsuit ps

Lists the running sessions on stdout, newest first. The counts are the AWS
profiles, the GitHub rules, the GitLab rules, the SSH hosts and the added
dirs of each session.
`,
	"prune": `Usage: stillsuit prune

Removes the mise volumes that are no longer needed: each volume whose
project dir is gone or whose image is gone, if no container uses it. A
volume in use is kept. Prints one line per removed volume on stderr.
`,
	"login": `Usage: stillsuit login [--config PATH] [mcp [NAME]]

Logs in to the remote MCP server NAME of the config file and writes its
token file. Opens the login page in the browser. If the browser runs on
another machine, paste the URL of the page it ended on. Without NAME, a
terminal gets a menu of the configured servers.

  --config PATH  Read the config from this file instead of
                 ~/.config/stillsuit/config.json.
`,
	"list": `Usage: stillsuit list [-s ID] [KIND]

Shows what a running session has, grouped by kind. KIND is aws, tfc,
github, gitlab, ssh, dir or egress and shows that kind only.

  -s, --session ID  The session, as ps shows it, or a prefix of its id.
                    Without it the only running session is used. With
                    several, a terminal gets a menu.
`,
	"add": `Usage: stillsuit add [-s ID] [KIND [VALUE...]]

Gives a running session more of a kind. The change ends with the session.
Missing values are asked for in a terminal.

  stillsuit add aws [PROFILE...]
  stillsuit add tfc ORG/TEAM
  stillsuit add github [--last] [MATCH PERMISSIONS]
  stillsuit add gitlab [--last] [MATCH PERMISSIONS]
  stillsuit add ssh [USER@HOST[:PORT]...]
  stillsuit add dir [PATH...]
  stillsuit add egress [ENTRY...]

  -s, --session ID  The session, see stillsuit list -h.
  --last            Put the new GitHub or GitLab rule at the end of the list
                    instead of the front.
`,
	"remove": `Usage: stillsuit remove [-s ID] [KIND [VALUE...]]

Takes something away from a running session. Missing values are chosen
from a menu in a terminal.

  stillsuit remove aws [PROFILE...]
  stillsuit remove tfc ORG/TEAM
  stillsuit remove github [MATCH...]
  stillsuit remove gitlab [MATCH...]
  stillsuit remove ssh [USER@HOST[:PORT]...]
  stillsuit remove dir [PATH...]
  stillsuit remove egress [ENTRY...]

  -s, --session ID  The session, see stillsuit list -h.
`,
	"exec": `Usage: stillsuit exec [-s ID] [--root] [-- COMMAND [ARGS...]]

Runs a shell in the container of a running session, as the developer in the
project dir. With -- it runs COMMAND instead, with no shell. The exit code
is the one of the shell or command.

  -s, --session ID  The session, see stillsuit list -h.
  --root            Run as root with --privileged. This can leave the sandbox
                    and bypass the egress filter. Only you should run it.
`,
}
