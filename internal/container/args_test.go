package container

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"stillsuit/internal/session"
)

func baseSpec() Spec {
	return Spec{
		Image:     "stillsuit:abc",
		Workdir:   "/home/u/proj",
		HomeDir:   "/home/u",
		Name:      "stillsuit-test",
		SessionID: "sess1",
		UID:       501,
		GID:       20,
		Contribution: session.Contribution{
			Mounts: []session.Mount{{Host: "/tmp/aws", Container: "/home/u/.aws", ReadOnly: true}},
			Env:    map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "secret", "B": "2"},
		},
		ClaudeArgs: []string{"-p", "hello world", "--flag=x"},
	}
}

func TestBuildArgs(t *testing.T) {
	s := baseSpec()
	s.Contribution.ClaudeArgs = []string{"--model", "opus"}
	b, err := BuildArgs(s, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"run", "--rm", "--init", "--userns=keep-id",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--http-proxy=false",
		"--name", "stillsuit-test", "-i", "--label", "stillsuit.session=sess1", "-t",
		"--user", "501:20", "--workdir", "/home/u/proj",
		"--mount", "type=volume,destination=/home/u,U=true",
		"-v", "/home/u/proj:/home/u/proj",
		"-v", "/tmp/aws:/home/u/.aws:ro",
		"--env", "B", "--env", "CLAUDE_CODE_OAUTH_TOKEN",
		"--env", "GIT_CONFIG_COUNT", "--env", "GIT_CONFIG_KEY_0", "--env", "GIT_CONFIG_KEY_1",
		"--env", "GIT_CONFIG_VALUE_0", "--env", "GIT_CONFIG_VALUE_1",
		"--env", "GIT_TERMINAL_PROMPT", "--env", "HOME", "--env", "MISE_TRUSTED_CONFIG_PATHS",
		"stillsuit:abc", "claude", "--model", "opus", "-p", "hello world", "--flag=x",
	}
	if !reflect.DeepEqual(b.Args, want) {
		t.Errorf("args:\n got %q\nwant %q", b.Args, want)
	}
	if b.Env["HOME"] != "/home/u" || b.Env["CLAUDE_CODE_OAUTH_TOKEN"] != "secret" ||
		b.Env["MISE_TRUSTED_CONFIG_PATHS"] != "/home/u/proj" {
		t.Errorf("env: %v", b.Env)
	}
	for _, a := range b.Args {
		if strings.Contains(a, "secret") {
			t.Errorf("secret in args: %q", a)
		}
	}
}

func TestBuildArgsNoTTYAndCommand(t *testing.T) {
	s := baseSpec()
	s.Command = []string{"sh", "-c"}
	s.ClaudeArgs = []string{"id"}
	s.Contribution.ClaudeArgs = []string{"--model", "opus"}
	s.SessionID = ""
	b, err := BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range b.Args {
		if a == "-t" {
			t.Error("-t without a tty")
		}
	}
	for _, a := range b.Args {
		if a == "--label" {
			t.Error("label without a session id")
		}
	}
	tail := b.Args[len(b.Args)-4:]
	if !reflect.DeepEqual(tail, []string{"stillsuit:abc", "sh", "-c", "id"}) {
		t.Errorf("tail: %q", tail)
	}
}

