package main

import (
	"encoding/json"
	"io"
	"strconv"

	"stillsuit/internal/control"
	"stillsuit/internal/gitlab"
)

func init() { kindCmds[control.KindGitLab] = gitlabCmd{} }

// gitlabCmd is the command side of the gitlab kind. It lists only, add and
// remove are not available yet. See docs/spec/control.md#gitlab.
type gitlabCmd struct{}

func (gitlabCmd) AddArgs(*kindEnv, []string, bool) (any, error) {
	return nil, usagef("gitlab is not available yet")
}

func (gitlabCmd) RemoveArgs([]string) (any, error) {
	return nil, usagef("gitlab is not available yet")
}

func (gitlabCmd) RemoveChoices(json.RawMessage) ([]removeChoice, error) { return nil, nil }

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

func (gitlabCmd) Done(io.Writer, string, json.RawMessage) error { return nil }
