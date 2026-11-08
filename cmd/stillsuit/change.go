package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"stillsuit/internal/control"
)

// registeredKinds returns the kind words that have a command side, in menu
// order.
func registeredKinds() []string {
	var out []string
	for _, k := range kindWords {
		if _, ok := kindCmds[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

func (e *cmdEnv) kindEnv(ctx context.Context, info control.Info) *kindEnv {
	return &kindEnv{Ctx: ctx, Dir: info.Dir, cmd: e}
}

// runList prints what the session has on stdout.
func (e *cmdEnv) runList(ctx context.Context, info control.Info, c Command) error {
	lists, err := e.Client.List(ctx, info.Dir, c.Kind)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, l := range lists {
		fmt.Fprintln(&b, l.Kind)
		var lines []string
		if k, ok := kindCmds[l.Kind]; ok {
			if lines, err = k.FormatList(l.Items); err != nil {
				return fmt.Errorf("bad list of %s from the session: %v", l.Kind, err)
			}
		} else {
			lines = []string{string(l.Items)}
		}
		if len(lines) == 0 {
			lines = []string{"none"}
		}
		for _, line := range lines {
			fmt.Fprintf(&b, "  %s\n", line)
		}
	}
	fmt.Fprint(e.Stdout, b.String())
	return nil
}

// done prints the success lines of a change. The session applied the change,
// so an answer the command cannot read is no failure.
func (e *cmdEnv) done(k kindCmd, kind, op string, result json.RawMessage) {
	if err := k.Done(e.Stderr, op, result); err != nil {
		fmt.Fprintf(e.Stderr, "stillsuit: %s %s done, cannot read the answer: %v\n", op, kind, err)
	}
}

func (e *cmdEnv) runAdd(ctx context.Context, info control.Info, c Command) error {
	kind := c.Kind
	if kind == "" {
		if !e.Interactive {
			return usagef("add needs a kind: %s", strings.Join(kindWords, ", "))
		}
		kinds := registeredKinds()
		i, err := e.pick(ctx, "kind", "Add what?", kinds)
		if err != nil {
			return err
		}
		kind = kinds[i]
	}
	k := kindCmds[kind]
	payload, err := k.AddArgs(e.kindEnv(ctx, info), c.Values, c.Last)
	if err != nil {
		return err
	}
	res, err := e.Client.Add(ctx, info.Dir, kind, payload)
	if err != nil {
		return err
	}
	e.done(k, kind, control.OpAdd, res)
	return nil
}

func (e *cmdEnv) runRemove(ctx context.Context, info control.Info, c Command) error {
	kind, values := c.Kind, c.Values
	if len(values) == 0 {
		if !e.Interactive {
			if kind == "" {
				return usagef("remove needs a kind and values")
			}
			return usagef("remove %s needs values", kind)
		}
		var err error
		if kind, values, err = e.chooseRemove(ctx, info, kind); err != nil {
			return err
		}
	}
	k := kindCmds[kind]
	payload, err := k.RemoveArgs(values)
	if err != nil {
		return err
	}
	res, err := e.Client.Remove(ctx, info.Dir, kind, payload)
	if err != nil {
		return err
	}
	e.done(k, kind, control.OpRemove, res)
	return nil
}

// chooseRemove shows a menu of what the session has, of one kind or across
// all kinds with a kind in front of each item.
func (e *cmdEnv) chooseRemove(ctx context.Context, info control.Info, kind string) (string, []string, error) {
	lists, err := e.Client.List(ctx, info.Dir, kind)
	if err != nil {
		return "", nil, err
	}
	type entry struct {
		kind   string
		values []string
	}
	var entries []entry
	var labels []string
	for _, l := range lists {
		k, ok := kindCmds[l.Kind]
		if !ok || !slices.Contains(kindWords, l.Kind) {
			continue
		}
		choices, err := k.RemoveChoices(l.Items)
		if err != nil {
			return "", nil, fmt.Errorf("bad list of %s from the session: %v", l.Kind, err)
		}
		for _, ch := range choices {
			label := ch.Label
			if kind == "" {
				label = fmt.Sprintf("%-6s  %s", l.Kind, ch.Label)
			}
			entries = append(entries, entry{l.Kind, ch.Values})
			labels = append(labels, label)
		}
	}
	i, err := e.pick(ctx, "item", "Remove what?", labels)
	if err != nil {
		return "", nil, err
	}
	return entries[i].kind, entries[i].values, nil
}
