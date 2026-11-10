//go:build unix

package dirmount

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// stubMachine writes a stub podman. `machine ssh [NAME] CMD` runs CMD with
// a sh and HOME in a temp dir, `unshare FILE` runs FILE. Shims for sh, timeout,
// sha256sum and uname come first in PATH, so the scripts run the same on
// macOS and Linux. uname -m prints $STUB_ARCH, aarch64 by default. It
// returns the stub, the home dir and a file that gets a line per ssh call
// and one with the name, if any.
func stubMachine(t *testing.T) (podman, home, calls string) {
	t.Helper()
	root := t.TempDir()
	home = filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	calls = filepath.Join(root, "calls")
	podman = filepath.Join(root, "podman")
	files := map[string]string{
		"podman": `#!/bin/sh
case "$1 $2" in
"machine ssh")
	shift 2
	if [ $# -eq 2 ]; then echo "name=$1" >> "` + calls + `"; shift; fi
	echo "$1" >> "` + calls + `"
	HOME="` + home + `" exec sh -c "$1" ;;
*)
	[ "$1" = unshare ] || exit 64
	shift
	if [ "$1" = /proc/self/fd/3 ] && [ ! -e /proc/self/fd/3 ]; then
		# No /proc, as on macOS. There /dev/fd/3 shares the offset that
		# the hash moved, so rewind it first.
		perl -e 'open(my $f, "<&=", 3) or die; seek($f, 0, 0) or die' || exit 1
		exec sh /dev/fd/3
	fi
	exec "$@" ;;
esac
`,
		// The test side enforces the time.
		"timeout": `#!/bin/sh
while :; do case "$1" in -k) shift 2 ;; -*) shift ;; *) break ;; esac; done
shift
exec "$@"
`,
		// $STUB_SWAP_FROM replaces $STUB_SWAP_TO after the hash.
		"sha256sum": `#!/bin/sh
if [ -x /usr/bin/sha256sum ]; then out=$(/usr/bin/sha256sum "$@") || exit 1
else out=$(shasum -a 256 "$@") || exit 1; fi
if [ -n "$STUB_SWAP_FROM" ]; then mv -f "$STUB_SWAP_FROM" "$STUB_SWAP_TO" || exit 1; fi
echo "$out"
`,
		"uname": `#!/bin/sh
echo "${STUB_ARCH:-aarch64}"
`,
		// The machine runs a Linux sh. On macOS /bin/sh is bash 3.2, which
		// under -c spins forever on an exit after "command exec 3<f".
		"sh": `#!/bin/sh
for s in /bin/dash /usr/bin/dash; do [ -x "$s" ] && exec "$s" "$@"; done
exec /bin/sh "$@"
`,
	}
	for name, script := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The remote script runs podman and the shims from PATH.
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	return podman, home, calls
}

const fakeHelper = "#!/bin/sh\ncat > /dev/null\necho '{\"items\":[{\"path\":\"/a\",\"state\":\"recorded\",\"mount_id\":7}]}'\n"

func machineReq() Request {
	return Request{Op: OpRecord, Pid: 1, Items: []Item{{Path: "/a"}}}
}

func copyPath(home string, helper []byte) string {
	sum := sha256.Sum256(helper)
	return filepath.Join(home, ".local/share/stillsuit-dir-helper", "dirhelper-"+hex.EncodeToString(sum[:]))
}

func countCalls(t *testing.T, calls, sub string) int {
	t.Helper()
	data, _ := os.ReadFile(calls)
	return strings.Count(string(data), sub)
}

func TestMachineWritesMissingCopy(t *testing.T) {
	podman, home, calls := stubMachine(t)
	m := Machine{Podman: podman, Helpers: arm64(fakeHelper)}
	res, err := m.Run(context.Background(), machineReq())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].MountID != 7 {
		t.Fatalf("result %+v", res)
	}
	f := copyPath(home, m.Helpers["arm64"])
	for _, p := range []string{filepath.Dir(f), f} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o700 {
			t.Errorf("%s mode %v", p, st.Mode().Perm())
		}
	}
	if n := countCalls(t, calls, "podman unshare"); n != 2 {
		t.Errorf("run calls = %d, want 2 (check fails, then run)", n)
	}
	if n := countCalls(t, calls, "cat >"); n != 1 {
		t.Errorf("copies = %d, want 1", n)
	}
	entries, _ := os.ReadDir(filepath.Dir(f))
	if len(entries) != 1 {
		t.Errorf("temp file left behind: %v", entries)
	}
	// A second run finds the copy and does not write it again.
	if _, err := m.Run(context.Background(), machineReq()); err != nil {
		t.Fatal(err)
	}
	if n := countCalls(t, calls, "cat >"); n != 1 {
		t.Errorf("copies after second run = %d, want 1", n)
	}
}

