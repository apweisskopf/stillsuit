//go:build unix

package dirmount

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path"
	"strings"
	"time"
)

// ErrNotBuiltIn is returned by a Machine without a helper. This is a macOS
// build made without the mise task build-helper.
var ErrNotBuiltIn = errors.New("the dir mount helper is not built in")

// ErrCopy is returned when the helper copy in the podman machine is still
// missing or wrong after it was written.
var ErrCopy = errors.New("the dir mount helper copy in the podman machine failed its check")

// ErrCopyTimeout is returned when the copy of the helper into the podman
// machine runs out of its own time.
var ErrCopyTimeout = errors.New("the copy of the dir mount helper into the podman machine ran out of time")

// ErrShared is returned when a share of the podman machine covers the dir of
// the helper copy. The container could then change the copy.
var ErrShared = errors.New("a share of the podman machine covers the dir of the dir mount helper, refusing to use it")

const (
	// helperDir is in the home dir of the machine user. The scripts refuse
	// to run when a share of the machine covers it.
	helperDir = `$HOME/.local/share/stillsuit-dir-helper`
	// missingMark is what the check prints when the copy is missing or
	// has another hash, followed by " arch=" and `uname -m`. The exit code
	// is missingCode.
	missingMark = "stillsuit-dir-helper-missing"
	missingCode = 97
	// sharedMark is what the scripts print when a share covers helperDir.
	// The exit code is sharedCode.
	sharedMark = "stillsuit-dir-helper-shared"
	sharedCode = 98
)

// machineArch maps `uname -m` in the machine to the Go arch of the build.
var machineArch = map[string]string{"x86_64": "amd64", "aarch64": "arm64"}

// Machine runs the helper in the podman machine, for macOS. It copies the
// helper into the machine and runs it there under `podman unshare`, both
// with `podman machine ssh`.
type Machine struct {
	// Podman is the podman command. Empty means "podman" from PATH.
	Podman string
	// Name of the podman machine. Empty means the default machine.
	Name string
	// Shares are the paths of the machine shares inside the machine. A run
	// fails with ErrShared when one of them covers the helper dir.
	Shares []string
	// Helpers are the Linux builds of the helper by Go arch, amd64 and
	// arm64. The run picks the one for the arch of the machine. Empty
	// means the helper is not built in.
	Helpers map[string][]byte
	// Timeout of the check and the run together, in the machine and on
	// the host. The copy in between does not count. Zero means
	// DefaultTimeout.
	Timeout time.Duration
	// CopyTimeout of the copy. Zero means DefaultTimeout.
	CopyTimeout time.Duration
}

// Run implements Runner.
func (m Machine) Run(ctx context.Context, req Request) (Result, error) {
	if len(m.Helpers) == 0 {
		return Result{}, ErrNotBuiltIn
	}
	shares := make([]string, 0, len(m.Shares))
	for _, s := range m.Shares {
		if !path.IsAbs(s) {
			return Result{}, fmt.Errorf("podman machine share %q is not an absolute path", s)
		}
		shares = append(shares, path.Clean(s))
	}
	hashes := map[string]string{}
	for arch, data := range m.Helpers {
		sum := sha256.Sum256(data)
		hashes[arch] = hex.EncodeToString(sum[:])
	}
	timeout := m.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	start := time.Now()
	res, err := runHelper(ctx, m.ssh(runScript(shares, hashes, timeout)), req, timeout)
	used := time.Since(start)
	arch, missing := isMissing(err)
	if !missing {
		return res, sharedErr(err)
	}
	goArch, ok := machineArch[arch]
	if !ok {
		return Result{}, fmt.Errorf("the podman machine has the arch %q, the dir mount helper is built only for x86_64 and aarch64", arch)
	}
	helper := m.Helpers[goArch]
	if len(helper) == 0 {
		return Result{}, fmt.Errorf("%w for the arch %s of the podman machine", ErrNotBuiltIn, arch)
	}
	if err := m.copyHelper(ctx, shares, hashes[goArch], helper); err != nil {
		return Result{}, err
	}
	// The check and the rerun share one timeout. The copy has its own.
	left := timeout - used
	if left <= 0 {
		return Result{}, ErrTimeout
	}
	res, err = runHelper(ctx, m.ssh(runScript(shares, hashes, left)), req, left)
	if _, missing := isMissing(err); missing {
		return Result{}, ErrCopy
	}
	return res, sharedErr(err)
}

func (m Machine) ssh(script string) *exec.Cmd {
	return m.sshContext(context.Background(), script)
}

