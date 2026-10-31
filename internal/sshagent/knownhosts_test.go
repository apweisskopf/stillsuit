package sshagent

import (
	"bytes"
	"crypto/dsa"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/config"
	"stillsuit/internal/sshagent/rules"
)

func edKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func ecKey(t *testing.T, c elliptic.Curve) ssh.PublicKey {
	t.Helper()
	priv, err := ecdsa.GenerateKey(c, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func rsaKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// dsaKey returns a DSA key, an old type that still counts.
func dsaKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	var p dsa.Parameters
	if err := dsa.GenerateParameters(&p, rand.Reader, dsa.L1024N160); err != nil {
		t.Fatal(err)
	}
	priv := &dsa.PrivateKey{PublicKey: dsa.PublicKey{Parameters: p}}
	if err := dsa.GenerateKey(priv, rand.Reader); err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// line returns a known_hosts line for names and k.
func line(names string, k ssh.PublicKey) string {
	return names + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// hashed returns the hashed form of name, the way ssh-keygen -H writes it.
func hashed(t *testing.T, name string) string {
	t.Helper()
	salt := make([]byte, 20)
	rand.Read(salt)
	mac := hmac.New(sha1.New, salt)
	mac.Write([]byte(name))
	return "|1|" + base64.StdEncoding.EncodeToString(salt) + "|" + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func writeKnownHosts(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func host(t *testing.T, s string) config.SSHHost {
	t.Helper()
	h, err := config.ParseSSHHost(s)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func sameKeys(got, want []ssh.PublicKey) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if !bytes.Equal(got[i].Marshal(), want[i].Marshal()) {
			return false
		}
	}
	return true
}

func TestKnownHostsName(t *testing.T) {
	for in, want := range map[string]string{
		"u@h.example.com":      "h.example.com",
		"u@h.example.com:22":   "h.example.com",
		"u@h.example.com:2222": "[h.example.com]:2222",
		"u@10.0.0.1:1":         "[10.0.0.1]:1",
	} {
		if got := KnownHostsName(host(t, in)); got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}

func TestLoadHostKeys(t *testing.T) {
	plain, plain2 := edKey(t), ecKey(t, elliptic.P256())
	p384, p521, rsaK := ecKey(t, elliptic.P384()), ecKey(t, elliptic.P521()), rsaKey(t)
	port, hash, hashPort := edKey(t), edKey(t), edKey(t)
	multi, ip := edKey(t), edKey(t)
	revoked, ca, wild, neg, dsaK := edKey(t), edKey(t), edKey(t), edKey(t), dsaKey(t)
	bad := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(edKey(t))))
	path := writeKnownHosts(t,
		"# a comment",
		"",
		"   ",
		line("plain.example.com", plain),
		line("Plain.Example.Com", plain2),
		line("plain.example.com", plain),
		line("p384.example.com", p384),
		line("p521.example.com", p521),
		line("rsa.example.com", rsaK),
		line("[port.example.com]:2222", port),
		line(hashed(t, "hash.example.com"), hash),
		line(hashed(t, "[hash.example.com]:2200"), hashPort),
		line("other.example.com,multi.example.com,10.1.2.3", multi),
		line("10.0.0.1", ip),
		line("revoked.example.com", revoked),
		line("plain.example.com", revoked),
		line("@revoked *", revoked),
		line("@cert-authority ca.example.com", ca),
		line("@other ca.example.com", ca),
		line("*.wild.example.com,w?ld.example.com", wild),
		line("!neg.example.com", neg),
		line("dsa.example.com", dsaK),
		"bad.example.com",
		"bad.example.com ssh-ed25519",
		"bad.example.com ssh-ed25519 !!notbase64",
		"bad.example.com ssh-rsa "+strings.Fields(bad)[1],
		"bad.example.com "+bad+"\r",
		"|1|bad|bad,|1|x "+bad,
	)
	tests := []struct {
		host string
		want []ssh.PublicKey
	}{
		{"u@plain.example.com", []ssh.PublicKey{plain, plain2}},
		{"u@PLAIN.example.com:22", []ssh.PublicKey{plain, plain2}},
		{"u@p384.example.com", []ssh.PublicKey{p384}},
		{"u@p521.example.com", []ssh.PublicKey{p521}},
		{"u@rsa.example.com", []ssh.PublicKey{rsaK}},
		{"u@dsa.example.com", []ssh.PublicKey{dsaK}},
		{"u@port.example.com:2222", []ssh.PublicKey{port}},
		{"u@hash.example.com", []ssh.PublicKey{hash}},
		{"u@Hash.Example.com", []ssh.PublicKey{hash}},
		{"u@hash.example.com:2200", []ssh.PublicKey{hashPort}},
		{"u@multi.example.com", []ssh.PublicKey{multi}},
		{"u@10.1.2.3", []ssh.PublicKey{multi}},
		{"u@10.0.0.1", []ssh.PublicKey{ip}},
		// "\r" at the end of a line is dropped.
		{"u@bad.example.com", []ssh.PublicKey{mustParse(t, bad)}},
	}
	var hosts []config.SSHHost
	for _, tt := range tests {
		hosts = append(hosts, host(t, tt.host))
	}
	got, errs := LoadHostKeys(path, hosts)
	if len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}
	for i, tt := range tests {
		if got[i].Host != hosts[i] || !sameKeys(got[i].Keys, tt.want) {
			t.Errorf("%s: got %d keys", tt.host, len(got[i].Keys))
		}
	}
}

func mustParse(t *testing.T, authorized string) ssh.PublicKey {
	t.Helper()
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(authorized))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestLoadHostKeysNoKey(t *testing.T) {
	ok, k := edKey(t), edKey(t)
	path := writeKnownHosts(t,
		line("ok.example.com", ok),
		line("revoked.example.com", k),
		line("@revoked other.example.com", k),
		line("@cert-authority ca.example.com", edKey(t)),
		line("*.wild.example.com", edKey(t)),
		line("w?ld.example.com", edKey(t)),
		line("!neg.example.com", edKey(t)),
		line("port.example.com", edKey(t)),
		line("[port2.example.com]:2222", edKey(t)),
		line(hashed(t, "hash.example.com"), edKey(t)),
	)
	for _, h := range []string{
		"u@revoked.example.com",
		"u@ca.example.com",
		"u@x.wild.example.com",
		"u@wild.example.com",
		"u@neg.example.com",
		"u@port.example.com:2222",
		"u@port2.example.com",
		"u@hash.example.com:2222",
		"u@unknown.example.com",
	} {
		got, errs := LoadHostKeys(path, []config.SSHHost{host(t, "u@ok.example.com"), host(t, h)})
		if len(got) != 1 || len(errs) != 1 {
			t.Errorf("%s: got %d hosts, errors %v", h, len(got), errs)
			continue
		}
		msg := errs[0].Error()
		if !strings.Contains(msg, h) || !strings.Contains(msg, path) || !strings.Contains(msg, "Connect once") {
			t.Errorf("%s: error %q", h, msg)
		}
	}
}

func TestLoadHostKeysMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	hosts := []config.SSHHost{host(t, "u@a.example.com"), host(t, "v@b.example.com:2222")}
	got, errs := LoadHostKeys(path, hosts)
	if len(got) != 0 || len(errs) != 2 {
		t.Fatalf("got %v, %v", got, errs)
	}
	// The same error as a file without the key.
	empty := writeKnownHosts(t, "# empty")
	_, want := LoadHostKeys(empty, hosts)
	for i := range errs {
		if !strings.Contains(errs[i].Error(), hosts[i].String()) {
			t.Errorf("error %q does not name %s", errs[i], hosts[i])
		}
		if got := strings.ReplaceAll(errs[i].Error(), path, empty); got != want[i].Error() {
			t.Errorf("got %q, want %q", got, want[i])
		}
	}
}

func TestLoadHostKeysUnreadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read any file")
	}
	path := writeKnownHosts(t, "# x")
	os.Chmod(path, 0)
	_, errs := LoadHostKeys(path, []config.SSHHost{host(t, "u@a.example.com"), host(t, "u@b.example.com")})
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), path) {
		t.Fatalf("errors: %v", errs)
	}
}

// A host certificate around an @revoked plain key is denied, since the
// plain key is not allowed.
func TestRevokedKeyBlocksCert(t *testing.T) {
	h := newHostSigner(t)
	path := writeKnownHosts(t,
		line("h.example.com", h.PublicKey()),
		line("h.example.com", edKey(t)),
		line("@revoked *", h.PublicKey()),
	)
	got, errs := LoadHostKeys(path, []config.SSHHost{host(t, "u@h.example.com")})
	if len(errs) != 0 || len(got) != 1 {
		t.Fatalf("got %d hosts, errors %v", len(got), errs)
	}
	cert := &ssh.Certificate{Key: h.PublicKey(), CertType: ssh.HostCert, ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, newHostSigner(t)); err != nil {
		t.Fatal(err)
	}
	sid := bytes.Repeat([]byte{1}, 32)
	sig, err := h.Sign(rand.Reader, sid)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := allowlist(got)
	m := append([]byte{27}, wire("session-bind@openssh.com", cert.Marshal(), sid, ssh.Marshal(sig), false)...)
	if d := rules.NewConn(a).Decide(m); d.Action != rules.Deny || d.Reason != rules.ReasonHostUnknown {
		t.Errorf("cert around revoked key: %s", d)
	}
}
