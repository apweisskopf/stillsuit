package main

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"text/tabwriter"
)

// kindCmd is the command side of one kind. The package of the kind adds one
// in an init function of its own file in cmd/stillsuit:
//
//	func init() { kindCmds[control.KindSSH] = sshCmd{} }
//
// The generic code picks the session, the kind and the menus, and talks to
// the session. A kindCmd only knows the values of its kind.
type kindCmd interface {
	// AddArgs returns the payload of Client.Add. values are the values on
	// the command line, last is --last. The hook asks for what is missing
	// through e when e.Interactive(), else it returns a usagef error that
	// says which argument to give. It checks the values and returns a usagef
	// error for a bad one, before anything runs.
	AddArgs(e *kindEnv, values []string, last bool) (any, error)
	// RemoveArgs returns the payload of Client.Remove for the values. It
	// asks for nothing, the menu is generic. It checks the values like
	// AddArgs.
	RemoveArgs(e *kindEnv, values []string) (any, error)
	// RemoveChoices turns the items of ListResult for this kind into the
	// lines of the remove menu. Each choice holds the values that go to
	// RemoveArgs.
	RemoveChoices(items json.RawMessage) ([]removeChoice, error)
	// FormatList turns the items into the lines of list, without the kind
	// name and the indent. No line means "none". Align columns with
	// columns.
	FormatList(items json.RawMessage) ([]string, error)
	// Done prints the success lines of a change to w, from the result of
	// the session. op is control.OpAdd or control.OpRemove. It returns an
	// error when it cannot read the result, nothing is printed then.
	Done(w io.Writer, op string, result json.RawMessage) error
}

// removeChoice is one line of the remove menu.
type removeChoice struct {
	Label  string
	Values []string
}

// kindCmds holds the kinds that have a command side. A kind word without
// an entry is "not available yet".
var kindCmds = map[string]kindCmd{}

// kindEnv is what a kindCmd gets from the command.
type kindEnv struct {
	// Ctx ends with Ctrl-C.
	Ctx context.Context
	// Dir is the session dir.
	Dir string
	cmd *cmdEnv
}

// Interactive reports whether the command may prompt.
func (e *kindEnv) Interactive() bool { return e.cmd.Interactive }

// Stdin is where the answers come from. Read it only through Ask, or hand it to a child process the command runs.
func (e *kindEnv) Stdin() io.Reader { return e.cmd.Stdin }

// Getenv returns a variable of the command, not of the session.
func (e *kindEnv) Getenv(key string) string { return e.cmd.Getenv(key) }

// Stderr is where progress and prompts go.
func (e *kindEnv) Stderr() io.Writer { return e.cmd.Stderr }

// Ask prints prompt and returns the answer. Empty input or the end of input
// aborts the command.
func (e *kindEnv) Ask(prompt string) (string, error) {
	if !e.cmd.Interactive {
		return "", usagef("needs a terminal to ask: %s", strings.TrimSpace(prompt))
	}
	return e.cmd.prompter().ask(e.Ctx, prompt)
}

// Choose shows a menu and returns the index of the item. None is an error
// with exit code 1. Without a terminal it is a usagef error, also for one
// item. noun names the thing for the messages. Without a terminal the
// message says to give the noun as an argument, so name the argument in
// it.
func (e *kindEnv) Choose(noun, title string, items []string) (int, error) {
	if !e.cmd.Interactive && len(items) > 0 {
		return 0, usagef("needs a terminal to choose a %s, give the %s as an argument", noun, noun)
	}
	return e.cmd.pick(e.Ctx, noun, title, items)
}

// Items returns the raw list items of a kind in the session.
func (e *kindEnv) Items(kind string) (json.RawMessage, error) {
	lists, err := e.cmd.Client.List(e.Ctx, e.Dir, kind)
	if err != nil {
		return nil, err
	}
	for _, l := range lists {
		if l.Kind == kind {
			return l.Items, nil
		}
	}
	return nil, nil
}

// columns aligns rows into lines. Each cell is followed by two spaces, the
// last cell of a row is not padded.
func columns(rows [][]string) []string {
	if len(rows) == 0 {
		return nil
	}
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	for _, r := range rows {
		w.Write([]byte(strings.Join(r, "\t") + "\n"))
	}
	w.Flush()
	return strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
}
