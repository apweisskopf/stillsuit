package app

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"stillsuit/internal/session"
)

// checkNFS checks the nested mounts on NFS, see docs/spec/container.md.
// mounts are in podman order, so a parent mount comes before the mounts
// nested in it. For each nested mount, every dir from the source of the
// outer mount down to the dir that holds the target must allow go+x, if it
// is on NFS. isNFS tells whether a dir is on NFS. A dir that does not
// exist is not checked. The error names the failing dirs and the chmod
// command that fixes them.
func checkNFS(mounts []session.Mount, isNFS func(string) (bool, error)) error {
	var failed []string
	seen := map[string]bool{}
	for i, m := range mounts {
		outer, ok := outerMount(m.Container, mounts[:i])
		if !ok {
			continue
		}
		rel, err := filepath.Rel(outer.Container, m.Container)
		if err != nil {
			return err
		}
		for _, d := range pathDirs(outer.Host, filepath.Dir(rel)) {
			if seen[d] {
				continue
			}
			seen[d] = true
			fi, err := os.Stat(d)
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				return err
			}
			onNFS, err := isNFS(d)
			if err != nil {
				return err
			}
			if onNFS && fi.Mode().Perm()&0o011 != 0o011 {
				failed = append(failed, d)
			}
		}
	}
	if len(failed) == 0 {
		return nil
	}
	quoted := make([]string, len(failed))
	for i, d := range failed {
		quoted[i] = shellQuote(d)
	}
	return fmt.Errorf("these dirs are on NFS and need go+x, so the container can mount into them:\n  %s\nfix it with:\n  chmod go+x %s",
		strings.Join(failed, "\n  "), strings.Join(quoted, " "))
}

// outerMount returns the innermost mount in earlier whose target strictly
// contains target.
func outerMount(target string, earlier []session.Mount) (session.Mount, bool) {
	var out session.Mount
	found := false
	for _, o := range earlier {
		if isInside(target, o.Container) && (!found || len(o.Container) > len(out.Container)) {
			out, found = o, true
		}
	}
	return out, found
}

// pathDirs returns root and each dir below it on the way to root/rel, in
// that order. rel "." gives root alone.
func pathDirs(root, rel string) []string {
	out := []string{root}
	if rel == "." {
		return out
	}
	d := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		d = filepath.Join(d, part)
		out = append(out, d)
	}
	return out
}

// shellSafe matches words that need no quoting in a POSIX shell.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellQuote quotes s for a POSIX shell if it needs it.
func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
