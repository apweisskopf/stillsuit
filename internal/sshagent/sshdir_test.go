package sshagent

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/session"
)

func TestWriteDir(t *testing.T) {
	home := t.TempDir()
	s, err := session.New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	k1, k2, k3 := newHostSigner(t).PublicKey(), newHostSigner(t).PublicKey(), newHostSigner(t).PublicKey()
	ca1, ca2 := newHostSigner(t).PublicKey(), newHostSigner(t).PublicKey()
	r1, r2 := newHostSigner(t).PublicKey(), newHostSigner(t).PublicKey()
	line := func(name string, k ssh.PublicKey) string {
		return name + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
	}
	c, err := WriteDir(s, []HostKeys{
		{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{k1, k2}, CAKeys: []ssh.PublicKey{ca1}},
		// Same name form, another user: no new lines.
		{Host: entry(t, "root@BUILD.example.com:22"), Keys: []ssh.PublicKey{k1, k2}, CAKeys: []ssh.PublicKey{ca1}},
		{Host: entry(t, "git@git.example.com:2222"), Keys: []ssh.PublicKey{k3}},
		{Host: entry(t, "git@10.0.0.1"), Keys: []ssh.PublicKey{k3}},
		// A host with only CA keys.
		{Host: entry(t, "deploy@web.example.com:2200"), CAKeys: []ssh.PublicKey{ca1, ca2}},
	}, []ssh.PublicKey{r1, r2})
	if err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(s.Dir, "ssh")
	want := session.Contribution{Mounts: []session.Mount{
		{Host: dir, Container: "/etc/stillsuit/ssh", ReadOnly: true},
		{Host: filepath.Join(dir, "config"), Container: "/etc/ssh/ssh_config.d/stillsuit.conf", ReadOnly: true},
	}}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("contribution %+v, want %+v", c, want)
	}

	kh, err := os.ReadFile(filepath.Join(dir, "known_hosts"))
	if err != nil {
		t.Fatal(err)
	}
	wantKH := strings.Join([]string{
		line("build.example.com", k1),
		line("build.example.com", k2),
		line("@cert-authority build.example.com", ca1),
		line("[git.example.com]:2222", k3),
		line("10.0.0.1", k3),
		line("@cert-authority [web.example.com]:2200", ca1),
		line("@cert-authority [web.example.com]:2200", ca2),
		line("@revoked *", r1),
		line("@revoked *", r2),
	}, "\n") + "\n"
	if string(kh) != wantKH {
		t.Errorf("known_hosts:\n%s\nwant:\n%s", kh, wantKH)
	}
	// Each line parses as a known_hosts line with one name.
	for _, l := range strings.Split(strings.TrimSpace(string(kh)), "\n") {
		_, names, _, _, _, err := ssh.ParseKnownHosts([]byte(l))
		if err != nil || len(names) != 1 {
			t.Errorf("line %q: names %v, %v", l, names, err)
		}
	}

	conf, err := os.ReadFile(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	wantConf := "Host *\n    StrictHostKeyChecking yes\n" +
		"    UserKnownHostsFile /etc/stillsuit/ssh/known_hosts\n    GlobalKnownHostsFile /dev/null\n" +
		"    UpdateHostKeys no\n    HashKnownHosts no\n"
	if string(conf) != wantConf {
		t.Errorf("config:\n%s", conf)
	}

	for p, mode := range map[string]os.FileMode{
		dir:                               0o700 | os.ModeDir,
		filepath.Join(dir, "known_hosts"): 0o600,
		filepath.Join(dir, "config"):      0o600,
	} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != mode {
			t.Errorf("%s: mode %v, want %v", p, fi.Mode(), mode)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("ssh dir has %d entries, want 2", len(entries))
	}
}

func TestWriteDirEmpty(t *testing.T) {
	s, err := session.New(t.TempDir(), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := WriteDir(s, nil, nil); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.Dir, "ssh")
	kh, err := os.ReadFile(filepath.Join(dir, "known_hosts"))
	if err != nil {
		t.Fatal(err)
	}
	if len(kh) != 0 {
		t.Errorf("known_hosts:\n%s", kh)
	}
	conf, err := os.ReadFile(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(conf), "Host *\n    StrictHostKeyChecking yes\n") {
		t.Errorf("config:\n%s", conf)
	}
}
