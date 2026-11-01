package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"stillsuit/internal/config"
)

// sshGTimeout is how long one ssh -G call may take.
const sshGTimeout = 10 * time.Second

// maxSymlinkHops is how many symlinks a known_hosts path may pass through,
// like the limit of the Linux kernel.
const maxSymlinkHops = 40

// sshGFunc runs ssh with args in dir and returns its output. A call that
// times out returns an error that wraps context.DeadlineExceeded.
type sshGFunc func(ctx context.Context, dir string, args ...string) (stdout, stderr string, err error)

// runSSHG is the real sshGFunc.
var runSSHG = newSSHG("ssh", sshGTimeout)

// newSSHG returns an sshGFunc that runs name with its own timeout. On
// timeout the process is killed. WaitDelay stops the wait for children,
// such as a Match exec command, that still hold the output open.
func newSSHG(name string, timeout time.Duration) sshGFunc {
	return func(ctx context.Context, dir string, args ...string) (string, string, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = dir
		cmd.WaitDelay = time.Second
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err != nil && ctx.Err() != nil {
			err = fmt.Errorf("%w: %v", ctx.Err(), err)
		}
		return stdout.String(), stderr.String(), err
	}
}

// resolveKnownHostsFiles asks ssh -G for the known_hosts files of each
// host. The calls run in parallel in home. The result has one path list
// per host, in host order, user files first, then global files, each in
// the order ssh -G prints them. A host with an error gets nil. A path
// must be absolute and must not lie inside one of the writable dirs, with
// symlinks resolved. See the spec, ssh.md, Known hosts files.
func resolveKnownHostsFiles(ctx context.Context, sshG sshGFunc, lookPath func(string) (string, error), home string, writable []string, hosts []config.SSHHost) ([][]string, []error) {
	paths := make([][]string, len(hosts))
	if len(hosts) == 0 {
		return paths, nil
	}
	if _, err := lookPath("ssh"); err != nil {
		return paths, []error{errors.New("ssh not found in PATH, it is needed to find the known_hosts files of the SSH hosts")}
	}
	errs := make([][]error, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			paths[i], errs[i] = knownHostsFilesOf(ctx, sshG, home, writable, h)
		}()
	}
	wg.Wait()
	var all []error
	for _, e := range errs {
		all = append(all, e...)
	}
	return paths, all
}

// knownHostsFilesOf runs ssh -G for one host and checks its paths. It
// returns nil paths if there is any error.
func knownHostsFilesOf(ctx context.Context, sshG sshGFunc, home string, writable []string, h config.SSHHost) ([]string, []error) {
	port := h.Port
	if port == 0 {
		port = 22
	}
	stdout, stderr, err := sshG(ctx, home, "-G", "-l", h.User, "-p", strconv.Itoa(port), "--", h.Host)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, []error{fmt.Errorf("ssh host %s: ssh -G did not finish within %s", h, sshGTimeout)}
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil, []error{fmt.Errorf("ssh host %s: ssh -G exited, but a child process, such as a Match exec command, kept its output open", h)}
	}
	if err != nil {
		return nil, []error{fmt.Errorf("ssh host %s: ssh -G failed: %s", h, lastLine(stderr, err))}
	}
	values := sshGValues(stdout, "userknownhostsfile", "globalknownhostsfile")
	user, userOK := values["userknownhostsfile"]
	global, globalOK := values["globalknownhostsfile"]
	switch {
	case !userOK && !globalOK:
		return nil, []error{fmt.Errorf("ssh host %s: ssh -G printed no userknownhostsfile and no globalknownhostsfile", h)}
	case !userOK:
		return nil, []error{fmt.Errorf("ssh host %s: ssh -G printed no userknownhostsfile", h)}
	case !globalOK:
		return nil, []error{fmt.Errorf("ssh host %s: ssh -G printed no globalknownhostsfile", h)}
	}
	if user == "none" && global == "none" {
		return nil, []error{fmt.Errorf("ssh host %s: no known_hosts file is set, UserKnownHostsFile and GlobalKnownHostsFile are none", h)}
	}
	var files []string
	if user != "none" {
		files = append(files, strings.Fields(user)...)
	}
	if global != "none" {
		for _, p := range strings.Fields(global) {
			if rest, ok := strings.CutPrefix(p, "~/"); ok {
				p = filepath.Join(home, rest)
			}
			files = append(files, p)
		}
	}
	var errs []error
	for _, p := range files {
		if !filepath.IsAbs(p) {
			errs = append(errs, fmt.Errorf("ssh host %s: known_hosts path %s is not absolute", h, p))
			continue
		}
		dir, err := writableDirOf(p, writable)
		if err != nil {
			errs = append(errs, fmt.Errorf("ssh host %s: known_hosts path %s: %v", h, p, err))
			continue
		}
		if dir != "" {
			errs = append(errs, fmt.Errorf("ssh host %s: known_hosts path %s lies inside %s, which the container can write", h, p, dir))
		}
	}
	if errs != nil {
		return nil, errs
	}
	return files, nil
}

// sshGValues returns the values of keys in the output of ssh -G. Keys
// are matched in lowercase and the first line of each key counts, even
// without a value. A key whose first line has no value counts as missing.
func sshGValues(out string, keys ...string) map[string]string {
	want := make(map[string]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	values := make(map[string]string, len(keys))
	for _, line := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), " ")
		k = strings.ToLower(k)
		v = strings.TrimSpace(v)
		if !want[k] {
			continue
		}
		if _, seen := values[k]; !seen {
			values[k] = v
		}
	}
	for k, v := range values {
		if v == "" {
			delete(values, k)
		}
	}
	return values
}

// writableDirOf returns the dir of writable that holds p or is p, or ""
// if there is none. Each place on the way to the file is checked, see
// symlinkHops. The writable dirs are compared with symlinks resolved. An
// error while following the symlinks is returned.
func writableDirOf(p string, writable []string) (string, error) {
	hops, err := symlinkHops(p)
	if err != nil {
		return "", err
	}
	for _, w := range writable {
		rw := resolveLoose(w)
		for _, hop := range hops {
			if same, inside := relate(hop, rw); same || inside {
				return w, nil
			}
		}
	}
	return "", nil
}

// symlinkHops walks the absolute path p one part at a time, the way the
// kernel does, and returns every place it passes: each dir, each symlink
// and the path it ends at. Each has the dirs above it resolved. A ".."
// goes up from the place reached so far, after any symlink before it. A
// symlink is followed even if its target does not exist, so a dangling
// link into a writable dir is caught. A relative target is taken from
// the dir of the link. A part that does not exist is passed like a dir
// and the walk goes on, so the parts after it are checked too. More than
// maxSymlinkHops symlinks, such as a loop, is an error, and so is a part
// that cannot be read.
func symlinkHops(p string) ([]string, error) {
	var hops []string
	todo := strings.Split(p, string(filepath.Separator))
	cur := string(filepath.Separator)
	links := 0
	for len(todo) > 0 {
		part := todo[0]
		todo = todo[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, part)
		hops = append(hops, next)
		fi, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			cur = next
			continue
		}
		if err != nil {
			return nil, err
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			cur = next
			continue
		}
		links++
		if links > maxSymlinkHops {
			return nil, fmt.Errorf("more than %d symlinks, it may be a loop", maxSymlinkHops)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return nil, err
		}
		if filepath.IsAbs(target) {
			cur = string(filepath.Separator)
		}
		todo = append(strings.Split(target, string(filepath.Separator)), todo...)
	}
	return append(hops, cur), nil
}