func TestBuildArgsErrors(t *testing.T) {
	for name, mod := range map[string]func(*Spec){
		"colon in mount": func(s *Spec) { s.Contribution.Mounts[0].Host = "/a:b" },
		"comma in mount": func(s *Spec) { s.Contribution.Mounts[0].Container = "/a,b" },
		"colon in home":  func(s *Spec) { s.HomeDir = "/a:b" },
		"colon in work":  func(s *Spec) { s.Workdir = "/a:b" },
		"comma in work":  func(s *Spec) { s.Workdir = "/a,b" },
		"relative mount": func(s *Spec) { s.Contribution.Mounts[0].Host = "rel" },
		"no image":       func(s *Spec) { s.Image = "" },
		"relative home":  func(s *Spec) { s.HomeDir = "home" },
		"no name":        func(s *Spec) { s.Name = "" },
		"bad env name":   func(s *Spec) { s.Contribution.Env["A=B"] = "x" },
		"bad git count": func(s *Spec) {
			s.Contribution.Env["GIT_CONFIG_COUNT"] = "x"
			s.Contribution.Env[session.EnvGitHubProxy] = "http://p"
		},
		"owned HOME":     func(s *Spec) { s.Contribution.Env["HOME"] = "/x" },
		"owned proxy":    func(s *Spec) { s.Contribution.Env["https_proxy"] = "http://x" },
		"owned no_proxy": func(s *Spec) { s.Contribution.Env["no_proxy"] = "x" },
		"owned git name": func(s *Spec) { s.Contribution.Env["GIT_AUTHOR_NAME"] = "x" },
		"owned prompt":   func(s *Spec) { s.Contribution.Env["GIT_TERMINAL_PROMPT"] = "1" },
		"owned term":     func(s *Spec) { s.Contribution.Env["TERM_PROGRAM"] = "x" },
		"owned mise":     func(s *Spec) { s.Contribution.Env["MISE_TRUSTED_CONFIG_PATHS"] = "/" },
		"negative count": func(s *Spec) {
			s.Contribution.Env["GIT_CONFIG_COUNT"] = "-1"
			s.Contribution.Env[session.EnvGitHubProxy] = "http://p"
		},
	} {
		s := baseSpec()
		s.Contribution.Mounts = append([]session.Mount(nil), s.Contribution.Mounts...)
		mod(&s)
		if _, err := BuildArgs(s, nil, false); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestGitHubProxyWiring(t *testing.T) {
	s := baseSpec()
	s.Contribution.Env[session.EnvGitHubProxy] = "http://user:pw@host.containers.internal:1234"
	b, err := BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"GIT_CONFIG_COUNT":   "3",
		"GIT_CONFIG_KEY_0":   "http.https://github.com/.proxy",
		"GIT_CONFIG_VALUE_0": "http://user:pw@host.containers.internal:1234",
		"GIT_CONFIG_KEY_1":   "url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_1": "git@github.com:",
		"GIT_CONFIG_KEY_2":   "url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_2": "ssh://git@github.com/",
	}
	for k, v := range want {
		if b.Env[k] != v {
			t.Errorf("%s = %q, want %q", k, b.Env[k], v)
		}
	}

	// Existing git config entries are kept.
	s = baseSpec()
	s.Contribution.Env[session.EnvGitHubProxy] = "http://p:1"
	s.Contribution.Env["GIT_CONFIG_COUNT"] = "2"
	s.Contribution.Env["GIT_CONFIG_KEY_0"] = "a.b"
	s.Contribution.Env["GIT_CONFIG_VALUE_0"] = "1"
	s.Contribution.Env["GIT_CONFIG_KEY_1"] = "c.d"
	s.Contribution.Env["GIT_CONFIG_VALUE_1"] = "2"
	b, err = BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if b.Env["GIT_CONFIG_COUNT"] != "5" || b.Env["GIT_CONFIG_KEY_2"] != "http.https://github.com/.proxy" ||
		b.Env["GIT_CONFIG_VALUE_2"] != "http://p:1" || b.Env["GIT_CONFIG_KEY_1"] != "c.d" {
		t.Errorf("append: %v", b.Env)
	}

	// No GitHub proxy: only the SSH rewrite.
	b, _ = BuildArgs(baseSpec(), nil, false)
	if b.Env["GIT_CONFIG_COUNT"] != "2" || b.Env["GIT_CONFIG_VALUE_0"] != "git@github.com:" {
		t.Errorf("no proxy: %v", b.Env)
	}
	if _, ok := b.Env[session.EnvGitHubProxy]; ok {
		t.Error("GitHub proxy var set without a proxy")
	}
}

func TestContributionGitConfig(t *testing.T) {
	entries := []session.GitConfigEntry{
		{Key: "credential.https://gitlab.example.com.helper", Value: ""},
		{Key: "credential.https://gitlab.example.com.helper", Value: "!f() { :; }; f"},
		{Key: "url.https://gitlab.example.com/.insteadOf", Value: "git@gitlab.example.com:"},
	}
	gitConfig := func(env map[string]string) [][2]string {
		n, err := strconv.Atoi(env["GIT_CONFIG_COUNT"])
		if err != nil {
			t.Fatalf("GIT_CONFIG_COUNT %q", env["GIT_CONFIG_COUNT"])
		}
		var out [][2]string
		for i := range n {
			out = append(out, [2]string{env[fmt.Sprintf("GIT_CONFIG_KEY_%d", i)], env[fmt.Sprintf("GIT_CONFIG_VALUE_%d", i)]})
		}
		return out
	}
	github := [][2]string{
		{"url.https://github.com/.insteadOf", "git@github.com:"},
		{"url.https://github.com/.insteadOf", "ssh://git@github.com/"},
	}
	var contributed [][2]string
	for _, e := range entries {
		contributed = append(contributed, [2]string{e.Key, e.Value})
	}

	// With the GitHub proxy: the GitHub entries, then the contribution.
	s := baseSpec()
	s.Contribution.Env[session.EnvGitHubProxy] = "http://p:1"
	s.Contribution.GitConfig = entries
	b, err := BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([][2]string{{"http.https://github.com/.proxy", "http://p:1"}}, github...), contributed...)
	if got := gitConfig(b.Env); !reflect.DeepEqual(got, want) {
		t.Errorf("with proxy:\n got %q\nwant %q", got, want)
	}
	for i := range len(want) {
		for _, k := range []string{fmt.Sprintf("GIT_CONFIG_KEY_%d", i), fmt.Sprintf("GIT_CONFIG_VALUE_%d", i)} {
			if !slices.Contains(b.Args, k) {
				t.Errorf("args lack --env %s", k)
			}
		}
	}

	// Without the GitHub proxy.
	s = baseSpec()
	s.Contribution.GitConfig = entries
	b, err = BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want = append(append([][2]string{}, github...), contributed...)
	if got := gitConfig(b.Env); !reflect.DeepEqual(got, want) {
		t.Errorf("without proxy:\n got %q\nwant %q", got, want)
	}

	// Raw GIT_CONFIG_* env of a contribution stays in front.
	s = baseSpec()
	s.Contribution.Env["GIT_CONFIG_COUNT"] = "1"
	s.Contribution.Env["GIT_CONFIG_KEY_0"] = "a.b"
	s.Contribution.Env["GIT_CONFIG_VALUE_0"] = "1"
	s.Contribution.GitConfig = entries
	b, err = BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want = append(append([][2]string{{"a.b", "1"}}, github...), contributed...)
	if got := gitConfig(b.Env); !reflect.DeepEqual(got, want) {
		t.Errorf("with raw env:\n got %q\nwant %q", got, want)
	}

	// An empty key is an error.
	s = baseSpec()
	s.Contribution.GitConfig = []session.GitConfigEntry{{Key: "", Value: "x"}}
	if _, err := BuildArgs(s, nil, false); err == nil {
		t.Error("empty key: no error")
	}
}

