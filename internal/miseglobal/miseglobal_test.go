package miseglobal

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// envOf returns a getenv for the fake host env m.
func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// write writes data to p, with its parent dirs.
func write(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// link makes a symlink at p to target, with the parent dirs of p.
func link(t *testing.T, target, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
}

// realDir resolves the symlinks of a temp dir, as on macOS /var is
// /private/var.
func realDir(t *testing.T, d string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestFindDir(t *testing.T) {
	home := t.TempDir()
	other := t.TempDir()
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"default", nil, filepath.Join(home, ".config", "mise")},
		{"xdg", map[string]string{"XDG_CONFIG_HOME": filepath.Join(other, "xdg")}, filepath.Join(other, "xdg", "mise")},
		{"config dir", map[string]string{"MISE_CONFIG_DIR": filepath.Join(other, "m"), "XDG_CONFIG_HOME": filepath.Join(other, "xdg")}, filepath.Join(other, "m")},
		{"global file", map[string]string{"MISE_GLOBAL_CONFIG_FILE": filepath.Join(other, "g", "x.toml"), "MISE_CONFIG_DIR": filepath.Join(other, "m")}, filepath.Join(other, "g")},
		{"empty values", map[string]string{"MISE_GLOBAL_CONFIG_FILE": "", "MISE_CONFIG_DIR": "", "XDG_CONFIG_HOME": ""}, filepath.Join(home, ".config", "mise")},
		{"relative values", map[string]string{"MISE_GLOBAL_CONFIG_FILE": "g/x.toml", "MISE_CONFIG_DIR": "m", "XDG_CONFIG_HOME": "xdg"}, filepath.Join(home, ".config", "mise")},
		{"relative file, xdg", map[string]string{"MISE_GLOBAL_CONFIG_FILE": "x.toml", "XDG_CONFIG_HOME": filepath.Join(other, "xdg")}, filepath.Join(other, "xdg", "mise")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// None of the dirs exist.
			f, err := Find(envOf(tc.env), home)
			if err != nil {
				t.Fatal(err)
			}
			if f.Dir != tc.want || f.Config != "" || f.Lock != "" {
				t.Errorf("Find = %+v, want dir %s and no files", f, tc.want)
			}
			if got := f.Refused(); !slices.Equal(got, []string{tc.want}) {
				t.Errorf("Refused = %v, want [%s]", got, tc.want)
			}
		})
	}
}

func TestFindNilEnv(t *testing.T) {
	home := t.TempDir()
	f, err := Find(nil, home)
	if err != nil || f.Dir != filepath.Join(home, ".config", "mise") {
		t.Errorf("Find(nil) = %+v, %v", f, err)
	}
}

func TestFindFileOrder(t *testing.T) {
	cases := []struct {
		files []string
		want  string
		lock  string
	}{
		{[]string{"config.toml", "mise.toml", "config.local.toml"}, "config.toml", "mise.lock"},
		{[]string{"mise.toml", "config.local.toml"}, "mise.toml", "mise.lock"},
		{[]string{"config.local.toml"}, "config.local.toml", "mise.local.lock"},
		{[]string{"other.toml"}, "", ""},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.files, ","), func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, ".config", "mise")
			for _, n := range tc.files {
				write(t, filepath.Join(dir, n), "")
			}
			f, err := Find(envOf(nil), home)
			if err != nil {
				t.Fatal(err)
			}
			want, lock := "", ""
			if tc.want != "" {
				want, lock = filepath.Join(dir, tc.want), filepath.Join(dir, tc.lock)
			}
			if f.Config != want || f.Lock != lock || f.ConfigTarget != "" || f.LockTarget != "" {
				t.Errorf("Find = %+v, want config %q, lock %q", f, want, lock)
			}
		})
	}
}

func TestFindGlobalFile(t *testing.T) {
	cases := []struct{ name, lock string }{
		{"x.toml", "mise.lock"},
		{"tools.local.toml", "mise.local.lock"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home, other := t.TempDir(), t.TempDir()
			// Files in the default dir are not read with the variable set.
			write(t, filepath.Join(home, ".config", "mise", "config.toml"), "")
			file := filepath.Join(other, tc.name)
			write(t, file, "")
			f, err := Find(envOf(map[string]string{"MISE_GLOBAL_CONFIG_FILE": file}), home)
			if err != nil {
				t.Fatal(err)
			}
			if f.Dir != other || f.Config != file || f.Lock != filepath.Join(other, tc.lock) {
				t.Errorf("Find = %+v", f)
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		home, other := t.TempDir(), t.TempDir()
		write(t, filepath.Join(home, ".config", "mise", "config.toml"), "")
		f, err := Find(envOf(map[string]string{"MISE_GLOBAL_CONFIG_FILE": filepath.Join(other, "x.toml")}), home)
		if err != nil || f.Config != "" || f.Dir != other {
			t.Errorf("Find = %+v, %v, want no host file", f, err)
		}
	})
}

func TestFindConfigDirIsFile(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, "m")
	write(t, file, "")
	f, err := Find(envOf(map[string]string{"MISE_CONFIG_DIR": file}), home)
	if err != nil || f.Config != "" || f.Dir != file {
		t.Errorf("Find = %+v, %v, want no host file", f, err)
	}
}

