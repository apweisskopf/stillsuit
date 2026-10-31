package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// AddedDir is one dir from --add-dir after resolution and the overlap rules.
type AddedDir struct {
	// Given is the path as the developer wrote it. Messages use it.
	Given string
	// Path is the absolute path with symlinks resolved. It is the mount
	// source and target, and the value of claude's --add-dir.
	Path string
	// Mount says whether the dir gets its own mount. It is false when the
	// dir is the project dir or is visible through the project mount or
	// the mount of another added dir.
	Mount bool
	// ClaudeArg says whether claude gets --add-dir=Path for it. It is false
	// only for the project dir itself.
	ClaudeArg bool
}

// resolveAddDirs resolves the --add-dir values, checks each one against the
// refused dirs and applies the overlap rules. A relative path is relative to
// project, the current dir. All errors are bad arguments (exit code 2).
func resolveAddDirs(given []string, project, home, configDir string) ([]AddedDir, error) {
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
		p, err := resolveAddDir(g, proj, home)
		if err != nil {
			return nil, err
		}
		if reason := refusedReason(p, home, configDir); reason != "" {
			return nil, fmt.Errorf("refusing --add-dir %s (resolved %s), %s", g, p, reason)
		}
		dirs = append(dirs, AddedDir{Given: g, Path: p})
	}
	return planAddedDirs(proj, dirs), nil
}

// resolveAddDir expands ~, makes the path absolute against cwd, resolves
// symlinks, spells it as on disk (see onDiskName) and checks that the
// result is a dir.
func resolveAddDir(given, cwd, home string) (string, error) {
	p := given
	switch {
	case p == "~":
		p = home
	case strings.HasPrefix(p, "~/"):
		p = filepath.Join(home, p[2:])
	case strings.HasPrefix(p, "~"):
		return "", fmt.Errorf("--add-dir %s: only ~ and ~/ are expanded, ~user is not supported", given)
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("--add-dir %s: no such dir", given)
		}
		return "", fmt.Errorf("--add-dir %s: %w", given, err)
	}
	r = onDiskName(r)
	fi, err := os.Stat(r)
	if err != nil {
		return "", fmt.Errorf("--add-dir %s: %w", given, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("--add-dir %s: not a dir", given)
	}
	return r, nil
}

// planAddedDirs applies the overlap rules to resolved dirs. project and
// every Path must be resolved. Paths are compared with relate, so it reads
// the filesystem only for paths that differ as strings. The result keeps
// the given order and holds each dir once, the first time it was given:
//   - equal to the project dir: no mount, no claude arg
//   - inside the project dir or inside another added dir: no mount, claude arg
//   - anything else, also a dir that contains the project dir: mount and
//     claude arg. The project dir then has no mount, see container.Mounts
func planAddedDirs(project string, dirs []AddedDir) []AddedDir {
	var out []AddedDir
	for i, d := range dirs {
		if seenBefore(d.Path, dirs[:i]) {
			continue
		}
		d.Mount, d.ClaudeArg = false, false
		same, inProject := relate(d.Path, project)
		if same {
			out = append(out, d)
			continue
		}
		d.ClaudeArg = true
		d.Mount = !inProject
		for _, o := range dirs {
			if _, inside := relate(d.Path, o.Path); inside {
				d.Mount = false
				break
			}
		}
		out = append(out, d)
	}
	return out
}

// addDirMounts returns the paths of the added dirs that get their own mount,
// in the given order. It is pure.
func addDirMounts(dirs []AddedDir) []string {
	var out []string
	for _, d := range dirs {
		if d.Mount {
			out = append(out, d.Path)
		}
	}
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

// seenBefore reports whether p is the same dir as one in earlier.
func seenBefore(p string, earlier []AddedDir) bool {
	for _, e := range earlier {
		if same, _ := relate(p, e.Path); same {
			return true
		}
	}
	return false
}
