package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"stillsuit/internal/dirmount"
)

// TestMain clears the system dirs. Most tests use temp dirs, and those sit
// in /tmp on Linux and in /private on macOS. The tests for the system dirs
// set their own list.
//
// It also lets the test binary act as the dir mount helper, as the
// stillsuit binary does. A session in the integration tests runs the
// start record with the test binary.
func TestMain(m *testing.M) {
	if os.Getenv(dirmount.EnvHelper) == "1" {
		os.Exit(dirmount.HelperMain(os.Stdin, os.Stdout))
	}
	systemDirs = nil
	os.Exit(m.Run())
}

// useSystemDirs sets the system dirs for one test.
func useSystemDirs(t *testing.T, dirs ...string) {
	t.Helper()
	old := systemDirs
	systemDirs = dirs
	t.Cleanup(func() { systemDirs = old })
}

func TestSystemDirsRefused(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	cfg := filepath.Join(home, ".config", "stillsuit")
	// host stands in for /.
	host := filepath.Join(root, "host")
	run := filepath.Join(host, "run")
	tmp := filepath.Join(host, "private", "tmp")
	varDir := filepath.Join(host, "var")
	opt := filepath.Join(host, "opt")
	for _, d := range []string{home, filepath.Join(run, "podman"), filepath.Join(tmp, "x"), varDir, opt} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// var/run points to run, as on most Linux hosts.
	varRun := filepath.Join(varDir, "run")
	if err := os.Symlink(run, varRun); err != nil {
		t.Fatal(err)
	}
	// tmp points into private, as on macOS.
	tmpLink := filepath.Join(host, "tmp")
	if err := os.Symlink(tmp, tmpLink); err != nil {
		t.Fatal(err)
	}
	// A listed dir that does not exist.
	missing := filepath.Join(opt, "lib32")
	useSystemDirs(t, run, varRun, tmpLink, missing)

	tests := []struct {
		name    string
		project string
		ok      bool
	}{
		{"equal", run, false},
		{"inside", filepath.Join(run, "podman"), false},
		{"contains", host, false},
		{"contains the link", varDir, false},
		{"symlink to", tmpLink, false},
		{"equal to symlink target", tmp, false},
		{"inside symlink target", filepath.Join(tmp, "x"), false},
		{"contains symlink target", filepath.Join(host, "private"), false},
		{"contains a missing system dir", opt, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkProjectDir(tc.project, home, cfg, nil)
			if (err == nil) != tc.ok {
				t.Errorf("checkProjectDir(%s) = %v, want ok=%v", tc.project, err, tc.ok)
			}
			if err != nil && !strings.Contains(err.Error(), "system dir") {
				t.Errorf("error %q does not name a system dir", err)
			}
		})
	}
}

func TestSystemDirsAddDir(t *testing.T) {
	home, proj, cfg := addDirFixture(t)
	run := filepath.Join(filepath.Dir(home), "run")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	useSystemDirs(t, run)
	_, err := resolveAddDirs(ad(run), proj, home, cfg, nil)
	if err == nil || !strings.Contains(err.Error(), "system dir") {
		t.Errorf("resolveAddDirs(%s) = %v, want a system dir refusal", run, err)
	}
}

func TestDefaultSystemDirs(t *testing.T) {
	linux := defaultSystemDirs("linux")
	darwin := defaultSystemDirs("darwin")
	for _, d := range []string{"/etc", "/usr", "/run", "/var/run", "/tmp", "/proc", "/dev"} {
		if !contains(linux, d) || !contains(darwin, d) {
			t.Errorf("%s missing", d)
		}
	}
	for _, d := range []string{"/private", "/System"} {
		if contains(linux, d) || !contains(darwin, d) {
			t.Errorf("%s should be on darwin only", d)
		}
	}
	for _, d := range []string{"/opt", "/srv", "/mnt", "/home", "/var"} {
		if contains(darwin, d) {
			t.Errorf("%s listed", d)
		}
	}
}

// TestSystemDirsHost checks dirs that exist on every Linux and macOS host.
func TestSystemDirsHost(t *testing.T) {
	useSystemDirs(t, defaultSystemDirs(runtime.GOOS)...)
	home := filepath.Join(t.TempDir(), "home")
	for _, d := range []string{"/etc", "/usr/bin", "/tmp"} {
		r, err := filepath.EvalSymlinks(d)
		if err != nil {
			t.Fatal(err)
		}
		if refusedReason(r, home, "", nil) == "" {
			t.Errorf("%s (%s) allowed", d, r)
		}
	}
}