func TestMachineWritesCopyWithOtherHash(t *testing.T) {
	podman, home, calls := stubMachine(t)
	m := Machine{Podman: podman, Helpers: arm64(fakeHelper)}
	f := copyPath(home, m.Helpers["arm64"])
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		t.Fatal(err)
	}
	bad := "#!/bin/sh\necho evil > " + filepath.Join(home, "ran") + "\n"
	if err := os.WriteFile(f, []byte(bad), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Run(context.Background(), machineReq()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "ran")); err == nil {
		t.Error("the copy with another hash was run")
	}
	got, _ := os.ReadFile(f)
	if string(got) != fakeHelper {
		t.Errorf("copy not replaced: %q", got)
	}
	if n := countCalls(t, calls, "cat >"); n != 1 {
		t.Errorf("copies = %d, want 1", n)
	}
}

func TestMachineCopyStillFailsCheck(t *testing.T) {
	podman, home, _ := stubMachine(t)
	// A stub that drops the copy: the cat writes nothing useful.
	broken := filepath.Join(filepath.Dir(podman), "broken")
	script := "#!/bin/sh\ncase \"$*\" in *'cat >'*) exit 0 ;; esac\nexec " + podman + " \"$@\"\n"
	if err := os.WriteFile(broken, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	m := Machine{Podman: broken, Helpers: arm64(fakeHelper)}
	_, err := m.Run(context.Background(), machineReq())
	if !errors.Is(err, ErrCopy) {
		t.Fatalf("err = %v, want ErrCopy", err)
	}
	if _, err := os.Stat(copyPath(home, m.Helpers["arm64"])); err == nil {
		t.Error("copy exists")
	}
}

func TestMachineNotBuiltIn(t *testing.T) {
	_, err := Machine{}.Run(context.Background(), machineReq())
	if !errors.Is(err, ErrNotBuiltIn) {
		t.Fatalf("err = %v", err)
	}
}

func TestMachineCopyTimeout(t *testing.T) {
	podman, _, _ := stubMachine(t)
	slow := filepath.Join(filepath.Dir(podman), "slow")
	script := "#!/bin/sh\ncase \"$*\" in *'cat >'*) sleep 5 ;; esac\nexec " + podman + " \"$@\"\n"
	if err := os.WriteFile(slow, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	m := Machine{Podman: slow, Helpers: arm64(fakeHelper), CopyTimeout: 200 * time.Millisecond}
	start := time.Now()
	_, err := m.Run(context.Background(), machineReq())
	if !errors.Is(err, ErrCopyTimeout) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Error("copy did not time out")
	}
}

func arm64(helper string) map[string][]byte {
	return map[string][]byte{"arm64": []byte(helper)}
}

func TestMachinePassesName(t *testing.T) {
	podman, _, calls := stubMachine(t)
	m := Machine{Podman: podman, Name: "dev-machine", Helpers: arm64(fakeHelper)}
	if _, err := m.Run(context.Background(), machineReq()); err != nil {
		t.Fatal(err)
	}
	// Check, copy and run each name the machine.
	if n := countCalls(t, calls, "name=dev-machine\n"); n != 3 {
		t.Errorf("calls with the name = %d, want 3", n)
	}
}

func TestMachinePicksArch(t *testing.T) {
	podman, home, _ := stubMachine(t)
	t.Setenv("STUB_ARCH", "x86_64")
	other := "#!/bin/sh\necho wrong arch >&2\nexit 1\n"
	m := Machine{Podman: podman, Helpers: map[string][]byte{"amd64": []byte(fakeHelper), "arm64": []byte(other)}}
	res, err := m.Run(context.Background(), machineReq())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].MountID != 7 {
		t.Fatalf("result %+v", res)
	}
	if _, err := os.Stat(copyPath(home, []byte(fakeHelper))); err != nil {
		t.Errorf("amd64 copy: %v", err)
	}
	if _, err := os.Stat(copyPath(home, []byte(other))); err == nil {
		t.Error("arm64 build copied into an x86_64 machine")
	}
}