func TestFindSymlinks(t *testing.T) {
	home, dots := t.TempDir(), realDir(t, t.TempDir())
	dir := filepath.Join(home, ".config", "mise")
	// A chain: config.toml -> dots/a/link.toml -> dots/b/config.toml.
	write(t, filepath.Join(dots, "b", "config.toml"), "[tools]\nnode = \"22\"\n")
	link(t, filepath.Join(dots, "b", "config.toml"), filepath.Join(dots, "a", "link.toml"))
	link(t, filepath.Join(dots, "a", "link.toml"), filepath.Join(dir, "config.toml"))
	// The lockfile lies next to the symlink, and is a symlink itself.
	write(t, filepath.Join(dots, "c", "mise.lock"), "lock bytes")
	link(t, filepath.Join(dots, "c", "mise.lock"), filepath.Join(dir, "mise.lock"))

	f, err := Find(envOf(nil), home)
	if err != nil {
		t.Fatal(err)
	}
	want := Files{
		Dir:          dir,
		Config:       filepath.Join(dir, "config.toml"),
		ConfigTarget: filepath.Join(dots, "b", "config.toml"),
		Lock:         filepath.Join(dir, "mise.lock"),
		LockTarget:   filepath.Join(dots, "c", "mise.lock"),
	}
	if f != want {
		t.Fatalf("Find = %+v, want %+v", f, want)
	}
	if got := f.Refused(); !slices.Equal(got, []string{dir, filepath.Join(dots, "b"), filepath.Join(dots, "c")}) {
		t.Errorf("Refused = %v", got)
	}

	g, warn, err := Read(f)
	if err != nil || warn != "" {
		t.Fatalf("Read = %v, %q", err, warn)
	}
	if !reflect.DeepEqual(g.Tools, map[string]any{"node": "22"}) || string(g.Lock) != "lock bytes" || !g.HasLock {
		t.Errorf("Read = %+v", g)
	}
}

func TestFindBrokenSymlink(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "mise")
	link(t, filepath.Join(home, "gone.toml"), filepath.Join(dir, "config.toml"))
	write(t, filepath.Join(dir, "mise.toml"), "")
	link(t, filepath.Join(home, "gone.lock"), filepath.Join(dir, "mise.lock"))

	f, err := Find(envOf(nil), home)
	if err != nil {
		t.Fatal(err)
	}
	// The lookup goes on to mise.toml. The broken lockfile adds no
	// refused dir.
	if f.Config != filepath.Join(dir, "mise.toml") || f.ConfigTarget != "" || f.LockTarget != "" {
		t.Errorf("Find = %+v", f)
	}
	if got := f.Refused(); !slices.Equal(got, []string{dir}) {
		t.Errorf("Refused = %v", got)
	}
}

func TestFindLoop(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "mise")
	a, b := filepath.Join(dir, "config.toml"), filepath.Join(home, "b.toml")
	link(t, b, a)
	link(t, a, b)
	_, err := Find(envOf(nil), home)
	if err == nil || !strings.Contains(err.Error(), a) {
		t.Errorf("Find = %v, want an error that names %s", err, a)
	}

	// A loop at the lockfile too.
	home = t.TempDir()
	dir = filepath.Join(home, ".config", "mise")
	write(t, filepath.Join(dir, "config.toml"), "")
	lock := filepath.Join(dir, "mise.lock")
	link(t, lock, lock)
	_, err = Find(envOf(nil), home)
	if err == nil || !strings.Contains(err.Error(), lock) {
		t.Errorf("Find = %v, want an error that names %s", err, lock)
	}
}

