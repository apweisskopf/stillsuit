package app

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"stillsuit/internal/claudedir"
	"stillsuit/internal/session"
)

func TestPlanAddedDirs(t *testing.T) {
	const proj = "/w/proj"
	d := func(p string) AddedDir { return AddedDir{Given: p, Path: p} }
	want := func(p string, mount, claude bool) AddedDir {
		return AddedDir{Given: p, Path: p, Mount: mount, ClaudeArg: claude}
	}
	tests := []struct {
		name string
		// proj is the project dir. Empty means the default.
		proj string
		in   []AddedDir
		want []AddedDir
	}{
		{"none", "", nil, nil},
		{"equal to project", "", []AddedDir{d(proj)}, []AddedDir{want(proj, false, false)}},
		{"sibling", "", []AddedDir{d("/w/other")}, []AddedDir{want("/w/other", true, true)}},
		{"given twice", "", []AddedDir{d("/w/other"), d("/w/other")}, []AddedDir{want("/w/other", true, true)}},
		{"inside project", "", []AddedDir{d("/w/proj/sub")}, []AddedDir{want("/w/proj/sub", false, true)}},
		{"contains project", "", []AddedDir{d("/w")}, []AddedDir{want("/w", true, true)}},
		{"prefix is not inside", "", []AddedDir{d("/w/proj2")}, []AddedDir{want("/w/proj2", true, true)}},
		{
			"inside another added dir, either order",
			"",
			[]AddedDir{d("/x/a/b"), d("/x/a"), d("/x/a/c")},
			[]AddedDir{want("/x/a/b", false, true), want("/x/a", true, true), want("/x/a/c", false, true)},
		},
		{
			"contains the project and is inside another added dir",
			"/w/x/p",
			[]AddedDir{d("/w"), d("/w/x")},
			[]AddedDir{want("/w", true, true), want("/w/x", false, true)},
		},
		{
			"inside an added dir that contains the project",
			"",
			[]AddedDir{d("/w"), d("/w/other")},
			[]AddedDir{want("/w", true, true), want("/w/other", false, true)},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.proj
			if p == "" {
				p = proj
			}
			got := planAddedDirs(p, tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestPlanAddedDirsKeepsFirstGiven(t *testing.T) {
	got := planAddedDirs("/p", []AddedDir{{Given: "../o", Path: "/o"}, {Given: "/o", Path: "/o"}})
	if len(got) != 1 || got[0].Given != "../o" {
		t.Errorf("got %+v", got)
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
		got, err := resolveAddDirs([]string{tc.given}, proj, home, cfg, nil)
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
	got, err := resolveAddDirs([]string{"../other"}, cwd, home, cfg, nil)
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
		_, err := resolveAddDirs([]string{"../other", tc.given}, proj, home, cfg, nil)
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
		_, err := resolveAddDirs([]string{given}, proj, home, cfg, nil)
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
		if _, err := resolveAddDirs([]string{given}, proj, home, cfg, nil); err == nil {
			t.Errorf("%s accepted", given)
		}
	}
	for _, p := range []string{filepath.Join(home, "LIBRARY", "x"), homeUpper, filepath.Join(home, ".SSH")} {
		if err := checkProjectDir(p, home, cfg, nil); err == nil {
			t.Errorf("project %s accepted", p)
		}
	}

	got, err := resolveAddDirs([]string{"../PROJ", "../other", "../OTHER", "SUB"}, proj, home, cfg, nil)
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
	if got[2].Given != "SUB" || got[2].Mount || !got[2].ClaudeArg {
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
	got, err = resolveAddDirs([]string{"~/Work/Proj/Sub", "~/WORK", "~/work/OTHER"}, projUpper, home, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []AddedDir{
		{Given: "~/Work/Proj/Sub", Path: filepath.Join(proj, "sub"), ClaudeArg: true},
		{Given: "~/WORK", Path: filepath.Join(home, "work"), Mount: true, ClaudeArg: true},
		{Given: "~/work/OTHER", Path: other, ClaudeArg: true},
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

func TestAddDirMountsAndClaudeArgs(t *testing.T) {
	dirs := planAddedDirs("/w/proj", []AddedDir{
		{Path: "/x/b"}, {Path: "/w/proj"}, {Path: "/w/proj/sub"}, {Path: "/w"}, {Path: "/w/a"},
	})
	if got, want := addDirMounts(dirs), []string{"/x/b", "/w"}; !reflect.DeepEqual(got, want) {
		t.Errorf("mounts %q, want %q", got, want)
	}
	want := []string{"--add-dir=/x/b", "--add-dir=/w/proj/sub", "--add-dir=/w", "--add-dir=/w/a"}
	if got := addDirClaudeArgs(dirs); !reflect.DeepEqual(got, want) {
		t.Errorf("claude args %q, want %q", got, want)
	}
	if addDirMounts(nil) != nil || addDirClaudeArgs(nil) != nil {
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
	st.claudeDir = func(context.Context, *session.Session, []string) (session.Contribution, error) {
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
	if want := []string{other, parent}; !reflect.DeepEqual(r.spec.AddDirs, want) {
		t.Errorf("AddDirs %q, want %q", r.spec.AddDirs, want)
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
