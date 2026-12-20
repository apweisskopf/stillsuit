package main

import (
	"encoding/json"
	"fmt"
	"io"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/tfc"
)

func init() { kindCmds[control.KindTFC] = tfcCmd{} }

// tfcCmd is the command side of the tfc kind. See docs/spec/tfc.md. Both
// ops take exactly one team, also in a terminal.
type tfcCmd struct{}

func tfcArgs(op string, values []string) (any, error) {
	if len(values) != 1 {
		return nil, usagef("tfc: %s tfc takes one ORG/TEAM, for example: stillsuit %s tfc example-org/team-a", op, op)
	}
	if _, err := config.ParseTFCTeam(values[0]); err != nil {
		return nil, usagef("tfc: team %q: %v", values[0], err)
	}
	return values[0], nil
}

func (tfcCmd) AddArgs(_ *kindEnv, values []string, _ bool) (any, error) {
	return tfcArgs(control.OpAdd, values)
}

func (tfcCmd) RemoveArgs(_ *kindEnv, values []string) (any, error) {
	return tfcArgs(control.OpRemove, values)
}

// RemoveChoices returns nothing, remove tfc has no menu.
func (tfcCmd) RemoveChoices(json.RawMessage) ([]removeChoice, error) { return nil, nil }

func (tfcCmd) FormatList(items json.RawMessage) ([]string, error) {
	var l []tfc.ListItem
	if err := json.Unmarshal(items, &l); err != nil {
		return nil, err
	}
	var rows [][]string
	for _, t := range l {
		row := []string{t.Team, "expires " + tfc.Clock(t.Expires)}
		if t.Default {
			row = append(row, "default")
		}
		rows = append(rows, row)
	}
	return columns(rows), nil
}

func (tfcCmd) Done(w io.Writer, op string, result json.RawMessage) error {
	var r tfc.ListItem
	if err := json.Unmarshal(result, &r); err != nil {
		return err
	}
	if op == control.OpRemove {
		fmt.Fprintf(w, "Removed tfc %s\n", r.Team)
		return nil
	}
	fmt.Fprintf(w, "stillsuit: tfc team %s valid until %s\n", r.Team, tfc.Clock(r.Expires))
	return nil
}
