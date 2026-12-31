package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/gitlab"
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
	text, err := formatList(lists)
	if err != nil {
		return err
	}
	fmt.Fprint(e.Stdout, text)
	return nil
}

// formatList returns the list text of stillsuit list. The session writes the
// same text to its grants mirror, after the session ID line.
func formatList(lists []control.KindList) (string, error) {
	var b strings.Builder
	for _, l := range lists {
		fmt.Fprintln(&b, l.Kind)
		var lines []string
		var err error
		if k, ok := kindCmds[l.Kind]; ok {
			if lines, err = k.FormatList(l.Items); err != nil {
				return "", fmt.Errorf("bad list of %s from the session: %v", l.Kind, err)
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
	return b.String(), nil
}

// done prints the success lines of a change. The session applied the change,
// so an answer the command cannot read is no failure.
func (e *cmdEnv) done(k kindCmd, kind, op string, result json.RawMessage) {
	if err := k.Done(e.Stderr, op, result); err != nil {
		fmt.Fprintf(e.Stderr, "stillsuit: %s %s done, cannot read the answer: %v\n", op, kind, err)
	}
}

// gitlabTimeout is how long add and remove of gitlab and tfc wait for the
// session, see docs/spec/control.md#control-channel.
const gitlabTimeout = 3 * time.Minute

// permSets are the permission sets of the menu, in menu order.
var permSets = []string{config.PermRead, config.PermWrite}

// changeClient returns the client for a change of kind. A GitLab or
// tfc change waits longer than the others.
func (e *cmdEnv) changeClient(kind string) *control.Client {
	if kind != control.KindGitLab && kind != control.KindTFC {
		return e.Client
	}
	c := *e.Client
	c.Timeout = e.GitLabTimeout
	if c.Timeout <= 0 {
		c.Timeout = gitlabTimeout
	}
	return &c
}

// hasGitLabSection asks the session, with the request of ps, whether it has
// a gitlab section.
func (e *cmdEnv) hasGitLabSection(ctx context.Context, info control.Info) (bool, error) {
	counts, err := e.Client.Counts(ctx, info.Dir)
	if err != nil {
		return false, err
	}
	return counts[control.KindGitLab] != nil, nil
}

func errNoGitLabSection() error {
	return failf("%s", gitlab.NoSection)
}

// listHint adds the way to look up a result to a wait that ran out. The
// client also returns ErrNoAnswer for a dial timeout before anything was
// sent. The hint says "may", so it stays correct then.
func listHint(err error) error {
	if errors.Is(err, control.ErrNoAnswer) {
		return fmt.Errorf("%w. The change may have been applied. Run stillsuit list to see it", err)
	}
	return err
}

// changeErr prints the warnings of a failed change, then returns the error
// with the list hint for a wait that ran out.
func (e *cmdEnv) changeErr(err error) error {
	var ce *control.Error
	if errors.As(err, &ce) && ce.Code == control.CodeFailed {
		printWarnings(e.Stderr, ce.Warnings)
	}
	return listHint(err)
}

func (e *cmdEnv) runAdd(ctx context.Context, info control.Info, c Command) error {
	kind := c.Kind
	if kind == "" {
		if !e.Interactive {
			return usagef("add needs a kind: %s", strings.Join(kindWords, ", "))
		}
		kinds := registeredKinds()
		ok, err := e.hasGitLabSection(ctx, info)
		if err != nil {
			return err
		}
		if !ok {
			kinds = slices.DeleteFunc(kinds, func(k string) bool { return k == control.KindGitLab })
		}
		// add tfc has no prompt, so it is not in the menu.
		kinds = slices.DeleteFunc(kinds, func(k string) bool { return k == control.KindTFC })
		i, err := e.pick(ctx, "kind", "Add what?", kinds)
		if err != nil {
			return err
		}
		kind = kinds[i]
	}
	if kind == control.KindGitLab && c.Kind != "" {
		ok, err := e.hasGitLabSection(ctx, info)
		if err != nil {
			return err
		}
		if !ok {
			return errNoGitLabSection()
		}
	}
	k := kindCmds[kind]
	payload, err := k.AddArgs(e.kindEnv(ctx, info), c.Values, c.Last)
	if err != nil {
		return err
	}
	res, err := e.changeClient(kind).Add(ctx, info.Dir, kind, payload)
	if err != nil {
		return e.changeErr(err)
	}
	e.done(k, kind, control.OpAdd, res)
	return nil
}

func (e *cmdEnv) runRemove(ctx context.Context, info control.Info, c Command) error {
	kind, values := c.Kind, c.Values
	if kind == control.KindGitLab {
		ok, err := e.hasGitLabSection(ctx, info)
		if err != nil {
			return err
		}
		if !ok {
			return errNoGitLabSection()
		}
	}
	// remove tfc has no menu, RemoveArgs says it needs a team.
	if len(values) == 0 && kind != control.KindTFC {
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
	payload, err := k.RemoveArgs(e.kindEnv(ctx, info), values)
	if err != nil {
		return err
	}
	res, err := e.changeClient(kind).Remove(ctx, info.Dir, kind, payload)
	if err != nil {
		return e.changeErr(err)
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
