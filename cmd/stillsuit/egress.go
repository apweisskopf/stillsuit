package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"stillsuit/internal/app"
	"stillsuit/internal/config"
	"stillsuit/internal/control"
)

func init() { kindCmds[control.KindEgress] = egressCmd{} }

// egressCmd is the command side of the egress kind. The session applies
// the change, see docs/spec/egress.md#changes-during-a-session.
type egressCmd struct{}

// AddArgs asks for one entry as a line when none is given.
func (egressCmd) AddArgs(e *kindEnv, values []string, _ bool) (any, error) {
	if len(values) == 0 {
		if !e.Interactive() {
			return nil, usagef("add egress needs an entry: give HOST or HOST:PORT")
		}
		v, err := e.Ask("Egress entry (HOST or HOST:PORT): ")
		if err != nil {
			return nil, err
		}
		values = []string{v}
	}
	return egressArgs(values)
}

func (egressCmd) RemoveArgs(_ *kindEnv, values []string) (any, error) {
	return egressArgs(values)
}

// egressArgs checks the entries with the rules of the egress key.
func egressArgs(values []string) (any, error) {
	for _, v := range values {
		if _, err := config.ParseEgressEntry(v); err != nil {
			return nil, usagef("egress entry %q: %v", v, err)
		}
	}
	return app.EgressArgs{Entries: values}, nil
}

func (egressCmd) RemoveChoices(items json.RawMessage) ([]removeChoice, error) {
	var l app.EgressList
	if err := json.Unmarshal(items, &l); err != nil {
		return nil, err
	}
	var out []removeChoice
	for _, i := range l.Entries {
		if i.Source != app.SourceAuto {
			out = append(out, removeChoice{Label: i.Entry, Values: []string{i.Entry}})
		}
	}
	return out, nil
}

// FormatList shows one line per entry with its source and its services, and
// the deny log on the last line.
func (egressCmd) FormatList(items json.RawMessage) ([]string, error) {
	var l app.EgressList
	if err := json.Unmarshal(items, &l); err != nil {
		return nil, err
	}
	if l.DenyLog == "" {
		return []string{"egress is open"}, nil
	}
	if len(l.Entries) == 0 {
		return []string{"none, all network access is blocked", "deny log: " + l.DenyLog}, nil
	}
	var rows [][]string
	for _, i := range l.Entries {
		rows = append(rows, []string{i.Entry, i.Source, i.Services})
	}
	lines := columns(rows)
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return append(lines, "deny log: "+l.DenyLog), nil
}

func (egressCmd) Done(w io.Writer, op string, result json.RawMessage) error {
	var r app.EgressResult
	if err := json.Unmarshal(result, &r); err != nil {
		return err
	}
	for _, a := range r.Already {
		fmt.Fprintf(w, "egress %s is already allowed\n", a)
	}
	for _, d := range r.Done {
		if op == control.OpAdd {
			fmt.Fprintf(w, "Added egress %s\n", d)
		} else if s := r.Services[d]; s != "" {
			fmt.Fprintf(w, "Removed egress %s from the list, it stays open for %s\n", d, s)
		} else {
			fmt.Fprintf(w, "Removed egress %s\n", d)
		}
	}
	return nil
}
