package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"

	"stillsuit/internal/app"
	"stillsuit/internal/control"
)

func init() { kindCmds[control.KindDir] = dirCmd{} }

// dirCmd is the command side of the dir kind. It resolves the paths on the
// host, the session runs the other checks. See docs/spec/control.md#directories.
type dirCmd struct{}

// AddArgs asks for one path as a line when none is given. Each path takes
// the mode suffix of --add-dir. A bad mode or a path that is not a dir is a
// bad argument, nothing is sent.
func (dirCmd) AddArgs(e *kindEnv, values []string, _ bool) (any, error) {
	if len(values) == 0 {
		if !e.Interactive() {
			return nil, usagef("add dir needs a path: give the dir as an argument")
		}
		v, err := e.Ask("Dir to add (path, :rw for read-write): ")
		if err != nil {
			return nil, err
		}
		values = []string{v}
	}
	var dirs []app.DirArg
	for _, v := range values {
		given, mode, err := app.ParseDirMode(v)
		if err != nil {
			return nil, usagef("add dir %v", err)
		}
		p, err := app.ResolveDirArg(given, e.cmd.Cwd, e.cmd.Home)
		if err != nil {
			return nil, usagef("%v", err)
		}
		dirs = append(dirs, app.DirArg{Path: p, Mode: mode})
	}
	return app.DirAddArgs{Dirs: dirs}, nil
}

// RemoveArgs resolves the paths like add dir. A path that is gone from the
// host is taken as written. A path takes no mode.
func (dirCmd) RemoveArgs(e *kindEnv, values []string) (any, error) {
	var paths []string
	for _, v := range values {
		if strings.HasSuffix(v, ":"+app.DirRO) || strings.HasSuffix(v, ":"+app.DirRW) {
			return nil, usagef("remove dir %s: remove dir takes no mode, give the path only", v)
		}
		p, err := app.ResolveRemoveDirArg(v, e.cmd.Cwd, e.cmd.Home)
		if err != nil {
			return nil, usagef("%v", err)
		}
		paths = append(paths, p)
	}
	return app.DirRemoveArgs{Paths: paths}, nil
}

// RemoveChoices lists the added dirs with their modes. The project dir is
// not in the menu.
func (dirCmd) RemoveChoices(items json.RawMessage) ([]removeChoice, error) {
	var l []app.DirItem
	if err := json.Unmarshal(items, &l); err != nil {
		return nil, err
	}
	var added []app.DirItem
	var rows [][]string
	for _, d := range l {
		if d.Role == app.DirAdded {
			added = append(added, d)
			rows = append(rows, []string{d.Path, d.Mode})
		}
	}
	labels := columns(rows)
	var out []removeChoice
	for i, d := range added {
		v := d.Abs
		if v == "" {
			v = d.Path
		}
		out = append(out, removeChoice{Label: labels[i], Values: []string{v}})
	}
	return out, nil
}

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

func (dirCmd) Done(w io.Writer, op string, result json.RawMessage) error {
	switch op {
	case control.OpAdd:
		var r app.DirAddResult
		if err := json.Unmarshal(result, &r); err != nil {
			return err
		}
		for _, d := range r.Dirs {
			switch d.Outcome {
			case app.DirOutcomeProject:
				fmt.Fprintf(w, "stillsuit: %s is the project dir, always read-write\n", d.Path)
			case app.DirOutcomeSame:
				fmt.Fprintf(w, "stillsuit: %s (%s) is already in the session\n", d.Path, d.Mode)
			case app.DirOutcomeCovered:
				fmt.Fprintf(w, "stillsuit: %s (%s) is already covered by %s\n", d.Path, d.Mode, d.By)
			case app.DirOutcomeMounted:
				fmt.Fprintf(w, "stillsuit: added %s (%s)\n", d.Path, d.Mode)
			default:
				return fmt.Errorf("unknown outcome %q for %s", d.Outcome, d.Path)
			}
			if d.Hint {
				fmt.Fprintf(w, "stillsuit: claude does not know the dir yet. In claude run: /add-dir %s\n", escapeControl(d.Abs))
			}
		}
	case control.OpRemove:
		var r app.DirRemoveResult
		if err := json.Unmarshal(result, &r); err != nil {
			return err
		}
		for _, d := range r.Dirs {
			if d.Gone {
				fmt.Fprintf(w, "stillsuit: %s was no longer mounted, its line is removed\n", d.Path)
			} else {
				fmt.Fprintf(w, "stillsuit: removed %s\n", d.Path)
			}
			for _, o := range d.Dropped {
				fmt.Fprintf(w, "stillsuit: also removed %s, it was inside %s\n", o, d.Path)
			}
		}
	}
	return nil
}

// escapeControl writes control characters as \xNN and leaves everything
// else as it is, so a normal path stays pasteable.
func escapeControl(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			fmt.Fprintf(&b, `\x%02x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
