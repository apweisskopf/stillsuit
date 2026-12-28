package app

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"stillsuit/internal/session"
)

// checkProjectDir refuses a project dir that would expose host secrets.
// The project is mounted read-write, so it must not be:
//   - /, the home dir or a parent of the home dir
//   - ~/.config itself
//   - equal to, a parent of or inside one of the dirs that hold secrets
//     or stillsuit state
//   - equal to, a parent of or inside a system dir, see systemDirs
//   - equal to, a parent of or inside a mise global dir, see
//     miseglobal.Files.Refused
//
// All paths are compared with symlinks resolved.
func checkProjectDir(project, home, configDir string, mise []string) error {
	proj, err := resolveProject(project)
	if err != nil {
		return err
	}
	if reason := refusedReason(proj, home, configDir, mise); reason != "" {
		return fmt.Errorf("refusing to run in %s, %s", proj, reason)
	}
	return nil
}

// resolveProject makes the project path absolute, resolves symlinks and
// spells it as on disk, see onDiskName.
func resolveProject(project string) (string, error) {
	abs, err := filepath.Abs(project)
	if err != nil {
		return "", err
	}
	proj, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve project path: %w", err)
	}
	return onDiskName(proj), nil
}

// refusedReason says why dir must not be mounted, or returns "" if it may.
// dir must have its symlinks resolved. The rules are the ones of
// checkProjectDir and apply to added dirs too. Paths are compared by
// filesystem identity, see relate, so a path in another case or another
// Unicode form on a case-insensitive filesystem is caught too. mise are
// the mise global dirs, see miseglobal.Files.Refused.
func refusedReason(dir, home, configDir string, mise []string) string {
	home = resolveLoose(home)
	if same, _ := relate(dir, string(filepath.Separator)); same {
		return fmt.Sprintf("it contains the home dir %s", home)
	}
	if same, inside := relate(home, dir); same || inside {
		return fmt.Sprintf("it contains the home dir %s", home)
	}
	if same, _ := relate(dir, resolveLoose(filepath.Join(home, ".config"))); same {
		return "it holds the stillsuit config"
	}
	guarded := []string{
		configDir,
		filepath.Join(home, ".config", "stillsuit"),
		session.StateDir(home),
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".terraform.d"),
		filepath.Join(home, ".config", "gh"),
		filepath.Join(home, ".config", "glab-cli"),
		filepath.Join(home, ".claude"),
		filepath.Join(home, ".gnupg"),
		filepath.Join(home, ".kube"),
		filepath.Join(home, ".docker"),
		filepath.Join(home, "Library"),
	}
	for _, g := range guarded {
		if g == "" {
			continue
		}
		g = resolveLoose(g)
		if same, inside := relate(dir, g); same || inside {
			return fmt.Sprintf("it overlaps %s", g)
		}
		if _, inside := relate(g, dir); inside {
			return fmt.Sprintf("it overlaps %s", g)
		}
	}
	for _, m := range mise {
		m = resolveLoose(m)
		if same, inside := relate(dir, m); same || inside {
			return fmt.Sprintf("it overlaps %s, a host mise dir or the target dir of a symlinked mise file", m)
		}
		if _, inside := relate(m, dir); inside {
			return fmt.Sprintf("it overlaps %s, a host mise dir or the target dir of a symlinked mise file", m)
		}
	}
	for _, s := range systemDirs {
		if systemDirOverlaps(dir, s) {
			return fmt.Sprintf("it overlaps the system dir %s", s)
		}
	}
	return ""
}

// storageReason says why dir must not be mounted because of a podman
// storage dir, or returns "" if it may. dir must have its symlinks
// resolved. The storage dirs, graphroot and the volume path, hold the mise
// volumes of all projects. A dir that is, contains or lies inside one
// gives write access past the overlay. No storage dirs match nothing, as
// on macOS, see storageDirsOn.
func storageReason(dir string, storage []string) string {
	for _, d := range storage {
		s := resolveLoose(d)
		if same, inside := relate(dir, s); same || inside {
			return fmt.Sprintf("it overlaps the podman storage dir %s", s)
		}
		if _, inside := relate(s, dir); inside {
			return fmt.Sprintf("it overlaps the podman storage dir %s", s)
		}
	}
	return ""
}

// refusedDirError is a refused dir that only the preflight finds, as it
// needs podman. It is a bad argument like the other refused dirs, so its
// exit code is 2.
type refusedDirError struct{ msg string }

func (e *refusedDirError) Error() string { return e.msg }

// ExitCode is the exit code of stillsuit for this error.
func (e *refusedDirError) ExitCode() int { return 2 }

// checkStorageDir refuses the project dir or an added dir that overlaps
// a podman storage dir. project must be resolved. added are the
// --add-dir paths as given, without the mode, resolved here again against
// project with the rules of --add-dir. The messages are the ones of
// checkProjectDir and resolveAddDirs.
func checkStorageDir(project string, added []string, home string, storage []string) error {
	if len(storage) == 0 {
		return nil
	}
	if reason := storageReason(project, storage); reason != "" {
		return &refusedDirError{fmt.Sprintf("refusing to run in %s, %s", project, reason)}
	}
	for _, g := range added {
		p, err := resolveAddDir(g, project, home)
		if err != nil {
			return &refusedDirError{err.Error()}
		}
		if reason := storageReason(p, storage); reason != "" {
			return &refusedDirError{fmt.Sprintf("refusing --add-dir %s (resolved %s), %s", g, p, reason)}
		}
	}
	return nil
}

