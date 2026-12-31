//go:build integration

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/claudedir"
	"stillsuit/internal/config"
	"stillsuit/internal/container"
	"stillsuit/internal/control"
	"stillsuit/internal/egress"
	"stillsuit/internal/ghproxy"
	"stillsuit/internal/ghproxy/fakegithub"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/gitlab"
	"stillsuit/internal/image"
	"stillsuit/internal/misevol"
	"stillsuit/internal/session"
)

// TestSessionIntegration runs the whole chain with a shell command in place
// of claude. It needs podman and network for the image build. It builds the
// shared test image or reuses it, see image.TestImage. No real Claude token
// is used. GitHub is a fake on the host, with a fake token. Nothing reaches
// the real GitHub.
//
// It runs one session per GitHub config: a read rule, a write rule and no
// github section. The image is built once and reused.
func TestSessionIntegration(t *testing.T) {
	requireRootless(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	// Temp config dir with a fake Claude token in the claudetoken format.
	cfgDir := t.TempDir()
	tokenFile, _ := json.Marshal(map[string]any{
		"token":   fakeClaudeToken,
		"created": time.Now().UTC().Format(time.RFC3339),
	})
	if err := os.WriteFile(filepath.Join(cfgDir, "claude-token"), tokenFile, 0o600); err != nil {
		t.Fatal(err)
	}
	// The run builds stillsuit-test images with the cleanup off. The
	// stillsuit images of a real run must survive it.
	before := stillsuitImages(t)
	t.Cleanup(func() {
		after := map[string]bool{}
		for _, ref := range stillsuitImages(t) {
			after[ref] = true
		}
		for _, ref := range before {
			if !after[ref] {
				t.Errorf("image %s from before the run is gone", ref)
			}
		}
	})
	// The proxy CA from STILLSUIT_TEST_PROXY_CA_FILE, if set.
	proxyCAFile, _, err := image.HostProxyCA()
	if err != nil {
		t.Fatal(err)
	}
	// The mise volumes of the runs are test volumes, with lock and stamp
	// files in a temp dir.
	mise := misevol.New(misevol.TestConfig(t.TempDir()), nil)
	h := &sessionHarness{home: home, cfgDir: cfgDir, proxyCAFile: proxyCAFile, mise: mise}

	t.Run("read", func(t *testing.T) {
		fake := fakegithub.New(t)
		rc := rules.Config{HasSection: true, Rules: []rules.Rule{{Match: fakegithub.Repo, Permission: rules.PermRead}}}
		// An added dir next to the project, mounted read-write at its path with
		// the :rw suffix.
		added := h.tempDir(t, "added-")
		h.addDirs = []string{added + ":rw"}
		defer func() { h.addDirs = nil }()
		script := `
echo "== lsremote"
git ls-remote ` + fakegithub.RepoURL + ` HEAD && echo LSREMOTE_OK
echo "== gh"
echo "login=$(gh api user --jq .login)"
echo "== push"
mkdir -p "$HOME/pushtest" && cd "$HOME/pushtest" && git init -q . &&
  git -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m t &&
  git push ` + fakegithub.RepoURL + ` HEAD:refs/heads/t 2>&1
echo "push_exit=$?"
cd "$OLDPWD"
echo "== env"
env | grep -E '^(GH_TOKEN|GITHUB_TOKEN)=' | sed 's/=.*/=<set>/'
echo "gh_token_dummy=$(env | grep -c '^GH_TOKEN=')"
if [ -e "$HOME/.claude/settings.json" ]; then
  if echo '{}' > "$HOME/.claude/settings.json.tmp" && mv "$HOME/.claude/settings.json.tmp" "$HOME/.claude/settings.json"; then echo settings_replaced=yes; else echo settings_replaced=no; fi
else
  echo settings_absent
fi
[ -e "$HOME/.claude.json" ] && echo claudejson_exists
[ -n "$CLAUDE_CODE_OAUTH_TOKEN" ] && echo oauth_token_set
touch "$PWD/created-in-container" && echo project_write_ok
touch "` + added + `/created-in-container" && echo added_write_ok
`
		hostSettings := filepath.Join(home, ".claude", "settings.json")
		settingsBefore, settingsErr := os.ReadFile(hostSettings)
		out, logData, proj := h.run(t, fake, rc, script)

		for _, want := range []string{
			"LSREMOTE_OK", fake.Head + "\tHEAD", "login=" + fakegithub.Login, "claudejson_exists",
			"oauth_token_set", "project_write_ok", "added_write_ok",
			"denied by GitHub proxy", "needs permission write", "push_exit=128",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q", want)
			}
		}
		if strings.Contains(out, "push_exit=0") {
			t.Error("git push worked")
		}
		if !strings.Contains(out, "403") {
			t.Error("push output has no 403")
		}
		if fake.Ref(t, "refs/heads/t") != "" {
			t.Error("the push reached the fake repo")
		}
		if strings.Contains(out, "GITHUB_TOKEN=") {
			t.Error("GITHUB_TOKEN is set")
		}
		// The container gets a copy of settings.json. Replacing it by rename
		// works and never reaches the host file.
		if settingsErr == nil {
			if !strings.Contains(out, "settings_replaced=yes") {
				t.Error("settings.json cannot be replaced in the container")
			}
			if after, _ := os.ReadFile(hostSettings); !bytes.Equal(after, settingsBefore) {
				t.Error("host settings.json changed")
			}
		}

		// The files from the container belong to the developer.
		for _, dir := range []string{proj, added} {
			st2, err := os.Stat(filepath.Join(dir, "created-in-container"))
			if err != nil {
				t.Fatalf("file not created: %v", err)
			}
			if uid := st2.Sys().(*syscall.Stat_t).Uid; int(uid) != os.Getuid() {
				t.Errorf("file owner uid in %s = %d, want %d", dir, uid, os.Getuid())
			}
		}
		if !strings.Contains(logData, "allow GET api.github.com /user") {
			t.Error("gh request did not go through the proxy")
		}
	})

	t.Run("added parent", func(t *testing.T) {
		fake := fakegithub.New(t)
		// An added dir that contains the project. The project mount sits on
		// top of its mount.
		parent := h.tempDir(t, "parent-")
		if err := os.WriteFile(filepath.Join(parent, "parent-file"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		h.addDirs, h.projParent, h.markProject = []string{parent + ":rw"}, parent, "created-by-test"
		defer func() { h.addDirs, h.projParent, h.markProject = nil, "", "" }()
		script := `
[ -e "$PWD/created-by-test" ] && echo project_content_ok
[ -e "` + parent + `/parent-file" ] && echo parent_content_ok
touch "$PWD/created-in-container" && echo project_write_ok
touch "` + parent + `/created-in-container" && echo parent_write_ok
`
		out, _, proj := h.run(t, fake, rules.Config{}, script)

		if filepath.Dir(proj) != parent {
			t.Fatalf("project %s is not in %s", proj, parent)
		}
		for _, want := range []string{"project_content_ok", "parent_content_ok", "project_write_ok", "parent_write_ok"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q", want)
			}
		}
		for _, dir := range []string{proj, parent} {
			if _, err := os.Stat(filepath.Join(dir, "created-in-container")); err != nil {
				t.Errorf("file not created in %s: %v", dir, err)
			}
		}
		// The shell command replaces claude, so its argv cannot show the
		// arg. The unit tests check that BuildArgs puts it there.
		if !slices.Contains(h.claudeArgs, "--add-dir="+parent) {
			t.Errorf("claude args %v lack --add-dir=%s", h.claudeArgs, parent)
		}
	})

	t.Run("added ro parent", func(t *testing.T) {
		fake := fakegithub.New(t)
		// A ro added dir that contains the project. The project mount sits
		// on top of it and stays writable, the outer dir does not.
		parent := h.tempDir(t, "roparent-")
		if err := os.WriteFile(filepath.Join(parent, "parent-file"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		h.addDirs, h.projParent, h.markProject = []string{parent + ":ro"}, parent, "created-by-test"
		defer func() { h.addDirs, h.projParent, h.markProject = nil, "", "" }()
		script := `
[ -e "$PWD/created-by-test" ] && echo project_content_ok
[ -e "` + parent + `/parent-file" ] && echo parent_content_ok
touch "$PWD/created-in-container" && echo project_write_ok
touch "` + parent + `/created-in-container" 2>&1 | grep -q 'Read-only file system' && echo parent_write_refused
command -v unshare >/dev/null && echo unshare_present
unshare -rm sh -c 'echo userns_ok; mount -o remount,rw,bind "` + parent + `" 2>/dev/null && echo remount_ok; touch "` + parent + `/created-after-remount" 2>&1' | sed 's/^touch: .*Read-only file system.*/remount_write_refused/'
exit 0
`
		out, _, proj := h.run(t, fake, rules.Config{}, script)

		if filepath.Dir(proj) != parent {
			t.Fatalf("project %s is not in %s", proj, parent)
		}
		for _, want := range []string{"project_content_ok", "parent_content_ok", "project_write_ok", "parent_write_refused", "unshare_present", "userns_ok", "remount_write_refused"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q", want)
			}
		}
		for _, bad := range []string{"remount_ok"} {
			if strings.Contains(out, bad) {
				t.Errorf("output has %q", bad)
			}
		}
		if _, err := os.Stat(filepath.Join(proj, "created-in-container")); err != nil {
			t.Errorf("file not created in %s: %v", proj, err)
		}
		for _, name := range []string{"created-in-container", "created-after-remount"} {
			if _, err := os.Stat(filepath.Join(parent, name)); err == nil {
				t.Errorf("%s appeared in the ro dir %s", name, parent)
			}
		}
		if !slices.Contains(h.claudeArgs, "--add-dir="+parent) {
			t.Errorf("claude args %v lack --add-dir=%s", h.claudeArgs, parent)
		}
	})

	// The one session with open egress.
	t.Run("write", func(t *testing.T) {
		h.open = true
		defer func() { h.open = false }()
		fake := fakegithub.NewWrite(t)
		rc := rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "fake-owner/*", Permission: rules.PermWrite}}}
		script := `
git ls-remote ` + fakegithub.RepoURL + ` HEAD && echo LSREMOTE_OK
mkdir -p "$HOME/pushtest" && cd "$HOME/pushtest" && git init -q . &&
  git -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m t &&
  echo "pushed=$(git rev-parse HEAD)" &&
  git push ` + fakegithub.RepoURL + ` HEAD:refs/heads/t 2>&1
echo "push_exit=$?"
`
		out, logData, _ := h.run(t, fake, rc, script)

		for _, want := range []string{"LSREMOTE_OK", "push_exit=0"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q", want)
			}
		}
		_, pushed, _ := strings.Cut(out, "pushed=")
		pushed, _, _ = strings.Cut(pushed, "\n")
		if got := fake.Ref(t, "refs/heads/t"); got == "" || got != pushed {
			t.Errorf("pushed branch in the fake repo = %q, want %q", got, pushed)
		}
		if len(fake.ReceivePack()) == 0 {
			t.Error("no receive-pack request reached the fake")
		}
		if !strings.Contains(logData, "allow POST github.com /"+fakegithub.Repo+".git/git-receive-pack") {
			t.Error("the push did not go through the proxy")
		}
		if strings.Contains(logData, "egress: filter") {
			t.Error("a filter runs with open egress")
		}
	})

	t.Run("no section", func(t *testing.T) {
		fake := fakegithub.New(t)
		script := `
git ls-remote ` + fakegithub.RepoURL + ` HEAD 2>&1
echo "lsremote_exit=$?"
gh api user 2>&1
echo "gh_exit=$?"
[ -e "$HOME/.ssh" ] && echo home_ssh_exists
[ -f /etc/stillsuit/ssh/known_hosts ] && [ ! -s /etc/stillsuit/ssh/known_hosts ] && echo ssh_known_hosts_empty
[ -f /etc/ssh/ssh_config.d/stillsuit.conf ] && echo ssh_config_ok
[ "$SSH_AUTH_SOCK" = ` + container.SSHAuthSock + ` ] && [ -S "$SSH_AUTH_SOCK" ] && echo ssh_relay_ok
[ -n "$STILLSUIT_SSH_AGENT" ] && [ -n "$STILLSUIT_SSH_AGENT_PASSWORD" ] && echo ssh_agent_env_set
ssh-add -l >/dev/null 2>&1; echo "ssh_add_exit=$?"
[ -f "$HOME/.aws/credentials" ] && [ ! -s "$HOME/.aws/credentials" ] && [ -f "$HOME/.aws/config" ] && [ ! -s "$HOME/.aws/config" ] && echo aws_files_empty
touch "$HOME/.aws/x" 2>/dev/null && echo aws_writable
[ -n "$AWS_PROFILE" ] && echo aws_profile_set
touch "$HOME/.terraform.d/x" 2>/dev/null && echo tfc_home_writable
[ "$(cat "$HOME/.terraform.d/credentials.tfrc.json" 2>/dev/null)" = "{}" ] && echo tfc_link_default
touch /etc/stillsuit/tfc/x 2>/dev/null && echo tfc_mount_writable
[ "$(tail -n +2 /etc/stillsuit/info/list.txt)" = "stub list" ] && echo info_list_ok
touch /etc/stillsuit/info/x 2>/dev/null && echo info_mount_writable
[ -e ` + gitlab.ContainerDir + ` ] && echo gitlab_dir_exists
git config --list | grep -iE '^credential\.|followredirects|` + gitlab.ContainerDir + `' | sed 's/^/gitlab_git_config /'
git config --get-regexp '^url\.' | grep -iv '^url\.https://github\.com/\.insteadof ' | sed 's/^/gitlab_git_config /'
true
`
		out, logData, _ := h.run(t, fake, rules.Config{}, script)

		for _, want := range []string{"denied by GitHub proxy", "no github section in the config, and GitHub refused it without a token", "GET /user, no github section in the config"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q", want)
			}
		}
		if strings.Contains(out, "lsremote_exit=0") || strings.Contains(out, "gh_exit=0") {
			t.Error("a GitHub request worked without a github section")
		}
		// Without a gitlab section there is nothing of GitLab in the
		// container.
		for _, bad := range []string{"gitlab_dir_exists", "gitlab_git_config"} {
			if strings.Contains(out, bad) {
				t.Errorf("output has %q without a gitlab section", bad)
			}
		}
		// Without SSH hosts the SSH env, mounts and relay are there, with
		// an empty allowlist. The filter denies even the list of keys.
		for _, want := range []string{"ssh_known_hosts_empty", "ssh_config_ok", "ssh_relay_ok", "ssh_agent_env_set", "aws_files_empty", "tfc_home_writable", "tfc_link_default", "info_list_ok"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q without SSH hosts and AWS profiles", want)
			}
		}
		for _, bad := range []string{"home_ssh_exists", "ssh_add_exit=0", "aws_writable", "aws_profile_set", "tfc_mount_writable", "info_mount_writable"} {
			if strings.Contains(out, bad) {
				t.Errorf("output has %q", bad)
			}
		}
		if !strings.Contains(logData, "sshagent: deny list reason=no-hosts") {
			t.Error("log lacks the denied list request")
		}
		if strings.Contains(out+h.stderr, "SSH relay did not start") {
			t.Error("relay warning in a working session")
		}
		// Only git ls-remote reaches GitHub, without the token.
		if reqs := fake.Requests(); len(reqs) != 1 || reqs[0].Authorization != "" {
			t.Errorf("the fake GitHub got %+v", reqs)
		}
	})

	// The project dir is a git repo with a remote for the fake repo. The
	// rule @remotes read gives read.
	remotesRead := rules.Rule{Match: "@remotes", Permission: rules.PermRead}
	t.Run("current repo read", func(t *testing.T) {
		fake := fakegithub.New(t)
		h.projRemotes = map[string]string{"origin": fakegithub.RepoURL}
		defer func() { h.projRemotes = nil }()
		out, logData, _ := h.run(t, fake, rules.Config{HasSection: true, Rules: []rules.Rule{remotesRead}}, currentRepoScript)
		for _, want := range []string{"LSREMOTE_OK", fake.Head + "\tHEAD", "denied by GitHub proxy", "needs permission write", "rule 1 (@remotes) grants read", "push_exit=128"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q", want)
			}
		}
		if strings.Contains(out, "push_exit=0") || fake.Ref(t, "refs/heads/t") != "" {
			t.Error("the push worked with a read rule")
		}
		if !strings.Contains(h.stderr, "stillsuit: github read for "+fakegithub.Repo+" (remote origin), rule 1 (@remotes)") {
			t.Errorf("stderr lacks the start line:\n%s", tail(h.stderr))
		}
		for _, want := range []string{"stillsuit: pinned the remotes of ", "stillsuit:   origin " + fakegithub.RepoURL} {
			if !strings.Contains(h.stderr, want) {
				t.Errorf("stderr lacks the pin line %q:\n%s", want, tail(h.stderr))
			}
		}
		if !strings.Contains(logData, "cfg=1") {
			t.Error("log lacks cfg=1")
		}
	})

	// Same, with @origin write in front.
	t.Run("current repo write", func(t *testing.T) {
		fake := fakegithub.NewWrite(t)
		h.projRemotes = map[string]string{"origin": fakegithub.RepoURL}
		defer func() { h.projRemotes = nil }()
		rc := rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "@origin", Permission: rules.PermWrite}, remotesRead}}
		out, _, _ := h.run(t, fake, rc, currentRepoScript)
		for _, want := range []string{"LSREMOTE_OK", "push_exit=0"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q", want)
			}
		}
		_, pushed, _ := strings.Cut(out, "pushed=")
		pushed, _, _ = strings.Cut(pushed, "\n")
		if got := fake.Ref(t, "refs/heads/t"); got == "" || got != pushed {
			t.Errorf("pushed branch in the fake repo = %q, want %q", got, pushed)
		}
		if !strings.Contains(h.stderr, "stillsuit: github write for "+fakegithub.Repo+" (remote origin), rule 1 (@origin)") {
			t.Errorf("stderr lacks the start line:\n%s", tail(h.stderr))
		}
	})

	t.Run("ssh", func(t *testing.T) { testSSHSession(t, h) })

	t.Run("add dir", func(t *testing.T) { testAddDirSession(t, h) })

	t.Run("add ro dir over the project", func(t *testing.T) { testAddRODirOverProject(t, h) })

	t.Run("mise", func(t *testing.T) { testMiseSession(t, h) })

	t.Run("mcp", func(t *testing.T) { testMCPSession(t, h) })

	t.Run("egress", func(t *testing.T) { testEgressSession(t, h) })

	t.Run("egress bypass", func(t *testing.T) { testEgressBypass(t, h) })
}