func TestGitIdentity(t *testing.T) {
	s := baseSpec()
	s.GitName, s.GitEmail = "Ada Lovelace", "ada@example.com"
	b, err := BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"GIT_AUTHOR_NAME": "Ada Lovelace", "GIT_COMMITTER_NAME": "Ada Lovelace",
		"GIT_AUTHOR_EMAIL": "ada@example.com", "GIT_COMMITTER_EMAIL": "ada@example.com",
		"GIT_TERMINAL_PROMPT": "0",
	} {
		if b.Env[k] != v {
			t.Errorf("%s = %q, want %q", k, b.Env[k], v)
		}
	}

	// Unset identity: no identity vars, but prompts stay off.
	b, _ = BuildArgs(baseSpec(), nil, false)
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		if _, ok := b.Env[k]; ok {
			t.Errorf("%s set without an identity", k)
		}
	}
	if b.Env["GIT_TERMINAL_PROMPT"] != "0" {
		t.Error("GIT_TERMINAL_PROMPT not 0")
	}
}

func TestOnlyExpectedEnvPasses(t *testing.T) {
	host := []string{
		"AWS_SECRET_ACCESS_KEY=a", "GH_TOKEN=b", "ANTHROPIC_API_KEY=c", "GITHUB_TOKEN=d", "HOME=/evil",
	}
	b, err := BuildArgs(baseSpec(), host, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"AWS_SECRET_ACCESS_KEY", "GH_TOKEN", "ANTHROPIC_API_KEY", "GITHUB_TOKEN"} {
		if _, ok := b.Env[k]; ok {
			t.Errorf("host %s passed", k)
		}
	}
	if b.Env["HOME"] != "/home/u" {
		t.Errorf("HOME = %q", b.Env["HOME"])
	}
	// Every env key has a matching "--env KEY" and no value in the args.
	var flagged []string
	for i, a := range b.Args {
		if a == "--env" {
			flagged = append(flagged, b.Args[i+1])
		}
		if strings.Contains(a, "=") && i > 0 && b.Args[i-1] == "--env" {
			t.Errorf("--env with a value: %q", a)
		}
	}
	sort.Strings(flagged)
	var keys []string
	for k := range b.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if !reflect.DeepEqual(flagged, keys) {
		t.Errorf("--env keys %v, env keys %v", flagged, keys)
	}
}

