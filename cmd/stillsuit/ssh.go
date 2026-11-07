package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/sshagent"
)

func init() { kindCmds[control.KindSSH] = sshCmd{} }

// sshCmd is the command side of the ssh kind. The checks of a new entry
// run in the session, with the host agent of the session, see
// docs/spec/control.md#add-ssh.
type sshCmd struct{}

// AddArgs asks for one entry as a line when none is given.
func (sshCmd) AddArgs(e *kindEnv, values []string, _ bool) (any, error) {
	if len(values) == 0 {
		if !e.Interactive() {
			return nil, usagef("add ssh needs an entry: give USER@HOST or USER@HOST:PORT")
		}
		v, err := e.Ask("SSH entry (USER@HOST or USER@HOST:PORT): ")
		if err != nil {
			return nil, err
		}
		values = []string{v}
	}
	return sshArgs(values)
}

func (sshCmd) RemoveArgs(values []string) (any, error) {
	return sshArgs(values)
}

// sshArgs checks the entries with the rules of --ssh-host.
func sshArgs(values []string) (any, error) {
	for _, v := range values {
		if _, err := config.ParseSSHHost(v); err != nil {
			return nil, usagef("ssh entry %q: %v", v, err)
		}
	}
	return sshagent.KindArgs{Entries: values}, nil
}

func (sshCmd) RemoveChoices(items json.RawMessage) ([]removeChoice, error) {
	var it []sshagent.KindItem
	if err := json.Unmarshal(items, &it); err != nil {
		return nil, err
	}
	var out []removeChoice
	for _, i := range it {
		out = append(out, removeChoice{Label: i.Entry, Values: []string{i.Entry}})
	}
	return out, nil
}

// FormatList shows one line per entry, as written, with its source and
// the number of host keys and CA keys found.
func (sshCmd) FormatList(items json.RawMessage) ([]string, error) {
	var it []sshagent.KindItem
	if err := json.Unmarshal(items, &it); err != nil {
		return nil, err
	}
	var rows [][]string
	for _, i := range it {
		rows = append(rows, []string{i.Entry, i.Source, fmt.Sprintf("keys=%d cas=%d", i.Keys, i.CAs)})
	}
	return columns(rows), nil
}

func (sshCmd) Done(w io.Writer, op string, result json.RawMessage) error {
	var r sshagent.KindResult
	if err := json.Unmarshal(result, &r); err != nil {
		return err
	}
	for _, msg := range r.Warnings {
		fmt.Fprintf(w, "stillsuit: warning: %s\n", strings.TrimSpace(msg))
	}
	for _, a := range r.Already {
		fmt.Fprintf(w, "ssh %s is already allowed\n", a)
	}
	for _, i := range r.Done {
		if op == control.OpAdd {
			fmt.Fprintf(w, "Added ssh %s keys=%d cas=%d\n", i.Entry, i.Keys, i.CAs)
		} else {
			fmt.Fprintf(w, "Removed ssh %s\n", i.Entry)
		}
	}
	return nil
}