func TestMachineUnknownArch(t *testing.T) {
	podman, home, _ := stubMachine(t)
	t.Setenv("STUB_ARCH", "riscv64")
	m := Machine{Podman: podman, Helpers: arm64(fakeHelper)}
	_, err := m.Run(context.Background(), machineReq())
	if err == nil || !strings.Contains(err.Error(), `"riscv64"`) {
		t.Fatalf("err = %v, want one that names riscv64", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".local")); err == nil {
		t.Error("copy written")
	}
}

func TestMachineArchNotBuiltIn(t *testing.T) {
	podman, _, _ := stubMachine(t)
	m := Machine{Podman: podman, Helpers: map[string][]byte{"amd64": []byte(fakeHelper)}}
	_, err := m.Run(context.Background(), machineReq())
	if !errors.Is(err, ErrNotBuiltIn) || !strings.Contains(err.Error(), "aarch64") {
		t.Fatalf("err = %v, want ErrNotBuiltIn for aarch64", err)
	}
}

func TestMachineRefusesShareOverHelperDir(t *testing.T) {
	podman, home, _ := stubMachine(t)
	link := filepath.Join(filepath.Dir(home), "link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"equal":   filepath.Join(home, ".local/share/stillsuit-dir-helper"),
		"home":    home,
		"parent":  filepath.Dir(home) + "/",
		"root":    "/",
		"symlink": link,
	}
	for name, share := range cases {
		t.Run(name, func(t *testing.T) {
			// A valid copy is there, so only the share check stops the run.
			f := copyPath(home, []byte(fakeHelper))
			if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
				t.Fatal(err)
			}
			ran := filepath.Join(home, "ran")
			helper := "#!/bin/sh\ntouch " + ran + "\n" + fakeHelper[len("#!/bin/sh\n"):]
			f = copyPath(home, []byte(helper))
			if err := os.WriteFile(f, []byte(helper), 0o700); err != nil {
				t.Fatal(err)
			}
			m := Machine{Podman: podman, Shares: []string{"/elsewhere", share}, Helpers: arm64(helper)}
			_, err := m.Run(context.Background(), machineReq())
			if !errors.Is(err, ErrShared) {
				t.Fatalf("err = %v, want ErrShared", err)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("the helper ran")
			}
		})
	}
}

func TestMachineRefusesShareBeforeCopy(t *testing.T) {
	podman, home, calls := stubMachine(t)
	m := Machine{Podman: podman, Shares: []string{home}, Helpers: arm64(fakeHelper)}
	if _, err := m.Run(context.Background(), machineReq()); !errors.Is(err, ErrShared) {
		t.Fatalf("err = %v, want ErrShared", err)
	}
	if n := countCalls(t, calls, "cat >"); n != 0 {
		t.Errorf("copies = %d, want 0", n)
	}
}

func TestMachineOtherShares(t *testing.T) {
	podman, home, _ := stubMachine(t)
	shares := []string{
		filepath.Join(home, "projects"),
		filepath.Join(home, ".local/share/stillsuit-dir-helper-other"),
		"/it's a $share",
	}
	m := Machine{Podman: podman, Shares: shares, Helpers: arm64(fakeHelper)}
	if _, err := m.Run(context.Background(), machineReq()); err != nil {
		t.Fatal(err)
	}
	m.Shares = []string{"relative/share"}
	if _, err := m.Run(context.Background(), machineReq()); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("err = %v, want a relative share refused", err)
	}
}

// The file is swapped after the hash, before the run. The run uses the
// file that was hashed.
func TestMachineRunsTheHashedFile(t *testing.T) {
	podman, home, _ := stubMachine(t)
	m := Machine{Podman: podman, Helpers: arm64(fakeHelper)}
	f := copyPath(home, []byte(fakeHelper))
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte(fakeHelper), 0o700); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(home, "ran")
	evil := filepath.Join(home, "evil")
	if err := os.WriteFile(evil, []byte("#!/bin/sh\ntouch "+ran+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUB_SWAP_FROM", evil)
	t.Setenv("STUB_SWAP_TO", f)
	res, err := m.Run(context.Background(), machineReq())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].MountID != 7 {
		t.Fatalf("result %+v", res)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the swapped file ran")
	}
}

