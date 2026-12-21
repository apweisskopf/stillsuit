package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMountBelow(t *testing.T) {
	tests := []struct {
		dir    string
		mounts []string
		want   string
	}{
		{"/a/b", nil, ""},
		{"/a/b", []string{"/", "/a"}, ""},
		// A mount exactly at the dir is the dir itself.
		{"/a/b", []string{"/a/b", "/a/b/"}, ""},
		// A shared name prefix is beside the dir, not below it.
		{"/a/b", []string{"/a/bc", "/a/b-x"}, ""},
		{"/a/b", []string{"/a/bc", "/a/b/c"}, "/a/b/c"},
		// The first in sorted order, so the outer one of two nested mounts.
		{"/a/b", []string{"/a/b/d/e", "/a/b/c/x", "/a/b/d"}, "/a/b/c/x"},
		{"/a/b", []string{"/a/b/with space"}, "/a/b/with space"},
	}
	for _, tc := range tests {
		if got := mountBelow(tc.dir, tc.mounts); got != tc.want {
			t.Errorf("mountBelow(%s, %q) = %q, want %q", tc.dir, tc.mounts, got, tc.want)
		}
	}
}

const fakeMountinfo = `22 1 0:21 / / rw,relatime shared:1 - btrfs /dev/vda3 rw
36 22 0:33 / /home/dev/my\040dir/sub rw,relatime shared:2 - tmpfs tmpfs rw
37 22 0:34 / /home/dev/tab\011and\134back rw shared:3 - tmpfs tmpfs rw

`

func TestParseMountinfo(t *testing.T) {
	got, err := parseMountinfo(strings.NewReader(fakeMountinfo))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/", "/home/dev/my dir/sub", "/home/dev/tab\tand\\back"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, bad := range []string{
		"22 1 0:21 /\n",
		`22 1 0:21 / /a\04 rw - x y rw`,
		`22 1 0:21 / /a\0x9 rw - x y rw`,
		`22 1 0:21 / /a\ rw - x y rw`,
		"22 1 0:21 / rel rw - x y rw",
	} {
		if _, err := parseMountinfo(strings.NewReader(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	// A file that cannot be read names what failed.
	if _, err := readMountinfo(filepath.Join(t.TempDir(), "none")); err == nil || !strings.Contains(err.Error(), "host mounts") {
		t.Errorf("missing file: %v", err)
	}
	if _, err := readMountinfo(mountinfoFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Errorf("real mountinfo: %v", err)
	}
}

// subEnv is a preflight env where every check passes, with a fake mount
// table on Linux or stub machine mounts on macOS. calls counts the reads.
func subEnv(mounts func() ([]string, error), machine func(context.Context) ([]string, error)) env {
	n := 0
	e := storageEnv(nil, nil, &n)
	e.mounts, e.machineMounts = mounts, machine
	return e
}

func TestCheckROSubmounts(t *testing.T) {
	table := strings.Join([]string{
		`22 1 0:21 / / rw - btrfs /dev/vda3 rw`,
		`23 22 0:22 / /data/at rw - tmpfs tmpfs rw`,
		`24 22 0:23 / /data/below/m rw - tmpfs tmpfs rw`,
		`25 22 0:24 / /data/besidex rw - tmpfs tmpfs rw`,
		`26 22 0:25 / /data/sp\040ace/m rw - tmpfs tmpfs rw`,
	}, "\n")
	mountsCalls := 0
	mounts := func() ([]string, error) {
		mountsCalls++
		return parseMountinfo(strings.NewReader(table))
	}
	dir := func(path, mode string, mount bool) AddedDir {
		return AddedDir{Given: path, Path: path, Mode: mode, Mount: mount, ClaudeArg: true}
	}
	tests := []struct {
		name  string
		added []AddedDir
		want  string
	}{
		{"below", []AddedDir{dir("/data/below", DirRO, true)}, "/data/below/m"},
		{"at", []AddedDir{dir("/data/at", DirRO, true)}, ""},
		{"beside", []AddedDir{dir("/data/beside", DirRO, true)}, ""},
		{"escaped", []AddedDir{dir("/data/sp ace", DirRO, true)}, "/data/sp ace/m"},
		{"rw", []AddedDir{dir("/data/below", DirRW, true)}, ""},
		// The project dir given as an added dir has no mount of its own.
		{"project", []AddedDir{{Given: ".", Path: "/data/below", Mode: DirRO}}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := preflight(t.Context(), subEnv(mounts, nil), Options{Home: t.TempDir(), Egress: testEgress}, tc.added, nil)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("no error")
			}
			var rd *refusedDirError
			if errors.As(err, &rd) {
				t.Errorf("refused dir error, want exit code 1: %v", err)
			}
			for _, w := range []string{tc.added[0].Given, tc.want, "a host mount", ":rw", "no mount below it"} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%v: no %q", err, w)
				}
			}
		})
	}
	// Without a ro dir the mounts are not read.
	mountsCalls = 0
	if _, _, err := preflight(t.Context(), subEnv(mounts, nil), Options{Home: t.TempDir(), Egress: testEgress}, []AddedDir{dir("/data/below", DirRW, true)}, nil); err != nil || mountsCalls != 0 {
		t.Errorf("rw only: err=%v reads=%d", err, mountsCalls)
	}
	// A failed read ends the start.
	failing := func() ([]string, error) { return nil, errors.New("stillsuit cannot read the host mounts: boom") }
	if _, _, err := preflight(t.Context(), subEnv(failing, nil), Options{Home: t.TempDir(), Egress: testEgress}, []AddedDir{dir("/data/at", DirRO, true)}, nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("failed read: %v", err)
	}
	// A host with neither source fails closed with a ro dir.
	if _, _, err := preflight(t.Context(), subEnv(nil, nil), Options{Home: t.TempDir(), Egress: testEgress}, []AddedDir{dir("/data/at", DirRO, true)}, nil); err == nil || !strings.Contains(err.Error(), ":rw") {
		t.Errorf("no source: %v", err)
	}
}

