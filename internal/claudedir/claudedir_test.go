package claudedir

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stillsuit/internal/session"
)

func TestProjectDirName(t *testing.T) {
	// Expected values come from the Claude Code function run in node.
	tests := []struct{ path, want string }{
		{"/Users/dev/projects/stillsuit", "-Users-dev-projects-stillsuit"},
		{"/Users/dev/my.project_v2", "-Users-dev-my-project-v2"},
		{"/home/dev/café/\U0001F600x", "-home-dev-caf----x"},
		{"/home/dev/" + strings.Repeat("a", 250), "-home-dev-" + strings.Repeat("a", 190) + "-u4xdh7"},
		{"/home/dev/" + strings.Repeat("very-long-dir-name/", 15) + "end",
			"-home-dev-" + strings.Repeat("very-long-dir-name-", 10) + "-5sbp2s"},
	}
	for _, tt := range tests {
		if got := ProjectDirName(tt.path); got != tt.want {
			t.Errorf("ProjectDirName(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

func TestClaudeJSON(t *testing.T) {
	b, err := claudeJSON("/home/dev/proj")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"hasCompletedOnboarding": true,
		"projects": map[string]any{
			"/home/dev/proj": map[string]any{"hasTrustDialogAccepted": true},
		},
	}
	if !jsonEqual(got, want) {
		t.Errorf("got %s", b)
	}
}

func TestManagedSettings(t *testing.T) {
	for _, disable := range []bool{false, true} {
		b, err := managedSettings(disable)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{
			"permissions":       map[string]any{"defaultMode": "auto"},
			"env":               map[string]any{"DISABLE_AUTOUPDATER": "1"},
			"autoMemoryEnabled": false,
		}
		if disable {
			want["disableAllHooks"] = true
		}
		if !jsonEqual(got, want) {
			t.Errorf("disable=%v: got %s", disable, b)
		}
	}
}

func TestHooksNeedDisabling(t *testing.T) {
	home := "/home/dev"
	tests := []struct {
		name     string
		settings string
		want     bool
	}{
		{"no file", "", false},
		{"no hooks", `{"permissions":{"allow":[]}}`, false},
		{"hook without path", `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo done > \"$CLAUDE_ENV_FILE\""}]}]}}`, false},
		{"hook with home var", `{"hooks":{"Stop":[{"matcher":"","hooks":[{"type":"command","command":"bash $HOME/bin/x.sh"}]}]}}`, true},
		{"hook with absolute path", `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/opt/tool/check"}]}]}}`, true},
		{"status line with tilde", `{"statusLine":{"type":"command","command":"~/.claude/status.sh"}}`, true},
		{"status line with braced home", `{"statusLine":{"type":"command","command":"bash \"${HOME}/s.sh\""}}`, true},
		{"status line with literal home", `{"statusLine":{"type":"command","command":"bash x/home/dev/s.sh"}}`, true},
		{"status line without path", `{"statusLine":{"type":"command","command":"echo hi"}}`, false},
		{"file suggestion", `{"fileSuggestion":{"type":"command","command":"/usr/local/bin/fd"}}`, true},
		{"broken json", `{"hooks":`, true},
		{"dev null redirect", `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo x > /dev/null 2>&1"}]}]}}`, false},
		{"dev stderr", `{"statusLine":{"type":"command","command":"echo hi >/dev/stderr"}}`, false},
		{"dev null and real path", `{"statusLine":{"type":"command","command":"cat /dev/null /opt/x"}}`, true},
		{"home prefix of other dir", `{"statusLine":{"type":"command","command":"echo x/home/devops/y"}}`, false},
		{"home at end", `{"statusLine":{"type":"command","command":"echo x/home/dev"}}`, true},
		{"home before quote", `{"statusLine":{"type":"command","command":"echo 'x/home/dev'"}}`, true},
		{"apiKeyHelper path is not checked", `{"apiKeyHelper":"/usr/local/bin/key"}`, false},
		{"apiKeyHelper no path", `{"apiKeyHelper":"mykey"}`, false},
		{"awsAuthRefresh path is not checked", `{"awsAuthRefresh":"~/bin/login"}`, false},
		{"awsCredentialExport path is not checked", `{"awsCredentialExport":"bash $HOME/c.sh"}`, false},
		{"otelHeadersHelper path is not checked", `{"otelHeadersHelper":"/opt/h"}`, false},
		{"tool by name is not detected", `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"osascript -e done"}]}]}}`, false},
	}
	for _, tt := range tests {
		p := filepath.Join(t.TempDir(), "settings.json")
		if tt.settings != "" {
			if err := os.WriteFile(p, []byte(tt.settings), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got, _ := hooksNeedDisabling(p, home); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestPrepare(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	for _, d := range []string{"plugins", "skills", "projects/-other-project/memory"} {
		if err := os.MkdirAll(filepath.Join(claudeDir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	settings := `{"statusLine":{"type":"command","command":"bash $HOME/.claude/s.sh"}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	// CLAUDE.md is a symlink, as with a dotfiles manager.
	realMD := filepath.Join(home, "dotfiles", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(realMD), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realMD, []byte("# hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realMD, filepath.Join(claudeDir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	// The host home path itself may contain symlinks, for example on macOS.
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}

	proj := filepath.Join(home, "work", "my.proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := session.New(proj, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c, err := Prepare(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}

	projDir := filepath.Join(claudeDir, "projects", ProjectDirName(s.ProjectPath))
	memDir := filepath.Join(projDir, "memory")
	if fi, err := os.Stat(memDir); err != nil || !fi.IsDir() {
		t.Fatalf("project memory dir not created on host: %v", err)
	}

	byContainer := map[string]session.Mount{}
	for _, m := range c.Mounts {
		byContainer[m.Container] = m
	}
	want := map[string]struct {
		host string
		ro   bool
	}{
		claudeDir:                                 {filepath.Join(s.Dir, "claude"), false},
		filepath.Join(home, ".claude.json"):       {filepath.Join(s.Dir, "claude.json"), false},
		ManagedSettingsPath:                       {filepath.Join(s.Dir, "managed-settings.json"), true},
		filepath.Join(claudeDir, "settings.json"): {filepath.Join(realHome, ".claude", "settings.json"), true},
		filepath.Join(claudeDir, "plugins"):       {filepath.Join(realHome, ".claude", "plugins"), true},
		filepath.Join(claudeDir, "skills"):        {filepath.Join(realHome, ".claude", "skills"), true},
		filepath.Join(claudeDir, "CLAUDE.md"):     {filepath.Join(realHome, "dotfiles", "CLAUDE.md"), true},
		projDir:                                   {filepath.Join(realHome, ".claude", "projects", ProjectDirName(s.ProjectPath)), false},
		memDir:                                    {filepath.Join(s.Dir, "claude-memory"), false},
	}
	if len(c.Mounts) != len(want) {
		t.Errorf("got %d mounts, want %d: %+v", len(c.Mounts), len(want), c.Mounts)
	}
	for ctr, w := range want {
		m, ok := byContainer[ctr]
		if !ok {
			t.Errorf("no mount at %s", ctr)
			continue
		}
		if m.Host != w.host || m.ReadOnly != w.ro {
			t.Errorf("mount at %s: got %s ro=%v, want %s ro=%v", ctr, m.Host, m.ReadOnly, w.host, w.ro)
		}
	}
	for _, m := range c.Mounts {
		if strings.Contains(m.Container, "-other-project") {
			t.Errorf("other project mounted: %s", m.Container)
		}
	}

	// Parent mounts come first.
	for i, m := range c.Mounts {
		for _, n := range c.Mounts[i+1:] {
			if strings.HasPrefix(m.Container, n.Container+"/") {
				t.Errorf("%s comes before its parent %s", m.Container, n.Container)
			}
		}
	}

	// ~/.claude.json trusts the resolved project path.
	var cfg struct {
		Projects map[string]map[string]any `json:"projects"`
	}
	readJSON(t, filepath.Join(s.Dir, "claude.json"), &cfg)
	if cfg.Projects[s.ProjectPath]["hasTrustDialogAccepted"] != true {
		t.Errorf("project %s not trusted: %+v", s.ProjectPath, cfg.Projects)
	}

	// The status line uses $HOME, so hooks are off.
	var managed map[string]any
	readJSON(t, filepath.Join(s.Dir, "managed-settings.json"), &managed)
	if managed["disableAllHooks"] != true {
		t.Errorf("hooks not disabled: %+v", managed)
	}
	if managed["autoMemoryEnabled"] != false {
		t.Errorf("auto memory not off: %+v", managed)
	}
	if _, ok := managed["autoMemoryDirectory"]; ok {
		t.Errorf("autoMemoryDirectory set: %+v", managed)
	}

	if c.Env["DISABLE_AUTOUPDATER"] != "1" || c.Env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Errorf("env: %+v", c.Env)
	}
}

// newTestSession returns a session for a project under a fake home.
func newTestSession(t *testing.T, home string) *session.Session {
	t.Helper()
	proj := filepath.Join(home, "work", "proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := session.New(proj, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func captureStderr(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := stderr
	stderr = &buf
	t.Cleanup(func() { stderr = old })
	return &buf
}

func TestPrepareHooksStayOn(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo done > /dev/null"}]}]}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	errOut := captureStderr(t)
	s := newTestSession(t, home)
	if _, err := Prepare(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	var managed map[string]any
	readJSON(t, filepath.Join(s.Dir, "managed-settings.json"), &managed)
	if _, ok := managed["disableAllHooks"]; ok {
		t.Errorf("hooks disabled: %+v", managed)
	}
	if errOut.Len() != 0 {
		t.Errorf("unexpected stderr: %q", errOut.String())
	}
}

func TestPrepareHooksOffNotice(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"statusLine":{"type":"command","command":"bash $HOME/s.sh"}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	errOut := captureStderr(t)
	s := newTestSession(t, home)
	if _, err := Prepare(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	got := errOut.String()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "status line references a host path") {
		t.Errorf("stderr = %q", got)
	}
}

func TestPrepareMissingClaudeDir(t *testing.T) {
	home := t.TempDir()
	s := newTestSession(t, home)
	c, err := Prepare(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(home, ".claude"))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("claude dir: %v %v", fi, err)
	}
	// No shared entries exist, so only the generated mounts and the
	// project mounts are left.
	if len(c.Mounts) != 5 {
		t.Errorf("got %d mounts: %+v", len(c.Mounts), c.Mounts)
	}
}

func TestPrepareTwoSessions(t *testing.T) {
	home := t.TempDir()
	s1 := newTestSession(t, home)
	c1, err := Prepare(context.Background(), s1)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := session.New(s1.ProjectPath, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	c2, err := Prepare(context.Background(), s2)
	if err != nil {
		t.Fatal(err)
	}
	if s1.Dir == s2.Dir {
		t.Fatal("sessions share a dir")
	}
	projDir := filepath.Join(home, ".claude", "projects", ProjectDirName(s1.ProjectPath))
	host := func(c session.Contribution) string {
		for _, m := range c.Mounts {
			if m.Container == projDir {
				return m.Host
			}
		}
		t.Fatal("no project mount")
		return ""
	}
	if host(c1) != host(c2) {
		t.Errorf("project dir differs: %s vs %s", host(c1), host(c2))
	}
	for _, m := range c2.Mounts {
		if strings.HasPrefix(m.Host, s1.Dir) {
			t.Errorf("session 2 mounts session 1 dir: %s", m.Host)
		}
	}
}

func TestPrepareSymlinkedProjectDir(t *testing.T) {
	home := t.TempDir()
	s := newTestSession(t, home)
	name := ProjectDirName(s.ProjectPath)
	target := filepath.Join(home, "elsewhere", "transcripts")
	if err := os.MkdirAll(filepath.Join(target, "memory"), 0o700); err != nil {
		t.Fatal(err)
	}
	projects := filepath.Join(home, ".claude", "projects")
	if err := os.MkdirAll(projects, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(projects, name)); err != nil {
		t.Fatal(err)
	}
	c, err := Prepare(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	wantHost, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	projDir := filepath.Join(projects, name)
	found := false
	for _, m := range c.Mounts {
		if m.Container == projDir {
			found = true
			if m.Host != wantHost {
				t.Errorf("host = %s, want %s", m.Host, wantHost)
			}
		}
	}
	if !found {
		t.Error("no project mount")
	}
}

func TestPrepareOddProjectPath(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "work", "my proj:x")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := session.New(proj, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	c, err := Prepare(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	// The name under projects/ replaces ':' and ' ', so the mounts for the
	// project dir have none of them.
	name := ProjectDirName(s.ProjectPath)
	if strings.ContainsAny(name, ": ") {
		t.Fatalf("name %q has ':' or ' '", name)
	}
	projDir := filepath.Join(s.HomeDir, ".claude", "projects", name)
	found := false
	for _, m := range c.Mounts {
		if strings.ContainsAny(m.Host+m.Container, ":,") {
			t.Errorf("mount with ':' or ',': %+v", m)
		}
		if m.Container == projDir {
			found = true
		}
	}
	if !found {
		t.Error("no project mount")
	}
}

func TestProjectDirNameUnicodeForms(t *testing.T) {
	// Claude Code normalizes to NFC first. This code does not, so the
	// decomposed form of e-acute maps to another name. This pins that.
	nfc := "/home/dev/caf\u00e9"
	nfd := "/home/dev/cafe\u0301"
	if got, want := ProjectDirName(nfc), "-home-dev-caf-"; got != want {
		t.Errorf("NFC: got %q, want %q", got, want)
	}
	if got, want := ProjectDirName(nfd), "-home-dev-cafe-"; got != want {
		t.Errorf("NFD: got %q, want %q", got, want)
	}
	// Invalid UTF-8 becomes U+FFFD, one unit, one dash.
	if got, want := ProjectDirName("/home/dev/a\xffb"), "-home-dev-a-b"; got != want {
		t.Errorf("invalid UTF-8: got %q, want %q", got, want)
	}
}

// Podman creates missing mount targets as container root, which leaves dirs
// the user cannot delete on Linux. Prepare must create them.
func TestPrepareCreatesMountTargets(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	for _, d := range []string{"plugins", "skills"} {
		if err := os.MkdirAll(filepath.Join(claudeDir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"settings.json", "CLAUDE.md"} {
		if err := os.WriteFile(filepath.Join(claudeDir, f), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	proj := filepath.Join(home, "work", "p")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := session.New(proj, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c, err := Prepare(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}

	var base string
	for _, m := range c.Mounts {
		if m.Container == claudeDir {
			base = m.Host
		}
	}
	if base == "" {
		t.Fatal("no mount for the claude dir")
	}
	checked := 0
	for _, m := range c.Mounts {
		rel, err := filepath.Rel(claudeDir, m.Container)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		// The memory target sits in the host project dir.
		if filepath.Base(rel) == "memory" {
			continue
		}
		fi, err := os.Stat(filepath.Join(base, rel))
		if err != nil {
			t.Errorf("mount target %s missing: %v", rel, err)
			continue
		}
		hostFi, err := os.Stat(m.Host)
		if err != nil {
			t.Fatal(err)
		}
		if fi.IsDir() != hostFi.IsDir() {
			t.Errorf("mount target %s: dir=%v, host dir=%v", rel, fi.IsDir(), hostFi.IsDir())
		}
		checked++
	}
	// plugins, skills, settings.json, CLAUDE.md and the project dir.
	if checked != 5 {
		t.Errorf("checked %d targets, want 5", checked)
	}
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