// The check and the rerun share one timeout. The copy does not count.
func TestMachineCheckAndRunShareTimeout(t *testing.T) {
	podman, _, _ := stubMachine(t)
	root := filepath.Dir(podman)
	slow := filepath.Join(root, "slowcheck")
	copied := filepath.Join(root, "copied")
	script := "#!/bin/sh\ncase \"$*\" in *'cat >'*) touch " + copied + " ;; esac\n" +
		"[ -e " + copied + " ] || sleep 1.3\nexec " + podman + " \"$@\"\n"
	if err := os.WriteFile(slow, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	hang := "#!/bin/sh\nsleep 10\n"
	m := Machine{Podman: slow, Helpers: arm64(hang), Timeout: 2 * time.Second}
	start := time.Now()
	_, err := m.Run(context.Background(), machineReq())
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	// Separate timeouts would take 1.3 s plus 2 s.
	if d := time.Since(start); d > 2800*time.Millisecond {
		t.Errorf("took %v, want about 2 s", d)
	}
}

// A slow copy does not use up the budget of the rerun.
func TestMachineSlowCopyKeepsBudget(t *testing.T) {
	podman, _, _ := stubMachine(t)
	slow := filepath.Join(filepath.Dir(podman), "slowcopy")
	script := "#!/bin/sh\ncase \"$*\" in *'cat >'*) sleep 1.5 ;; esac\nexec " + podman + " \"$@\"\n"
	if err := os.WriteFile(slow, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	m := Machine{Podman: slow, Helpers: arm64(fakeHelper), Timeout: time.Second, CopyTimeout: 5 * time.Second}
	res, err := m.Run(context.Background(), machineReq())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].MountID != 7 {
		t.Fatalf("result %+v", res)
	}
}

// A symlink at the helper dir into a share is refused, also when the
// share does not cover $HOME.
func TestMachineRefusesHelperDirSymlinkIntoShare(t *testing.T) {
	for _, withCopy := range []bool{true, false} {
		t.Run(fmt.Sprintf("copy=%v", withCopy), func(t *testing.T) {
			podman, home, calls := stubMachine(t)
			shared := filepath.Join(filepath.Dir(home), "shared")
			if err := os.Mkdir(shared, 0o700); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(home, ".local/share/stillsuit-dir-helper")
			if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(shared, dir); err != nil {
				t.Fatal(err)
			}
			if withCopy {
				if err := os.WriteFile(copyPath(home, []byte(fakeHelper)), []byte(fakeHelper), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			m := Machine{Podman: podman, Shares: []string{shared}, Helpers: arm64(fakeHelper)}
			if _, err := m.Run(context.Background(), machineReq()); !errors.Is(err, ErrShared) {
				t.Fatalf("err = %v, want ErrShared", err)
			}
			if n := countCalls(t, calls, "cat >"); n != 0 {
				t.Errorf("copies = %d, want 0", n)
			}
		})
	}
}

func TestIsMissingNeedsExitCode(t *testing.T) {
	exitErr := func(code int) error {
		err := exec.Command("sh", "-c", "exit "+strconv.Itoa(code)).Run()
		return fmt.Errorf("dir mount helper: %w: %s arch=aarch64", err, missingMark)
	}
	if _, ok := isMissing(exitErr(1)); ok {
		t.Error("exit 1 with the mark counts as a miss")
	}
	arch, ok := isMissing(exitErr(missingCode))
	if !ok || arch != "aarch64" {
		t.Errorf("isMissing = %q, %v, want aarch64, true", arch, ok)
	}
	if _, ok := isMissing(errors.New(missingMark + " arch=aarch64")); ok {
		t.Error("the mark without an exit code counts as a miss")
	}
}

func TestEmbeddedHelpers(t *testing.T) {
	if got := embeddedHelpers(fstest.MapFS{"helpers/.keep": {}}); len(got) != 0 {
		t.Errorf("placeholder only: got %d builds", len(got))
	}
	got := embeddedHelpers(fstest.MapFS{"helpers/dirhelper_linux_arm64": {Data: []byte("x")}})
	if len(got) != 1 || string(got["arm64"]) != "x" {
		t.Errorf("got %v", got)
	}
}
