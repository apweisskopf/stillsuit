package app

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"stillsuit/internal/session"
)

// The modes of an added dir.
const (
	// DirRO is the default mode of an added dir.
	DirRO = "ro"
	// DirRW is the mode of the project dir and of PATH:rw.
	DirRW = "rw"
)

// ParseDirMode splits the value of --add-dir, or the dir of the add dir
// command, into path and mode. The mode is the text after the last ':'.
// Only "ro" and "rw" count. Without a ':' the mode is DirRO. The path is
// not checked. A ':' left in it is refused later with the other refused
// dirs. The errors are bad arguments (exit code 2). It is pure.
func ParseDirMode(value string) (path, mode string, err error) {
	path, mode = value, DirRO
	if i := strings.LastIndex(value, ":"); i >= 0 {
		path, mode = value[:i], value[i+1:]
		if mode != DirRO && mode != DirRW {
			return "", "", fmt.Errorf("%s: bad mode %q, the modes are ro and rw", value, mode)
		}
	}
	if path == "" {
		return "", "", fmt.Errorf("%s: the path is empty", value)
	}
	return path, mode, nil
}

// parseAddDirs parses the --add-dir values with ParseDirMode. The dirs
// have Value, Given and Mode set, and no Path yet.
func parseAddDirs(values []string) ([]AddedDir, error) {
	var out []AddedDir
	for _, v := range values {
		p, m, err := ParseDirMode(v)
		if err != nil {
			return nil, fmt.Errorf("--add-dir %w", err)
		}
		out = append(out, AddedDir{Value: v, Given: p, Mode: m})
	}
	return out, nil
}

// addDirPaths returns the paths of parsed dirs as given, without the mode.
func addDirPaths(dirs []AddedDir) []string {
	var out []string
	for _, d := range dirs {
		out = append(out, d.Given)
	}
	return out
}

// AddedDir is one dir from --add-dir after resolution and the overlap rules.
type AddedDir struct {
	// Value is the whole value as the developer wrote it, with the mode.
	Value string
	// Given is the path part of Value. Messages use it.
	Given string
	// Mode is DirRO or DirRW.
	Mode string
	// Path is the absolute path with symlinks resolved. It is the mount
	// source and target, and the value of claude's --add-dir.
	Path string
	// Mount says whether the dir gets its own mount. It is false when the
	// dir is the project dir or has the mode of the nearest dir around it
	// and is visible through that mount.
	Mount bool
	// ClaudeArg says whether claude gets --add-dir=Path for it. It is false
	// only for the project dir itself.
	ClaudeArg bool
}

// resolveAddDirs resolves the parsed --add-dir values, see parseAddDirs,
// checks each one against the refused dirs and applies the overlap rules. A
// relative path is relative to project, the current dir. mise are the mise
// global dirs, see miseglobal.Files.Refused. All errors are bad arguments
// (exit code 2).
func resolveAddDirs(given []AddedDir, project, home, configDir string, mise []string) ([]AddedDir, error) {
	if len(given) == 0 {
		return nil, nil
	}
	// Relative paths are joined to the resolved current dir, so ".." works
	// as it does in the shell when the current dir is reached by a symlink.
	proj, err := resolveProject(project)
	if err != nil {
		return nil, err
	}
	dirs := make([]AddedDir, 0, len(given))
	for _, g := range given {
		p, err := resolveAddDir(g.Given, proj, home)
		if err != nil {
			return nil, err
		}
		if reason := refusedReason(p, home, configDir, mise); reason != "" {
			return nil, fmt.Errorf("refusing --add-dir %s (resolved %s), %s", g.Given, p, reason)
		}
		g.Path = p
		dirs = append(dirs, g)
	}
	return planAddedDirs(proj, dirs)
}

// resolveAddDir expands ~, makes the path absolute against cwd, resolves
// symlinks, spells it as on disk (see onDiskName) and checks that the
// result is a dir.
func resolveAddDir(given, cwd, home string) (string, error) {
	return resolveDirAs("--add-dir", given, cwd, home)
}

// expandDir expands ~ and makes the path absolute against cwd. label names
// the argument in messages.
func expandDir(label, given, cwd, home string) (string, error) {
	p := given
	switch {
	case p == "~":
		p = home
	case strings.HasPrefix(p, "~/"):
		p = filepath.Join(home, p[2:])
	case strings.HasPrefix(p, "~"):
		return "", fmt.Errorf("%s %s: only ~ and ~/ are expanded, ~user is not supported", label, given)
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	return p, nil
}

// resolveDirAs is resolveAddDir with the argument named label in messages.
func resolveDirAs(label, given, cwd, home string) (string, error) {
	p, err := expandDir(label, given, cwd, home)
	if err != nil {
		return "", err
	}
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("%s %s: no such dir", label, given)
		}
		return "", fmt.Errorf("%s %s: %w", label, given, err)
	}
	r = onDiskName(r)
	fi, err := os.Stat(r)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", label, given, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s %s: not a dir", label, given)
	}
	return r, nil
}

// dirBase resolves the current dir, but only for a relative path. An
// absolute path or one starting with ~ does not need it, so it works in a
// current dir that is gone.
func dirBase(given, cwd string) (string, error) {
	if filepath.IsAbs(given) || strings.HasPrefix(given, "~") {
		return "", nil
	}
	proj, err := resolveProject(cwd)
	if err != nil {
		return "", fmt.Errorf("current dir: %w", err)
	}
	return proj, nil
}

