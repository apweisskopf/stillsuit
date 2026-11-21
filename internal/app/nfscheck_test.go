package app

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"stillsuit/internal/claudedir"
	"stillsuit/internal/session"
)

// mkdirMode creates dir with exactly mode, whatever the umask.
func mkdirMode(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
	return dir
}

// allNFS fakes NFS for every path and records the paths it was asked about.
func allNFS(asked *[]string) func(string) (bool, error) {
	return func(p string) (bool, error) {
		*asked = append(*asked, p)
		return true, nil
	}
}

func TestCheckNFSProjectDir(t *testing.T) {
	for _, tc := range []struct {
		mode os.FileMode
		ok   bool
	}{{0o700, false}, {0o711, true}, {0o701, false}, {0o710, false}} {
		proj := mkdirMode(t, filepath.Join(t.TempDir(), "proj"), tc.mode)
		mounts := []session.Mount{
			{Host: proj, Container: "/h/.claude/projects/p"},
			{Host: t.TempDir(), Container: "/h/.claude/projects/p/memory"},
		}
		var asked []string
		err := checkNFS(mounts, allNFS(&asked))
		if (err == nil) != tc.ok {
			t.Errorf("mode %o: err = %v", tc.mode, err)
		}
		if !tc.ok && !strings.Contains(err.Error(), "chmod go+x "+proj) {
			t.Errorf("mode %o: no chmod command: %v", tc.mode, err)
		}
	}
}

// Every dir from the outer mount source down to the parent of the target is
// checked. The target and the dirs above the source are not.
func TestCheckNFSDirsOnTheWay(t *testing.T) {
	above := mkdirMode(t, filepath.Join(t.TempDir(), "above"), 0o700)
	base := mkdirMode(t, filepath.Join(above, "claude"), 0o711)
	mid := mkdirMode(t, filepath.Join(base, "a"), 0o700)
	low := mkdirMode(t, filepath.Join(mid, "b"), 0o700)
	mkdirMode(t, filepath.Join(low, "target"), 0o700)
	mounts := []session.Mount{
		{Host: base, Container: "/h/.claude"},
		{Host: "/src", Container: "/h/.claude/a/b/target"},
	}
	var asked []string
	err := checkNFS(mounts, allNFS(&asked))
	if err == nil {
		t.Fatal("no error")
	}
	want := "chmod go+x " + mid + " " + low
	if !strings.HasSuffix(err.Error(), want) {
		t.Errorf("err = %v\nwant suffix %q", err, want)
	}
	if got, want := asked, []string{base, mid, low}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("asked %q, want %q", got, want)
	}
}

// With three levels, the closest outer mount counts. memory/ lies inside
// the projects/p mount, so the claude/ mount is not its outer mount.
func TestCheckNFSClosestOuterMount(t *testing.T) {
	base := mkdirMode(t, filepath.Join(t.TempDir(), "claude"), 0o711)
	mkdirMode(t, filepath.Join(base, "projects"), 0o755)
	mkdirMode(t, filepath.Join(base, "projects", "p"), 0o755)
	proj := mkdirMode(t, filepath.Join(t.TempDir(), "p"), 0o700)
	mounts := []session.Mount{
		{Host: base, Container: "/h/.claude"},
		{Host: proj, Container: "/h/.claude/projects/p"},
		{Host: t.TempDir(), Container: "/h/.claude/projects/p/memory"},
	}
	var asked []string
	err := checkNFS(mounts, allNFS(&asked))
	if err == nil {
		t.Fatal("no error")
	}
	if !strings.HasSuffix(err.Error(), "\n  chmod go+x "+proj) {
		t.Errorf("err = %v\nwant only %s", err, proj)
	}
}