// On macOS the mounts are all mounts in the podman machine, read from a
// stub machine config.
func TestCheckROSubmountsMachineShares(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "m.json")
	write := func(s string) {
		if err := os.WriteFile(cfg, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads := 0
	shares := func(context.Context) ([]string, error) {
		reads++
		_, targets, err := readShares(cfg)
		return targets, err
	}
	write(`{"Mounts": [
		{"Source": "/Users", "Target": "/Users"},
		{"Source": "/Users/dev/at", "Target": "/Users/dev/at"},
		{"Source": "/Users/dev/below/m", "Target": "/Users/dev/below/m"},
		{"Source": "/Users/dev/besidex", "Target": "/Users/dev/besidex"},
		{"Source": "/Users/dev/sp ace/m", "Target": "/Users/dev/sp ace/m"},
		{"Source": "/Volumes/data", "Target": "/Users/dev/other/data"}
	]}`)
	dir := func(path, mode string, mount bool) AddedDir {
		return AddedDir{Given: path, Path: path, Mode: mode, Mount: mount, ClaudeArg: true}
	}
	tests := []struct {
		name  string
		added []AddedDir
		want  string
		reads int
	}{
		{"below", []AddedDir{dir("/Users/dev/below", DirRO, true)}, "/Users/dev/below/m", 1},
		{"at", []AddedDir{dir("/Users/dev/at", DirRO, true)}, "", 1},
		{"beside", []AddedDir{dir("/Users/dev/beside", DirRO, true)}, "", 1},
		{"space", []AddedDir{dir("/Users/dev/sp ace", DirRO, true)}, "/Users/dev/sp ace/m", 1},
		// A mount whose source differs from its target counts too.
		{"other source", []AddedDir{dir("/Users/dev/other", DirRO, true)}, "/Users/dev/other/data", 1},
		{"rw", []AddedDir{dir("/Users/dev/below", DirRW, true)}, "", 0},
		{"project", []AddedDir{{Given: ".", Path: "/Users/dev/below", Mode: DirRO}}, "", 0},
		{"none", nil, "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reads = 0
			_, _, err := preflight(t.Context(), subEnv(nil, shares), Options{Home: t.TempDir(), Egress: testEgress}, tc.added, nil)
			if reads != tc.reads {
				t.Errorf("reads %d, want %d", reads, tc.reads)
			}
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range []string{tc.added[0].Given, tc.want, "a share of the podman machine", ":rw"} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%v: no %q", err, w)
				}
			}
		})
	}
	// A failed read ends the start and names the config file.
	for _, bad := range []string{`not json`, `{}`, `{"Mounts": [{"Source": "/x"}]}`, `{"Mounts": [{"Source": "/x", "Target": "x"}]}`} {
		write(bad)
		_, _, err := preflight(t.Context(), subEnv(nil, shares), Options{Home: t.TempDir(), Egress: testEgress}, []AddedDir{dir("/Users/dev/at", DirRO, true)}, nil)
		if err == nil || !strings.Contains(err.Error(), cfg) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

// The start ends with exit code 1 before any side effect when a ro added
// dir has a mount below it. A rw dir with a mount below it starts.
func TestRunROSubmountExit1(t *testing.T) {
	for _, tc := range []struct {
		suffix string
		code   int
	}{{"", 1}, {":ro", 1}, {":rw", 0}} {
		r := &recorder{}
		r.home = t.TempDir()
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		proj := filepath.Join(root, "w", "proj")
		other := filepath.Join(root, "other")
		for _, d := range []string{proj, other} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		st := r.steps(t, newCA(t))
		mounts := func() ([]string, error) {
			return []string{"/", other, filepath.Join(other, "m"), filepath.Join(proj, "m")}, nil
		}
		st.preflight = func(ctx context.Context, o Options, added []AddedDir, writable []string) (sshSetup, string, error) {
			r.events = append(r.events, "preflight")
			return preflight(ctx, subEnv(mounts, nil), o, added, writable)
		}
		var stderr strings.Builder
		code, err := run(t.Context(), t.Context(), st, Options{
			ConfigDir: t.TempDir(), Home: r.home, Egress: testEgress, ProjectDir: proj, AddDirs: []string{"../../other" + tc.suffix}, Stderr: &stderr,
		})
		if code != tc.code {
			t.Fatalf("%q: code=%d err=%v", tc.suffix, code, err)
		}
		if tc.code == 1 {
			if err == nil || !strings.Contains(err.Error(), "../../other") || !strings.Contains(err.Error(), filepath.Join(other, "m")) {
				t.Errorf("%q: err %v", tc.suffix, err)
			}
			if contains(r.events, "session") || contains(r.events, "run") {
				t.Errorf("%q: events %v", tc.suffix, r.events)
			}
		}
	}
}

// hostEnv sets the mount source of this OS, so a start with a ro dir does
// not hit the fail-closed default.
func TestHostEnvMountSource(t *testing.T) {
	e := hostEnv()
	switch runtime.GOOS {
	case "linux":
		if e.mounts == nil || e.machineMounts != nil {
			t.Error("want mounts only on Linux")
		}
	case "darwin":
		if e.mounts != nil || e.machineMounts == nil {
			t.Error("want machineMounts only on macOS")
		}
	default:
		if e.mounts != nil || e.machineMounts != nil {
			t.Error("want no mount source")
		}
	}
}