// storageFixture is a home dir with a podman storage dir in it, as for
// rootless podman, and a project dir beside it. All paths are resolved.
// link points to the storage dir. storageLink is the storage dir spelt
// through a symlink to its parent.
func storageFixture(t *testing.T) (home, storage, proj, link, storageLink string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(root, "home")
	storage = filepath.Join(home, ".local", "share", "containers", "storage")
	proj = filepath.Join(home, "work", "proj")
	for _, d := range []string{filepath.Join(storage, "volumes", "v", "_data"), proj} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link = filepath.Join(home, "work", "link")
	if err := os.Symlink(storage, link); err != nil {
		t.Fatal(err)
	}
	parentLink := filepath.Join(root, "containers")
	if err := os.Symlink(filepath.Dir(storage), parentLink); err != nil {
		t.Fatal(err)
	}
	return home, storage, proj, link, filepath.Join(parentLink, "storage")
}

func TestStorageReason(t *testing.T) {
	home, storage, proj, _, storageLink := storageFixture(t)
	// A volume path outside graphroot, as containers.conf can set.
	volumes := filepath.Join(home, "data", "volumes")
	if err := os.MkdirAll(filepath.Join(volumes, "v", "_data"), 0o755); err != nil {
		t.Fatal(err)
	}
	both := []string{storage, volumes}
	tests := []struct {
		name    string
		dir     string
		storage []string
		want    string
	}{
		{"equal", storage, []string{storage}, storage},
		{"inside", filepath.Join(storage, "volumes", "v", "_data"), []string{storage}, storage},
		{"contains", filepath.Join(home, ".local"), []string{storage}, storage},
		{"storage dir through a symlink, equal", storage, []string{storageLink}, storage},
		{"storage dir through a symlink, inside", filepath.Join(storage, "volumes"), []string{storageLink}, storage},
		{"storage dir through a symlink, contains", filepath.Dir(filepath.Dir(storage)), []string{storageLink}, storage},
		{"volume path equal", volumes, both, volumes},
		{"volume path inside", filepath.Join(volumes, "v", "_data"), both, volumes},
		{"volume path contains", filepath.Join(home, "data"), both, volumes},
		{"beside", proj, both, ""},
		{"parent of home beside", filepath.Join(home, "work"), both, ""},
		{"no storage dir", storage, nil, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := storageReason(tc.dir, tc.storage)
			want := ""
			if tc.want != "" {
				want = "it overlaps the podman storage dir " + tc.want
			}
			if got != want {
				t.Errorf("storageReason(%s, %v) = %q, want %q", tc.dir, tc.storage, got, want)
			}
		})
	}
}

// storageEnv is a preflight env where every check passes. storage is what
// the storage dir read returns.
func storageEnv(storage []string, err error, calls *int) env {
	return env{
		lookPath: func(n string) (string, error) { return "/bin/" + n, nil },
		run:      func(context.Context, string, ...string) (string, error) { return "", nil },
		stat:     func(string) (os.FileInfo, error) { return nil, nil },
		getenv:   func(string) string { return "" },
		storageDirs: func(context.Context) ([]string, error) {
			*calls++
			return storage, err
		},
	}
}

// wantExit2 checks that err is a refused dir with exit code 2 and that
// its message holds want.
func wantExit2(t *testing.T, err error, want string) {
	t.Helper()
	var ce interface{ ExitCode() int }
	if !errors.As(err, &ce) || ce.ExitCode() != 2 {
		t.Fatalf("err %v, want exit code 2", err)
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("err %q lacks %q", err, want)
	}
}

