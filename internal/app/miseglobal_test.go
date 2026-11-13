package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stillsuit/internal/control"
	"stillsuit/internal/miseglobal"
)

const miseReason = "a host mise dir or the target dir"

// miseRule is one rule of the host mise dir lookup, with the fake host env
// that selects it.
type miseRule struct {
	name string
	env  map[string]string
	dir  string
}

// miseRules returns each lookup rule with its host mise dir. base holds
// the dirs outside home. Only the parent of each dir exists.
func miseRules(t *testing.T, home, base string) []miseRule {
	t.Helper()
	rules := []miseRule{
		{"default", nil, filepath.Join(home, ".config", "mise")},
		{"xdg", map[string]string{"XDG_CONFIG_HOME": filepath.Join(base, "x")}, filepath.Join(base, "x", "mise")},
		{"config dir", map[string]string{"MISE_CONFIG_DIR": filepath.Join(base, "c", "mise")}, filepath.Join(base, "c", "mise")},
		{"global file", map[string]string{"MISE_GLOBAL_CONFIG_FILE": filepath.Join(base, "g", "mise", "tools.toml")}, filepath.Join(base, "g", "mise")},
	}
	for _, r := range rules {
		if err := os.MkdirAll(filepath.Dir(r.dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return rules
}

func envFunc(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// miseRefused finds the mise global dirs for env.
func miseRefused(t *testing.T, env map[string]string, home string) []string {
	t.Helper()
	f, err := miseglobal.Find(envFunc(env), home)
	if err != nil {
		t.Fatal(err)
	}
	return f.Refused()
}

// wantRefused checks that dir is refused as project dir and as added dir.
// With reason set, the message must hold it.
func wantRefused(t *testing.T, dir, home, proj, cfg string, mise []string, reason string) {
	t.Helper()
	err := checkProjectDir(dir, home, cfg, mise)
	if err == nil || !strings.Contains(err.Error(), reason) {
		t.Errorf("checkProjectDir(%s) = %v, want %q", dir, err, reason)
	}
	_, err = resolveAddDirs([]string{dir}, proj, home, cfg, mise)
	if err == nil || !strings.Contains(err.Error(), reason) {
		t.Errorf("resolveAddDirs(%s) = %v, want %q", dir, err, reason)
	}
}

func wantAllowed(t *testing.T, dir, home, proj, cfg string, mise []string) {
	t.Helper()
	if err := checkProjectDir(dir, home, cfg, mise); err != nil {
		t.Errorf("checkProjectDir(%s) = %v, want ok", dir, err)
	}
	if _, err := resolveAddDirs([]string{dir}, proj, home, cfg, mise); err != nil {
		t.Errorf("resolveAddDirs(%s) = %v, want ok", dir, err)
	}
}

func TestMiseDirRefused(t *testing.T) {
	home, proj, cfg := addDirFixture(t)
	base := filepath.Join(filepath.Dir(home), "else")
	for _, r := range miseRules(t, home, base) {
		t.Run(r.name, func(t *testing.T) {
			mise := miseRefused(t, r.env, home)
			// The dir does not exist. It and a dir inside it are still
			// refused, and so is its parent.
			for _, d := range []string{r.dir, filepath.Join(r.dir, "sub")} {
				if got := refusedReason(d, home, cfg, mise); !strings.Contains(got, miseReason) {
					t.Errorf("refusedReason(%s) = %q", d, got)
				}
			}
			// The parent of the default dir is ~/.config, which is
			// refused as the stillsuit config dir.
			parentReason := miseReason
			if r.name == "default" {
				parentReason = "refusing"
			}
			wantRefused(t, filepath.Dir(r.dir), home, proj, cfg, mise, parentReason)

			if err := os.MkdirAll(filepath.Join(r.dir, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			wantRefused(t, r.dir, home, proj, cfg, mise, miseReason)
			wantRefused(t, filepath.Join(r.dir, "sub"), home, proj, cfg, mise, miseReason)
			wantRefused(t, filepath.Dir(r.dir), home, proj, cfg, mise, parentReason)
		})
	}
}

// A symlink to the host mise dir is refused, as the dirs are compared with
// symlinks resolved.
func TestMiseDirRefusedSymlink(t *testing.T) {
	home, proj, cfg := addDirFixture(t)
	real := filepath.Join(filepath.Dir(home), "dots", "mise")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(home, ".config", "mise")); err != nil {
		t.Fatal(err)
	}
	mise := miseRefused(t, nil, home)
	wantRefused(t, real, home, proj, cfg, mise, miseReason)
	wantRefused(t, filepath.Join(home, ".config", "mise"), home, proj, cfg, mise, miseReason)
}

// miseLinks makes a host mise dir whose config.toml is a chain of two
// symlinks into dots/b and whose mise.lock is a symlink into dots/c.
func miseLinks(t *testing.T, miseDir, dots string) {
	t.Helper()
	for _, d := range []string{miseDir, filepath.Join(dots, "a"), filepath.Join(dots, "b", "sub"), filepath.Join(dots, "c")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(dots, "b", "config.toml"), filepath.Join(dots, "c", "mise.lock")} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range [][2]string{
		{filepath.Join(dots, "b", "config.toml"), filepath.Join(dots, "a", "link.toml")},
		{filepath.Join(dots, "a", "link.toml"), filepath.Join(miseDir, "config.toml")},
		{filepath.Join(dots, "c", "mise.lock"), filepath.Join(miseDir, "mise.lock")},
	} {
		if err := os.Symlink(l[0], l[1]); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMiseTargetDirsRefused(t *testing.T) {
	home, proj, cfg := addDirFixture(t)
	dots := filepath.Join(filepath.Dir(home), "dots")
	miseLinks(t, filepath.Join(home, ".config", "mise"), dots)
	mise := miseRefused(t, nil, home)

	// The final target of the chain, inside it and around it.
	wantRefused(t, filepath.Join(dots, "b"), home, proj, cfg, mise, miseReason)
	wantRefused(t, filepath.Join(dots, "b", "sub"), home, proj, cfg, mise, miseReason)
	wantRefused(t, dots, home, proj, cfg, mise, miseReason)
	// The target of the lockfile.
	wantRefused(t, filepath.Join(dots, "c"), home, proj, cfg, mise, miseReason)
	// A link in the middle of the chain is not refused.
	wantAllowed(t, filepath.Join(dots, "a"), home, proj, cfg, mise)
}

func TestMiseBrokenSymlinkNotRefused(t *testing.T) {
	home, proj, cfg := addDirFixture(t)
	dots := filepath.Join(filepath.Dir(home), "dots")
	miseDir := filepath.Join(home, ".config", "mise")
	for _, d := range []string{miseDir, filepath.Join(dots, "gone"), filepath.Join(dots, "lockgone")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// config.toml is broken, so mise.toml is the host file. Its lockfile
	// is broken too.
	if err := os.Symlink(filepath.Join(dots, "gone", "config.toml"), filepath.Join(miseDir, "config.toml")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(miseDir, "mise.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dots, "lockgone", "mise.lock"), filepath.Join(miseDir, "mise.lock")); err != nil {
		t.Fatal(err)
	}
	mise := miseRefused(t, nil, home)
	wantAllowed(t, filepath.Join(dots, "gone"), home, proj, cfg, mise)
	wantAllowed(t, filepath.Join(dots, "lockgone"), home, proj, cfg, mise)
}

// The start refuses the host mise dir and the target dirs as project dir
// and as --add-dir with exit 2, before any step.
func TestRunMiseDirRefused(t *testing.T) {
	home, proj, cfg := addDirFixture(t)
	base := filepath.Join(filepath.Dir(home), "else")
	dots := filepath.Join(filepath.Dir(home), "dots")
	miseDir := filepath.Join(base, "m")
	miseLinks(t, miseDir, dots)
	env := map[string]string{"MISE_CONFIG_DIR": miseDir}
	for _, tc := range []struct {
		name    string
		project string
		added   []string
	}{
		{"project", miseDir, nil},
		{"project around", base, nil},
		{"project target", filepath.Join(dots, "b", "sub"), nil},
		{"add dir", proj, []string{miseDir}},
		{"add dir target", proj, []string{filepath.Join(dots, "c")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &recorder{home: home}
			st := r.steps(t, newCA(t))
			st.getenv = envFunc(env)
			code, err := run(t.Context(), t.Context(), st, Options{
				ConfigDir: cfg, Home: home, ProjectDir: tc.project, AddDirs: tc.added,
			})
			if code != 2 || err == nil || !strings.Contains(err.Error(), miseReason) {
				t.Errorf("code=%d err=%v", code, err)
			}
			if len(r.events) != 0 {
				t.Errorf("events: %v", r.events)
			}
		})
	}
}

// A symlink loop of the host file or the lockfile ends the start with
// exit 1 and names the path.
func TestRunMiseLoop(t *testing.T) {
	for _, name := range []string{"config.toml", "mise.lock"} {
		t.Run(name, func(t *testing.T) {
			home, proj, cfg := addDirFixture(t)
			miseDir := filepath.Join(home, ".config", "mise")
			if err := os.MkdirAll(miseDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if name == "mise.lock" {
				if err := os.WriteFile(filepath.Join(miseDir, "config.toml"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			loop := filepath.Join(miseDir, name)
			if err := os.Symlink(loop, loop); err != nil {
				t.Fatal(err)
			}
			r := &recorder{home: home}
			code, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), Options{
				ConfigDir: cfg, Home: home, ProjectDir: proj,
			})
			if code != 1 || err == nil || !strings.Contains(err.Error(), loop) {
				t.Errorf("code=%d err=%v, want exit 1 naming %s", code, err, loop)
			}
			if len(r.events) != 0 {
				t.Errorf("events: %v", r.events)
			}
		})
	}
}

// add dir finds the host global files again and refuses the same dirs as
// the start. A loop fails with exit 1.
func TestDirAddMiseDir(t *testing.T) {
	e := newDirEnv(t)
	k := e.recorded(t)
	miseDir := e.dir(t, "dots/mise")
	// The env of the session is read at the add, not at the start.
	e.env = map[string]string{"MISE_CONFIG_DIR": miseDir}
	ok := e.dir(t, "w/ok")
	for _, p := range []string{miseDir, e.dir(t, "dots/mise/sub"), e.dir(t, "dots")} {
		_, err := addDirs(t, k, ok, p)
		wantCode(t, err, control.CodeUsage, "refusing add dir "+p+", it overlaps")
		wantCode(t, err, control.CodeUsage, miseReason)
	}

	dots := e.dir(t, "links")
	miseLinks(t, filepath.Join(e.home, "m2"), dots)
	e.env = map[string]string{"MISE_CONFIG_DIR": filepath.Join(e.home, "m2")}
	for _, p := range []string{filepath.Join(dots, "b"), filepath.Join(dots, "c")} {
		_, err := addDirs(t, k, p)
		wantCode(t, err, control.CodeUsage, "refusing add dir "+p+", it overlaps")
		wantCode(t, err, control.CodeUsage, miseReason)
	}
	if _, err := addDirs(t, k, filepath.Join(dots, "a")); err != nil {
		t.Errorf("add of a link dir in the middle of the chain: %v", err)
	}

	loop := filepath.Join(e.home, "m3", "config.toml")
	e.dir(t, "m3")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	e.env = map[string]string{"MISE_CONFIG_DIR": filepath.Join(e.home, "m3")}
	e.log.Reset()
	_, err := addDirs(t, k, ok)
	wantCode(t, err, control.CodeFailed, loop)
	if got := e.log.String(); !strings.Contains(got, "reason=mise-global") {
		t.Errorf("log %q", got)
	}
}