func TestMountOrder(t *testing.T) {
	s := baseSpec()
	s.Contribution.Mounts = []session.Mount{{Host: "/h/claude", Container: "/home/u/.claude"}}
	b, _ := BuildArgs(s, nil, false)
	home, nested := -1, -1
	for i, a := range b.Args {
		if strings.HasPrefix(a, "type=volume") {
			home = i
		}
		if a == "/h/claude:/home/u/.claude" {
			nested = i
		}
	}
	if home < 0 || nested < 0 || home > nested {
		t.Errorf("HOME volume at %d, nested mount at %d", home, nested)
	}
}

func TestCheckPath(t *testing.T) {
	for p, ok := range map[string]bool{"/a/b": true, "rel": false, "/a:b": false, "/a,b": false, "": false} {
		if err := CheckPath(p); (err == nil) != ok {
			t.Errorf("CheckPath(%q) = %v", p, err)
		}
	}
}

func TestHostProxyEnv(t *testing.T) {
	host := []string{
		"HTTP_PROXY=http://127.0.0.1:3128",
		"https_proxy=http://proxy.example.com:3128",
		"NO_PROXY=localhost, github.com,.github.com,*.github.com,API.github.com,uploads.github.com,example.com,10.0.0.0/8",
		"PATH=/bin",
	}
	b, err := BuildArgs(baseSpec(), host, false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"HTTP_PROXY":  "http://host.containers.internal:3128",
		"https_proxy": "http://proxy.example.com:3128",
		"NO_PROXY":    "localhost,example.com,10.0.0.0/8,host.containers.internal",
		"no_proxy":    "localhost,example.com,10.0.0.0/8,host.containers.internal",
	}
	for k, v := range want {
		if b.Env[k] != v {
			t.Errorf("%s = %q, want %q", k, b.Env[k], v)
		}
	}
	for _, k := range []string{"HTTPS_PROXY", "http_proxy", "PATH"} {
		if _, ok := b.Env[k]; ok {
			t.Errorf("%s should not be set", k)
		}
	}

	// No host proxy: no proxy vars at all.
	b, _ = BuildArgs(baseSpec(), []string{"NO_PROXY=x"}, false)
	for _, k := range []string{"NO_PROXY", "no_proxy", "HTTP_PROXY"} {
		if _, ok := b.Env[k]; ok {
			t.Errorf("%s set without a host proxy", k)
		}
	}
}

func TestTermProgramEnv(t *testing.T) {
	for name, c := range map[string]struct {
		host []string
		want string
		set  bool
	}{
		"set":   {[]string{"TERM_PROGRAM=tmux"}, "tmux", true},
		"unset": {[]string{"PATH=/bin"}, "", false},
		"empty": {[]string{"TERM_PROGRAM="}, "", false},
	} {
		b, err := BuildArgs(baseSpec(), c.host, false)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := b.Env["TERM_PROGRAM"]
		if ok != c.set || got != c.want {
			t.Errorf("%s: TERM_PROGRAM = %q, set %v, want %q, set %v", name, got, ok, c.want, c.set)
		}
	}

	// The other terminal vars never pass.
	host := []string{
		"TERM_PROGRAM=tmux", "TERM=tmux-256color", "COLORTERM=truecolor", "TERM_PROGRAM_VERSION=3.5",
		"TMUX=/tmp/tmux-1000/default,1,0", "TMUX_PANE=%0",
	}
	b, err := BuildArgs(baseSpec(), host, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"TERM", "COLORTERM", "TERM_PROGRAM_VERSION", "TMUX", "TMUX_PANE"} {
		if _, ok := b.Env[k]; ok {
			t.Errorf("host %s passed", k)
		}
	}
}

