package app

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"stillsuit/internal/claudedir"
	"stillsuit/internal/session"
)

// ad parses --add-dir values for the tests, which have no bad ones.
func ad(values ...string) []AddedDir {
	out, err := parseAddDirs(values)
	if err != nil {
		panic(err)
	}
	return out
}

// mustPlan is planAddedDirs for tests with valid dirs.
func mustPlan(project string, dirs []AddedDir) []AddedDir {
	out, err := planAddedDirs(project, dirs)
	if err != nil {
		panic(err)
	}
	return out
}

// absAd is ad for absolute paths, which count as resolved.
func absAd(values ...string) []AddedDir {
	out := ad(values...)
	for i := range out {
		out[i].Path = out[i].Given
	}
	return out
}

func TestParseDirMode(t *testing.T) {
	tests := []struct {
		value, path, mode string
		// errs are the parts of the error, none for a good value.
		errs []string
	}{
		{value: "/a", path: "/a", mode: "ro"},
		{value: "/a:ro", path: "/a", mode: "ro"},
		{value: "/a:rw", path: "/a", mode: "rw"},
		{value: "~/a:rw", path: "~/a", mode: "rw"},
		{value: "../a/:ro", path: "../a/", mode: "ro"},
		{value: "/a:", errs: []string{"/a:", "bad mode", "ro and rw"}},
		{value: "/a:RO", errs: []string{"bad mode", "ro and rw"}},
		{value: "/a:Rw", errs: []string{"bad mode"}},
		{value: "/a:x", errs: []string{"bad mode"}},
		{value: "/a:ro ", errs: []string{"bad mode"}},
		{value: "/a:b", errs: []string{"bad mode"}},
		{value: ":ro", errs: []string{"path is empty"}},
		{value: ":rw", errs: []string{"path is empty"}},
		{value: ":", errs: []string{"bad mode"}},
		{value: "", errs: []string{"path is empty"}},
		// The last ':' is the mode, a ':' left in the path stays there.
		{value: "/a:b:ro", path: "/a:b", mode: "ro"},
		{value: "/a:b:rw", path: "/a:b", mode: "rw"},
		{value: "/a:ro:rw", path: "/a:ro", mode: "rw"},
	}
	for _, tc := range tests {
		path, mode, err := ParseDirMode(tc.value)
		if tc.errs != nil {
			if err == nil {
				t.Errorf("%q accepted as %q %q", tc.value, path, mode)
				continue
			}
			for _, w := range tc.errs {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%q: error %q misses %q", tc.value, err, w)
				}
			}
			continue
		}
		if err != nil || path != tc.path || mode != tc.mode {
			t.Errorf("%q: got %q %q %v, want %q %q", tc.value, path, mode, err, tc.path, tc.mode)
		}
	}
}

