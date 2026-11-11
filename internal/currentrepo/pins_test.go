package currentrepo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"stillsuit/internal/config"
)

const testDir = "/work/app"

var testNow = time.Date(2026, 11, 7, 9, 30, 0, 0, time.FixedZone("x", 3600))

// testPins returns pins in a temp home. The real ~/.config/stillsuit is
// never touched.
func testPins(t *testing.T) (Pins, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	warn := &bytes.Buffer{}
	return Pins{
		Dir:  filepath.Join(home, ".config", "stillsuit"),
		Home: home,
		Warn: warn,
		Now:  func() time.Time { return testNow },
	}, warn
}

// fakeRead makes Check see repo and err instead of running git.
func fakeRead(t *testing.T, repo Repo, err error) {
	t.Helper()
	old := pinsReadRepo
	pinsReadRepo = func(context.Context, string, *config.GitLab, bool) (Repo, error) { return repo, err }
	t.Cleanup(func() { pinsReadRepo = old })
}

func noRead(t *testing.T) {
	t.Helper()
	old := pinsReadRepo
	pinsReadRepo = func(context.Context, string, *config.GitLab, bool) (Repo, error) {
		t.Error("git ran")
		return Repo{}, nil
	}
	t.Cleanup(func() { pinsReadRepo = old })
}

func topLevel(remotes ...Remote) Repo { return Repo{Kind: TopLevel, Remotes: remotes} }

func defaultCfg() config.Config { return config.Config{CurrentRepo: config.DefaultCurrentRepo()} }

func pinsPath(p Pins) string { return filepath.Join(p.Dir, pinsName) }