func TestNoProxyVariants(t *testing.T) {
	p := "HTTPS_PROXY=http://proxy.example.com:1"
	for name, c := range map[string]struct {
		host []string
		want string
	}{
		"lowercase only": {[]string{p, "no_proxy=a.com,github.com"}, "a.com,host.containers.internal"},
		"both set":       {[]string{p, "NO_PROXY=up.com", "no_proxy=low.com"}, "up.com,host.containers.internal"},
		"star":           {[]string{p, "NO_PROXY=*"}, "*,host.containers.internal"},
		"empty":          {[]string{p}, "host.containers.internal"},
	} {
		b, err := BuildArgs(baseSpec(), c.host, false)
		if err != nil {
			t.Fatal(err)
		}
		if b.Env["NO_PROXY"] != c.want || b.Env["no_proxy"] != c.want {
			t.Errorf("%s: NO_PROXY=%q no_proxy=%q, want %q", name, b.Env["NO_PROXY"], b.Env["no_proxy"], c.want)
		}
	}

	// An empty proxy value counts as unset.
	b, _ := BuildArgs(baseSpec(), []string{"HTTP_PROXY=", "NO_PROXY=x"}, false)
	for _, k := range []string{"HTTP_PROXY", "NO_PROXY", "no_proxy"} {
		if _, ok := b.Env[k]; ok {
			t.Errorf("%s set for an empty proxy", k)
		}
	}
}