func TestPlanAddedDirs(t *testing.T) {
	const proj = "/w/proj"
	d := func(p, mode string) AddedDir { return AddedDir{Value: p + ":" + mode, Given: p, Path: p, Mode: mode} }
	want := func(p, mode string, mount, claude bool) AddedDir {
		return AddedDir{Value: p + ":" + mode, Given: p, Path: p, Mode: mode, Mount: mount, ClaudeArg: claude}
	}
	tests := []struct {
		name string
		// proj is the project dir. Empty means the default.
		proj string
		in   []AddedDir
		want []AddedDir
	}{
		{"none", "", nil, nil},
		{"equal to project, ro", "", []AddedDir{d(proj, "ro")}, []AddedDir{want(proj, "ro", false, false)}},
		{"equal to project, rw", "", []AddedDir{d(proj, "rw")}, []AddedDir{want(proj, "rw", false, false)}},
		{
			"equal to project in both modes is no error",
			"",
			[]AddedDir{d(proj, "ro"), d(proj, "rw")},
			[]AddedDir{want(proj, "ro", false, false)},
		},
		{"sibling ro", "", []AddedDir{d("/w/other", "ro")}, []AddedDir{want("/w/other", "ro", true, true)}},
		{"sibling rw", "", []AddedDir{d("/w/other", "rw")}, []AddedDir{want("/w/other", "rw", true, true)}},
		{"prefix is not inside", "", []AddedDir{d("/w/proj2", "ro")}, []AddedDir{want("/w/proj2", "ro", true, true)}},
		{
			"given twice with the same mode",
			"",
			[]AddedDir{d("/w/other", "ro"), d("/w/other", "ro")},
			[]AddedDir{want("/w/other", "ro", true, true)},
		},
		{"inside project, rw like the project", "", []AddedDir{d("/w/proj/sub", "rw")}, []AddedDir{want("/w/proj/sub", "rw", false, true)}},
		{"inside project, ro on top", "", []AddedDir{d("/w/proj/sub", "ro")}, []AddedDir{want("/w/proj/sub", "ro", true, true)}},
		{"contains project, ro", "", []AddedDir{d("/w", "ro")}, []AddedDir{want("/w", "ro", true, true)}},
		{"contains project, rw", "", []AddedDir{d("/w", "rw")}, []AddedDir{want("/w", "rw", true, true)}},
		{
			"inside another added dir with the same mode, either order",
			"",
			[]AddedDir{d("/x/a/b", "ro"), d("/x/a", "ro"), d("/x/a/c", "ro")},
			[]AddedDir{want("/x/a/b", "ro", false, true), want("/x/a", "ro", true, true), want("/x/a/c", "ro", false, true)},
		},
		{
			"inside another added dir with another mode, either order",
			"",
			[]AddedDir{d("/x/a/b", "rw"), d("/x/a", "ro")},
			[]AddedDir{want("/x/a/b", "rw", true, true), want("/x/a", "ro", true, true)},
		},
		{
			"the nearest dir decides, not the outer ones",
			"",
			[]AddedDir{d("/x", "rw"), d("/x/a", "ro"), d("/x/a/b", "ro"), d("/x/a/c", "rw")},
			[]AddedDir{
				want("/x", "rw", true, true), want("/x/a", "ro", true, true),
				want("/x/a/b", "ro", false, true), want("/x/a/c", "rw", true, true),
			},
		},
		{
			"inside the project, the project counts as the nearest rw dir",
			"/w/x/p",
			[]AddedDir{d("/w", "ro"), d("/w/x/p/s", "ro"), d("/w/x/p/t", "rw")},
			[]AddedDir{want("/w", "ro", true, true), want("/w/x/p/s", "ro", true, true), want("/w/x/p/t", "rw", false, true)},
		},
		{
			"contains the project and is inside another added dir",
			"/w/x/p",
			[]AddedDir{d("/w", "rw"), d("/w/x", "rw")},
			[]AddedDir{want("/w", "rw", true, true), want("/w/x", "rw", false, true)},
		},
		{
			"inside an added dir that contains the project, the same mode",
			"",
			[]AddedDir{d("/w", "ro"), d("/w/other", "ro")},
			[]AddedDir{want("/w", "ro", true, true), want("/w/other", "ro", false, true)},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.proj
			if p == "" {
				p = proj
			}
			got, err := planAddedDirs(p, tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestPlanAddedDirsKeepsFirstGiven(t *testing.T) {
	got, err := planAddedDirs("/p", []AddedDir{{Given: "../o", Path: "/o", Mode: "ro"}, {Given: "/o", Path: "/o", Mode: "ro"}})
	if err != nil || len(got) != 1 || got[0].Given != "../o" {
		t.Errorf("got %+v, %v", got, err)
	}
}

// The same dir in two modes is the only overlap error, and the message names
// both values.
func TestPlanAddedDirsTwoModes(t *testing.T) {
	_, err := planAddedDirs("/w/proj", []AddedDir{
		{Value: "/o:ro", Given: "/o", Path: "/o", Mode: "ro"},
		{Value: "/o/../o:rw", Given: "/o/../o", Path: "/o", Mode: "rw"},
	})
	if err == nil || !strings.Contains(err.Error(), "/o:ro") || !strings.Contains(err.Error(), "/o/../o:rw") {
		t.Errorf("err = %v", err)
	}
}

func TestDirMounts(t *testing.T) {
	const proj = "/home/u/w/proj"
	type m struct {
		path string
		ro   bool
	}
	tests := []struct {
		name  string
		added []string
		want  []m
	}{
		{"none", nil, []m{{proj, false}}},
		{"ro sibling is a plain ro mount", []string{"/home/u/w/a"}, []m{{proj, false}, {"/home/u/w/a", true}}},
		{"rw sibling is a plain rw mount", []string{"/home/u/w/a:rw"}, []m{{proj, false}, {"/home/u/w/a", false}}},
		{
			"same depth: the project first, then the given order",
			[]string{"/home/u/w/b", "/home/u/w/a:rw", "/home/u/x/y"},
			[]m{{proj, false}, {"/home/u/w/b", true}, {"/home/u/w/a", false}, {"/home/u/x/y", true}},
		},
		{"rw parent replaces the project mount", []string{"/home/u/w:rw"}, []m{{"/home/u/w", false}}},
		{"ro parent: the project on top, rw", []string{"/home/u/w"}, []m{{"/home/u/w", true}, {proj, false}}},
		{
			"ro parent given after a deeper dir: parents first",
			[]string{"/home/u/w/proj/sub", "/home/u/w", "/home/u/z"},
			[]m{{"/home/u/w", true}, {"/home/u/z", true}, {proj, false}, {"/home/u/w/proj/sub", true}},
		},
		{
			"a rw dir below a ro dir that holds the project",
			[]string{"/home/u/w/a:rw", "/home/u/w"},
			[]m{{"/home/u/w", true}, {proj, false}, {"/home/u/w/a", false}},
		},
		{
			"a ro dir inside the rw project goes on top",
			[]string{"/home/u/w/proj/sub"},
			[]m{{proj, false}, {"/home/u/w/proj/sub", true}},
		},
		{
			"a rw dir inside a rw parent of the project is visible through it",
			[]string{"/home/u/w:rw", "/home/u/w/a:rw"},
			[]m{{"/home/u/w", false}},
		},
	}
	for _, tc := range tests {
		dirs, err := planAddedDirs(proj, absAd(tc.added...))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		var got []m
		for _, mt := range dirMounts(proj, dirs) {
			if mt.Host != mt.Container {
				t.Errorf("%s: mount %+v", tc.name, mt)
			}
			got = append(got, m{mt.Host, mt.ReadOnly})
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The project dir is inside a ro dir that is inside a rw dir. The nearest
// dir of the project is the ro one, so it gets its own mount.
func TestDirMountsProjectInsideRoInsideRw(t *testing.T) {
	const proj = "/h/a/b/proj"
	dirs, err := planAddedDirs(proj, absAd("/h/a:rw", "/h/a/b:ro"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, mt := range dirMounts(proj, dirs) {
		got = append(got, mt.Host+":"+strconv.FormatBool(mt.ReadOnly))
	}
	if want := []string{"/h/a:false", "/h/a/b:true", proj + ":false"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// addDirFixture makes a home with a project, a sibling, a file, a refused
// dir and a symlink to the sibling. Paths are resolved.
func addDirFixture(t *testing.T) (home, proj, cfg string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(root, "home")
	proj = filepath.Join(home, "work", "proj")
	cfg = filepath.Join(home, ".config", "stillsuit")
	for _, d := range []string{
		proj,
		filepath.Join(proj, "sub"),
		filepath.Join(home, "work", "other"),
		filepath.Join(home, ".ssh"),
		cfg,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "work", "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "work", "other"), filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(home, "sshlink")); err != nil {
		t.Fatal(err)
	}
	return home, proj, cfg
}

func TestResolveAddDirs(t *testing.T) {
	home, proj, cfg := addDirFixture(t)
	other := filepath.Join(home, "work", "other")
	tests := []struct {
		given string
		want  string
	}{
		{"../other", other},
		{"~/work/other", other},
		{"~/link", other},
		{other + "/", other},
		{"sub", filepath.Join(proj, "sub")},
		{".", proj},
	}
	for _, tc := range tests {
		got, err := resolveAddDirs(ad(tc.given), proj, home, cfg, nil)
		if err != nil {
			t.Errorf("%s: %v", tc.given, err)
			continue
		}
		if len(got) != 1 || got[0].Path != tc.want || got[0].Given != tc.given {
			t.Errorf("%s: got %+v, want path %s", tc.given, got, tc.want)
		}
	}
}

func TestResolveAddDirsRelativeToResolvedCwd(t *testing.T) {
	home, proj, cfg := addDirFixture(t)
	// The current dir is reached by a symlink in another dir. ".." must
	// mean the parent of the real dir, as in the shell.
	cwd := filepath.Join(home, "projlink")
	if err := os.Symlink(proj, cwd); err != nil {
		t.Fatal(err)
	}
	got, err := resolveAddDirs(ad("../other"), cwd, home, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "work", "other"); got[0].Path != want {
		t.Errorf("got %s, want %s", got[0].Path, want)
	}
}

func TestResolveAddDirsErrors(t *testing.T) {
	home, proj, cfg := addDirFixture(t)
	tests := []struct {
		given string
		// want are the parts the message must have.
		want []string
	}{
		{"~user/x", []string{"--add-dir ~user/x", "~user"}},
		{"~", []string{"--add-dir ~", home, "home dir"}},
		{"../missing", []string{"--add-dir ../missing", "no such dir"}},
		{"../file", []string{"--add-dir ../file", "not a dir"}},
		{"~/.ssh", []string{"--add-dir ~/.ssh", filepath.Join(home, ".ssh"), "overlaps"}},
		{"~/.config/stillsuit", []string{"--add-dir ~/.config/stillsuit", "overlaps"}},
		{"../..", []string{"--add-dir ../..", "contains the home dir"}},
		{"~/.ssh/", []string{"--add-dir ~/.ssh/", "overlaps"}},
		{"~/sshlink", []string{"--add-dir ~/sshlink", filepath.Join(home, ".ssh"), "overlaps"}},
		{"~/.config", []string{"--add-dir ~/.config", "stillsuit config"}},
	}
	for _, tc := range tests {
		_, err := resolveAddDirs(ad("../other", tc.given), proj, home, cfg, nil)
		if err == nil {
			t.Errorf("%s accepted", tc.given)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: error %q misses %q", tc.given, err, w)
			}
		}
	}
}

func TestRunRefusesBadAddDirBeforeAnyStep(t *testing.T) {
	locked := os.Geteuid() != 0
	for _, dir := range []string{"missing", "~/.ssh", "~user/x", "afile", "locked/inner"} {
		if dir == "locked/inner" && !locked {
			continue
		}
		r := &recorder{}
		r.home = t.TempDir()
		if err := os.Mkdir(filepath.Join(r.home, ".ssh"), 0o700); err != nil {
			t.Fatal(err)
		}
		proj := t.TempDir()
		if err := os.WriteFile(filepath.Join(proj, "afile"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// A dir that cannot be searched, so resolving a path in it fails
		// with permission denied.
		if err := os.MkdirAll(filepath.Join(proj, "locked", "inner"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(proj, "locked"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(proj, "locked"), 0o755) })
		code, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), Options{
			ConfigDir: t.TempDir(), Home: r.home, ProjectDir: proj, AddDirs: []string{dir},
		})
		if err == nil || code != 2 || !strings.Contains(err.Error(), "--add-dir "+dir) {
			t.Errorf("%s: code=%d err=%v", dir, code, err)
		}
		if len(r.events) != 0 {
			t.Errorf("%s: events: %v", dir, r.events)
		}
	}
}

// A refused dir that is a symlink to another place is refused there too,
// and so is a parent of that place.
func TestResolveAddDirsRefusedDirIsSymlink(t *testing.T) {
	home, proj, cfg := addDirFixture(t)
	elsewhere := filepath.Join(filepath.Dir(home), "elsewhere")
	if err := os.MkdirAll(filepath.Join(elsewhere, "aws"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "aws"), filepath.Join(home, ".aws")); err != nil {
		t.Fatal(err)
	}
	for _, given := range []string{elsewhere, filepath.Join(elsewhere, "aws")} {
		_, err := resolveAddDirs(ad(given), proj, home, cfg, nil)
		if err == nil || !strings.Contains(err.Error(), "overlaps") {
			t.Errorf("%s: err=%v", given, err)
		}
	}
}

func TestRelateByStat(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(root, "a")
	ab := filepath.Join(a, "b")
	if err := os.MkdirAll(ab, 0o755); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		p, dir       string
		same, inside bool
	}{
		{a, a, true, false},
		{ab, a, false, true},
		{filepath.Join(ab, "missing"), a, false, true},
		{a, ab, false, false},
		{filepath.Join(root, "ab"), a, false, false},
		{ab, filepath.Join(root, "missing"), false, false},
	}
	for _, tc := range tests {
		same, inside := relateByStat(tc.p, tc.dir)
		if same != tc.same || inside != tc.inside {
			t.Errorf("relateByStat(%s, %s) = %v, %v, want %v, %v", tc.p, tc.dir, same, inside, tc.same, tc.inside)
		}
	}
}

func TestOnDiskNameWith(t *testing.T) {
	// A fake case-insensitive filesystem: the listing holds the names on
	// disk, and paths that differ only in case are the same file.
	listing := map[string][]string{
		"/":                 {"Users", "tmp"},
		"/Users":            {"u"},
		"/Users/u":          {"Projects", "projects-old", "Repos"},
		"/Users/u/Projects": {"app"},
		"/Users/u/Repos":    {"x"},
		"/Users/u/Repos/x":  {},
	}
	list := func(dir string) ([]string, error) {
		names, ok := listing[dir]
		if !ok {
			return nil, os.ErrPermission
		}
		return names, nil
	}
	same := func(a, b string) bool { return strings.EqualFold(a, b) }
	exists := func(string) bool { return true }
	tests := []struct{ p, want string }{
		{"/", "/"},
		{"/Users/u/Projects/app", "/Users/u/Projects/app"},
		{"/users/U/projects/APP", "/Users/u/Projects/app"},
		{"/Users/u/repos/x", "/Users/u/Repos/x"},
		{"/Users/u/repos/x/", "/Users/u/Repos/x"},
		// No match: the rest is kept as given.
		{"/Users/u/missing/Sub", "/Users/u/missing/Sub"},
		// Not listable: the rest is kept as given.
		{"/users/u/Projects/app/Docs", "/Users/u/Projects/app/Docs"},
		{"/Users/u/Repos/x/y", "/Users/u/Repos/x/y"},
	}
	for _, tc := range tests {
		if got := onDiskNameWith(tc.p, list, same, exists); got != tc.want {
			t.Errorf("onDiskNameWith(%s) = %s, want %s", tc.p, got, tc.want)
		}
	}
}

func TestOnDiskNameExactNameNeedsNoStat(t *testing.T) {
	list := func(dir string) ([]string, error) {
		return map[string][]string{"/": {"a", "A"}, "/a": {"b"}}[dir], nil
	}
	same := func(a, b string) bool {
		t.Errorf("same(%s, %s) called for an exact name", a, b)
		return false
	}
	exists := func(string) bool { return true }
	if got := onDiskNameWith("/a/b", list, same, exists); got != "/a/b" {
		t.Errorf("got %s", got)
	}
}

// A parent with mode 711 can be searched but not listed. Its child keeps
// the name as given, the parts below it are still spelled as on disk.
func TestOnDiskNameUnlistableParent(t *testing.T) {
	listing := map[string][]string{
		"/":                   {"Users"},
		"/Users":              {"u"},
		"/Users/u/Locked/Sub": {"app"},
	}
	list := func(dir string) ([]string, error) {
		names, ok := listing[dir]
		if !ok {
			return nil, os.ErrPermission
		}
		return names, nil
	}
	same := func(a, b string) bool { return strings.EqualFold(a, b) }
	exists := func(string) bool { return true }
	if got := onDiskNameWith("/users/U/Locked/Sub/APP", list, same, exists); got != "/Users/u/Locked/Sub/app" {
		t.Errorf("got %s", got)
	}
}

// On a case-sensitive filesystem the case swapped name does not exist, so
// no dir is listed.
func TestOnDiskNameCaseSensitiveNeedsNoListing(t *testing.T) {
	list := func(dir string) ([]string, error) {
		t.Errorf("list(%s) called on a case-sensitive filesystem", dir)
		return nil, nil
	}
	same := func(a, b string) bool { return false }
	exists := func(p string) bool { return p == "/a/B" }
	if got := onDiskNameWith("/a/B/1", list, same, exists); got != "/a/B/1" {
		t.Errorf("got %s", got)
	}
}

func TestOnDiskNameKeepsResolvedPath(t *testing.T) {
	_, proj, _ := addDirFixture(t)
	if got := onDiskName(proj); got != proj {
		t.Errorf("onDiskName(%s) = %s", proj, got)
	}
}

// caseInsensitive reports whether dir is on a case-insensitive filesystem,
// such as the default APFS on macOS.
func caseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "casetest"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(dir, "CASETEST"))
	return err == nil
}

func TestCaseVariantsOnCaseInsensitiveFS(t *testing.T) {
	home, proj, cfg := addDirFixture(t)
	if !caseInsensitive(t, filepath.Dir(home)) {
		t.Skip("the temp filesystem is case-sensitive")
	}
	if err := os.MkdirAll(filepath.Join(home, "Library", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	homeUpper := filepath.Join(filepath.Dir(home), "HOME")
	for _, given := range []string{"~/.SSH", "~/library", homeUpper, "~/.CONFIG", "~/.Config/Stillsuit"} {
		if _, err := resolveAddDirs(ad(given), proj, home, cfg, nil); err == nil {
			t.Errorf("%s accepted", given)
		}
	}
	for _, p := range []string{filepath.Join(home, "LIBRARY", "x"), homeUpper, filepath.Join(home, ".SSH")} {
		if err := checkProjectDir(p, home, cfg, nil); err == nil {
			t.Errorf("project %s accepted", p)
		}
	}

	got, err := resolveAddDirs(ad("../PROJ", "../other", "../OTHER", "SUB:rw"), proj, home, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %+v, want 3 dirs", got)
	}
	if got[0].Given != "../PROJ" || got[0].Mount || got[0].ClaudeArg {
		t.Errorf("project in another case: %+v", got[0])
	}
	if got[1].Given != "../other" || !got[1].Mount {
		t.Errorf("other: %+v", got[1])
	}
	if got[2].Given != "SUB" || got[2].Mode != "rw" || got[2].Mount || !got[2].ClaudeArg {
		t.Errorf("sub in another case: %+v", got[2])
	}

	// Every path is spelled as on disk, so the mounts and claude's
	// --add-dir name dirs that exist in the container.
	other := filepath.Join(home, "work", "other")
	if got[1].Path != other || got[2].Path != filepath.Join(proj, "sub") {
		t.Errorf("paths not as on disk: %+v", got)
	}
	projUpper := filepath.Join(home, "WORK", "PROJ")
	if p, err := resolveProject(projUpper); err != nil || p != proj {
		t.Errorf("resolveProject(%s) = %s, %v, want %s", projUpper, p, err, proj)
	}
	got, err = resolveAddDirs(ad("~/Work/Proj/Sub", "~/WORK", "~/work/OTHER"), projUpper, home, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []AddedDir{
		// A plain dir is ro, so it gets its own mount inside the rw project dir.
		{Value: "~/Work/Proj/Sub", Given: "~/Work/Proj/Sub", Mode: "ro", Path: filepath.Join(proj, "sub"), Mount: true, ClaudeArg: true},
		{Value: "~/WORK", Given: "~/WORK", Mode: "ro", Path: filepath.Join(home, "work"), Mount: true, ClaudeArg: true},
		{Value: "~/work/OTHER", Given: "~/work/OTHER", Mode: "ro", Path: other, ClaudeArg: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestRunRefusesAddDirBadPathForPodman(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	dir := filepath.Join(t.TempDir(), "a,b")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	code, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(), AddDirs: []string{dir},
	})
	if err == nil || code != 1 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if !contains(r.events, "session") || contains(r.events, "ghtoken") || contains(r.events, "run") {
		t.Errorf("events: %v", r.events)
	}
}

func TestAddDirClaudeArgs(t *testing.T) {
	dirs, err := planAddedDirs("/w/proj", absAd(
		"/x/b:rw", "/w/proj", "/w/proj/sub", "/w/proj:rw", "/w:rw", "/w/a",
	))
	if err != nil {
		t.Fatal(err)
	}
	// The mode is not told to claude, the project dir gets no arg.
	want := []string{"--add-dir=/x/b", "--add-dir=/w/proj/sub", "--add-dir=/w", "--add-dir=/w/a"}
	if got := addDirClaudeArgs(dirs); !reflect.DeepEqual(got, want) {
		t.Errorf("claude args %q, want %q", got, want)
	}
	if addDirClaudeArgs(nil) != nil {
		t.Error("no dirs should give nil")
	}
}

func TestRunPassesAddedDirs(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(base, "w")
	proj := filepath.Join(parent, "proj")
	other := filepath.Join(base, "other")
	for _, d := range []string{proj, other, filepath.Join(proj, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	st := r.steps(t, newCA(t))
	st.claudeDir = func(context.Context, *session.Session, []string, claudedir.MCP) (session.Contribution, error) {
		return session.Contribution{ClaudeArgs: []string{"--model", "m"}}, nil
	}
	_, err = run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: proj,
		AddDirs:    []string{"../../other", ".", "sub", parent},
		ClaudeArgs: []string{"-p", "hi"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// All dirs are ro. Depth order, the project dir first at its depth. sub
	// is ro inside the rw project dir, so it has its own mount.
	wantMounts := []session.Mount{
		{Host: other, Container: other, ReadOnly: true},
		{Host: parent, Container: parent, ReadOnly: true},
		{Host: proj, Container: proj},
		{Host: filepath.Join(proj, "sub"), Container: filepath.Join(proj, "sub"), ReadOnly: true},
	}
	if !reflect.DeepEqual(r.spec.DirMounts, wantMounts) {
		t.Errorf("DirMounts %+v, want %+v", r.spec.DirMounts, wantMounts)
	}
	// The preflight gets the project dir and every added dir, resolved, and
	// the Claude project dir that is mounted read-write.
	claudeProj := filepath.Join(r.home, ".claude", "projects", claudedir.ProjectDirName(proj))
	if want := []string{proj, other, proj, filepath.Join(proj, "sub"), parent, claudeProj}; !reflect.DeepEqual(r.writable, want) {
		t.Errorf("writable %q, want %q", r.writable, want)
	}
	wantArgs := []string{"--model", "m", "--add-dir=" + other, "--add-dir=" + filepath.Join(proj, "sub"), "--add-dir=" + parent}
	if !reflect.DeepEqual(r.spec.Contribution.ClaudeArgs, wantArgs) {
		t.Errorf("claude args %q, want %q", r.spec.Contribution.ClaudeArgs, wantArgs)
	}
	if !reflect.DeepEqual(r.spec.ClaudeArgs, []string{"-p", "hi"}) {
		t.Errorf("developer args %q", r.spec.ClaudeArgs)
	}
}

// runDirs runs the start with --add-dir values and returns the recorder, the
// stderr text, the exit code and the error. Relative values are relative to
// the project dir, which is base/w/proj.
func runDirs(t *testing.T, values ...string) (r *recorder, base, stderr string, code int, err error) {
	t.Helper()
	r = &recorder{}
	r.home = t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(root, "w", "proj")
	for _, d := range []string{proj, filepath.Join(root, "other"), filepath.Join(root, "a:b")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var buf strings.Builder
	code, err = run(t.Context(), t.Context(), r.steps(t, newCA(t)), Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: proj, AddDirs: values, Stderr: &buf,
	})
	return r, root, buf.String(), code, err
}

// The mode suffix errors end the start before any step. A ':' left in the
// path is a refused dir, exit 1, like a ',' is.
func TestRunModeSuffixErrors(t *testing.T) {
	tests := []struct {
		value string
		code  int
		want  string
	}{
		{"../other:", 2, "bad mode"},
		{"../other:RO", 2, "bad mode"},
		{"../other:x", 2, "ro and rw"},
		{":ro", 2, "path is empty"},
		{"../../a:b:ro", 1, "':'"},
	}
	for _, tc := range tests {
		r, _, _, code, err := runDirs(t, tc.value)
		if err == nil || code != tc.code || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: code=%d err=%v", tc.value, code, err)
		}
		if tc.code == 2 && len(r.events) != 0 {
			t.Errorf("%s: events: %v", tc.value, r.events)
		}
		if contains(r.events, "run") {
			t.Errorf("%s: container ran", tc.value)
		}
	}
}

// Plain, :ro and :rw all work. The mode is told to podman only, not to
// claude.
func TestRunModeSuffixMounts(t *testing.T) {
	for _, tc := range []struct {
		suffix string
		ro     bool
	}{{"", true}, {":ro", true}, {":rw", false}} {
		r, base, _, code, err := runDirs(t, "../../other"+tc.suffix)
		if err != nil || code != 0 {
			t.Fatalf("%q: code=%d err=%v", tc.suffix, code, err)
		}
		other := filepath.Join(base, "other")
		proj := filepath.Join(base, "w", "proj")
		want := []session.Mount{{Host: other, Container: other, ReadOnly: tc.ro}, {Host: proj, Container: proj}}
		// other is one level up from w, so it comes first.
		if !reflect.DeepEqual(r.spec.DirMounts, want) {
			t.Errorf("%q: mounts %+v, want %+v", tc.suffix, r.spec.DirMounts, want)
		}
		// The preflight and the guard get the path without the mode.
		if want := []string{"../../other"}; !reflect.DeepEqual(r.preflightDirs, want) {
			t.Errorf("%q: preflight dirs %q, want %q", tc.suffix, r.preflightDirs, want)
		}
		if got, want := r.spec.Contribution.ClaudeArgs, []string{"--add-dir=" + other}; !reflect.DeepEqual(got, want) {
			t.Errorf("%q: claude args %q, want %q", tc.suffix, got, want)
		}
		if !strings.Contains(r.log.String(), "added dir "+other+" mode="+map[bool]string{true: "ro", false: "rw"}[tc.ro]+" mount=true claude=true") {
			t.Errorf("%q: log %q", tc.suffix, r.log.String())
		}
	}
}

// The project dir in any mode is a no-op with a notice. It is no error.
func TestRunProjectDirNotice(t *testing.T) {
	for _, v := range []string{".", ".:ro", ".:rw", "../proj:rw"} {
		r, base, stderr, code, err := runDirs(t, v)
		if err != nil || code != 0 {
			t.Fatalf("%s: code=%d err=%v", v, code, err)
		}
		proj := filepath.Join(base, "w", "proj")
		if want := "stillsuit: " + proj + " is the project dir, always read-write\n"; !strings.Contains(stderr, want) {
			t.Errorf("%s: stderr %q lacks %q", v, stderr, want)
		}
		if want := []session.Mount{{Host: proj, Container: proj}}; !reflect.DeepEqual(r.spec.DirMounts, want) {
			t.Errorf("%s: mounts %+v", v, r.spec.DirMounts)
		}
		if len(r.spec.Contribution.ClaudeArgs) != 0 {
			t.Errorf("%s: claude args %q", v, r.spec.Contribution.ClaudeArgs)
		}
	}
	// A project dir under home shows as ~.
	r := &recorder{}
	r.home = t.TempDir()
	home, err := filepath.EvalSymlinks(r.home)
	if err != nil {
		t.Fatal(err)
	}
	// The project path is resolved, so home must be too.
	r.home = home
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	code, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: proj, AddDirs: []string{"."}, Stderr: &buf,
	})
	if err != nil || code != 0 {
		t.Fatalf("home: code=%d err=%v", code, err)
	}
	if want := "stillsuit: ~/proj is the project dir, always read-write\n"; !strings.Contains(buf.String(), want) {
		t.Errorf("home: stderr %q lacks %q", buf.String(), want)
	}
	// Twice, in both modes: still one notice and no error.
	_, _, stderr, code, err := runDirs(t, ".:ro", ".:rw")
	if err != nil || code != 0 || strings.Count(stderr, "is the project dir") != 1 {
		t.Errorf("twice: code=%d err=%v stderr=%q", code, err, stderr)
	}
}

func TestRunSameDirTwice(t *testing.T) {
	r, _, _, code, err := runDirs(t, "../../other", "../../other:ro")
	if err != nil || code != 0 || len(r.spec.DirMounts) != 2 {
		t.Errorf("same mode: code=%d err=%v mounts=%+v", code, err, r.spec.DirMounts)
	}
	r, _, _, code, err = runDirs(t, "../../other", "../../other:rw")
	if code != 2 || err == nil || !strings.Contains(err.Error(), "../../other:rw") || !strings.Contains(err.Error(), "../../other ") {
		t.Errorf("modes differ: code=%d err=%v", code, err)
	}
	if len(r.events) != 0 {
		t.Errorf("events: %v", r.events)
	}
}

// The mount order with the project dir inside a ro dir and a rw dir inside
// the project dir.
func TestRunMountOrderProjectInsideRoDir(t *testing.T) {
	r, base, _, code, err := runDirs(t, "..", "../../other:rw")
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	w, proj, other := filepath.Join(base, "w"), filepath.Join(base, "w", "proj"), filepath.Join(base, "other")
	want := []session.Mount{
		{Host: w, Container: w, ReadOnly: true},
		{Host: other, Container: other},
		{Host: proj, Container: proj},
	}
	if !reflect.DeepEqual(r.spec.DirMounts, want) {
		t.Errorf("mounts %+v, want %+v", r.spec.DirMounts, want)
	}
	// A rw dir that contains the project dir has no project mount.
	r, base, _, code, err = runDirs(t, "..:rw")
	w = filepath.Join(base, "w")
	if err != nil || code != 0 || !reflect.DeepEqual(r.spec.DirMounts, []session.Mount{{Host: w, Container: w}}) {
		t.Errorf("rw parent: code=%d err=%v mounts=%+v", code, err, r.spec.DirMounts)
	}
}

// The mount order feeds the NFS check, so a mount nested in a ro dir counts
// the dirs on its way like any other outer mount.
func TestCheckNFSNestedInRoDir(t *testing.T) {
	outer := mkdirMode(t, filepath.Join(t.TempDir(), "w"), 0o755)
	mid := mkdirMode(t, filepath.Join(outer, "mid"), 0o700)
	proj := mkdirMode(t, filepath.Join(mid, "proj"), 0o755)
	dirs, err := planAddedDirs(proj, absAd(outer))
	if err != nil {
		t.Fatal(err)
	}
	mounts := dirMounts(proj, dirs)
	if len(mounts) != 2 || mounts[0].Host != outer || !mounts[0].ReadOnly || mounts[1].Host != proj {
		t.Fatalf("mounts %+v", mounts)
	}
	var asked []string
	err = checkNFS(mounts, allNFS(&asked))
	if err == nil || !strings.HasSuffix(err.Error(), "chmod go+x "+mid) {
		t.Errorf("err = %v, want only %s", err, mid)
	}
	mkdirMode(t, mid, 0o711)
	if err := checkNFS(mounts, allNFS(&asked)); err != nil {
		t.Errorf("mode 0711: %v", err)
	}
}