// findIn writes config into a fake default host dir and finds it.
func findIn(t *testing.T, config string) Files {
	t.Helper()
	home := t.TempDir()
	write(t, filepath.Join(home, ".config", "mise", "config.toml"), config)
	f, err := Find(envOf(nil), home)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestReadNoTools(t *testing.T) {
	for name, config := range map[string]string{
		"no tools":    "[settings]\nexperimental = true\n",
		"empty tools": "[tools]\n[env]\nX = \"1\"\n",
		"empty file":  "",
	} {
		t.Run(name, func(t *testing.T) {
			g, warn, err := Read(findIn(t, config))
			if err != nil || warn != "" || len(g.Tools) != 0 {
				t.Errorf("Read = %+v, %q, %v", g, warn, err)
			}
		})
	}
	g, warn, err := Read(Files{Dir: t.TempDir()})
	if err != nil || warn != "" || len(g.Tools) != 0 {
		t.Errorf("Read without host file = %+v, %q, %v", g, warn, err)
	}
}

func TestReadDropsSelf(t *testing.T) {
	const fork = "github:someone/stillsuit"
	for name, entry := range map[string]string{
		"string":     "\"github:apweisskopf/stillsuit\" = \"latest\"\n",
		"other case": "\"GitHub:APWeisskopf/Stillsuit\" = \"latest\"\n",
		"table":      "[tools.\"github:apweisskopf/stillsuit\"]\nversion = \"latest\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			// The entry goes last, as it can open a table.
			g, warn, err := Read(findIn(t, "[tools]\nnode = \"22\"\n\""+fork+"\" = \"1\"\n"+entry))
			if err != nil || warn != "" || !reflect.DeepEqual(g.Tools, map[string]any{"node": "22", fork: "1"}) {
				t.Errorf("Read = %+v, %q, %v", g, warn, err)
			}
			g, warn, err = Read(findIn(t, "[tools]\n"+entry))
			if err != nil || warn != "" || len(g.Tools) != 0 {
				t.Errorf("Read with stillsuit only = %+v, %q, %v", g, warn, err)
			}
		})
	}
}

func TestReadWarnings(t *testing.T) {
	const secret = "ghp_s3cr3tT0kenValue"
	cases := []struct {
		name, config, want string
	}{
		{"parse", "[tools]\nnode = \"22\"\nbroken = " + secret + "\n", "line 3"},
		{"duplicate", "[tools]\nnode = \"22\"\n\n\nnode = \"" + secret + "\"\n", "line 5"},
		{"not a table", "tools = \"" + secret + "\"\n", "not a table"},
		{"array of tables", "[[tools]]\nnode = \"" + secret + "\"\n", "not a table"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := findIn(t, tc.config)
			g, warn, err := Read(f)
			if err != nil || len(g.Tools) != 0 {
				t.Fatalf("Read = %+v, %v", g, err)
			}
			if !strings.Contains(warn, f.Config) || !strings.Contains(warn, tc.want) {
				t.Errorf("warning %q, want the file and %q", warn, tc.want)
			}
			if strings.Contains(warn, secret) || strings.Contains(warn, "broken") || strings.Count(warn, "\n") > 0 {
				t.Errorf("warning %q leaks file content", warn)
			}
		})
	}
	t.Run("unreadable", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads every file")
		}
		f := findIn(t, "[tools]\nnode = \""+secret+"\"\n")
		if err := os.Chmod(f.Config, 0); err != nil {
			t.Fatal(err)
		}
		g, warn, err := Read(f)
		if err != nil || len(g.Tools) != 0 || !strings.Contains(warn, f.Config) || strings.Contains(warn, secret) {
			t.Errorf("Read = %+v, %q, %v", g, warn, err)
		}
	})
}

func TestReadLock(t *testing.T) {
	t.Run("none", func(t *testing.T) {
		g, _, err := Read(findIn(t, "[tools]\nnode = \"22\"\n"))
		if err != nil || g.HasLock || g.Lock != nil {
			t.Errorf("Read = %+v, %v", g, err)
		}
	})
	t.Run("no tools, unreadable lock", func(t *testing.T) {
		f := findIn(t, "")
		write(t, f.Lock, "x")
		if err := os.Chmod(f.Lock, 0); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Read(f); err != nil {
			t.Errorf("Read = %v, want no lockfile read without tools", err)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads every file")
		}
		f := findIn(t, "[tools]\nnode = \"22\"\n")
		write(t, f.Lock, "x")
		if err := os.Chmod(f.Lock, 0); err != nil {
			t.Fatal(err)
		}
		_, _, err := Read(f)
		if err == nil || !strings.Contains(err.Error(), f.Lock) {
			t.Errorf("Read = %v, want an error that names %s", err, f.Lock)
		}
	})
}