func TestPreflightStorageDir(t *testing.T) {
	home, storage, proj, link, storageLink := storageFixture(t)
	reason := ", it overlaps the podman storage dir " + storage
	inside := filepath.Join(storage, "volumes", "v", "_data")
	contains := filepath.Join(home, ".local")
	// A volume path outside graphroot, as containers.conf can set.
	volumes := filepath.Join(home, "data", "volumes")
	volInside := filepath.Join(volumes, "v", "_data")
	if err := os.MkdirAll(volInside, 0o755); err != nil {
		t.Fatal(err)
	}
	volLink := filepath.Join(home, "work", "vlink")
	if err := os.Symlink(volumes, volLink); err != nil {
		t.Fatal(err)
	}
	volReason := ", it overlaps the podman storage dir " + volumes
	both := []string{storage, volumes}
	for _, tc := range []struct {
		name    string
		storage []string
		project string
		added   []string
		want    string
	}{
		{"project equal", both, storage, nil, "refusing to run in " + storage + reason},
		{"project inside", both, inside, nil, "refusing to run in " + inside + reason},
		{"project contains", both, contains, nil, "refusing to run in " + contains + reason},
		{"project, storage dir through a symlink", []string{storageLink, volumes}, inside, nil, "refusing to run in " + inside + reason},
		{"added equal", both, proj, []string{storage}, "refusing --add-dir " + storage + " (resolved " + storage + ")" + reason},
		{"added inside", both, proj, []string{"~/.local/share/containers/storage/volumes"}, "refusing --add-dir ~/.local/share/containers/storage/volumes (resolved " + filepath.Join(storage, "volumes") + ")" + reason},
		{"added contains", both, proj, []string{"../../.local"}, "refusing --add-dir ../../.local (resolved " + contains + ")" + reason},
		{"added through a symlink", both, proj, []string{link}, "refusing --add-dir " + link + " (resolved " + storage + ")" + reason},
		{"added, storage dir through a symlink", []string{storageLink, volumes}, proj, []string{"../link/volumes"}, "(resolved " + filepath.Join(storage, "volumes") + ")" + reason},
		{"second added dir", both, proj, []string{"../../work", inside}, "refusing --add-dir " + inside},
		{"project equal to the volume path", both, volumes, nil, "refusing to run in " + volumes + volReason},
		{"project inside the volume path", both, volInside, nil, "refusing to run in " + volInside + volReason},
		{"project contains the volume path", both, filepath.Join(home, "data"), nil, "refusing to run in " + filepath.Join(home, "data") + volReason},
		{"added equal to the volume path", both, proj, []string{"~/data/volumes"}, "refusing --add-dir ~/data/volumes (resolved " + volumes + ")" + volReason},
		{"added inside the volume path", both, proj, []string{volInside}, "refusing --add-dir " + volInside + " (resolved " + volInside + ")" + volReason},
		{"added contains the volume path", both, proj, []string{"../../data"}, "refusing --add-dir ../../data (resolved " + filepath.Join(home, "data") + ")" + volReason},
		{"added, volume path through a symlink", both, proj, []string{"../vlink/v"}, "refusing --add-dir ../vlink/v (resolved " + filepath.Join(volumes, "v") + ")" + volReason},
		{"volume path spelt through a symlink", []string{storage, volLink}, proj, []string{volInside}, "refusing --add-dir " + volInside + " (resolved " + volInside + ")" + volReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			o := Options{ProjectDir: tc.project, Home: home, AddDirs: tc.added}
			_, _, err := preflight(t.Context(), storageEnv(tc.storage, nil, &calls), o, nil, nil)
			wantExit2(t, err, tc.want)
		})
	}

	// One podman call reads the storage dirs and checks that podman is
	// usable.
	t.Run("no overlap", func(t *testing.T) {
		calls := 0
		e := storageEnv(both, nil, &calls)
		e.run = func(_ context.Context, name string, args ...string) (string, error) {
			if name == "podman" {
				t.Errorf("podman %v", args)
			}
			return "", nil
		}
		o := Options{ProjectDir: proj, Home: home, AddDirs: []string{"~/work"}}
		if _, _, err := preflight(t.Context(), e, o, nil, nil); err != nil || calls != 1 {
			t.Errorf("err %v, %d reads", err, calls)
		}
	})

	// A failed read fails as the podman check does, with exit code 1.
	t.Run("read fails", func(t *testing.T) {
		calls := 0
		e := storageEnv(nil, errors.New("podman info: exit status 125: boom"), &calls)
		_, _, err := preflight(t.Context(), e, Options{ProjectDir: proj, Home: home}, nil, nil)
		var ce interface{ ExitCode() int }
		if err == nil || errors.As(err, &ce) || !strings.Contains(err.Error(), "podman is not usable") || !strings.Contains(err.Error(), "boom") {
			t.Errorf("err %v", err)
		}
	})

	// On macOS the storage dirs are paths inside the podman machine. The
	// check never refuses and does not read them, even if a path matches a
	// host dir. The plain podman info still checks that podman is usable.
	t.Run("macOS", func(t *testing.T) {
		calls := 0
		e := storageEnv(both, nil, &calls)
		e.storageDirs = storageDirsOn("darwin", e.storageDirs)
		o := Options{ProjectDir: storage, Home: home, AddDirs: []string{inside, volInside}}
		if _, _, err := preflight(t.Context(), e, o, nil, nil); err != nil || calls != 0 {
			t.Errorf("err %v, %d reads", err, calls)
		}
		e.run = func(_ context.Context, name string, _ ...string) (string, error) {
			if name == "podman" {
				return "down\n", errors.New("exit 125")
			}
			return "", nil
		}
		if _, _, err := preflight(t.Context(), e, o, nil, nil); err == nil || !strings.Contains(err.Error(), "podman is not usable") || !strings.Contains(err.Error(), "down") {
			t.Errorf("err %v", err)
		}
	})
}

func TestStorageDirsOn(t *testing.T) {
	dirs := []string{"/var/lib/containers/storage", "/srv/volumes"}
	read := func(context.Context) ([]string, error) { return dirs, nil }
	if got, err := storageDirsOn("linux", read)(t.Context()); !reflect.DeepEqual(got, dirs) || err != nil {
		t.Errorf("linux: %q %v", got, err)
	}
	if got, err := storageDirsOn("darwin", read)(t.Context()); got != nil || err != nil {
		t.Errorf("darwin: %q %v", got, err)
	}
	// The host steps read the storage dirs. Nil would skip the check.
	if hostEnv().storageDirs == nil || realDirPlatform().storage == nil {
		t.Error("the host steps do not read the storage dirs")
	}
}
