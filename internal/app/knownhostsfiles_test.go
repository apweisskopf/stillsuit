package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"stillsuit/internal/config"
)

// sshGReply is what the fake ssh -G returns for one host.
type sshGReply struct {
	stdout, stderr string
	err            error
}

// sshGCall is one call to the fake ssh -G.
type sshGCall struct {
	dir  string
	args []string
}

// fakeSSHG answers ssh -G per host, the last arg. It records the calls.
type fakeSSHG struct {
	mu      sync.Mutex
	replies map[string]sshGReply
	calls   []sshGCall
}

func (f *fakeSSHG) run(_ context.Context, dir string, args ...string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, sshGCall{dir, args})
	r := f.replies[args[len(args)-1]]
	return r.stdout, r.stderr, r.err
}

func lookPathOK(name string) (string, error) { return "/usr/bin/" + name, nil }

// sshGOut builds ssh -G output with the two values and some other lines.
func sshGOut(user, global string) string {
	return "user git\nhostname example.com\nport 22\nuserknownhostsfile " + user +
		"\nglobalknownhostsfile " + global + "\nhashknownhosts no\n"
}

// khDirs makes a home, a project and an added dir in a temp dir with
// symlinks resolved.
func khDirs(t *testing.T) (home, project, added string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(root, "home")
	project = filepath.Join(root, "project")
	added = filepath.Join(root, "added")
	for _, d := range []string{home, project, added} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return home, project, added
}

func TestKnownHostsFilesArgsAndDir(t *testing.T) {
	home, project, _ := khDirs(t)
	hosts := []config.SSHHost{
		{User: "git", Host: "a.example.com"},
		{User: "deploy", Host: "b.example.com", Port: 2222},
	}
	out := sshGOut("/k/user", "/k/global")
	f := &fakeSSHG{replies: map[string]sshGReply{
		"a.example.com": {stdout: out},
		"b.example.com": {stdout: out},
	}}
	_, errs := resolveKnownHostsFiles(context.Background(), f.run, lookPathOK, home, []string{project}, hosts)
	if errs != nil {
		t.Fatal(errs)
	}
	want := map[string][]string{
		"a.example.com": {"-G", "-l", "git", "-p", "22", "--", "a.example.com"},
		"b.example.com": {"-G", "-l", "deploy", "-p", "2222", "--", "b.example.com"},
	}
	if len(f.calls) != 2 {
		t.Fatalf("got %d calls", len(f.calls))
	}
	for _, c := range f.calls {
		if c.dir != home {
			t.Errorf("dir %s, want %s", c.dir, home)
		}
		if w := want[c.args[len(c.args)-1]]; !reflect.DeepEqual(c.args, w) {
			t.Errorf("args %q, want %q", c.args, w)
		}
	}
}

