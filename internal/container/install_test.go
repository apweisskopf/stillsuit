package container

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"stillsuit/internal/session"
)

const testImageID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func installSpec() InstallSpec {
	return InstallSpec{
		Image:     testImageID,
		Workdir:   "/home/u/src/proj",
		HomeDir:   "/home/u",
		Volume:    "stillsuit-mise-0123456789ab",
		UID:       501,
		GID:       20,
		Platform:  Platform{PastaLoopback: true},
		Name:      "stillsuit-inst",
		SessionID: "sess1",
	}
}

func TestBuildInstallArgs(t *testing.T) {
	host := []string{
		"HTTPS_PROXY=http://127.0.0.1:3128", "NO_PROXY=github.com,corp.example",
		"HOME=/evil", "CLAUDE_CODE_OAUTH_TOKEN=secret", "GH_TOKEN=secret", "GITHUB_TOKEN=secret",
		"AWS_SECRET_ACCESS_KEY=secret", "TERM_PROGRAM=iTerm.app",
		session.EnvGitHubProxy + "=http://u:secret@127.0.0.1:9",
		session.EnvSSHAgent + "=127.0.0.1:9", session.EnvSSHAgentPassword + "=secret",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.sshCommand", "GIT_CONFIG_VALUE_0=secret",
	}
	b, err := BuildInstallArgs(installSpec(), host)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"run", "--rm", "--init", "--userns=keep-id",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--http-proxy=false",
		"--name", "stillsuit-inst", "--label", "stillsuit.session=sess1",
		"--user", "501:20",
		"--network", "pasta:--map-host-loopback," + HostLoopbackAddr,
		"--add-host", "host.containers.internal:" + HostLoopbackAddr,
		"--workdir", "/home/u/src/proj",
		"--mount", "type=volume,destination=/home/u,U=true",
		"-v", "/home/u/src/proj:/home/u/src/proj:ro",
		"-v", "stillsuit-mise-0123456789ab:/opt/mise",
		"--env", "HOME", "--env", "HTTPS_PROXY", "--env", "MISE_CEILING_PATHS",
		"--env", "MISE_LOCKED", "--env", "MISE_TRUSTED_CONFIG_PATHS", "--env", "NO_PROXY", "--env", "no_proxy",
		testImageID, "mise", "install",
	}
	if !reflect.DeepEqual(b.Args, want) {
		t.Errorf("args:\n got %q\nwant %q", b.Args, want)
	}
	wantEnv := map[string]string{
		"HOME":                      "/home/u",
		"MISE_TRUSTED_CONFIG_PATHS": "/home/u/src/proj",
		"MISE_CEILING_PATHS":        "/home/u/src",
		"MISE_LOCKED":               "1",
		"HTTPS_PROXY":               "http://host.containers.internal:3128",
		"NO_PROXY":                  "corp.example,host.containers.internal",
		"no_proxy":                  "corp.example,host.containers.internal",
	}
	if !reflect.DeepEqual(b.Env, wantEnv) {
		t.Errorf("env:\n got %v\nwant %v", b.Env, wantEnv)
	}
	for _, a := range b.Args {
		if strings.Contains(a, "secret") {
			t.Errorf("secret in args: %q", a)
		}
	}
}

// Without a host proxy only HOME and the mise vars reach the container.
// No session file, added dir or Claude dir is mounted.
func TestBuildInstallArgsNoSessionParts(t *testing.T) {
	s := installSpec()
	s.Platform = Platform{}
	s.SessionID = ""
	b, err := BuildInstallArgs(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(b.Env))
	for k := range b.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"HOME", "MISE_CEILING_PATHS", "MISE_LOCKED", "MISE_TRUSTED_CONFIG_PATHS"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("env keys %v, want %v", keys, want)
	}
	var mounts []string
	for i, a := range b.Args {
		switch a {
		case "-i", "-t", "--network", "--label":
			t.Errorf("unexpected arg %q", a)
		case "-v", "--mount":
			mounts = append(mounts, b.Args[i+1])
		}
	}
	want := []string{
		"type=volume,destination=/home/u,U=true",
		"/home/u/src/proj:/home/u/src/proj:ro",
		"stillsuit-mise-0123456789ab:/opt/mise",
	}
	if !reflect.DeepEqual(mounts, want) {
		t.Errorf("mounts %q, want %q", mounts, want)
	}
}