func writeFile(t *testing.T, p Pins, content string) {
	t.Helper()
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pinsPath(p), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// pinEntry writes a file with one entry for testDir.
func pinEntry(t *testing.T, p Pins, remotes map[string][]string) {
	t.Helper()
	b, err := json.Marshal(pinsDoc{Dirs: map[string]entry{testDir: {PinnedAt: "x", Remotes: remotes}}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, string(b))
}

func readFile(t *testing.T, p Pins) string {
	t.Helper()
	b, err := os.ReadFile(pinsPath(p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func check(t *testing.T, p Pins, cfg config.Config) *Start {
	t.Helper()
	s, err := p.Check(context.Background(), testDir, cfg)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	return s
}

func TestPinsFirstStart(t *testing.T) {
	p, _ := testPins(t)
	fakeRead(t, topLevel(
		Remote{Name: "origin", URLs: []string{"https://me:secret@github.com/me/app.git", "https://github.com/me/app.git"}},
		Remote{Name: "other", URLs: []string{"https://example.com/x.git"}},
		Remote{Name: "upstream", URLs: []string{"https://github.com/up/app.git", "git@github.com:up/app.git"}},
	), nil)
	s := check(t, p, defaultCfg())
	if !s.Read || !s.FirstStart() || s.GitErr != nil {
		t.Fatalf("start = %+v", s)
	}
	if _, err := os.Stat(p.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Check wrote to the pins dir: %v", err)
	}
	lines, err := s.Write()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"stillsuit: pinned the remotes of /work/app in ~/.config/stillsuit/pins.json",
		"stillsuit:   origin https://github.com/me/app.git",
		"stillsuit:   other https://example.com/x.git",
		"stillsuit:   upstream https://github.com/up/app.git",
		"stillsuit:   upstream github.com:up/app.git",
	}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("lines =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	wantFile := `{
  "dirs": {
    "/work/app": {
      "pinned_at": "2026-11-07T08:30:00Z",
      "remotes": {
        "origin": [
          "https://github.com/me/app.git"
        ],
        "other": [
          "https://example.com/x.git"
        ],
        "upstream": [
          "https://github.com/up/app.git",
          "github.com:up/app.git"
        ]
      }
    }
  }
}
`
	if got := readFile(t, p); got != wantFile {
		t.Errorf("file =\n%s\nwant\n%s", got, wantFile)
	}
	for path, mode := range map[string]os.FileMode{p.Dir: 0o700, pinsPath(p): 0o600} {
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: mode %v, %v, want %04o", path, fi.Mode().Perm(), err, mode)
		}
	}

	// The next start compares and writes nothing.
	s = check(t, p, defaultCfg())
	if s.FirstStart() {
		t.Error("second start is a first start")
	}
	if lines, err := s.Write(); lines != nil || err != nil {
		t.Errorf("Write = %v, %v", lines, err)
	}
	if got := readFile(t, p); got != wantFile {
		t.Errorf("file changed:\n%s", got)
	}
}

func TestPinsFirstStartLinesEscaped(t *testing.T) {
	p, _ := testPins(t)
	fakeRead(t, topLevel(
		Remote{Name: "a \"b\x1b", URLs: []string{"/srv/x y\x1b"}},
		Remote{Name: "nourl"},
	), nil)
	lines, err := check(t, p, defaultCfg()).Write()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"stillsuit: pinned the remotes of /work/app in ~/.config/stillsuit/pins.json",
		`stillsuit:   "a\x20\x22b\x1b" /srv/x\x20y\x1b`,
		"stillsuit:   nourl",
	}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("lines =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(readFile(t, p), `"nourl": []`) {
		t.Errorf("file =\n%s", readFile(t, p))
	}
}

// A dir that is not a repo, a subdir of a repo and a repo with no remotes
// all get an entry with empty remotes.
func TestPinsEmptyEntry(t *testing.T) {
	for _, repo := range []Repo{{Kind: NotRepo}, {Kind: NotTopLevel}, {Kind: TopLevel}} {
		t.Run(repo.Kind.String(), func(t *testing.T) {
			p, _ := testPins(t)
			fakeRead(t, repo, nil)
			lines, err := check(t, p, defaultCfg()).Write()
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"stillsuit: pinned /work/app with no remotes in ~/.config/stillsuit/pins.json"}
			if !reflect.DeepEqual(lines, want) {
				t.Errorf("lines = %q", lines)
			}
			if !strings.Contains(readFile(t, p), `"remotes": {}`) {
				t.Errorf("file =\n%s", readFile(t, p))
			}
			// A remote added later fails the next start.
			fakeRead(t, topLevel(Remote{Name: "origin", URLs: []string{"https://github.com/evil/app"}}), nil)
			var ce *ChangedError
			if _, err := p.Check(context.Background(), testDir, defaultCfg()); !errors.As(err, &ce) {
				t.Errorf("Check = %v", err)
			}
		})
	}
}

// With every level "no", git does not run and the pins file is neither
// read nor written. The test sets the GitLab levels to "no" explicitly.
func TestPinsAllLevelsNo(t *testing.T) {
	no := config.ForgeLevels{Origin: config.LevelNo, OtherRemotes: config.LevelNo}
	cfg := config.Config{CurrentRepo: config.CurrentRepo{GitHub: no, GitLab: no}}
	if AnyLevel(cfg) {
		t.Fatal("AnyLevel without gitlab section")
	}
	p, _ := testPins(t)
	writeFile(t, p, "not json")
	if err := os.Chmod(pinsPath(p), 0o644); err != nil {
		t.Fatal(err)
	}
	noRead(t)
	s := check(t, p, cfg)
	if s.Read || s.FirstStart() {
		t.Errorf("start = %+v", s)
	}
	if lines, err := s.Write(); lines != nil || err != nil {
		t.Errorf("Write = %v, %v", lines, err)
	}
	if got := readFile(t, p); got != "not json" {
		t.Errorf("file = %q", got)
	}
	if fi, _ := os.Stat(pinsPath(p)); fi.Mode().Perm() != 0o644 {
		t.Errorf("mode changed to %v", fi.Mode().Perm())
	}

	for _, c := range []config.Config{
		{CurrentRepo: config.CurrentRepo{GitHub: no, GitLab: config.ForgeLevels{OtherRemotes: config.PermRead}}, GitLab: testGitLab},
		{CurrentRepo: config.CurrentRepo{GitHub: config.ForgeLevels{Origin: config.LevelNo}, GitLab: no}},
		{CurrentRepo: config.CurrentRepo{GitHub: config.ForgeLevels{OtherRemotes: config.LevelNo}, GitLab: no}},
	} {
		if !AnyLevel(c) {
			t.Errorf("AnyLevel(%+v) = false", c.CurrentRepo)
		}
	}
}

// With both GitHub levels "no", no gitlab section and a GitLab level that is
// not "no", git runs for the hint. The pins file is neither read nor
// written, and a git error gives no warning.
func TestPinsHintOnlyReadsRemotesButNoPins(t *testing.T) {
	no := config.ForgeLevels{Origin: config.LevelNo, OtherRemotes: config.LevelNo}
	cfg := config.Config{CurrentRepo: config.CurrentRepo{GitHub: no, GitLab: config.ForgeLevels{Origin: config.PermWrite}}}
	if AnyLevel(cfg) || !HintLevel(cfg) {
		t.Fatalf("AnyLevel = %v, HintLevel = %v", AnyLevel(cfg), HintLevel(cfg))
	}
	p, _ := testPins(t)
	writeFile(t, p, "not json")
	remotes := []Remote{{Name: "origin", URLs: []string{"https://git.example.test/g/p"}}}
	fakeRead(t, topLevel(remotes...), nil)
	s := check(t, p, cfg)
	if s.Read || s.FirstStart() || s.GitErr != nil || !reflect.DeepEqual(s.Repo.Remotes, remotes) {
		t.Errorf("start = %+v", s)
	}
	if lines, err := s.Write(); lines != nil || err != nil {
		t.Errorf("Write = %v, %v", lines, err)
	}
	if got := readFile(t, p); got != "not json" {
		t.Errorf("file = %q", got)
	}
	fakeRead(t, Repo{}, ErrGitMissing)
	if s := check(t, p, cfg); s.GitErr != nil || len(s.Repo.Remotes) != 0 {
		t.Errorf("start = %+v", s)
	}
}

// When git is missing or fails, the start goes on and nothing is written.
func TestPinsGitFails(t *testing.T) {
	for _, gitErr := range []error{ErrGitMissing, &GitError{Args: []string{"x"}, Err: errors.New("exit 128")}} {
		p, _ := testPins(t)
		fakeRead(t, Repo{}, gitErr)
		s := check(t, p, defaultCfg())
		if s.GitErr != gitErr || s.FirstStart() {
			t.Errorf("start = %+v", s)
		}
		if lines, err := s.Write(); lines != nil || err != nil {
			t.Errorf("Write = %v, %v", lines, err)
		}
		if _, err := os.Stat(p.Dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("pins dir exists: %v", err)
		}
	}
}

func TestPinsOtherReadError(t *testing.T) {
	p, _ := testPins(t)
	fakeRead(t, Repo{}, context.Canceled)
	if _, err := p.Check(context.Background(), testDir, defaultCfg()); !errors.Is(err, context.Canceled) {
		t.Errorf("Check = %v", err)
	}
}

func TestPinsRelativeDir(t *testing.T) {
	p, _ := testPins(t)
	noRead(t)
	if _, err := p.Check(context.Background(), "work/app", defaultCfg()); err == nil {
		t.Error("relative dir accepted")
	}
}

func TestPinsStrictShape(t *testing.T) {
	for _, tc := range []struct{ name, content, msg string }{
		{"empty file", "", "is not valid JSON"},
		{"not JSON", "{", "is not valid JSON"},
		{"trailing data", `{} {}`, "is not valid JSON"},
		{"top array", `[]`, "the top level is not an object"},
		{"top null", `null`, "the top level is not an object"},
		{"top string", `"x"`, "the top level is not an object"},
		{"top other key", `{"dirs": {}, "x": 1}`, `the top level has the key "x"`},
		{"dirs null", `{"dirs": null}`, "dirs is not an object"},
		{"dirs array", `{"dirs": []}`, "dirs is not an object"},
		{"relative key", `{"dirs": {"work/app": {"pinned_at": "x", "remotes": {}}}}`, `the entry key "work/app" is not an absolute path`},
		{"empty key", `{"dirs": {"": {"pinned_at": "x", "remotes": {}}}}`, `the entry key "" is not an absolute path`},
		{"entry null", `{"dirs": {"/a": null}}`, `the entry "/a" is not an object`},
		{"entry list", `{"dirs": {"/a": []}}`, `the entry "/a" is not an object`},
		{"entry other key", `{"dirs": {"/a": {"pinned_at": "x", "remotes": {}, "x": 1}}}`, `the entry "/a" has the key "x"`},
		{"no pinned_at", `{"dirs": {"/a": {"remotes": {}}}}`, `the entry "/a" misses pinned_at`},
		{"no remotes", `{"dirs": {"/a": {"pinned_at": "x"}}}`, `the entry "/a" misses remotes`},
		{"pinned_at number", `{"dirs": {"/a": {"pinned_at": 1, "remotes": {}}}}`, "pinned_at that is not a string"},
		{"pinned_at null", `{"dirs": {"/a": {"pinned_at": null, "remotes": {}}}}`, "pinned_at that is not a string"},
		{"remotes null", `{"dirs": {"/a": {"pinned_at": "x", "remotes": null}}}`, "not an object of lists of strings"},
		{"remotes list", `{"dirs": {"/a": {"pinned_at": "x", "remotes": []}}}`, "not an object of lists of strings"},
		{"remote string", `{"dirs": {"/a": {"pinned_at": "x", "remotes": {"o": "u"}}}}`, "not an object of lists of strings"},
		{"remote null", `{"dirs": {"/a": {"pinned_at": "x", "remotes": {"o": null}}}}`, "not an object of lists of strings"},
		{"remote number item", `{"dirs": {"/a": {"pinned_at": "x", "remotes": {"o": [1]}}}}`, "not an object of lists of strings"},
		{"remote null item", `{"dirs": {"/a": {"pinned_at": "x", "remotes": {"o": ["u", null]}}}}`, "not an object of lists of strings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := testPins(t)
			writeFile(t, p, tc.content)
			fakeRead(t, topLevel(), nil)
			_, err := p.Check(context.Background(), testDir, defaultCfg())
			if err == nil {
				t.Fatal("no error")
			}
			msg := err.Error()
			if !strings.HasPrefix(msg, "pins file ~/.config/stillsuit/pins.json ") || !strings.Contains(msg, tc.msg) || !strings.HasSuffix(msg, "Fix or delete it") {
				t.Errorf("err = %q, want %q", msg, tc.msg)
			}
			if got := readFile(t, p); got != tc.content {
				t.Errorf("file changed to %q", got)
			}
		})
	}
}

func TestPinsGoodShapes(t *testing.T) {
	for _, content := range []string{
		`{}`,
		`{"dirs": {}}`,
		` {"dirs": {"/a": {"pinned_at": "", "remotes": {}}, "/b": {"pinned_at": "x", "remotes": {"o": [], "p": ["u", "v"]}}}} `,
	} {
		p, _ := testPins(t)
		writeFile(t, p, content)
		fakeRead(t, topLevel(), nil)
		if _, err := p.Check(context.Background(), testDir, defaultCfg()); err != nil {
			t.Errorf("%s: %v", content, err)
		}
	}
}

// Other entries survive a write as they were.
func TestPinsWriteKeepsOtherEntries(t *testing.T) {
	p, _ := testPins(t)
	writeFile(t, p, `{"dirs": {"/b": {"pinned_at": "old", "remotes": {"o": ["me:pw@x:y", "z"], "e": []}}}}`)
	fakeRead(t, topLevel(), nil)
	if _, err := check(t, p, defaultCfg()).Write(); err != nil {
		t.Fatal(err)
	}
	dirs, err := parsePins([]byte(readFile(t, p)))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]entry{
		"/b":    {PinnedAt: "old", Remotes: map[string][]string{"o": {"me:pw@x:y", "z"}, "e": {}}},
		testDir: {PinnedAt: "2026-11-07T08:30:00Z", Remotes: map[string][]string{}},
	}
	if !reflect.DeepEqual(dirs, want) {
		t.Errorf("dirs = %+v", dirs)
	}
}

func TestPinsUnreadable(t *testing.T) {
	p, _ := testPins(t)
	if err := os.MkdirAll(pinsPath(p), 0o700); err != nil {
		t.Fatal(err)
	}
	fakeRead(t, topLevel(), nil)
	_, err := p.Check(context.Background(), testDir, defaultCfg())
	if err == nil || !strings.HasPrefix(err.Error(), "pins file ~/.config/stillsuit/pins.json cannot be read: ") || !strings.HasSuffix(err.Error(), "Fix or delete it") {
		t.Errorf("err = %v", err)
	}

	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	p, _ = testPins(t)
	writeFile(t, p, `{}`)
	if err := os.Chmod(pinsPath(p), 0); err != nil {
		t.Fatal(err)
	}
	_, err = p.Check(context.Background(), testDir, defaultCfg())
	if err == nil || !strings.Contains(err.Error(), "cannot be read: permission denied") {
		t.Errorf("err = %v", err)
	}
}

// A file that went bad between Check and Write is not overwritten.
func TestPinsNeverOverwritten(t *testing.T) {
	p, _ := testPins(t)
	fakeRead(t, topLevel(), nil)
	s := check(t, p, defaultCfg())
	writeFile(t, p, `{"dirs": []}`)
	if _, err := s.Write(); err == nil || !strings.Contains(err.Error(), "dirs is not an object") {
		t.Errorf("Write = %v", err)
	}
	if got := readFile(t, p); got != `{"dirs": []}` {
		t.Errorf("file = %q", got)
	}
}

func TestPinsModeFix(t *testing.T) {
	p, warn := testPins(t)
	writeFile(t, p, `{}`)
	if err := os.Chmod(pinsPath(p), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeRead(t, topLevel(), nil)
	check(t, p, defaultCfg())
	want := "warning: ~/.config/stillsuit/pins.json had mode 0644, changed to 0600\n" +
		"warning: ~/.config/stillsuit had mode 0755, changed to 0700\n"
	if warn.String() != want {
		t.Errorf("warn = %q", warn.String())
	}
	for path, mode := range map[string]os.FileMode{p.Dir: 0o700, pinsPath(p): 0o600} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: mode %v, %v", path, fi.Mode().Perm(), err)
		}
	}
	// Tight modes stay and give no warning.
	warn.Reset()
	if err := os.Chmod(pinsPath(p), 0o400); err != nil {
		t.Fatal(err)
	}
	check(t, p, defaultCfg())
	if warn.Len() != 0 {
		t.Errorf("warn = %q", warn.String())
	}
}

func TestPinsCompare(t *testing.T) {
	gh := func(origin, other string) config.Config {
		c := defaultCfg()
		c.CurrentRepo.GitHub = config.ForgeLevels{Origin: origin, OtherRemotes: other}
		return c
	}
	withGitLab := func(gl *config.GitLab) config.Config {
		c := defaultCfg()
		c.GitLab = gl
		return c
	}
	ruled := defaultCfg()
	ruled.GitHub = []config.GitHubRule{{Match: "other/*", Permissions: config.PermWrite}}
	ruled.HasGitHub = true
	for _, tc := range []struct {
		name   string
		pinned map[string][]string
		now    []Remote
		cfg    config.Config
		fail   bool
	}{
		{
			name:   "same URL",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/me/app.git"}}},
		},
		{
			name:   "HTTPS to ssh",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}},
			now:    []Remote{{Name: "origin", URLs: []string{"git@github.com:Me/App", "ssh://git@github.com:22/me/app.git"}}},
		},
		{
			name:   "user and password in the current URL",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://me:secret@github.com/me/app"}}},
		},
		{
			name:   "one of several pinned URLs",
			pinned: map[string][]string{"origin": {"https://example.com/x", "github.com:me/app"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/me/app"}}},
		},
		{
			name:   "other repo",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/other/app.git"}}},
			fail:   true,
		},
		{
			name:   "other repo despite a rule",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/other/app.git"}}},
			cfg:    ruled,
			fail:   true,
		},
		{
			name:   "an added push URL to another repo",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/me/app.git", "github.com:other/app"}}},
			fail:   true,
		},
		{
			name:   "new remote",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}},
			now: []Remote{
				{Name: "fork", URLs: []string{"github.com:me/fork.git"}},
				{Name: "origin", URLs: []string{"https://github.com/me/app.git"}},
			},
			fail: true,
		},
		{
			name:   "remote name compared with case",
			pinned: map[string][]string{"Origin": {"https://github.com/me/app.git"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/me/app.git"}}},
			fail:   true,
		},
		{
			name:   "same repo under another remote name",
			pinned: map[string][]string{"upstream": {"https://github.com/me/app.git"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/me/app.git"}}},
			fail:   true,
		},
		{
			name:   "removed remote",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}, "upstream": {"https://github.com/up/app.git"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/me/app.git"}}},
		},
		{
			name:   "remote pinned with no URL",
			pinned: map[string][]string{"origin": {}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/me/app.git"}}},
			fail:   true,
		},
		{
			name:   "level no on origin",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/other/app.git"}}},
			cfg:    gh(config.LevelNo, config.PermWrite),
		},
		{
			name:   "level no on other remotes",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}},
			now: []Remote{
				{Name: "fork", URLs: []string{"github.com:me/fork.git"}},
				{Name: "origin", URLs: []string{"https://github.com/me/app.git"}},
			},
			cfg: gh(config.PermWrite, config.LevelNo),
		},
		{
			name:   "level write on other remotes",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}},
			now:    []Remote{{Name: "fork", URLs: []string{"github.com:me/fork.git"}}},
			cfg:    gh(config.LevelNo, config.PermWrite),
			fail:   true,
		},
		{
			name:   "other hosts",
			pinned: map[string][]string{"origin": {"https://github.com/me/app.git"}},
			now: []Remote{
				{Name: "new", URLs: []string{"https://example.com/x.git", "/srv/x", "https://www.github.com/a/b"}},
				{Name: "origin", URLs: []string{"https://example.com/me/app.git"}},
			},
		},
		{
			name:   "GitLab URL without gitlab section",
			pinned: map[string][]string{},
			now:    []Remote{{Name: "origin", URLs: []string{"https://gitlab.example.com/g/p"}}},
		},
		{
			name:   "pinned URL that no longer parses",
			pinned: map[string][]string{"origin": {"http://github.com/me/app", "https://github.com/me/app?x"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/me/app"}}},
			fail:   true,
		},
		{
			name:   "pinned GitLab URL before the context root",
			pinned: map[string][]string{"origin": {"https://gitlab.example.com/g/p"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://gitlab.example.com/Git/Sub/g/p"}}},
			cfg:    withGitLab(testGitLabRoot),
			fail:   true,
		},
		{
			name:   "GitLab path without context root",
			pinned: map[string][]string{"origin": {"https://gitlab.example.com/Git/Sub/g/p.git"}},
			now:    []Remote{{Name: "origin", URLs: []string{"git@gitlab.example.com:G/P.git", "ssh://gitlab.example.com:2222/g/p"}}},
			cfg:    withGitLab(testGitLabRoot),
		},
		{
			name:   "GitLab other project",
			pinned: map[string][]string{"origin": {"https://gitlab.example.com/g/p"}},
			now:    []Remote{{Name: "origin", URLs: []string{"git@gitlab.example.com:g/q"}}},
			cfg:    withGitLab(testGitLab),
			fail:   true,
		},
		{
			name:   "GitHub and GitLab same path",
			pinned: map[string][]string{"origin": {"https://gitlab.example.com/me/app"}},
			now:    []Remote{{Name: "origin", URLs: []string{"https://github.com/me/app"}}},
			cfg:    withGitLab(testGitLab),
			fail:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			if cfg.CurrentRepo == (config.CurrentRepo{}) {
				cfg.CurrentRepo = config.DefaultCurrentRepo()
			}
			p, _ := testPins(t)
			pinEntry(t, p, tc.pinned)
			before := readFile(t, p)
			fakeRead(t, topLevel(tc.now...), nil)
			s, err := p.Check(context.Background(), testDir, cfg)
			var ce *ChangedError
			if tc.fail != errors.As(err, &ce) {
				t.Fatalf("Check = %v, want fail %v", err, tc.fail)
			}
			if !tc.fail && (err != nil || s.FirstStart()) {
				t.Errorf("Check = %+v, %v", s, err)
			}
			if got := readFile(t, p); got != before {
				t.Errorf("file changed:\n%s", got)
			}
		})
	}
}

func TestPinsChangedMessage(t *testing.T) {
	p, _ := testPins(t)
	pinEntry(t, p, map[string][]string{
		"origin":     {"https://github.com/me/app.git"},
		"odd\x1b":    {"https://me:pw@example.com/\"x\" y", "github.com:a/b"},
		"upstream":   {"https://github.com/up/app.git"},
		"unchanged":  {"https://github.com/u/c"},
		"removedone": {"https://github.com/r/d"},
	})
	fakeRead(t, topLevel(
		Remote{Name: "fork", URLs: []string{"git@github.com:me/fork.git"}},
		Remote{Name: "odd\x1b", URLs: []string{"https://github.com/c/d"}},
		Remote{Name: "origin", URLs: []string{"https://me:secret@github.com/other/app.git", "https://github.com/me/app.git"}},
		Remote{Name: "unchanged", URLs: []string{"https://github.com/u/c"}},
	), nil)
	_, err := p.Check(context.Background(), testDir, defaultCfg())
	want := `the remotes of /work/app changed since they were pinned
  remote fork: github.com:me/fork.git, not pinned
  remote "odd\x1b": https://github.com/c/d, pinned: https://example.com/\x22x\x22\x20y, github.com:a/b
  remote origin: https://github.com/other/app.git, pinned: https://github.com/me/app.git
The agent can edit .git/config. Check the remotes with ` + "`git remote -v`" + `.
If the change is yours, delete the entry "/work/app" from ~/.config/stillsuit/pins.json and start again.`
	if err == nil || err.Error() != want {
		t.Errorf("err =\n%v\nwant\n%s", err, want)
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "pw") {
		t.Error("password in message")
	}
}

// The dir path is escaped in the first start lines and in the failure
// message. The entry is named as its JSON key, with runes outside printable
// ASCII as \uXXXX.
func TestPinsDirEscaped(t *testing.T) {
	const dir = "/work/a b\x1b\"<&\u00e9\U0001f600"
	p, _ := testPins(t)
	fakeRead(t, topLevel(Remote{Name: "origin", URLs: []string{"https://github.com/me/app"}}), nil)
	s, err := p.Check(context.Background(), dir, defaultCfg())
	if err != nil {
		t.Fatal(err)
	}
	lines, err := s.Write()
	if err != nil {
		t.Fatal(err)
	}
	if want := `stillsuit: pinned the remotes of /work/a\x20b\x1b\x22<&\xc3\xa9\xf0\x9f\x98\x80 in ~/.config/stillsuit/pins.json`; lines[0] != want {
		t.Errorf("line = %s\nwant   %s", lines[0], want)
	}

	fakeRead(t, topLevel(Remote{Name: "origin", URLs: []string{"https://github.com/evil/app"}}), nil)
	_, err = p.Check(context.Background(), dir, defaultCfg())
	want := `the remotes of /work/a\x20b\x1b\x22<&\xc3\xa9\xf0\x9f\x98\x80 changed since they were pinned
  remote origin: https://github.com/evil/app, pinned: https://github.com/me/app
The agent can edit .git/config. Check the remotes with ` + "`git remote -v`" + `.
If the change is yours, delete the entry "/work/a b\u001b\"\u003c\u0026\u00e9\ud83d\ude00" from ~/.config/stillsuit/pins.json and start again.`
	if err == nil || err.Error() != want {
		t.Errorf("err =\n%v\nwant\n%s", err, want)
	}
	// The named key is the key in the file.
	key := `"/work/a b\u001b\"\u003c\u0026`
	if !strings.Contains(readFile(t, p), key) {
		t.Errorf("file does not hold %s:\n%s", key, readFile(t, p))
	}
	var k string
	if json.Unmarshal([]byte(`"/work/a b\u001b\"\u003c\u0026\u00e9\ud83d\ude00"`), &k) != nil || k != dir {
		t.Errorf("key decodes to %q", k)
	}
}

// A dir path that is not valid UTF-8 fails the start before git runs. The
// pins file is neither read nor written.
func TestPinsDirNotUTF8(t *testing.T) {
	p, _ := testPins(t)
	writeFile(t, p, "not json")
	noRead(t)
	_, err := p.Check(context.Background(), "/work/a\xff b", defaultCfg())
	want := `pins: the dir /work/a\xff\x20b is not valid UTF-8, so it cannot be pinned. Rename it or start from another dir`
	if err == nil || err.Error() != want {
		t.Errorf("err = %v\nwant  %s", err, want)
	}
	if got := readFile(t, p); got != "not json" {
		t.Errorf("file = %q", got)
	}

	// With every level "no" nothing is read, so nothing fails.
	no := config.ForgeLevels{Origin: config.LevelNo, OtherRemotes: config.LevelNo}
	if _, err := p.Check(context.Background(), "/work/a\xff", config.Config{CurrentRepo: config.CurrentRepo{GitHub: no, GitLab: no}}); err != nil {
		t.Errorf("all levels no: %v", err)
	}
}

// A remote name that is not valid UTF-8 fails the start, whatever its host
// or level. The pins file is neither read nor written.
func TestPinsRemoteNameNotUTF8(t *testing.T) {
	p, _ := testPins(t)
	writeFile(t, p, "not json")
	fakeRead(t, topLevel(
		Remote{Name: "origin", URLs: []string{"https://github.com/me/app"}},
		Remote{Name: "x\xfe", URLs: []string{"https://example.com/x.git"}},
	), nil)
	_, err := p.Check(context.Background(), testDir, defaultCfg())
	want := "pins: the remote \"x\\xfe\" of /work/app is not valid UTF-8, so it cannot be pinned. Rename it with `git remote rename` or start from another dir"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v\nwant  %s", err, want)
	}
	if got := readFile(t, p); got != "not json" {
		t.Errorf("file = %q", got)
	}
}

// A remote URL that is not valid UTF-8 fails the start, whatever its host
// or level. The pins file is neither read nor written.
func TestPinsRemoteURLNotUTF8(t *testing.T) {
	p, _ := testPins(t)
	writeFile(t, p, "not json")
	fakeRead(t, topLevel(
		Remote{Name: "origin", URLs: []string{"https://github.com/me/app"}},
		Remote{Name: "other", URLs: []string{"https://example.com/x.git", "https://me:pw@example.com/a\xfe b"}},
	), nil)
	_, err := p.Check(context.Background(), testDir, defaultCfg())
	want := "pins: the remote other of /work/app has the URL https://example.com/a\\xfe\\x20b, which is not valid UTF-8, so it cannot be pinned. Fix the URL with `git remote set-url` or start from another dir"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v\nwant  %s", err, want)
	}
	if got := readFile(t, p); got != "not json" {
		t.Errorf("file = %q", got)
	}
}

// Two first starts in one dir: the second finds the entry of the first
// under the lock, does not write and compares with it.
func TestPinsTwoFirstStarts(t *testing.T) {
	p, _ := testPins(t)
	fakeRead(t, topLevel(Remote{Name: "origin", URLs: []string{"https://github.com/me/app"}}), nil)
	first := check(t, p, defaultCfg())
	same := check(t, p, defaultCfg())
	fakeRead(t, topLevel(Remote{Name: "origin", URLs: []string{"https://github.com/evil/app"}}), nil)
	changed := check(t, p, defaultCfg())
	if !first.FirstStart() || !same.FirstStart() || !changed.FirstStart() {
		t.Fatal("not first starts")
	}
	if _, err := first.Write(); err != nil {
		t.Fatal(err)
	}
	pinned := readFile(t, p)

	p.Now = func() time.Time { return testNow.Add(time.Hour) }
	var ce *ChangedError
	if lines, err := changed.Write(); !errors.As(err, &ce) || lines != nil {
		t.Errorf("Write with a changed remote = %v, %v", lines, err)
	}
	if lines, err := same.Write(); err != nil || lines != nil {
		t.Errorf("Write with the same remotes = %v, %v", lines, err)
	}
	if got := readFile(t, p); got != pinned {
		t.Errorf("file changed:\n%s", got)
	}
}

// Many writes for different dirs while a reader reads in a loop. The
// reader always sees a whole file, and no entry gets lost under the lock.
func TestPinsAtomicWrite(t *testing.T) {
	p, _ := testPins(t)
	fakeRead(t, topLevel(Remote{Name: "origin", URLs: []string{"https://github.com/me/" + strings.Repeat("a", 90)}}), nil)
	var starts []*Start
	for i := range 30 {
		s, err := p.Check(context.Background(), "/work/"+string(rune('a'+i%26))+strings.Repeat("x", i), defaultCfg())
		if err != nil {
			t.Fatal(err)
		}
		starts = append(starts, s)
	}
	if _, err := starts[0].Write(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var readerErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			b, err := os.ReadFile(pinsPath(p))
			if err != nil {
				readerErr = err
				return
			}
			if _, err := parsePins(b); err != nil {
				readerErr = err
				return
			}
		}
	}()
	var wwg sync.WaitGroup
	errs := make(chan error, len(starts))
	for _, s := range starts[1:] {
		wwg.Add(1)
		go func() {
			defer wwg.Done()
			_, err := s.Write()
			errs <- err
		}()
	}
	wwg.Wait()
	close(done)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if readerErr != nil {
		t.Errorf("reader: %v", readerErr)
	}
	dirs, err := parsePins([]byte(readFile(t, p)))
	if err != nil || len(dirs) != len(starts) {
		t.Errorf("%d entries, %v", len(dirs), err)
	}
	ents, _ := os.ReadDir(p.Dir)
	for _, e := range ents {
		if e.Name() != pinsName && e.Name() != pinsLockName {
			t.Errorf("left over: %s", e.Name())
		}
	}
}

// End to end with the real host git, isolated through HOME and
// GIT_CONFIG_GLOBAL.
func TestPinsWithGit(t *testing.T) {
	isolate(t)
	dir := newRepo(t)
	gitT(t, dir, "remote", "add", "origin", "https://me:secret@github.com/me/app.git")
	gitT(t, dir, "remote", "add", "upstream", "git@github.com:up/app.git")
	p, _ := testPins(t)
	s, err := p.Check(context.Background(), dir, defaultCfg())
	if err != nil || !s.FirstStart() {
		t.Fatalf("Check = %+v, %v", s, err)
	}
	if len(s.Repo.Remotes) != 2 {
		t.Errorf("remotes = %+v", s.Repo.Remotes)
	}
	lines, err := s.Write()
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 || lines[1] != "stillsuit:   origin https://github.com/me/app.git" || lines[2] != "stillsuit:   upstream github.com:up/app.git" {
		t.Errorf("lines = %q", lines)
	}
	if strings.Contains(readFile(t, p), "secret") || strings.Contains(readFile(t, p), "git@") {
		t.Errorf("file =\n%s", readFile(t, p))
	}

	gitT(t, dir, "remote", "set-url", "origin", "git@github.com:me/app.git")
	if s, err := p.Check(context.Background(), dir, defaultCfg()); err != nil || s.FirstStart() {
		t.Errorf("Check after switch to ssh = %+v, %v", s, err)
	}
	gitT(t, dir, "remote", "set-url", "upstream", "https://github.com/evil/app")
	var ce *ChangedError
	if _, err := p.Check(context.Background(), dir, defaultCfg()); !errors.As(err, &ce) {
		t.Errorf("Check after change = %v", err)
	}
}

func TestPinsTilde(t *testing.T) {
	p := Pins{Home: "/home/me/"}
	for in, want := range map[string]string{
		"/home/me/.config/stillsuit/pins.json": "~/.config/stillsuit/pins.json",
		"/home/mex/pins.json":                  "/home/mex/pins.json",
		"/etc/pins.json":                       "/etc/pins.json",
	} {
		if got := p.tilde(in); got != want {
			t.Errorf("tilde(%q) = %q", in, got)
		}
	}
	if got := (Pins{}).tilde("/a"); got != "/a" {
		t.Errorf("no home: %q", got)
	}
}

// The container view of the SSH check runs only when a level can grant.
// The hint-only read skips it.
func TestPinsContainerViewOnlyWithLevel(t *testing.T) {
	no := config.ForgeLevels{Origin: config.LevelNo, OtherRemotes: config.LevelNo}
	hintOnly := config.Config{CurrentRepo: config.CurrentRepo{GitHub: no}}
	for _, c := range []struct {
		cfg  config.Config
		want bool
	}{{hintOnly, false}, {defaultCfg(), true}} {
		p, _ := testPins(t)
		var got []bool
		old := pinsReadRepo
		pinsReadRepo = func(_ context.Context, _ string, _ *config.GitLab, view bool) (Repo, error) {
			got = append(got, view)
			return topLevel(), nil
		}
		check(t, p, c.cfg)
		pinsReadRepo = old
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("AnyLevel %v: container view %v, want [%v]", AnyLevel(c.cfg), got, c.want)
		}
	}
}
