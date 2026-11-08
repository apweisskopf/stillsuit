package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/ghproxy"
)

func init() { kindCmds[control.KindGitHub] = githubCmd{} }

// githubCmd is the command side of the github kind: the rules of the
// GitHub proxy. See docs/spec/control.md#github.
type githubCmd struct{}

// githubPerms are the permission sets of the menu, in menu order.
var githubPerms = []string{config.PermRead, config.PermWrite}

func (githubCmd) AddArgs(e *kindEnv, values []string, last bool) (any, error) {
	if len(values) > 2 {
		return nil, usagef("add github takes MATCH and PERMISSIONS, not %d values", len(values))
	}
	var match, perm string
	if len(values) > 0 {
		match = values[0]
	} else {
		if !e.Interactive() {
			return nil, usagef("add github needs MATCH and PERMISSIONS, for example: stillsuit add github myorg/app read")
		}
		m, err := e.Ask("Match (owner/repo): ")
		if err != nil {
			return nil, err
		}
		match = m
	}
	if err := config.CheckGitHubMatch(match); err != nil {
		return nil, usagef("%v", err)
	}
	if len(values) > 1 {
		perm = values[1]
	} else {
		if !e.Interactive() {
			return nil, usagef("add github needs PERMISSIONS after MATCH: %s or %s", config.PermRead, config.PermWrite)
		}
		i, err := e.Choose("PERMISSIONS", "Permissions for "+match+"?", githubPerms)
		if err != nil {
			return nil, err
		}
		perm = githubPerms[i]
	}
	if err := config.CheckGitHubRule(match, perm); err != nil {
		return nil, usagef("%v", err)
	}
	return ghproxy.AddArgs{Match: match, Permissions: perm, Last: last}, nil
}

func (githubCmd) RemoveArgs(values []string) (any, error) {
	for _, v := range values {
		if err := config.CheckGitHubMatch(v); err != nil {
			return nil, usagef("%v", err)
		}
	}
	return ghproxy.RemoveArgs{Matches: values}, nil
}

func (githubCmd) RemoveChoices(items json.RawMessage) ([]removeChoice, error) {
	var l ghproxy.ListItems
	if err := json.Unmarshal(items, &l); err != nil {
		return nil, err
	}
	var rows [][]string
	for _, r := range l.Rules {
		rows = append(rows, []string{r.Match, r.Permissions})
	}
	labels := columns(rows)
	var out []removeChoice
	for i, r := range l.Rules {
		out = append(out, removeChoice{Label: labels[i], Values: []string{r.Match}})
	}
	return out, nil
}

func (githubCmd) FormatList(items json.RawMessage) ([]string, error) {
	var l ghproxy.ListItems
	if err := json.Unmarshal(items, &l); err != nil {
		return nil, err
	}
	if !l.Section && len(l.Defaults) == 0 {
		return []string{"no github section"}, nil
	}
	var rows [][]string
	for i, r := range l.Rules {
		rows = append(rows, []string{strconv.Itoa(i + 1), r.Match, r.Permissions, r.Source})
	}
	for _, d := range l.Defaults {
		rows = append(rows, []string{"-", d.Repo, d.Permissions, "default for remote " + d.Remote})
	}
	return columns(rows), nil
}

func (githubCmd) Done(w io.Writer, op string, result json.RawMessage) error {
	switch op {
	case control.OpAdd:
		var r ghproxy.AddResult
		if err := json.Unmarshal(result, &r); err != nil {
			return err
		}
		fmt.Fprintf(w, "Added github %s %s rule=%d\n", r.Rule.Match, r.Rule.Permissions, r.Number)
		if r.Started {
			fmt.Fprintln(w, "This rule started the list. The account-level reads are open")
		}
		for _, old := range r.Replaced {
			fmt.Fprintf(w, "It replaces %s %s (%s)\n", old.Match, old.Permissions, old.Source)
		}
	case control.OpRemove:
		var r ghproxy.RemoveResult
		if err := json.Unmarshal(result, &r); err != nil {
			return err
		}
		for _, old := range r.Removed {
			fmt.Fprintf(w, "Removed github %s %s source=%s\n", old.Match, old.Permissions, old.Source)
		}
		switch {
		case r.Left == 0 && r.Defaults == 1:
			fmt.Fprintln(w, "No github rule is left, all GitHub access is denied except the default grant for the current repo")
		case r.Left == 0 && r.Defaults > 1:
			fmt.Fprintln(w, "No github rule is left, all GitHub access is denied except the default grants for the current repo")
		case r.Left == 0:
			fmt.Fprintln(w, "No github rule is left, all GitHub access is denied")
		}
	}
	return nil
}