// ResolveDirArg resolves a path of the add dir command with the rules of
// --add-dir. A relative path is relative to cwd, the current dir of the
// command. The errors are bad arguments (exit code 2).
func ResolveDirArg(given, cwd, home string) (string, error) {
	proj, err := dirBase(given, cwd)
	if err != nil {
		return "", err
	}
	return resolveDirAs("add dir", given, proj, home)
}

// ResolveRemoveDirArg resolves a path of the remove dir command like
// ResolveDirArg. A path that no longer exists on the host is taken as
// written, with ~ expanded and made absolute.
func ResolveRemoveDirArg(given, cwd, home string) (string, error) {
	proj, err := dirBase(given, cwd)
	if err != nil {
		return "", err
	}
	p, err := expandDir("remove dir", given, proj, home)
	if err != nil {
		return "", err
	}
	if _, err := filepath.EvalSymlinks(p); err != nil && os.IsNotExist(err) {
		return filepath.Clean(p), nil
	}
	return resolveDirAs("remove dir", given, proj, home)
}

// planAddedDirs applies the overlap rules to resolved dirs. project and
// every Path must be resolved. Paths are compared with relate, so it reads
// the filesystem only for paths that differ as strings. The project dir
// counts as a rw dir. A dir gets its own mount when its mode differs from
// the mode of the nearest dir that contains it, or when no dir contains it.
// The result keeps the given order and holds each dir once, the first time
// it was given:
//   - equal to the project dir, in any mode: no mount, no claude arg
//   - given twice with the same mode: once
//   - given twice with different modes: an error
//   - anything else: claude arg, and a mount unless the mode is the one of
//     the nearest dir around it
func planAddedDirs(project string, dirs []AddedDir) ([]AddedDir, error) {
	var out []AddedDir
	for _, d := range dirs {
		d.Mount, d.ClaudeArg = false, false
		if same, _ := relate(d.Path, project); same {
			// Any number of these count once, whatever their modes.
			if !hasProjectDir(out) {
				out = append(out, d)
			}
			continue
		}
		dup := false
		for _, e := range out {
			if same, _ := relate(d.Path, e.Path); same && e.ClaudeArg {
				if e.Mode != d.Mode {
					return nil, fmt.Errorf("--add-dir %s and --add-dir %s are the same dir with different modes", e.Value, d.Value)
				}
				dup = true
				break
			}
		}
		if !dup {
			d.ClaudeArg = true
			out = append(out, d)
		}
	}
	for i := range out {
		if !out[i].ClaudeArg {
			continue
		}
		mode, found := nearestMode(out[i].Path, project, out)
		out[i].Mount = !found || mode != out[i].Mode
	}
	return out, nil
}

// hasProjectDir reports whether dirs holds the entry for the project dir.
func hasProjectDir(dirs []AddedDir) bool {
	for _, d := range dirs {
		if !d.ClaudeArg {
			return true
		}
	}
	return false
}

// nearestMode returns the mode of the nearest dir that strictly contains p,
// the project dir (rw) or one of dirs. found is false if none does. An
// empty project is left out.
func nearestMode(p, project string, dirs []AddedDir) (mode string, found bool) {
	best := ""
	if project != "" {
		if _, inside := relate(p, project); inside {
			mode, found, best = DirRW, true, project
		}
	}
	for _, o := range dirs {
		if !o.ClaudeArg {
			continue
		}
		if _, inside := relate(p, o.Path); inside && (!found || len(o.Path) > len(best)) {
			mode, found, best = o.Mode, true, o.Path
		}
	}
	return mode, found
}

// projectNeedsMount reports whether the project dir gets its own mount. It
// does not if the nearest dir that contains it is a rw added dir. With no
// dir around it, or a ro one, it does.
func projectNeedsMount(project string, dirs []AddedDir) bool {
	mode, found := nearestMode(project, "", dirs)
	return !found || mode != DirRW
}

// dirMounts returns the mounts of the project dir and the added dirs that
// get their own mount, each at its host path and ro for a ro dir. The
// order is stable by depth, parents before children. At the same depth the
// project dir comes first, then the added dirs in the given order. It is
// pure.
func dirMounts(project string, dirs []AddedDir) []session.Mount {
	var out []session.Mount
	if projectNeedsMount(project, dirs) {
		out = append(out, session.Mount{Host: project, Container: project})
	}
	for _, d := range dirs {
		if d.Mount {
			out = append(out, session.Mount{Host: d.Path, Container: d.Path, ReadOnly: d.Mode == DirRO})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.Count(out[i].Container, "/") < strings.Count(out[j].Container, "/")
	})
	return out
}

// addDirClaudeArgs returns one --add-dir=Path arg for each dir that has
// ClaudeArg set, in the given order. The = form keeps claude from reading
// the next arg as another dir. It is pure.
func addDirClaudeArgs(dirs []AddedDir) []string {
	var out []string
	for _, d := range dirs {
		if d.ClaudeArg {
			out = append(out, "--add-dir="+d.Path)
		}
	}
	return out
}
