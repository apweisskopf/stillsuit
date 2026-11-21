package claudedir

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// fakeNFS makes IsNFS report onNFS for every path until the test ends.
func fakeNFS(t *testing.T, onNFS bool) {
	t.Helper()
	old := IsNFS
	IsNFS = func(string) (bool, error) { return onNFS, nil }
	t.Cleanup(func() { IsNFS = old })
}

// setUmask sets a umask until the test ends. The umask is per process, so
// tests that use it must not run in parallel.
func setUmask(t *testing.T, mask int) {
	t.Helper()
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

func perm(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestPrepareProjectDirMode(t *testing.T) {
	setUmask(t, 0o077)
	for _, tc := range []struct {
		name  string
		onNFS bool
		want  os.FileMode
	}{
		{"local", false, 0o700},
		{"nfs", true, 0o711},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeNFS(t, tc.onNFS)
			home := t.TempDir()
			s := newTestSession(t, home)
			if _, err := Prepare(context.Background(), s, nil, MCP{}); err != nil {
				t.Fatal(err)
			}
			projDir := filepath.Join(home, ".claude", "projects", ProjectDirName(s.ProjectPath))
			if got := perm(t, projDir); got != tc.want {
				t.Errorf("project dir mode %o, want %o", got, tc.want)
			}
			for _, p := range []string{filepath.Join(home, ".claude"), filepath.Dir(projDir), filepath.Join(projDir, "memory")} {
				if got := perm(t, p); got != 0o700 {
					t.Errorf("%s mode %o, want 700", p, got)
				}
			}
		})
	}
}

// stillsuit never changes the mode of a dir it did not create.
func TestPrepareKeepsExistingProjectDirMode(t *testing.T) {
	fakeNFS(t, true)
	home := t.TempDir()
	s := newTestSession(t, home)
	projDir := filepath.Join(home, ".claude", "projects", ProjectDirName(s.ProjectPath))
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(context.Background(), s, nil, MCP{}); err != nil {
		t.Fatal(err)
	}
	if got := perm(t, projDir); got != 0o700 {
		t.Errorf("project dir mode %o, want 700", got)
	}
}

// Dirs on the way to a mount target in the session claude/ dir allow go+x,
// whatever the umask.
func TestMakeTargetDirsTraversable(t *testing.T) {
	setUmask(t, 0o077)
	base := t.TempDir()
	host := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(host, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := makeTarget(filepath.Join(base, "a", "b", "hook.sh"), host); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(base, "a"), filepath.Join(base, "a", "b")} {
		if got := perm(t, p); got != 0o755 {
			t.Errorf("%s mode %o, want 755", p, got)
		}
	}
	if got := perm(t, base); got != 0o700 {
		t.Errorf("existing dir changed to %o", got)
	}
}