// testMiseSession runs a cold and a warm start in one project dir with a
// mise config, on a test volume. The config has no tools, so nothing is
// downloaded. The volume, the install step and the stamp still run. The
// install step joins the egress filter.
func testMiseSession(t *testing.T, h *sessionHarness) {
	// Not under ~/.cache: podman creates the parent dirs of a mount in HOME
	// root-owned, and mise writes to ~/.cache, ~/.config and ~/.local.
	top, err := os.MkdirTemp(h.home, ".stillsuit-test-mise-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(top) })
	if top, err = filepath.EvalSymlinks(top); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(top, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "mise.toml"), []byte("[tools]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	name := h.mise.VolumeName(proj)
	if !strings.HasPrefix(name, "stillsuit-test-mise-") {
		t.Fatalf("not a test volume: %s", name)
	}
	t.Cleanup(func() { exec.Command("podman", "volume", "rm", "-f", name).Run() })
	h.projDir = proj
	defer func() { h.projDir = "" }()

	// Writes in the session go to the overlay and never reach the volume.
	script := `
grep -q ' /opt/mise ' /proc/mounts && echo mise_mounted
[ -e /opt/mise/session-marker ] && echo marker_survived
touch /opt/mise/session-marker && echo overlay_write_ok
`
	check := func(out, logData string) {
		t.Helper()
		for _, want := range []string{"mise_mounted", "overlay_write_ok"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q", want)
			}
		}
		if strings.Contains(out, "marker_survived") {
			t.Error("a session write reached the volume")
		}
		for _, want := range []string{
			"mise volume " + name + ": not in use\n",
			"mise install step exit code=0 err=<nil>\n",
			"mise stamp written image=",
			"mise volume " + name + ": lock released\n",
		} {
			if !strings.Contains(logData, want) {
				t.Errorf("log lacks %q", want)
			}
		}
		if strings.Contains(h.stderr, "filled again") {
			t.Errorf("stderr has a refill line:\n%s", tail(h.stderr))
		}
		// The install container is gone.
		users, err := exec.Command("podman", "ps", "-a", "--filter", "volume="+name, "--format", "{{.Names}}").Output()
		if err != nil || strings.TrimSpace(string(users)) != "" {
			t.Errorf("containers on the volume: %q %v", users, err)
		}
	}

	out, logData, _ := h.run(t, fakegithub.New(t), rules.Config{}, script)
	check(out, logData)
	if !strings.Contains(logData, "mise volume "+name+": created\n") || !strings.Contains(logData, "mise stamp: missing\n") {
		t.Errorf("cold start log lacks the create and the missing stamp")
	}
	label, err := exec.Command("podman", "volume", "inspect", "--format", `{{index .Labels "stillsuit-test.mise.project"}}`, name).Output()
	if err != nil || strings.TrimSpace(string(label)) != proj {
		t.Errorf("volume label %q: %v", label, err)
	}
	stamp, err := h.mise.ReadStamp(name)
	if err != nil || len(stamp) != 64 {
		t.Fatalf("stamp %q: %v", stamp, err)
	}

	out, logData, _ = h.run(t, fakegithub.New(t), rules.Config{}, script)
	check(out, logData)
	if !strings.Contains(logData, "mise stamp: current\n") || strings.Contains(logData, ": created\n") || strings.Contains(logData, ": wiped") {
		t.Errorf("warm start log is not warm")
	}
	if again, _ := h.mise.ReadStamp(name); again != stamp {
		t.Errorf("stamp changed from %s to %s", stamp, again)
	}
}

// testAddDirSession adds a dir to a running session over the control
// channel. The start record runs against the real container, and the
// container sees the dir without a restart.
func testAddDirSession(t *testing.T, h *sessionHarness) {
	skipNoDirChange(t)

	fake := fakegithub.New(t)
	extra := h.tempDir(t, "extra-")
	if err := os.WriteFile(filepath.Join(extra, "marker-from-host"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The container waits up to 30 seconds for the dir.
	script := `
for i in $(seq 1 300); do
  if [ -d '` + extra + `' ]; then ls '` + extra + `'; exit 0; fi
  sleep 0.1
done
echo extra_missing
exit 1
`
	addErr := make(chan error, 1)
	h.started = func(logPath, sessionDir string) {
		go func() { addErr <- addDirWhenRecorded(t, logPath, sessionDir, extra) }()
	}
	defer func() { h.started = nil }()
	out, logData, _ := h.run(t, fake, rules.Config{}, script)

	select {
	case err := <-addErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(45 * time.Second):
		t.Fatal("add dir did not end")
	}
	if !strings.Contains(out, "marker-from-host") {
		t.Errorf("the container did not see the added dir: %q", out)
	}
	if !regexp.MustCompile(`(?m)^control: add dir ` + regexp.QuoteMeta(extra) + ` mode=ro mount=[1-9][0-9]*$`).MatchString(logData) {
		t.Errorf("log has no add dir line for %s", extra)
	}
}

// skipNoDirChange skips a test that changes the dirs of a running session
// where the host cannot do that.
func skipNoDirChange(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the dir mount helper runs on Linux only")
	}
	if !kernelAtLeast(t, 6, 8) {
		t.Skip("changing dirs in a running session needs Linux 6.8")
	}
}

// testAddRODirOverProject adds two nested ro dirs over the project dir of
// a running session, the second one over the project clone of the first.
// The project dir stays writable, the ro dirs do not, also not after a
// remount in a user namespace. After the removes the project dir is on its
// own mount again.
func testAddRODirOverProject(t *testing.T, h *sessionHarness) {
	skipNoDirChange(t)

	fake := fakegithub.New(t)
	outer2 := h.tempDir(t, "roadd-")
	outer1 := filepath.Join(outer2, "mid")
	if err := os.Mkdir(outer1, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(outer1, "outer1-file"), filepath.Join(outer2, "outer2-file")} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.projParent = outer1
	defer func() { h.projParent = "" }()
	// The container and the test take turns through files in the project
	// dir. mounts lists the mounts at the project path.
	script := `
wait_for() { for i in $(seq 1 600); do [ -e "$1" ] && return 0; sleep 0.1; done; echo "missing_$2"; exit 1; }
P="$PWD"
mounts() { awk -v p="$P" '$5==p {print $1}' /proc/self/mountinfo | tr '\n' ' '; }
before=$(mounts)
touch "$P/ready"
wait_for "$P/step1" step1
touch "$P/w1" && echo s1_project_write_ok
[ -e '` + outer1 + `/outer1-file' ] && echo s1_outer_content_ok
touch '` + outer1 + `/x' 2>&1 | grep -q 'Read-only file system' && echo s1_outer_write_refused
unshare -rm sh -c 'echo s1_userns_ok; if mount -o remount,rw,bind "` + outer1 + `" 2>/dev/null; then echo s1_remount_ok; else echo s1_remount_refused; fi'
touch '` + outer1 + `/x' 2>&1 | grep -q 'Read-only file system' && echo s1_outer_still_refused
touch "$P/ack1"
wait_for "$P/step2" step2
touch "$P/w2" && echo s2_project_write_ok
[ -e '` + outer2 + `/outer2-file' ] && echo s2_outer_content_ok
touch '` + outer2 + `/x' 2>&1 | grep -q 'Read-only file system' && echo s2_outer_write_refused
touch '` + outer1 + `/x' 2>&1 | grep -q 'Read-only file system' && echo s2_inner_write_refused
touch "$P/ack2"
wait_for "$P/step3" step3
touch "$P/w3" && echo s3_project_write_ok
[ -e '` + outer1 + `/outer1-file' ] || echo s3_outer_gone
after=$(mounts)
[ -n "$before" ] && [ "$before" = "$after" ] && echo s3_same_project_mount
echo "project mounts before: $before after: $after"
exit 0
`
	hostErr := make(chan error, 1)
	h.started = func(logPath, sessionDir string) {
		go func() { hostErr <- roOverProjectSteps(t, logPath, sessionDir, outer1, outer2) }()
	}
	defer func() { h.started = nil }()
	out, logData, proj := h.run(t, fake, rules.Config{}, script)

	select {
	case err := <-hostErr:
		if err != nil {
			t.Fatalf("%v\ncontainer output:\n%s", err, out)
		}
	case <-time.After(90 * time.Second):
		t.Fatal("the host steps did not end")
	}
	for _, want := range []string{
		"s1_project_write_ok", "s1_outer_content_ok", "s1_outer_write_refused", "s1_userns_ok", "s1_remount_refused", "s1_outer_still_refused",
		"s2_project_write_ok", "s2_outer_content_ok", "s2_outer_write_refused", "s2_inner_write_refused",
		"s3_project_write_ok", "s3_outer_gone", "s3_same_project_mount",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "s1_remount_ok") {
		t.Errorf("the remount worked:\n%s", out)
	}
	for _, name := range []string{"w1", "w2", "w3"} {
		if _, err := os.Stat(filepath.Join(proj, name)); err != nil {
			t.Errorf("file not created in the project dir: %v", err)
		}
	}
	for _, dir := range []string{outer1, outer2} {
		if _, err := os.Stat(filepath.Join(dir, "x")); err == nil {
			t.Errorf("a file appeared in the ro dir %s", dir)
		}
	}
	for _, dir := range []string{outer1, outer2, outer1} {
		if !regexp.MustCompile(`(?m)^control: add dir ` + regexp.QuoteMeta(dir) + ` mode=ro mount=[1-9][0-9]*$`).MatchString(logData) {
			t.Errorf("log has no add dir line for %s", dir)
		}
		if !regexp.MustCompile(`(?m)^control: remove dir ` + regexp.QuoteMeta(dir) + ` mount=[1-9][0-9]*$`).MatchString(logData) {
			t.Errorf("log has no remove dir line for %s", dir)
		}
	}
}

// roOverProjectSteps is the host side of testAddRODirOverProject.
func roOverProjectSteps(t *testing.T, logPath, sessionDir, outer1, outer2 string) error {
	if err := waitRecorded(logPath); err != nil {
		return err
	}
	apps, _ := filepath.Glob(filepath.Join(outer1, "app-*"))
	if len(apps) != 1 {
		return fmt.Errorf("project dirs %v", apps)
	}
	proj := apps[0]
	c := &control.Client{Timeout: 20 * time.Second}
	add := func(dir string) error {
		res, err := c.Add(t.Context(), sessionDir, control.KindDir, DirAddArgs{Dirs: []DirArg{{Path: dir, Mode: DirRO}}})
		if err != nil {
			return fmt.Errorf("add dir %s: exit %d: %v", dir, control.ExitCode(err), err)
		}
		var r DirAddResult
		if err := json.Unmarshal(res, &r); err != nil {
			return err
		}
		if len(r.Dirs) != 1 || r.Dirs[0].Outcome != DirOutcomeMounted || r.Dirs[0].Mode != DirRO {
			return fmt.Errorf("add dir result %s", res)
		}
		return nil
	}
	remove := func(dir string) error {
		if _, err := c.Remove(t.Context(), sessionDir, control.KindDir, DirRemoveArgs{Paths: []string{dir}}); err != nil {
			return fmt.Errorf("remove dir %s: exit %d: %v", dir, control.ExitCode(err), err)
		}
		return nil
	}
	turn := func(step, ack string) error {
		if err := os.WriteFile(filepath.Join(proj, step), nil, 0o600); err != nil {
			return err
		}
		if ack == "" {
			return nil
		}
		return waitFile(filepath.Join(proj, ack))
	}
	if err := waitFile(filepath.Join(proj, "ready")); err != nil {
		return err
	}
	if err := add(outer1); err != nil {
		return err
	}
	if err := turn("step1", "ack1"); err != nil {
		return err
	}
	// outer2 clones the project clone of outer1.
	if err := add(outer2); err != nil {
		return err
	}
	if err := turn("step2", "ack2"); err != nil {
		return err
	}
	// The removes give the project dir its own mount back. A new add
	// clones that mount, so the session has its id again.
	for _, s := range []struct {
		f   func(string) error
		dir string
	}{{remove, outer2}, {remove, outer1}, {add, outer1}, {remove, outer1}} {
		if err := s.f(s.dir); err != nil {
			return err
		}
	}
	return turn("step3", "")
}

// waitFile waits up to 60 seconds for a file.
func waitFile(p string) error {
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(p); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("no %s", p)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// waitRecorded waits for the record lines in the session log.
func waitRecorded(logPath string) error {
	pidLine := regexp.MustCompile(`(?m)^dir record: pid=[1-9][0-9]* mnt_ns=[1-9][0-9]*$`)
	mountLine := regexp.MustCompile(`(?m)^dir record: /\S+ mount=[1-9][0-9]*$`)
	deadline := time.Now().Add(25 * time.Second)
	for {
		data, _ := os.ReadFile(logPath)
		if pidLine.Match(data) && mountLine.Match(data) {
			return nil
		}
		if strings.Contains(string(data), "dir record: failed") || time.Now().After(deadline) {
			return fmt.Errorf("no record in the session log:\n%s", data)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// addDirWhenRecorded waits for the record lines in the session log, then
// sends add dir for dir, read-only.
func addDirWhenRecorded(t *testing.T, logPath, sessionDir, dir string) error {
	if err := waitRecorded(logPath); err != nil {
		return err
	}
	c := &control.Client{Timeout: 20 * time.Second}
	res, err := c.Add(t.Context(), sessionDir, control.KindDir, DirAddArgs{Dirs: []DirArg{{Path: dir, Mode: DirRO}}})
	if err != nil {
		return fmt.Errorf("add dir: exit %d: %v", control.ExitCode(err), err)
	}
	var r DirAddResult
	if err := json.Unmarshal(res, &r); err != nil {
		return err
	}
	if len(r.Dirs) != 1 || r.Dirs[0].Outcome != DirOutcomeMounted {
		return fmt.Errorf("add dir result %s", res)
	}
	return nil
}

// kernelAtLeast reports whether the kernel is at least major.minor.
func kernelAtLeast(t *testing.T, major, minor int) bool {
	t.Helper()
	out, err := exec.Command("uname", "-r").Output()
	if err != nil {
		t.Fatal(err)
	}
	var ma, mi int
	if _, err := fmt.Sscanf(string(out), "%d.%d", &ma, &mi); err != nil {
		t.Fatalf("kernel version %q: %v", out, err)
	}
	return ma > major || (ma == major && mi >= minor)
}

// currentRepoScript reads and pushes to the fake repo.
const currentRepoScript = `
git ls-remote ` + fakegithub.RepoURL + ` HEAD && echo LSREMOTE_OK
mkdir -p "$HOME/pushtest" && cd "$HOME/pushtest" && git init -q . &&
  git -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m t &&
  echo "pushed=$(git rev-parse HEAD)" &&
  git push ` + fakegithub.RepoURL + ` HEAD:refs/heads/t 2>&1
echo "push_exit=$?"
`

const fakeClaudeToken = "sk-ant-oat01-fake-token-for-the-app-test"

// sessionHarness runs sessions that share the config dir and the image.
type sessionHarness struct {
	home        string
	cfgDir      string
	proxyCAFile string
	// addDirs go to the next run as --add-dir values.
	addDirs []string
	// projParent, if set, is the dir the next run makes its project in.
	projParent string
	// markProject, if set, is a file the next run makes in its project
	// before the session starts.
	markProject string
	// claudeArgs are the claude args of the last run's contributions. The
	// shell command replaces claude, so they never reach an argv.
	claudeArgs []string
	// sshHosts and ssh go to the next run as SSH hosts and as the result
	// of the preflight.
	sshHosts []config.SSHHost
	ssh      sshSetup
	// projRemotes, if set, make the project dir of the next run a git repo
	// with these remotes.
	projRemotes map[string]string
	// mcpServers go to the next run as the configured MCP servers.
	mcpServers []config.MCPServer
	// egress is the egress list of the next run. open runs it without the
	// filter.
	egress []config.EgressEntry
	open   bool
	// autoEgress turns the automatic entries of the next run on.
	autoEgress bool
	// editSteps, if set, changes the steps of the next run.
	editSteps func(*steps)
	// editSpec, if set, changes the container spec of the next run.
	editSpec func(*container.Spec)
	// started, if set, is called when the container of the next run
	// starts, with the session log and the session dir.
	started func(logPath, sessionDir string)
	// wantCode is the exit code the next run must have. A run with a
	// code other than 0 must also return an error, which goes to runErr.
	wantCode int
	runErr   error
	// stderr is the stderr of the last run.
	stderr string
	// mise is the store of the test mise volumes. projDir, if set, is the
	// project dir of the next run. The caller makes and removes it.
	mise    *misevol.Store
	projDir string
}

// tempDir makes a dir that the container can mount and removes it at the
// end of the test. It returns the resolved path. podman machine shares the
// home dir, not /tmp.
func (h *sessionHarness) tempDir(t *testing.T, prefix string) string {
	t.Helper()
	base := filepath.Join(h.home, ".cache", "stillsuit-test")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	// The container sees only the resolved path.
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// run runs one session with the fake GitHub, the rules and the script in
// place of claude. It checks what every session must leave behind and
// returns the output, the session log and the project dir.
func (h *sessionHarness) run(t *testing.T, fake *fakegithub.Server, rc rules.Config, script string) (string, string, string) {
	t.Helper()
	home := h.home
	// podman machine shares the home dir, not /tmp.
	base := filepath.Join(home, ".cache", "stillsuit-test")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if h.projParent != "" {
		base = h.projParent
	}
	proj := h.projDir
	if proj == "" {
		p, err := os.MkdirTemp(base, "app-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(p) })
		proj = p
	}
	if h.markProject != "" {
		if err := os.WriteFile(filepath.Join(proj, h.markProject), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resolved, err := filepath.EvalSymlinks(proj)
	if err != nil {
		t.Fatal(err)
	}
	if h.projRemotes != nil {
		makeGitRepo(t, resolved, h.projRemotes)
	}
	// Prepare creates the transcript dir for the project in the real
	// ~/.claude. Remove it again.
	t.Cleanup(func() {
		os.RemoveAll(filepath.Join(home, ".claude", "projects", claudedir.ProjectDirName(resolved)))
	})

	// Wrap steps to learn what the run created.
	st := realSteps()
	st.formatList = func([]control.KindList) (string, error) { return "stub list\n", nil }
	// Never run the real claude of the host.
	st.claudePlan = func(context.Context, string) (string, error) { return "pro", nil }
	// The real preflight asks gh for its login and the real container
	// sweep touches the developer's containers. Neither belongs in this test.
	// The SSH part comes from the test, not from the host agent and the
	// developer's known_hosts.
	st.preflight = func(context.Context, Options, []AddedDir, []string) (sshSetup, string, error) { return h.ssh, "", nil }
	st.sweepContainers = func(string) ([]string, error) { return nil, nil }
	// The host global mise files come from an empty dir of the test, not
	// from the real host env and ~/.config/mise.
	miseDir := t.TempDir()
	st.getenv = func(k string) string {
		if k == "MISE_CONFIG_DIR" {
			return miseDir
		}
		return ""
	}
	var logPath, sessionDir, name, proxyURL, filterAddr, filterPassword string
	openLogReal := st.openLog
	st.openLog = func(h string) (io.WriteCloser, string, error) {
		f, p, err := openLogReal(h)
		logPath = p
		return f, p, err
	}
	newSessionReal := st.newSession
	st.newSession = func(p, h string, l io.Writer) (*session.Session, error) {
		s, err := newSessionReal(p, h, l)
		if s != nil {
			sessionDir = s.Dir
		}
		return s, err
	}
	// The real load still runs on the config dir. The session then uses
	// the shared test CA, so the real ensureImage step finds or builds the
	// shared test image.
	loadCAReal := st.loadCA
	st.loadCA = func(dir string) (*ca.CA, error) {
		if _, err := loadCAReal(dir); err != nil {
			return nil, err
		}
		return image.TestCA()
	}
	// The cleanup is off, the test images are not stillsuit:* anyway. So
	// is the mise volume prune. The volumes are test volumes.
	st.cleanImages = func(context.Context, image.CleanupOptions) {}
	st.pruneMise = func(context.Context, *misevol.Store, misevol.PruneOptions) error { return nil }
	miseStore := h.mise
	if miseStore == nil {
		miseStore = misevol.New(misevol.TestConfig(t.TempDir()), nil)
	}
	st.miseStore = func(string) *misevol.Store { return miseStore }
	runContainerReal := st.runContainer
	st.runContainer = func(ctx context.Context, spec container.Spec) (int, error) {
		h.claudeArgs = spec.Contribution.ClaudeArgs
		filterAddr = spec.Contribution.Env[session.EnvSSHAgent]
		filterPassword = spec.Contribution.Env[session.EnvSSHAgentPassword]
		if h.editSpec != nil {
			h.editSpec(&spec)
		}
		if h.started != nil {
			h.started(logPath, sessionDir)
		}
		return runContainerReal(ctx, spec)
	}
	st.ghToken = func(context.Context) (string, ghproxy.ReadToken, error) { return fakegithub.Token, nil, nil }
	startProxyReal := st.startProxy
	st.startProxy = func(ctx context.Context, c ghproxy.Config) (proxy, error) {
		ghproxy.UseTestUpstream(&c, fake.Addr, fake.Roots)
		p, err := startProxyReal(ctx, c)
		if p != nil {
			proxyURL = p.Contribution().Env[session.EnvGitHubProxy]
		}
		return p, err
	}
	newNameReal := st.newName
	st.newName = func() string { name = newNameReal(); return name }
	t.Cleanup(func() {
		if name != "" {
			exec.Command("podman", "rm", "-f", "--ignore", name).Run()
		}
	})

	startHolderReal := st.startHolder
	st.startHolder = func(ctx context.Context, hd egress.Holder, e []egress.Entry) error {
		t.Cleanup(func() {
			exec.Command("podman", "rm", "-f", "--ignore", "--depend", hd.Name).Run()
			os.RemoveAll(hd.LogDir)
		})
		return startHolderReal(ctx, hd, e)
	}
	if h.editSteps != nil {
		h.editSteps(&st)
	}
	var stdout, stderr bytes.Buffer
	code, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir:   h.cfgDir,
		Home:        home,
		ProjectDir:  proj,
		AddDirs:     h.addDirs,
		SSHHosts:    h.sshHosts,
		ProxyCAFile: h.proxyCAFile,
		GitHubRules: rc,
		MCPServers:  h.mcpServers,
		Egress:      h.egress,
		EgressOpen:  h.open,
		AutoEgress:  h.autoEgress,
		ClaudeArgs:  []string{script},
		Stdin:       strings.NewReader(""),
		Stdout:      &stdout,
		Stderr:      &stderr,
		command:     []string{"sh", "-c"},
	})
	out := stdout.String()
	t.Logf("stdout:\n%s", out)
	h.runErr = err
	h.stderr = stderr.String()
	if code != h.wantCode || (err != nil) != (h.wantCode != 0) {
		t.Fatalf("code=%d err=%v\nstderr:\n%s", code, err, tail(stderr.String()))
	}
	if strings.Contains(out, fakegithub.Token) {
		t.Error("GitHub token in the output")
	}
	if filterPassword != "" && (strings.Contains(out, filterPassword) || strings.Contains(stderr.String(), filterPassword)) {
		t.Error("SSH filter password in the output")
	}

	// After the run.
	if name == "" {
		t.Fatal("no container name")
	}
	if err := exec.Command("podman", "container", "exists", name).Run(); err == nil {
		t.Error("container still exists")
	}
	u, err := url.Parse(proxyURL)
	if err != nil || u.Port() == "" {
		t.Fatalf("proxy URL %q: %v", proxyURL, err)
	}
	if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", u.Port()), time.Second); err == nil {
		c.Close()
		t.Error("proxy port still open")
	}
	// The SSH agent filter runs in every session and is gone after the
	// run.
	if filterAddr == "" {
		t.Error("no SSH agent filter address")
	}
	if _, port, ok := strings.Cut(filterAddr, ":"); ok {
		if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", port), time.Second); err == nil {
			c.Close()
			t.Error("SSH agent filter port still open")
		}
	}
	if _, err := os.Stat(sessionDir); !os.IsNotExist(err) {
		t.Errorf("session dir %s still exists", sessionDir)
	}
	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("log: %v", err)
	}
	t.Logf("log %s:\n%s", logPath, logData)
	secrets := []string{fakegithub.Token, fakeClaudeToken, u.User.String()}
	if filterPassword != "" {
		secrets = append(secrets, filterPassword)
	}
	for _, secret := range secrets {
		if strings.Contains(string(logData), secret) {
			t.Error("a secret is in the log")
		}
	}
	if len(logData) == 0 {
		t.Error("log is empty")
	}
	// The proxy logs to the session log. Every allowed request must have
	// reached the fake GitHub, and in read mode no write.
	fake.Verify(t, string(logData))
	os.Remove(logPath)
	return out, string(logData), proj
}

// makeGitRepo makes dir a git repo with the remotes. The git config of the
// developer stays out through GIT_CONFIG_GLOBAL and GIT_CONFIG_NOSYSTEM.
// HOME stays, podman needs it. The real repo check of the run reads the
// same env.
func makeGitRepo(t *testing.T, dir string, remotes map[string]string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	cmds := [][]string{{"init", "-q"}}
	for name, u := range remotes {
		cmds = append(cmds, []string{"remote", "add", name, u})
	}
	for _, args := range cmds {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
}

func tail(s string) string {
	if len(s) > 4000 {
		return s[len(s)-4000:]
	}
	return s
}

// stillsuitImages returns the stillsuit:<tag> images of podman.
func stillsuitImages(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("podman", "images", "--format", "{{.Repository}}:{{.Tag}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, ref := range strings.Fields(string(out)) {
		if r := strings.TrimPrefix(ref, "localhost/"); strings.HasPrefix(r, "stillsuit:") && !strings.HasSuffix(r, ":<none>") {
			refs = append(refs, r)
		}
	}
	return refs
}
