package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// mountinfoFile lists the mounts of the stillsuit process on Linux.
const mountinfoFile = "/proc/self/mountinfo"

// mountBelow returns the first mount point strictly below dir, in sorted
// order, or "" if there is none. A mount exactly at dir does not count, it
// is the dir itself. dir and the mounts are absolute and resolved. It is
// pure.
func mountBelow(dir string, mounts []string) string {
	var below []string
	for _, m := range mounts {
		if isInside(filepath.Clean(m), dir) {
			below = append(below, filepath.Clean(m))
		}
	}
	if len(below) == 0 {
		return ""
	}
	sort.Strings(below)
	return below[0]
}

// readMountinfo returns the mount points of a mountinfo file.
func readMountinfo(file string) ([]string, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("stillsuit cannot read the host mounts: %w", err)
	}
	defer f.Close()
	m, err := parseMountinfo(f)
	if err != nil {
		return nil, fmt.Errorf("stillsuit cannot read the host mounts from %s: %w", file, err)
	}
	return m, nil
}

// parseMountinfo returns the mount points of a mountinfo table, the fifth
// field of each line, with the octal escapes decoded. It fails on a line it
// does not expect.
func parseMountinfo(r io.Reader) ([]string, error) {
	var out []string
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64*1024), 1024*1024)
	for n := 1; s.Scan(); n++ {
		line := s.Text()
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 5 {
			return nil, fmt.Errorf("line %d has %d fields", n, len(f))
		}
		p, err := unescapeMountinfo(f[4])
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("line %d: mount point %q is not absolute", n, p)
		}
		out = append(out, p)
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// unescapeMountinfo decodes the octal escapes of the kernel, such as \040
// for a space.
func unescapeMountinfo(s string) (string, error) {
	if !strings.Contains(s, `\`) {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		if i+4 > len(s) {
			return "", fmt.Errorf("bad escape in %q", s)
		}
		v, err := strconv.ParseUint(s[i+1:i+4], 8, 8)
		if err != nil {
			return "", fmt.Errorf("bad escape in %q", s)
		}
		b.WriteByte(byte(v))
		i += 3
	}
	return b.String(), nil
}

// checkROSubmounts refuses a ro added dir with a mount strictly below it.
// On Linux the mounts are the host mounts, on macOS all mounts in the
// podman machine, read only when there is a ro dir. A rw dir and the
// project dir are not checked. It returns one error per problem.
func checkROSubmounts(ctx context.Context, e env, added []AddedDir) []error {
	var ro []AddedDir
	for _, d := range added {
		// A dir without its own mount is the project dir or lies inside an
		// added dir of the same mode, which is checked itself.
		if d.Mode == DirRO && d.Mount {
			ro = append(ro, d)
		}
	}
	if len(ro) == 0 {
		return nil
	}
	var mounts []string
	var what string
	var err error
	switch {
	case e.mounts != nil:
		what = "a host mount"
		mounts, err = e.mounts()
	case e.machineMounts != nil:
		what = "a share of the podman machine"
		mounts, err = e.machineMounts(ctx)
	default:
		err = errors.New("stillsuit cannot check the mounts below a read-only --add-dir on this host, use :rw")
	}
	if err != nil {
		return []error{err}
	}
	var errs []error
	for _, d := range ro {
		if m := mountBelow(d.Path, mounts); m != "" {
			errs = append(errs, fmt.Errorf("refusing read-only --add-dir %s (resolved %s), it has %s below it at %s. A read-only dir cannot have %s below it, podman would leave it writable. Use %s:rw or a dir with no mount below it",
				d.Given, d.Path, what, m, what, d.Given))
		}
	}
	return errs
}