func (m Machine) sshContext(ctx context.Context, script string) *exec.Cmd {
	podman := m.Podman
	if podman == "" {
		podman = "podman"
	}
	args := []string{"machine", "ssh"}
	if m.Name != "" {
		args = append(args, m.Name)
	}
	args = append(args, "sh -c "+shellQuote(script))
	return exec.CommandContext(ctx, podman, args...)
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shareCheck is the start of each script. It sets d to the helper dir and
// defines chk, which exits with sharedCode when a share is the helper dir or
// a parent of it. chk compares the paths as given and with symlinks
// resolved, including the helper dir itself when it exists. It runs once
// here. The copy script runs it again after the mkdir.
func shareCheck(shares []string) string {
	list := make([]string, len(shares))
	for i, s := range shares {
		list[i] = shellQuote(s)
	}
	return fmt.Sprintf(`d="%[1]s"; p="$(cd "$HOME" 2>/dev/null && pwd -P)"; p="${p%%/}/${d#"$HOME"/}"; `+
		`chk() { q="$(cd "$d" 2>/dev/null && pwd -P)"; `+
		`for s in %[2]s; do s="${s%%/}"; r="$(cd "$s/" 2>/dev/null && pwd -P)"; r="${r%%/}"; `+
		`for x in "$d" "$p" "$q"; do [ -n "$x" ] || continue; case "$x/" in "$s"/*|"${r:-$s}"/*) `+
		`echo "%[3]s: share ${s:-/} covers $x" >&2; exit %[4]d ;; esac; done; done; }; chk; `,
		helperDir, strings.Join(list, " "), sharedMark, sharedCode)
}

// runScript checks the copy for the arch of the machine and runs it. The
// check and the run are one ssh call. The script opens the copy once, then
// hashes and runs that same open file, so a change of the file in between
// does not count.
func runScript(shares []string, hashes map[string]string, timeout time.Duration) string {
	secs := int((timeout + time.Second - 1) / time.Second)
	return shareCheck(shares) +
		fmt.Sprintf(`case "$(uname -m)" in x86_64) h="%s" ;; aarch64) h="%s" ;; *) h= ;; esac; `+
			`f="$d/dirhelper-$h"; `+
			`if [ -n "$h" ] && [ -f "$f" ] && [ ! -L "$f" ] && command exec 3<"$f"; then `+
			`set -- $(sha256sum < /dev/fd/3); [ "$1" = "$h" ] && `+
			`exec timeout -k 1 %d podman unshare /proc/self/fd/3; fi; `+
			`echo "%s arch=$(uname -m)" >&2; exit %d`,
			hashes["amd64"], hashes["arm64"], secs, missingMark, missingCode)
}

// copyScriptFmt writes stdin to a temp name and renames it. Dir and file are
// 0700. It follows shareCheck, which sets d and chk.
const copyScriptFmt = `umask 077; f="$d/dirhelper-%s"; t="$d/.tmp-%s-$$"; ` +
	`mkdir -p "$d" && chk && chmod 0700 "$d" && cat > "$t" && chmod 0700 "$t" && mv -f "$t" "$f" || { rm -f "$t"; exit 1; }`

func (m Machine) copyHelper(ctx context.Context, shares []string, hash string, helper []byte) error {
	timeout := m.CopyTimeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := m.sshContext(cctx, shareCheck(shares)+fmt.Sprintf(copyScriptFmt, hash, hash))
	var stderr bytes.Buffer
	cmd.Stdin = bytes.NewReader(helper)
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("copy the dir mount helper into the podman machine: %w", ctx.Err())
		}
		if cctx.Err() != nil {
			return ErrCopyTimeout
		}
		err = fmt.Errorf("copy the dir mount helper into the podman machine: %w: %s", err, strings.TrimSpace(stderr.String()))
		return sharedErr(err)
	}
	return nil
}

// exitedWith reports whether err comes from a process that exited with code
// and printed mark. It returns the text after the mark.
func exitedWith(err error, code int, mark string) (string, bool) {
	var ee *exec.ExitError
	if err == nil || !errors.As(err, &ee) || ee.ExitCode() != code {
		return "", false
	}
	msg := err.Error()
	i := strings.Index(msg, mark)
	if i < 0 {
		return "", false
	}
	rest := msg[i+len(mark):]
	if j := strings.IndexByte(rest, '\n'); j >= 0 {
		rest = rest[:j]
	}
	return rest, true
}

// isMissing reports whether err is the miss of the check and returns the
// arch of the machine.
func isMissing(err error) (arch string, ok bool) {
	rest, ok := exitedWith(err, missingCode, missingMark)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(rest, " arch=")), true
}

// sharedErr turns the refusal of a script into ErrShared and returns other
// errors as they are.
func sharedErr(err error) error {
	if rest, ok := exitedWith(err, sharedCode, sharedMark); ok {
		return fmt.Errorf("%w:%s", ErrShared, rest)
	}
	return err
}

// embeddedHelpers returns the helper builds found in fsys, by Go arch.
func embeddedHelpers(fsys fs.FS) map[string][]byte {
	out := map[string][]byte{}
	for _, arch := range []string{"amd64", "arm64"} {
		if data, err := fs.ReadFile(fsys, "helpers/dirhelper_linux_"+arch); err == nil {
			out[arch] = data
		}
	}
	return out
}