// systemDirs are the host dirs that must not be mounted, nor a dir inside
// or around them. They hold host sockets, such as ssh-agent, gpg-agent and
// the podman API socket, or they hide parts of the image. A var so tests
// can use temp dirs instead.
var systemDirs = defaultSystemDirs(runtime.GOOS)

// defaultSystemDirs returns the system dirs for goos.
func defaultSystemDirs(goos string) []string {
	dirs := []string{
		"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32",
		"/proc", "/sys", "/dev", "/run", "/var/run", "/tmp",
	}
	if goos == "darwin" {
		dirs = append(dirs, "/private", "/System")
	}
	return dirs
}

// systemDirOverlaps reports whether dir equals, is inside or contains the
// system dir s. s is checked as written and with symlinks resolved. On
// Linux /var/run is often a symlink to /run, and /var still holds the
// name. A system dir that does not exist matches nothing. Any other error
// keeps the check on s as written.
func systemDirOverlaps(dir, s string) bool {
	r, err := filepath.EvalSymlinks(s)
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		r = filepath.Clean(s)
	}
	for _, p := range []string{filepath.Clean(s), r} {
		if same, inside := relate(dir, p); same || inside {
			return true
		}
		if _, inside := relate(p, dir); inside {
			return true
		}
	}
	return false
}

// relate reports whether p and dir are the same dir, or whether p is
// strictly inside dir. Both must have their symlinks resolved, as far as
// they exist.
//
// Equal strings, or p below dir as strings, are a match without looking at
// the filesystem. Otherwise relateByStat decides. Strings alone are not
// enough: on a case-insensitive filesystem ~/.SSH is ~/.ssh, and
// EvalSymlinks keeps the case as typed.
func relate(p, dir string) (same, inside bool) {
	p, dir = filepath.Clean(p), filepath.Clean(dir)
	if p == dir {
		return true, false
	}
	if isInside(p, dir) {
		return false, true
	}
	return relateByStat(p, dir)
}

// relateByStat walks p and its parents and compares each with dir by
// device and inode. A path that does not exist matches nothing. p must
// have its symlinks resolved, so each parent in the string is the real
// parent on disk.
func relateByStat(p, dir string) (same, inside bool) {
	di, err := os.Stat(dir)
	if err != nil {
		return false, false
	}
	for cur := p; ; cur = filepath.Dir(cur) {
		if fi, err := os.Stat(cur); err == nil && os.SameFile(fi, di) {
			return cur == p, cur != p
		}
		if filepath.Dir(cur) == cur {
			return false, false
		}
	}
}

// isInside reports whether p is strictly inside dir, compared as strings.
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

// onDiskName spells p, an absolute path with symlinks resolved, with the
// names its parent dirs list. On a case-insensitive filesystem
// EvalSymlinks keeps the case as typed, so ~/projects may be ~/Projects on
// disk. The mounts, the workdir and claude's --add-dir all use the result,
// so they agree with each other and with what the container sees. A part
// whose parent cannot be listed or does not match keeps its name as given.
// On macOS one fcntl call gives the result, see onDiskPath. The listing is
// the fallback.
func onDiskName(p string) string {
	if r, ok := onDiskPath(filepath.Clean(p)); ok {
		return r
	}
	return onDiskNameWith(p, listNames, sameEntry, entryExists)
}

// onDiskNameWith is onDiskName with the dir listing, the identity check
// and the existence check passed in. A part is kept without a listing if
// its case swapped name does not exist, so the dir is case-sensitive. Else
// it keeps the name if the parent lists it exactly. Otherwise it takes the
// listed name that same reports as the same file.
func onDiskNameWith(p string, list func(dir string) ([]string, error), same func(a, b string) bool, exists func(p string) bool) string {
	p = filepath.Clean(p)
	root := filepath.VolumeName(p) + string(filepath.Separator)
	rest := strings.TrimPrefix(p, root)
	if rest == "" || rest == p {
		return p
	}
	parts := strings.Split(rest, string(filepath.Separator))
	cur := root
	for _, part := range parts {
		name := part
		if swapped := swapCase(part); swapped != part && exists(filepath.Join(cur, swapped)) {
			if names, err := list(cur); err == nil {
				if n, ok := matchName(cur, part, names, same); ok {
					name = n
				}
			}
		}
		cur = filepath.Join(cur, name)
	}
	return cur
}

// swapCase returns s with upper and lower case letters swapped.
func swapCase(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsUpper(r) {
			return unicode.ToLower(r)
		}
		return unicode.ToUpper(r)
	}, s)
}

// matchName returns part if names holds it. Otherwise it returns the first
// name that same reports as the same file as part, both in dir. Names
// equal to part up to case are tried first.
func matchName(dir, part string, names []string, same func(a, b string) bool) (string, bool) {
	for _, n := range names {
		if n == part {
			return n, true
		}
	}
	given := filepath.Join(dir, part)
	for _, folded := range []bool{true, false} {
		for _, n := range names {
			if strings.EqualFold(n, part) == folded && same(given, filepath.Join(dir, n)) {
				return n, true
			}
		}
	}
	return "", false
}

// entryExists reports whether p exists. A symlink at the end is not
// followed.
func entryExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// listNames returns the names in dir.
func listNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}

// sameEntry reports whether a and b are the same file. A symlink at the
// end is not followed.
func sameEntry(a, b string) bool {
	ai, err := os.Lstat(a)
	if err != nil {
		return false
	}
	bi, err := os.Lstat(b)
	return err == nil && os.SameFile(ai, bi)
}