func TestDirMounts(t *testing.T) {
	const proj = "/home/u/w/proj"
	tests := []struct {
		name  string
		added []string
		want  []string
	}{
		{"none", nil, []string{proj}},
		{"siblings in given order", []string{"/home/u/w/b", "/home/u/w/a"}, []string{proj, "/home/u/w/b", "/home/u/w/a"}},
		{"parent replaces the project", []string{"/home/u/x", "/home/u/w", "/home/u/y"}, []string{"/home/u/x", "/home/u/w", "/home/u/y"}},
		{"two parents", []string{"/home/u/w", "/home/u"}, []string{"/home/u/w", "/home/u"}},
		{"prefix is not a parent", []string{"/home/u/w/pro"}, []string{proj, "/home/u/w/pro"}},
	}
	for _, tc := range tests {
		var got []string
		for _, m := range dirMounts(proj, tc.added) {
			if m.Host != m.Container || m.ReadOnly {
				t.Errorf("%s: mount %+v", tc.name, m)
			}
			got = append(got, m.Host)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestBuildArgsAddDirs(t *testing.T) {
	s := baseSpec()
	s.AddDirs = []string{"/home/u/other", "/home"}
	s.Contribution.ClaudeArgs = []string{"--model", "opus", "--add-dir=/home/u/other", "--add-dir=/home"}
	b, err := BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	var vols []string
	home := -1
	for i, a := range b.Args {
		if a == "-v" {
			if home < 0 {
				t.Errorf("-v before the HOME volume")
			}
			vols = append(vols, b.Args[i+1])
		}
		if strings.HasPrefix(a, "type=volume") {
			home = i
		}
	}
	// Only the project dir is trusted by mise, not the added dirs.
	if got := b.Env["MISE_TRUSTED_CONFIG_PATHS"]; got != "/home/u/proj" {
		t.Errorf("MISE_TRUSTED_CONFIG_PATHS = %q", got)
	}
	// /home contains the project dir, so the project dir has no mount.
	wantVols := []string{"/home/u/other:/home/u/other", "/home:/home", "/tmp/aws:/home/u/.aws:ro"}
	if !reflect.DeepEqual(vols, wantVols) {
		t.Errorf("mounts:\n got %q\nwant %q", vols, wantVols)
	}
	wantTail := []string{"stillsuit:abc", "claude", "--model", "opus", "--add-dir=/home/u/other", "--add-dir=/home",
		"-p", "hello world", "--flag=x"}
	if tail := b.Args[len(b.Args)-len(wantTail):]; !reflect.DeepEqual(tail, wantTail) {
		t.Errorf("tail:\n got %q\nwant %q", tail, wantTail)
	}
}

func TestBuildArgsRefusesTwoMountsAtOnePath(t *testing.T) {
	s := baseSpec()
	s.AddDirs = []string{"/home/u/.aws"}
	if _, err := BuildArgs(s, nil, false); err == nil || !strings.Contains(err.Error(), "two mounts") {
		t.Errorf("err = %v", err)
	}
}

func sshSpec() Spec {
	s := baseSpec()
	s.SSH = SSHRequired
	s.Contribution.Env[session.EnvSSHAgent] = "host.containers.internal:4000"
	s.Contribution.Env[session.EnvSSHAgentPassword] = "pw"
	return s
}

func TestSSHStartScript(t *testing.T) {
	s := sshSpec()
	s.Contribution.ClaudeArgs = []string{"--model", "opus"}
	b, err := BuildArgs(s, []string{"SSH_AUTH_SOCK=/host/agent.sock"}, false)
	if err != nil {
		t.Fatal(err)
	}
	tail := b.Args[len(b.Args)-9:]
	want := []string{"stillsuit:abc", "/usr/local/bin/stillsuit-ssh-start", "required", "claude", "--model", "opus", "-p", "hello world", "--flag=x"}
	if !reflect.DeepEqual(tail, want) {
		t.Errorf("command %q, want %q", tail, want)
	}
	if b.Env["SSH_AUTH_SOCK"] != "/tmp/stillsuit-ssh/agent.sock" {
		t.Errorf("SSH_AUTH_SOCK = %q", b.Env["SSH_AUTH_SOCK"])
	}
	if b.Env[session.EnvSSHAgent] != "host.containers.internal:4000" || b.Env[session.EnvSSHAgentPassword] != "pw" {
		t.Errorf("env: %v", b.Env)
	}
	for _, a := range b.Args {
		if a == "pw" || strings.Contains(a, "/host/agent.sock") {
			t.Errorf("secret or host socket in args: %q", a)
		}
	}

	// A test command goes after the start script too.
	s.Command = []string{"sh", "-c"}
	s.ClaudeArgs = []string{"id"}
	b, err = BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	tail = b.Args[len(b.Args)-6:]
	want = []string{"stillsuit:abc", "/usr/local/bin/stillsuit-ssh-start", "required", "sh", "-c", "id"}
	if !reflect.DeepEqual(tail, want) {
		t.Errorf("command %q, want %q", tail, want)
	}

	// Without SSH hosts at start the relay is optional. The env is the same.
	s.SSH = SSHOptional
	b, err = BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	tail = b.Args[len(b.Args)-6:]
	want = []string{"stillsuit:abc", "/usr/local/bin/stillsuit-ssh-start", "optional", "sh", "-c", "id"}
	if !reflect.DeepEqual(tail, want) {
		t.Errorf("command %q, want %q", tail, want)
	}
	if b.Env["SSH_AUTH_SOCK"] != "/tmp/stillsuit-ssh/agent.sock" || b.Env[session.EnvSSHAgent] == "" {
		t.Errorf("env: %v", b.Env)
	}
}

func TestNoSSH(t *testing.T) {
	b, err := BuildArgs(baseSpec(), []string{"SSH_AUTH_SOCK=/host/agent.sock"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Env["SSH_AUTH_SOCK"]; ok {
		t.Error("SSH_AUTH_SOCK set without SSH")
	}
	for _, a := range b.Args {
		if a == SSHStartScript {
			t.Error("start script without SSH")
		}
	}
}

func TestSSHErrors(t *testing.T) {
	s := baseSpec()
	s.Contribution.Env["SSH_AUTH_SOCK"] = "/x"
	if _, err := BuildArgs(s, nil, false); err == nil {
		t.Error("contribution sets SSH_AUTH_SOCK: no error")
	}
	for _, k := range []string{session.EnvSSHAgent, session.EnvSSHAgentPassword} {
		s := sshSpec()
		delete(s.Contribution.Env, k)
		if _, err := BuildArgs(s, nil, false); err == nil {
			t.Errorf("SSH without %s: no error", k)
		}
	}
	s = sshSpec()
	s.SSH = "maybe"
	if _, err := BuildArgs(s, nil, false); err == nil {
		t.Error("bad SSH mode: no error")
	}
}

// The session runs the image by its ID and mounts the mise volume with
// the overlay option, after the bind mounts and before the env.
func TestSessionMiseVolume(t *testing.T) {
	s := baseSpec()
	s.Image = testImageID
	s.MiseVolume = "stillsuit-mise-0123456789ab"
	b, err := BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(b.Args, "stillsuit-mise-0123456789ab:/opt/mise:O")
	if i < 1 || b.Args[i-1] != "-v" || b.Args[i-2] != "/tmp/aws:/home/u/.aws:ro" || b.Args[i+1] != "--env" {
		t.Errorf("mise mount at %d:\n%q", i, b.Args)
	}
	for _, a := range b.Args {
		if strings.Contains(a, "/opt/mise") && a != "stillsuit-mise-0123456789ab:/opt/mise:O" {
			t.Errorf("second /opt/mise arg %q", a)
		}
	}
	if j := slices.Index(b.Args, testImageID); j < 0 || b.Args[j+1] != "claude" {
		t.Errorf("image ID not the image arg:\n%q", b.Args)
	}

	s.MiseVolume = ""
	b, err = BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range b.Args {
		if strings.Contains(a, "/opt/mise") {
			t.Errorf("mise mount without a volume: %q", a)
		}
	}
}

func TestSessionMiseVolumeErrors(t *testing.T) {
	s := baseSpec()
	s.MiseVolume = "v:/x"
	if _, err := BuildArgs(s, nil, false); err == nil {
		t.Error("bad volume name: no error")
	}
	s = baseSpec()
	s.MiseVolume = "stillsuit-mise-0123456789ab"
	s.Contribution.Mounts = append(s.Contribution.Mounts, session.Mount{Host: "/x", Container: MiseDir})
	if _, err := BuildArgs(s, nil, false); err == nil || !strings.Contains(err.Error(), "two mounts") {
		t.Errorf("second mount at %s: %v", MiseDir, err)
	}
}

// With global tools, the session mounts the generated dir read-only
// outside HOME, after the mise volume, and sets MISE_CONFIG_DIR. Without
// them, neither.
func TestSessionMiseGlobal(t *testing.T) {
	s := baseSpec()
	s.MiseVolume = "stillsuit-mise-0123456789ab"
	s.MiseGlobalDir = "/tmp/sess/mise"
	b, err := BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(b.Args, "/tmp/sess/mise:/etc/stillsuit/mise:ro")
	if i < 2 || b.Args[i-1] != "-v" || b.Args[i-2] != "stillsuit-mise-0123456789ab:/opt/mise:O" || b.Args[i+1] != "--env" {
		t.Errorf("global mount at %d:\n%q", i, b.Args)
	}
	if b.Env["MISE_CONFIG_DIR"] != "/etc/stillsuit/mise" || !slices.Contains(b.Args, "MISE_CONFIG_DIR") {
		t.Errorf("env %v, args %q", b.Env, b.Args)
	}

	s.MiseGlobalDir = ""
	b, err = BuildArgs(s, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range b.Args {
		if strings.Contains(a, "/etc/stillsuit/mise") || a == "MISE_CONFIG_DIR" {
			t.Errorf("global arg without global tools: %q", a)
		}
	}
	if _, ok := b.Env["MISE_CONFIG_DIR"]; ok {
		t.Errorf("MISE_CONFIG_DIR without global tools: %v", b.Env)
	}
}

func TestSessionMiseGlobalErrors(t *testing.T) {
	s := baseSpec()
	s.MiseGlobalDir = "/tmp/a:b"
	if _, err := BuildArgs(s, nil, false); err == nil {
		t.Error("bad global dir: no error")
	}
	s = baseSpec()
	s.MiseGlobalDir = "/tmp/sess/mise"
	s.Contribution.Mounts = append(s.Contribution.Mounts, session.Mount{Host: "/x", Container: MiseConfigDir})
	if _, err := BuildArgs(s, nil, false); err == nil || !strings.Contains(err.Error(), "two mounts") {
		t.Errorf("second mount at %s: %v", MiseConfigDir, err)
	}
	s = baseSpec()
	s.Contribution.Env["MISE_CONFIG_DIR"] = "/x"
	if _, err := BuildArgs(s, nil, false); err == nil {
		t.Error("contribution sets MISE_CONFIG_DIR: no error")
	}
}
