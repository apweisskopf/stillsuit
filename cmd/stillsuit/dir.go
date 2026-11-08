package main

import (
	"encoding/json"
	"io"

	"stillsuit/internal/app"
	"stillsuit/internal/control"
)

func init() { kindCmds[control.KindDir] = dirCmd{} }

// dirCmd is the command side of the dir kind. It lists only, add and
// remove are not available yet. See docs/spec/control.md#directories.
type dirCmd struct{}

func (dirCmd) AddArgs(*kindEnv, []string, bool) (any, error) {
	return nil, usagef("dir is not available yet")
}

func (dirCmd) RemoveArgs([]string) (any, error) {
	return nil, usagef("dir is not available yet")
}

func (dirCmd) RemoveChoices(json.RawMessage) ([]removeChoice, error) { return nil, nil }

func (dirCmd) FormatList(items json.RawMessage) ([]string, error) {
	var l []app.DirItem
	if err := json.Unmarshal(items, &l); err != nil {
		return nil, err
	}
	var rows [][]string
	for _, d := range l {
		rows = append(rows, []string{d.Path, d.Mode, d.Role})
	}
	return columns(rows), nil
}

func (dirCmd) Done(io.Writer, string, json.RawMessage) error { return nil }