func TestBuildInstallArgsErrors(t *testing.T) {
	for name, mod := range map[string]func(*InstallSpec){
		"no image":        func(s *InstallSpec) { s.Image = "" },
		"no name":         func(s *InstallSpec) { s.Name = "" },
		"rel workdir":     func(s *InstallSpec) { s.Workdir = "proj" },
		"colon workdir":   func(s *InstallSpec) { s.Workdir = "/a:b" },
		"rel home":        func(s *InstallSpec) { s.HomeDir = "u" },
		"comma home":      func(s *InstallSpec) { s.HomeDir = "/a,b" },
		"no volume":       func(s *InstallSpec) { s.Volume = "" },
		"volume path":     func(s *InstallSpec) { s.Volume = "/opt/x" },
		"volume colon":    func(s *InstallSpec) { s.Volume = "v:/x" },
		"volume as flag":  func(s *InstallSpec) { s.Volume = "-v" },
		"volume with opt": func(s *InstallSpec) { s.Volume = "v,ro" },
	} {
		s := installSpec()
		mod(&s)
		if _, err := BuildInstallArgs(s, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestInstallExit(t *testing.T) {
	for _, tc := range []struct {
		in, want int
		inErr    bool
		wantErr  bool
	}{
		{0, 0, false, false},
		{1, ExitMise, false, true},
		{2, ExitMise, false, true},
		{124, ExitMise, false, true},
		{128, ExitMise, false, true},
		{129, 129, false, true},
		{130, 130, false, true},
		{143, 143, false, true},
		{125, 125, true, true},
		{126, 126, true, true},
		{127, 127, true, true},
	} {
		var in error
		if tc.inErr {
			in = os.ErrInvalid
		}
		code, err := installExit(tc.in, in)
		if code != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("%d: code=%d err=%v", tc.in, code, err)
		}
		if tc.inErr && err != in {
			t.Errorf("%d: podman error replaced: %v", tc.in, err)
		}
		if !tc.inErr && err != nil && !strings.Contains(err.Error(), "mise install step failed") {
			t.Errorf("%d: message %q", tc.in, err)
		}
	}
}

func TestRunInstall(t *testing.T) {
	for _, tc := range []struct {
		exit, want int
		msg        string
	}{
		{0, 0, ""},
		{1, ExitMise, "mise install step failed with exit 1"},
		{130, 130, "mise install step failed with exit 130"},
		{125, 125, "podman failed"},
		{127, 127, "command not found"},
	} {
		dir := fakePodman(t, `echo to-stdout; echo to-stderr >&2; read x && echo stdin-has-data; exit `+strconv.Itoa(tc.exit))
		var out bytes.Buffer
		s := installSpec()
		s.Output = &out
		code, err := RunInstall(t.Context(), s)
		if code != tc.want {
			t.Errorf("exit %d: code %d, want %d", tc.exit, code, tc.want)
		}
		if tc.msg == "" && err != nil || tc.msg != "" && (err == nil || !strings.Contains(err.Error(), tc.msg)) {
			t.Errorf("exit %d: err %v, want %q", tc.exit, err, tc.msg)
		}
		if o := out.String(); !strings.Contains(o, "to-stdout") || !strings.Contains(o, "to-stderr") || strings.Contains(o, "stdin-has-data") {
			t.Errorf("exit %d: output %q", tc.exit, o)
		}
		// The lockfile hint follows a failed mise only, after its output.
		if o := out.String(); strings.HasSuffix(o, "\n"+MiseLockHint+"\n") != (tc.want == ExitMise) || strings.Count(o, MiseLockHint) > 1 {
			t.Errorf("exit %d: hint in output %q", tc.exit, o)
		}
		args, _ := os.ReadFile(filepath.Join(dir, "args"))
		if !strings.HasSuffix(string(args), testImageID+"\nmise\ninstall\n") {
			t.Errorf("args:\n%s", args)
		}
		env, _ := os.ReadFile(filepath.Join(dir, "env"))
		if !strings.Contains(string(env), "MISE_CEILING_PATHS=/home/u/src\n") || !strings.Contains(string(env), "MISE_LOCKED=1\n") {
			t.Errorf("podman env lacks the ceiling or the locked mode:\n%s", env)
		}
	}
}
