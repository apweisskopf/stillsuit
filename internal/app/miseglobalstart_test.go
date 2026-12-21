package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stillsuit/internal/container"
	"stillsuit/internal/miseglobal"
)

const (
	globalConfig = "[settings]\nexperimental = true\n\n[tools]\nnode = \"22\"\n\"npm:@scope/pkg\" = { version = \"1.0.0\", secret_opt = \"hunter2\" }\n"
	globalLock   = "[[tools.node]]\nversion = \"22.1.0\"\n"
)

// writeGlobal writes the fake host global config under the fake home.
func writeGlobal(t *testing.T, home, config, lock string) string {
	t.Helper()
	dir := filepath.Join(home, ".config", "mise")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if lock != "" {
		if err := os.WriteFile(filepath.Join(dir, "mise.lock"), []byte(lock), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// globalStart runs a start in project with the global config written
// into the fake home. The files of the session dir at the install step
// and at the container run are read into the two maps.
func globalStart(t *testing.T, r *recorder, project, config, lock string, edit func(*Options)) (m miseRun, atInstall, atRun map[string]string) {
	t.Helper()
	read := func(dirs ...string) map[string]string {
		out := map[string]string{}
		for _, d := range dirs {
			entries, _ := os.ReadDir(d)
			for _, e := range entries {
				b, _ := os.ReadFile(filepath.Join(d, e.Name()))
				out[filepath.Join(filepath.Base(d), e.Name())] = string(b)
			}
		}
		return out
	}
	r.onInstall = func() {
		atInstall = read(filepath.Join(r.session.Dir, miseglobal.SessionDir), filepath.Join(r.session.Dir, miseglobal.InstallDir))
	}
	r.onRun = func() {
		atRun = read(filepath.Join(r.session.Dir, miseglobal.SessionDir), filepath.Join(r.session.Dir, miseglobal.InstallDir))
	}
	m = doMiseStart(t, r, project, t.Context(), func(o *Options) {
		if config != "" {
			writeGlobal(t, o.Home, config, lock)
		}
		if edit != nil {
			edit(o)
		}
	})
	return m, atInstall, atRun
}

// A project dir without a mise config but with global tools gets the
// volume, the lock, the install step and the session mount. The install
// step and the session get the generated dirs.
func TestMiseGlobalOnly(t *testing.T) {
	r, _ := newMiseRecorder(t)
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, atInstall, _ := globalStart(t, r, project, globalConfig, globalLock, nil)
	if m.err != nil || m.code != 0 {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	if !contains(r.events, "install") || m.stamp(t) != fakeImageID {
		t.Errorf("events %v, stamp %q", r.events, m.stamp(t))
	}
	if !contains(r.misePodman.calls, "create "+m.volume+" stillsuit-test.mise.project="+project) {
		t.Errorf("podman calls: %v", r.misePodman.calls)
	}
	log := r.log.String()
	for _, l := range []string{"mise volume " + m.volume + ": lock taken", "mise volume " + m.volume + ": lock released"} {
		if !strings.Contains(log, l+"\n") {
			t.Errorf("log lacks %q:\n%s", l, log)
		}
	}
	dir := r.session.Dir
	if r.installSpec.GlobalDir != filepath.Join(dir, "mise-install") || !r.installSpec.NoProjectConfig {
		t.Errorf("install spec: %+v", r.installSpec)
	}
	if r.spec.MiseVolume != m.volume || r.spec.MiseGlobalDir != filepath.Join(dir, "mise") {
		t.Errorf("session spec: volume %q global %q", r.spec.MiseVolume, r.spec.MiseGlobalDir)
	}
	// The files exist at the install step. Only the install dir has the
	// lockfile.
	if len(atInstall) != 3 || atInstall["mise-install/mise.lock"] != globalLock ||
		atInstall["mise/config.toml"] == "" || atInstall["mise/config.toml"] != atInstall["mise-install/config.toml"] {
		t.Errorf("files at the install step: %v", atInstall)
	}
	cfg := atInstall["mise/config.toml"]
	if !strings.Contains(cfg, "[tools]") || strings.Contains(cfg, "experimental") {
		t.Errorf("generated config:\n%s", cfg)
	}
}

// The log line names the host file and the tool names. Values stay out.
func TestMiseGlobalLogLine(t *testing.T) {
	r, project := newMiseRecorder(t)
	var host string
	m := doMiseStart(t, r, project, t.Context(), func(o *Options) {
		host = writeGlobal(t, o.Home, globalConfig, globalLock)
	})
	if m.err != nil || m.code != 0 {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	want := "mise global tools: file=\"" + host + "\" tools=\"node\",\"npm:@scope/pkg\"\n"
	log := r.log.String()
	if !strings.Contains(log, want) {
		t.Errorf("log lacks %q:\n%s", want, log)
	}
	for _, v := range []string{"hunter2", "1.0.0", "secret_opt"} {
		if strings.Contains(log, v) {
			t.Errorf("log has the value %q:\n%s", v, log)
		}
	}
}

// With a project config and global tools, both get the install step.
func TestMiseGlobalWithProject(t *testing.T) {
	r, project := newMiseRecorder(t)
	m, _, atRun := globalStart(t, r, project, globalConfig, "", nil)
	if m.err != nil || m.code != 0 {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	if r.installSpec.NoProjectConfig || r.installSpec.GlobalDir == "" || r.spec.MiseGlobalDir == "" {
		t.Errorf("install spec %+v, session global %q", r.installSpec, r.spec.MiseGlobalDir)
	}
	// Without a host lockfile, no copy.
	if _, ok := atRun["mise-install/mise.lock"]; ok {
		t.Errorf("lockfile copy without a host lockfile: %v", atRun)
	}
}

// Without a mise config and without global tools there is no volume, no
// lock and no install step, also after a warning for the host file.
func TestMiseGlobalWarningMeansNone(t *testing.T) {
	const secret = "token = \"hunter2\" ="
	for _, rebuild := range []bool{false, true} {
		r, _ := newMiseRecorder(t)
		project := t.TempDir()
		m, _, _ := globalStart(t, r, project, "[tools]\n"+secret+"\n", "", func(o *Options) { o.RebuildMise = rebuild })
		if m.err != nil || m.code != 0 {
			t.Fatalf("code=%d err=%v", m.code, m.err)
		}
		if len(r.misePodman.calls) != 0 || contains(r.events, "install") || r.spec.MiseVolume != "" || r.spec.MiseGlobalDir != "" {
			t.Errorf("calls %v, events %v, spec %+v", r.misePodman.calls, r.events, r.spec)
		}
		warn := "stillsuit: warning: cannot parse the mise global config "
		if !strings.Contains(m.stderr, warn) || !strings.Contains(m.stderr, ", line 2, no global tools\n") {
			t.Errorf("stderr: %q", m.stderr)
		}
		if !strings.Contains(r.log.String(), "warning: cannot parse the mise global config ") {
			t.Errorf("log:\n%s", r.log.String())
		}
		if strings.Contains(m.stderr+r.log.String(), "hunter2") {
			t.Error("the warning leaks the file content")
		}
		line := "stillsuit: --rebuild-mise: the project dir has no mise config, there is nothing to refill\n"
		if strings.Contains(m.stderr, line) != rebuild {
			t.Errorf("rebuild=%v stderr: %q", rebuild, m.stderr)
		}
	}
}

// With a project config, a warning goes on without global tools.
func TestMiseGlobalWarningWithProject(t *testing.T) {
	r, project := newMiseRecorder(t)
	m, _, _ := globalStart(t, r, project, "[tools\n", "", nil)
	if m.err != nil || m.code != 0 {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	if !strings.Contains(m.stderr, "stillsuit: warning: cannot parse the mise global config ") ||
		r.installSpec.GlobalDir != "" || r.spec.MiseGlobalDir != "" || r.spec.MiseVolume != m.volume {
		t.Errorf("stderr %q, install %+v, session global %q", m.stderr, r.installSpec, r.spec.MiseGlobalDir)
	}
}

// --rebuild-mise with global tools only wipes and refills, and prints no
// no-config line.
func TestMiseGlobalRebuild(t *testing.T) {
	r, _ := newMiseRecorder(t)
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := r.mise.VolumeName(project)
	r.misePodman.volumes[name] = true
	if err := r.mise.WriteStamp(name, fakeImageID); err != nil {
		t.Fatal(err)
	}
	m, _, _ := globalStart(t, r, project, globalConfig, globalLock, func(o *Options) { o.RebuildMise = true })
	if m.err != nil || m.code != 0 {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	if !contains(r.misePodman.calls, "rm "+name) || !contains(r.events, "install") ||
		!strings.Contains(m.stderr, "the mise volume is filled again: --rebuild-mise is given\n") ||
		strings.Contains(m.stderr, "nothing to refill") {
		t.Errorf("calls %v, stderr %q", r.misePodman.calls, m.stderr)
	}
}

// A change of the global tools between two starts does not wipe a current
// volume. The stamp stays the image ID.
func TestMiseGlobalChangeNoWipe(t *testing.T) {
	r, project := newMiseRecorder(t)
	name := r.mise.VolumeName(project)
	r.misePodman.volumes[name] = true
	if err := r.mise.WriteStamp(name, fakeImageID); err != nil {
		t.Fatal(err)
	}
	changed := "[tools]\nnode = \"24\"\npython = \"3.13\"\n"
	for _, cfg := range []string{globalConfig, changed} {
		r.events = nil
		m, atInstall, _ := globalStart(t, r, project, cfg, globalLock, nil)
		if m.err != nil || m.code != 0 {
			t.Fatalf("code=%d err=%v", m.code, m.err)
		}
		if contains(r.misePodman.calls, "rm "+name) || strings.Contains(m.stderr, "filled again") ||
			!contains(r.events, "install") || m.stamp(t) != fakeImageID {
			t.Errorf("calls %v, stderr %q, stamp %q", r.misePodman.calls, m.stderr, m.stamp(t))
		}
		if got := atInstall[filepath.Join(miseglobal.InstallDir, "config.toml")]; !strings.Contains(got, "node") ||
			(cfg == changed) != strings.Contains(got, "python") {
			t.Errorf("install config %q", got)
		}
	}
}

// Exit 123 from the start install in the session shows the message also
// with global tools and no project config, and names the deny log. Without
// either it does not.
func TestMiseGlobalSessionExit123(t *testing.T) {
	for _, global := range []bool{true, false} {
		r, _ := newMiseRecorder(t)
		project := t.TempDir()
		r.code = container.ExitMise
		cfg := ""
		if global {
			cfg = globalConfig
		}
		m, _, _ := globalStart(t, r, project, cfg, globalLock, nil)
		if global != (m.err != nil && strings.Contains(m.err.Error(), "mise install in the container failed") &&
			strings.Contains(m.err.Error(), "see the blocked targets in "+r.holder.LogDir)) {
			t.Errorf("global=%v: err %v", global, m.err)
		}
		if m.code != container.ExitMise {
			t.Errorf("global=%v: code %d", global, m.code)
		}
	}
}

// An unreadable host lockfile ends the start with exit 1 before any
// volume step.
func TestMiseGlobalLockfileUnreadable(t *testing.T) {
	r, project := newMiseRecorder(t)
	m := doMiseStart(t, r, project, t.Context(), func(o *Options) {
		writeGlobal(t, o.Home, globalConfig, "")
		// A dir where the lockfile should be fails the read.
		if err := os.Mkdir(filepath.Join(o.Home, ".config", "mise", "mise.lock"), 0o700); err != nil {
			t.Fatal(err)
		}
	})
	if m.code != 1 || m.err == nil || !strings.Contains(m.err.Error(), "mise.lock") {
		t.Errorf("code=%d err=%v", m.code, m.err)
	}
	if len(r.misePodman.calls) != 0 || contains(r.events, "install") {
		t.Errorf("calls %v, events %v", r.misePodman.calls, r.events)
	}
}