func TestKnownHostsFilesPaths(t *testing.T) {
	home, project, added := khDirs(t)
	tests := []struct {
		name   string
		stdout string
		want   []string
	}{
		{"defaults", sshGOut("/h/.ssh/known_hosts /h/.ssh/known_hosts2", "/etc/ssh/ssh_known_hosts /etc/ssh/ssh_known_hosts2"),
			[]string{"/h/.ssh/known_hosts", "/h/.ssh/known_hosts2", "/etc/ssh/ssh_known_hosts", "/etc/ssh/ssh_known_hosts2"}},
		{"path with a space splits", sshGOut("/h/my /files/kh", "/g"), []string{"/h/my", "/files/kh", "/g"}},
		{"user none", sshGOut("none", "/g1 /g2"), []string{"/g1", "/g2"}},
		{"global none", sshGOut("/u", "none"), []string{"/u"}},
		{"tilde in global", sshGOut("/u", "~/.ssh/global /g"), []string{"/u", filepath.Join(home, ".ssh/global"), "/g"}},
		{"percent and dollar literal", sshGOut("/u/%h", "/g/%h/$HOME /g/${X}"), []string{"/u/%h", "/g/%h/$HOME", "/g/${X}"}},
		{"keys in upper case, first line counts", "UserKnownHostsFile /u1\nGLOBALKNOWNHOSTSFILE /g1\nuserknownhostsfile /u2\nglobalknownhostsfile /g2\n",
			[]string{"/u1", "/g1"}},
		{"dev null", sshGOut("/dev/null", "none"), []string{"/dev/null"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeSSHG{replies: map[string]sshGReply{"h": {stdout: tt.stdout, stderr: "warning: ignored\n"}}}
			hosts := []config.SSHHost{{User: "u", Host: "h"}}
			got, errs := resolveKnownHostsFiles(context.Background(), f.run, lookPathOK, home, []string{project, added}, hosts)
			if errs != nil {
				t.Fatal(errs)
			}
			if !reflect.DeepEqual(got, [][]string{tt.want}) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestKnownHostsFilesErrors(t *testing.T) {
	home, project, added := khDirs(t)
	// link in home points into the project, sub links the added dir.
	link := filepath.Join(home, "link")
	if err := os.Symlink(project, link); err != nil {
		t.Fatal(err)
	}
	addedLink := filepath.Join(home, "addedlink")
	if err := os.Symlink(added, addedLink); err != nil {
		t.Fatal(err)
	}
	host := config.SSHHost{User: "deploy", Host: "h", Port: 2222}
	tests := []struct {
		name     string
		reply    sshGReply
		writable []string
		want     []string
	}{
		{"exit error with stderr", sshGReply{stderr: "debug\nBad configuration option: foo\n", err: errors.New("exit status 255")}, nil,
			[]string{"ssh host deploy@h:2222: ssh -G failed: Bad configuration option: foo"}},
		{"exit error without stderr", sshGReply{err: errors.New("exit status 255")}, nil,
			[]string{"ssh host deploy@h:2222: ssh -G failed: exit status 255"}},
		{"timeout", sshGReply{err: context.DeadlineExceeded}, nil,
			[]string{"ssh host deploy@h:2222: ssh -G did not finish within 10s"}},
		{"output held open", sshGReply{stdout: sshGOut("/u", "/g"), stderr: "unrelated\n", err: exec.ErrWaitDelay}, nil,
			[]string{"ssh host deploy@h:2222: ssh -G exited, but a child process, such as a Match exec command, kept its output open"}},
		{"no user value", sshGReply{stdout: "globalknownhostsfile /g\n"}, nil,
			[]string{"ssh host deploy@h:2222: ssh -G printed no userknownhostsfile"}},
		{"no global value", sshGReply{stdout: "userknownhostsfile /u\n"}, nil,
			[]string{"ssh host deploy@h:2222: ssh -G printed no globalknownhostsfile"}},
		{"no value", sshGReply{stdout: "user deploy\nuserknownhostsfile\n"}, nil,
			[]string{"ssh host deploy@h:2222: ssh -G printed no userknownhostsfile and no globalknownhostsfile"}},
		{"first line without value counts", sshGReply{stdout: "userknownhostsfile\nuserknownhostsfile /u\nglobalknownhostsfile /g\n"}, nil,
			[]string{"ssh host deploy@h:2222: ssh -G printed no userknownhostsfile"}},
		{"both none", sshGReply{stdout: sshGOut("none", "none")}, nil,
			[]string{"ssh host deploy@h:2222: no known_hosts file is set, UserKnownHostsFile and GlobalKnownHostsFile are none"}},
		{"relative user and global", sshGReply{stdout: sshGOut("~/.ssh/known_hosts", "known_hosts ~ /g")}, nil,
			[]string{
				"ssh host deploy@h:2222: known_hosts path ~/.ssh/known_hosts is not absolute",
				"ssh host deploy@h:2222: known_hosts path known_hosts is not absolute",
				"ssh host deploy@h:2222: known_hosts path ~ is not absolute",
			}},
		{"none among paths", sshGReply{stdout: sshGOut("/u none", "none")}, nil,
			[]string{"ssh host deploy@h:2222: known_hosts path none is not absolute"}},
		{"inside project and added dir", sshGReply{stdout: sshGOut(filepath.Join(project, "kh"), filepath.Join(added, "a/b/kh")+" "+added)},
			[]string{project, added},
			[]string{
				"ssh host deploy@h:2222: known_hosts path " + filepath.Join(project, "kh") + " lies inside " + project + ", which the container can write",
				"ssh host deploy@h:2222: known_hosts path " + filepath.Join(added, "a/b/kh") + " lies inside " + added + ", which the container can write",
				"ssh host deploy@h:2222: known_hosts path " + added + " lies inside " + added + ", which the container can write",
			}},
		{"inside through a symlink", sshGReply{stdout: sshGOut(filepath.Join(link, "kh"), "~/link/kh")},
			[]string{project},
			[]string{
				"ssh host deploy@h:2222: known_hosts path " + filepath.Join(link, "kh") + " lies inside " + project + ", which the container can write",
				"ssh host deploy@h:2222: known_hosts path " + filepath.Join(link, "kh") + " lies inside " + project + ", which the container can write",
			}},
		{"writable dir given as a symlink", sshGReply{stdout: sshGOut(filepath.Join(added, "kh"), "none")},
			[]string{addedLink},
			[]string{"ssh host deploy@h:2222: known_hosts path " + filepath.Join(added, "kh") + " lies inside " + addedLink + ", which the container can write"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeSSHG{replies: map[string]sshGReply{"h": tt.reply, "ok": {stdout: sshGOut("/u", "/g")}}}
			hosts := []config.SSHHost{host, {User: "git", Host: "ok"}}
			got, errs := resolveKnownHostsFiles(context.Background(), f.run, lookPathOK, home, tt.writable, hosts)
			if got[0] != nil {
				t.Errorf("failing entry got paths %q", got[0])
			}
			if !reflect.DeepEqual(got[1], []string{"/u", "/g"}) {
				t.Errorf("other entry got %q", got[1])
			}
			var msgs []string
			for _, e := range errs {
				msgs = append(msgs, e.Error())
			}
			if !reflect.DeepEqual(msgs, tt.want) {
				t.Errorf("got errors\n%s\nwant\n%s", strings.Join(msgs, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

func TestKnownHostsFilesSymlinkHops(t *testing.T) {
	home, project, added := khDirs(t)
	root := filepath.Dir(home)
	link := func(target, name string) string {
		t.Helper()
		p := filepath.Join(home, name)
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// dangling points to a file in the project that does not exist yet.
	dangling := link(filepath.Join(project, "kh"), "dangling")
	// chain1 -> chain2 -> a file in the added dir.
	link(filepath.Join(added, "kh"), "chain2")
	chain1 := link("chain2", "chain1")
	// relative goes up from home into the project with a relative target.
	relative := link("../project/sub/kh", "relative")
	// danglingDir is a dangling link to a dir in the project, used as a
	// parent dir.
	danglingDir := link(filepath.Join(project, "later"), "danglingdir")
	loopA := filepath.Join(home, "loopa")
	link(loopA, "loopb")
	link(filepath.Join(home, "loopb"), "loopa")
	// up goes into the project and back up with "..". The kernel takes
	// ".." after the link, so the walk ends in project/a/safe/kh.
	if err := os.MkdirAll(filepath.Join(project, "a/b/c"), 0o755); err != nil {
		t.Fatal(err)
	}
	up := link(filepath.Join(project, "a/b/c"), "up")
	// upMissing passes project/new, which does not exist yet. The paths
	// with ".." are not built with filepath.Join, which would clean them.
	upMissing := link(project+"/new/../../safe/kh", "upmissing")
	// upDir passes the real dir project/a.
	upDir := link(project+"/a/../../safe/kh", "updir")
	// outside points to a file outside all writable dirs.
	outside := link(filepath.Join(root, "elsewhere", "kh"), "outside")
	notYet := filepath.Join(root, "notyet")
	// A regular file used as a parent dir gives ENOTDIR.
	regular := filepath.Join(home, "regular")
	if err := os.WriteFile(regular, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writable := []string{project, added, notYet}
	tests := []struct {
		name string
		path string
		want string
	}{
		{"dangling link into the project", dangling, "lies inside " + project},
		{"chain of two links into the added dir", chain1, "lies inside " + added},
		{"relative link target", relative, "lies inside " + project},
		{"dangling link as a parent dir", filepath.Join(danglingDir, "kh"), "lies inside " + project},
		{"loop", loopA, "more than 40 symlinks"},
		{"dot dot after a link", up + "/../../safe/kh", "lies inside " + project},
		{"dot dot after a part that does not exist", upMissing, "lies inside " + project},
		{"dot dot after a real dir", upDir, "lies inside " + project},
		{"writable dir that does not exist yet", filepath.Join(notYet, "kh"), "lies inside " + notYet},
		{"part is not a dir", filepath.Join(regular, "kh"), "not a directory"},
		{"link outside", outside, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeSSHG{replies: map[string]sshGReply{"h": {stdout: sshGOut(tt.path, "none")}}}
			hosts := []config.SSHHost{{User: "u", Host: "h"}}
			got, errs := resolveKnownHostsFiles(context.Background(), f.run, lookPathOK, home, writable, hosts)
			if tt.want == "" {
				if errs != nil || !reflect.DeepEqual(got, [][]string{{tt.path}}) {
					t.Errorf("got %q, errors %v", got, errs)
				}
				return
			}
			if got[0] != nil {
				t.Errorf("got paths %q", got[0])
			}
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), "known_hosts path "+tt.path) || !strings.Contains(errs[0].Error(), tt.want) {
				t.Errorf("errors %v, want one that has %q", errs, tt.want)
			}
		})
	}
}

func TestKnownHostsFilesNoSSH(t *testing.T) {
	home, _, _ := khDirs(t)
	f := &fakeSSHG{}
	noSSH := func(string) (string, error) { return "", exec.ErrNotFound }
	hosts := []config.SSHHost{{User: "a", Host: "h1"}, {User: "b", Host: "h2"}}
	got, errs := resolveKnownHostsFiles(context.Background(), f.run, noSSH, home, nil, hosts)
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "ssh not found in PATH") {
		t.Errorf("errors %v, want one line for ssh missing", errs)
	}
	if len(got) != 2 || got[0] != nil || got[1] != nil {
		t.Errorf("got %q", got)
	}
	if len(f.calls) != 0 {
		t.Errorf("ssh -G ran %d times", len(f.calls))
	}
}

func TestKnownHostsFilesNoHosts(t *testing.T) {
	f := &fakeSSHG{}
	noSSH := func(string) (string, error) { return "", exec.ErrNotFound }
	got, errs := resolveKnownHostsFiles(context.Background(), f.run, noSSH, t.TempDir(), nil, nil)
	if len(got) != 0 || errs != nil {
		t.Errorf("got %q, errors %v", got, errs)
	}
}

func TestKnownHostsFilesParallel(t *testing.T) {
	home, _, _ := khDirs(t)
	const n = 4
	var arrived sync.WaitGroup
	arrived.Add(n)
	all := make(chan struct{})
	go func() { arrived.Wait(); close(all) }()
	// Each call waits until all calls have started.
	sshG := func(ctx context.Context, dir string, args ...string) (string, string, error) {
		arrived.Done()
		select {
		case <-all:
			return sshGOut("/u", "/g"), "", nil
		case <-time.After(5 * time.Second):
			return "", "", errors.New("calls did not run in parallel")
		}
	}
	var hosts []config.SSHHost
	for i := range n {
		hosts = append(hosts, config.SSHHost{User: "u", Host: "h" + strconv.Itoa(i)})
	}
	got, errs := resolveKnownHostsFiles(context.Background(), sshG, lookPathOK, home, nil, hosts)
	if errs != nil {
		t.Fatal(errs)
	}
	for i, p := range got {
		if !reflect.DeepEqual(p, []string{"/u", "/g"}) {
			t.Errorf("host %d: got %q", i, p)
		}
	}
}

// fakeSSHBin writes an executable named ssh with script as its body into a
// temp dir and puts only that dir on PATH.
func fakeSSHBin(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func TestRunSSHGArgsAndDir(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The fake prints its args one per line and its working dir, and
	// warns on stderr.
	fakeSSHBin(t, `for a in "$@"; do echo "arg $a"; done; echo "pwd $(/bin/pwd)"; echo warning >&2`)
	stdout, stderr, err := runSSHG(context.Background(), dir, "-G", "-l", "us er", "-p", "22", "--", "-h")
	if err != nil {
		t.Fatal(err)
	}
	want := "arg -G\narg -l\narg us er\narg -p\narg 22\narg --\narg -h\npwd " + dir + "\n"
	if stdout != want {
		t.Errorf("stdout %q, want %q", stdout, want)
	}
	if stderr != "warning\n" {
		t.Errorf("stderr %q", stderr)
	}
}

func TestRunSSHGExitError(t *testing.T) {
	fakeSSHBin(t, "echo out; echo bad option >&2; exit 255\n")
	stdout, stderr, err := runSSHG(context.Background(), t.TempDir(), "-G")
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want an exit error", err)
	}
	if stdout != "out\n" || stderr != "bad option\n" {
		t.Errorf("stdout %q, stderr %q", stdout, stderr)
	}
}

// killChildAtEnd kills the process whose pid is in pidFile when the test
// ends.
func killChildAtEnd(t *testing.T, pidFile string) {
	t.Helper()
	t.Cleanup(func() {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

func TestRunSSHGOutputHeldOpen(t *testing.T) {
	childFile := filepath.Join(t.TempDir(), "child")
	killChildAtEnd(t, childFile)
	// The fake exits 0, but a child keeps stdout open, as a Match exec
	// command could.
	fakeSSHBin(t, "/bin/sleep 5 &\necho $! > "+childFile+"\necho out\n")
	start := time.Now()
	_, _, err := runSSHG(context.Background(), t.TempDir(), "-G")
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("err %v, want exec.ErrWaitDelay", err)
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestRunSSHGTimeout(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	childFile := filepath.Join(t.TempDir(), "child")
	killChildAtEnd(t, childFile)
	// The fake records its pid and hangs. A child of the shell holds
	// stdout open too, as a Match exec command could.
	fakeSSHBin(t, "echo $$ > "+pidFile+"\n/bin/sleep 10 &\necho $! > "+childFile+"\nexec /bin/sleep 30\n")
	sshG := newSSHG("ssh", 200*time.Millisecond)
	start := time.Now()
	_, _, err := sshG(context.Background(), t.TempDir(), "-G")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want a timeout", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("process %d still there: %v", pid, err)
	}
}
