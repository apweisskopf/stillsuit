package app

import (
	"os"
	"path/filepath"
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
			err := checkProjectDir(tc.project, home, cfg)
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
	_, err := resolveAddDirs([]string{run}, proj, home, cfg)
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
		if refusedReason(r, home, "") == "" {
			t.Errorf("%s (%s) allowed", d, r)
		}
	}
}