const fullConfig = `[settings]
experimental = true

[env]
SECRET = "x"

[tools]
node = "22"
python = ["3.12", "3.11", "3.10"]
"npm:@scope/pkg" = "1.2.3"
"go:golang.org/x/tools/gopls" = "0.24.0"
ruby = { version = "3.3", os = ["linux", "macos"] }

[tools.rust]
version = "1.80"
postinstall = """
echo one
echo "two"
"""

[hooks]
enter = "echo hi"
`

func TestWrite(t *testing.T) {
	f := findIn(t, fullConfig)
	write(t, f.Lock, "lock\x00bytes\n")
	g, warn, err := Read(f)
	if err != nil || warn != "" {
		t.Fatalf("Read = %v, %q", err, warn)
	}
	dir := t.TempDir()
	if err := Write(dir, g); err != nil {
		t.Fatal(err)
	}

	wantTools := map[string]any{
		"node":                        "22",
		"python":                      []any{"3.12", "3.11", "3.10"},
		"npm:@scope/pkg":              "1.2.3",
		"go:golang.org/x/tools/gopls": "0.24.0",
		"ruby":                        map[string]any{"version": "3.3", "os": []any{"linux", "macos"}},
		"rust":                        map[string]any{"version": "1.80", "postinstall": "echo one\necho \"two\"\n"},
	}
	for _, d := range []string{SessionDir, InstallDir} {
		data, err := os.ReadFile(filepath.Join(dir, d, ConfigFile))
		if err != nil {
			t.Fatal(err)
		}
		// Only the [tools] table, parsed back to the same tools.
		var doc map[string]any
		if _, err := toml.Decode(string(data), &doc); err != nil {
			t.Fatalf("%s: %v\n%s", d, err, data)
		}
		if !reflect.DeepEqual(doc, map[string]any{"tools": wantTools}) {
			t.Errorf("%s/config.toml parses to %#v", d, doc)
		}
		if !strings.Contains(string(data), `"npm:@scope/pkg"`) {
			t.Errorf("%s/config.toml lacks the quoted key:\n%s", d, data)
		}
	}
	lock, err := os.ReadFile(filepath.Join(dir, InstallDir, LockFile))
	if err != nil || string(lock) != "lock\x00bytes\n" {
		t.Errorf("lockfile copy = %q, %v", lock, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, SessionDir, LockFile)); !os.IsNotExist(err) {
		t.Errorf("session dir has a lockfile: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, SessionDir)); len(entries) != 1 {
		t.Errorf("session dir holds %d files, want 1", len(entries))
	}

	for _, p := range []string{SessionDir, InstallDir} {
		if fi, err := os.Stat(filepath.Join(dir, p)); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s mode = %v, %v, want 0700", p, fi.Mode().Perm(), err)
		}
	}
	for _, p := range []string{
		filepath.Join(SessionDir, ConfigFile),
		filepath.Join(InstallDir, ConfigFile),
		filepath.Join(InstallDir, LockFile),
	} {
		if fi, err := os.Stat(filepath.Join(dir, p)); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, %v, want 0600", p, fi.Mode().Perm(), err)
		}
	}
}

func TestWriteLocalLockName(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "mise")
	write(t, filepath.Join(dir, "config.local.toml"), "[tools]\nnode = \"22\"\n")
	write(t, filepath.Join(dir, "mise.local.lock"), "local")
	write(t, filepath.Join(dir, "mise.lock"), "other")
	f, err := Find(envOf(nil), home)
	if err != nil {
		t.Fatal(err)
	}
	g, _, err := Read(f)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := Write(out, g); err != nil {
		t.Fatal(err)
	}
	if lock, err := os.ReadFile(filepath.Join(out, InstallDir, "mise.lock")); err != nil || string(lock) != "local" {
		t.Errorf("lockfile copy = %q, %v", lock, err)
	}
}

func TestWriteNoTools(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, Global{Lock: []byte("x"), HasLock: true}); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("Write without tools wrote %d entries", len(entries))
	}
}

func TestWriteFails(t *testing.T) {
	g := Global{Tools: map[string]any{"node": "22"}, Lock: []byte("x"), HasLock: true}
	dir := t.TempDir()
	// A dir where the lockfile copy goes.
	if err := os.MkdirAll(filepath.Join(dir, InstallDir, LockFile), 0o700); err != nil {
		t.Fatal(err)
	}
	err := Write(dir, g)
	if want := filepath.Join(dir, InstallDir, LockFile); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Write = %v, want an error that names %s", err, want)
	}

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o700) })
		err := Write(dir, g)
		if want := filepath.Join(dir, SessionDir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Write = %v, want an error that names %s", err, want)
		}
	}
}
