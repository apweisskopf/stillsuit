package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/gitlab"
)

func init() { kindCmds[control.KindGitLab] = gitlabCmd{} }

// gitlabCmd is the command side of the gitlab kind: the rules of the
// GitLab token. See docs/spec/control.md#gitlab.
type gitlabCmd struct{}

func (gitlabCmd) AddArgs(e *kindEnv, values []string, last bool) (any, error) {
	if len(values) > 2 {
		return nil, usagef("add gitlab takes MATCH and PERMISSIONS, not %d values", len(values))
	}
	var match, perm string
	if len(values) > 0 {
		match = values[0]
	} else {
		if !e.Interactive() {
			return nil, usagef("add gitlab needs MATCH and PERMISSIONS, for example: stillsuit add gitlab team/app read")
		}
		m, err := e.Ask("Match (group/project): ")
		if err != nil {
			return nil, err
		}
		match = m
	}
	if err := config.CheckGitLabMatch(match); err != nil {
		return nil, usagef("%v", err)
	}
	if len(values) > 1 {
		perm = values[1]
	} else {
		if !e.Interactive() {
			return nil, usagef("add gitlab needs PERMISSIONS after MATCH: %s or %s", config.PermRead, config.PermWrite)
		}
		i, err := e.Choose("PERMISSIONS", "Permissions for "+match+"?", permSets)
		if err != nil {
			return nil, err
		}
		perm = permSets[i]
	}
	if err := config.CheckGitLabRule(match, perm); err != nil {
		return nil, usagef("%v", err)
	}
	return gitlab.AddArgs{Match: match, Permissions: perm, Last: last}, nil
}

func (gitlabCmd) RemoveArgs(_ *kindEnv, values []string) (any, error) {
	for _, v := range values {
		if err := config.CheckGitLabMatch(v); err != nil {
			return nil, usagef("%v", err)
		}
	}
	return gitlab.RemoveArgs{Matches: values}, nil
}

func (gitlabCmd) RemoveChoices(items json.RawMessage) ([]removeChoice, error) {
	var l gitlab.ListItems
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

func (gitlabCmd) FormatList(items json.RawMessage) ([]string, error) {
	var l gitlab.ListItems
	if err := json.Unmarshal(items, &l); err != nil {
		return nil, err
	}
	if !l.Section {
		return []string{"no gitlab section"}, nil
	}
	var rows [][]string
	for i, r := range l.Rules {
		rows = append(rows, []string{strconv.Itoa(i + 1), r.Match, r.Permissions, r.Source})
	}
	for _, d := range l.Defaults {
		rows = append(rows, []string{"-", d.Path, d.Permissions, "default for remote " + d.Remote})
	}
	return columns(rows), nil
}

func (gitlabCmd) Done(w io.Writer, op string, result json.RawMessage) error {
	switch op {
	case control.OpAdd:
		var r gitlab.AddResult
		if err := json.Unmarshal(result, &r); err != nil {
			return err
		}
		fmt.Fprintf(w, "Added gitlab %s %s rule=%d\n", r.Rule.Match, r.Rule.Permissions, r.Number)
		for _, old := range r.Replaced {
			fmt.Fprintf(w, "It replaces %s %s (%s)\n", old.Match, old.Permissions, old.Source)
		}
		fmt.Fprintf(w, "The new token covers %d read and %d write projects\n", r.Read, r.Write)
		printWarnings(w, r.Warnings)
	case control.OpRemove:
		var r gitlab.RemoveResult
		if err := json.Unmarshal(result, &r); err != nil {
			return err
		}
		for _, old := range r.Removed {
			fmt.Fprintf(w, "Removed gitlab %s %s source=%s\n", old.Match, old.Permissions, old.Source)
		}
		if r.NoProject {
			fmt.Fprintln(w, "No gitlab project is left, the session has no GitLab token")
		} else {
			fmt.Fprintf(w, "The new token covers %d read and %d write projects\n", r.Read, r.Write)
		}
		printWarnings(w, r.Warnings)
	}
	return nil
}

func printWarnings(w io.Writer, warnings []string) {
	for _, msg := range warnings {
		for _, line := range strings.Split(strings.TrimSpace(msg), "\n") {
			fmt.Fprintf(w, "stillsuit: warning: %s\n", line)
		}
	}
}
