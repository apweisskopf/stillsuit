package app

import (
	"fmt"
	"path/filepath"
	"strings"

	"stillsuit/internal/session"
)

// checkProjectDir refuses a project dir that would expose host secrets.
// The project is mounted read-write, so it must not be:
//   - /, the home dir or a parent of the home dir
//   - ~/.config itself
//   - equal to, a parent of or inside one of the dirs that hold secrets
//     or stillsuit state
//
// All paths are compared with symlinks resolved.
func checkProjectDir(project, home, configDir string) error {
	abs, err := filepath.Abs(project)
	if err != nil {
		return err
	}
	proj, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return fmt.Errorf("resolve project path: %w", err)
	}
	home = resolveLoose(home)
	if proj == string(filepath.Separator) || proj == home || isInside(home, proj) {
		return fmt.Errorf("refusing to run in %s, it contains the home dir %s", proj, home)
	}
	if proj == resolveLoose(filepath.Join(home, ".config")) {
		return fmt.Errorf("refusing to run in %s, it holds the stillsuit config", proj)
	}
	guarded := []string{
		configDir,
		filepath.Join(home, ".config", "stillsuit"),
		session.StateDir(home),
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".config", "gh"),
		filepath.Join(home, ".claude"),
	}
	for _, g := range guarded {
		if g == "" {
			continue
		}
		g = resolveLoose(g)
		if proj == g || isInside(g, proj) || isInside(proj, g) {
			return fmt.Errorf("refusing to run in %s, it overlaps %s", proj, g)
		}
	}
	return nil
}

// isInside reports whether p is strictly inside dir.
func isInside(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolveLoose resolves symlinks in the longest existing part of p. The
// rest is appended unchanged, so a dir that does not exist yet still gets
// a comparable path.
func resolveLoose(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for cur := p; ; cur = filepath.Dir(cur) {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		if filepath.Dir(cur) == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
	}
}