// The mounts of the real Claude dir prep pass on NFS when stillsuit
// created ~/.claude/projects/<p>/, whatever the umask.
func TestCheckNFSClaudeDirMounts(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	oldNFS := claudedir.IsNFS
	claudedir.IsNFS = func(string) (bool, error) { return true, nil }
	t.Cleanup(func() { claudedir.IsNFS = oldNFS })

	home := t.TempDir()
	proj := filepath.Join(home, "work", "proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	// A hook file below a dir that is not mounted gives a deeper target.
	if err := os.MkdirAll(filepath.Join(home, ".claude", "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "hooks", "h.sh"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"` + filepath.Join(home, ".claude", "hooks", "h.sh") + `"}]}]}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := session.New(proj, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	c, err := claudedir.Prepare(t.Context(), s, nil, claudedir.MCP{})
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	if err := checkNFS(c.Mounts, allNFS(&asked)); err != nil {
		t.Error(err)
	}
	projDir := filepath.Join(home, ".claude", "projects", claudedir.ProjectDirName(s.ProjectPath))
	for _, d := range []string{filepath.Join(s.Dir, "claude", "hooks"), projDir} {
		if !strings.Contains(strings.Join(asked, "\n")+"\n", d+"\n") {
			t.Errorf("%s not checked, asked %q", d, asked)
		}
	}
}

func TestCheckNFSLocalNeverChecked(t *testing.T) {
	proj := mkdirMode(t, filepath.Join(t.TempDir(), "proj"), 0o700)
	mounts := []session.Mount{
		{Host: proj, Container: "/h/p"},
		{Host: t.TempDir(), Container: "/h/p/memory"},
	}
	local := func(string) (bool, error) { return false, nil }
	if err := checkNFS(mounts, local); err != nil {
		t.Errorf("err = %v", err)
	}
}

// Mounts that are not nested are not checked, whatever their mode.
func TestCheckNFSNotNested(t *testing.T) {
	a := mkdirMode(t, filepath.Join(t.TempDir(), "a"), 0o700)
	b := mkdirMode(t, filepath.Join(t.TempDir(), "b"), 0o700)
	mounts := []session.Mount{{Host: a, Container: "/w/a"}, {Host: b, Container: "/w/ab"}}
	var asked []string
	if err := checkNFS(mounts, allNFS(&asked)); err != nil || len(asked) > 0 {
		t.Errorf("err = %v, asked %q", err, asked)
	}
}

func TestCheckNFSQuotesForTheShell(t *testing.T) {
	proj := mkdirMode(t, filepath.Join(t.TempDir(), "it's a dir"), 0o700)
	mounts := []session.Mount{
		{Host: proj, Container: "/h/p"},
		{Host: t.TempDir(), Container: "/h/p/memory"},
	}
	var asked []string
	err := checkNFS(mounts, allNFS(&asked))
	if err == nil {
		t.Fatal("no error")
	}
	want := "chmod go+x '" + filepath.Dir(proj) + `/it'\''s a dir'`
	if !strings.HasSuffix(err.Error(), want) {
		t.Errorf("err = %v\nwant suffix %q", err, want)
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/home/u/.claude": "/home/u/.claude",
		"/a b":            "'/a b'",
		"/it's":           `'/it'\''s'`,
		"/x/$HOME":        "'/x/$HOME'",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

// A failing check stops the start with exit code 1 before the container.
func TestRunStopsOnNFSCheck(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	proj := mkdirMode(t, filepath.Join(t.TempDir(), "proj"), 0o700)
	st := r.steps(t, newCA(t))
	st.claudeDir = func(context.Context, *session.Session, []string, claudedir.MCP) (session.Contribution, error) {
		return session.Contribution{Mounts: []session.Mount{
			{Host: proj, Container: filepath.Join(r.home, ".claude/projects/p")},
			{Host: t.TempDir(), Container: filepath.Join(r.home, ".claude/projects/p/memory")},
		}}, nil
	}
	var asked []string
	st.isNFS = allNFS(&asked)
	var stderr bytes.Buffer
	code, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: t.TempDir(),
		Stderr:     &stderr,
		Stdout:     io.Discard,
	})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "chmod go+x "+proj) {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if contains(r.events, "run") {
		t.Error("container ran")
	}
}
