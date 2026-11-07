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
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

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

// loadOne looks up hosts with LoadKnownHosts, each in the one file at path.
func loadOne(path string, hosts []config.SSHHost) ([]HostKeys, []ssh.PublicKey, []error) {
	entries := make([]HostFiles, len(hosts))
	for i, h := range hosts {
		entries[i] = HostFiles{Host: h, Paths: []string{path}}
	}
	return LoadKnownHosts(entries, nil)
}

func TestKnownHostsLookup(t *testing.T) {
	plain, plain2 := edKey(t), ecKey(t, elliptic.P256())
	p384, p521, rsaK := ecKey(t, elliptic.P384()), ecKey(t, elliptic.P521()), rsaKey(t)
	port, hash, hashPort := edKey(t), edKey(t), edKey(t)
	multi, ip := edKey(t), edKey(t)
	negOther, plainHash := edKey(t), edKey(t)
	bang, trailing, negHash := edKey(t), edKey(t), edKey(t)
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
		// A negated name that does not match leaves the line counting.
		line("!x.n.test,a.n.test", negOther),
		// After a plain name, a hashed name never matches. The plain name
		// still counts.
		line("b.n.test,"+hashed(t, "c.n.test"), plainHash),
		// "!" alone negates the empty name, which never matches.
		line("!,e1.n.test", bang),
		// An empty name after a trailing comma never matches.
		line("e2.n.test,", trailing),
		// A negated hashed name is a pattern that never matches.
		line("!"+hashed(t, "e3.n.test")+",e3.n.test", negHash),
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
		{"u@a.n.test", []ssh.PublicKey{negOther}},
		{"u@b.n.test", []ssh.PublicKey{plainHash}},
		{"u@e1.n.test", []ssh.PublicKey{bang}},
		{"u@e2.n.test", []ssh.PublicKey{trailing}},
		{"u@e3.n.test", []ssh.PublicKey{negHash}},
		// "\r" at the end of a line is dropped.
		{"u@bad.example.com", []ssh.PublicKey{mustParse(t, bad)}},
	}
	var hosts []config.SSHHost
	for _, tt := range tests {
		hosts = append(hosts, host(t, tt.host))
	}
	got, _, errs := loadOne(path, hosts)
	if len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}
	for i, tt := range tests {
		if got[i].Host != hosts[i] || !sameKeys(got[i].Keys, tt.want) || len(got[i].CAKeys) != 0 {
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

func TestKnownHostsLookupNoKey(t *testing.T) {
	ok, k := edKey(t), edKey(t)
	path := writeKnownHosts(t,
		line("ok.example.com", ok),
		line("revoked.example.com", k),
		line("@revoked other.example.com", k),
		line("@cert-authority !ca.example.com,ca.example.com", edKey(t)),
		line("*.wild.example.com", edKey(t)),
		line("w?ld.example.com", edKey(t)),
		line("!neg.example.com", edKey(t)),
		line("port.example.com", edKey(t)),
		line("[port2.example.com]:2222", edKey(t)),
		line(hashed(t, "hash.example.com"), edKey(t)),
		// A matching negated name rules the line out, before or after the
		// name, also without case, with "*" and with a port.
		line("!neg1.n.test,neg1.n.test", edKey(t)),
		line("neg2.n.test,!neg2.n.test", edKey(t)),
		line("!NEG3.n.test,neg3.n.test", edKey(t)),
		line("!*.w.n.test,x.w.n.test", edKey(t)),
		line("[neg4.n.test]:2222,![neg4.n.test]:2222", edKey(t)),
		// A name field that starts with a hashed name is one hash. Mixed
		// with other names it never matches.
		line(hashed(t, "mix1.n.test")+",mix2.n.test", edKey(t)),
		// After a plain name, a hashed name never matches.
		line("other.n.test,"+hashed(t, "mix3.n.test"), edKey(t)),
	)
	for _, h := range []string{
		"u@neg1.n.test",
		"u@neg2.n.test",
		"u@neg3.n.test",
		"u@x.w.n.test",
		"u@neg4.n.test:2222",
		"u@mix1.n.test",
		"u@mix2.n.test",
		"u@mix3.n.test",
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
		got, _, errs := loadOne(path, []config.SSHHost{host(t, "u@ok.example.com"), host(t, h)})
		if len(got) != 1 || len(errs) != 1 {
			t.Errorf("%s: got %d hosts, errors %v", h, len(got), errs)
			continue
		}
		msg := errs[0].Error()
		if !strings.Contains(msg, h) || !strings.Contains(msg, path) || !strings.Contains(msg, "no usable host key or CA key") ||
			!strings.Contains(msg, "Connect once") {
			t.Errorf("%s: error %q", h, msg)
		}
	}
}

// A host certificate around an @revoked plain key is denied as revoked.
func TestRevokedKeyBlocksCert(t *testing.T) {
	h := newHostSigner(t)
	path := writeKnownHosts(t,
		line("h.example.com", h.PublicKey()),
		line("h.example.com", edKey(t)),
		line("@revoked *", h.PublicKey()),
	)
	got, revoked, errs := loadOne(path, []config.SSHHost{host(t, "u@h.example.com")})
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
	a, _ := allowlist(got, revoked)
	m := append([]byte{27}, wire("session-bind@openssh.com", cert.Marshal(), sid, ssh.Marshal(sig), false)...)
	if d := rules.NewConn(a, time.Now).Decide(m); d.Action != rules.Deny || d.Reason != rules.ReasonCertRevoked {
		t.Errorf("cert around revoked key: %s", d)
	}
}

// hostCert returns a host certificate for k, signed by a new CA.
func hostCert(t *testing.T, k ssh.PublicKey) *ssh.Certificate {
	t.Helper()
	cert := &ssh.Certificate{Key: k, CertType: ssh.HostCert, ValidPrincipals: []string{"h.example.com"}, ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, newHostSigner(t)); err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestKnownHostsLookupCA(t *testing.T) {
	wild, star, named := edKey(t), edKey(t), edKey(t)
	port, portWild, upper := edKey(t), edKey(t), edKey(t)
	neg, hash, hashPort, ip := edKey(t), edKey(t), edKey(t), edKey(t)
	revokedCA, plain, certCA := edKey(t), edKey(t), edKey(t)
	negCase, negPort, negHash, negAfter := edKey(t), edKey(t), edKey(t), edKey(t)
	mixedHash, plainHash, kelvin, kelvinPlain := edKey(t), edKey(t), edKey(t), edKey(t)
	path := writeKnownHosts(t,
		line("@cert-authority *.example.com", wild),
		line("@cert-authority *", star),
		line("@cert-authority named.example.com", named),
		line("@cert-authority *.example.com", wild),
		line("@cert-authority [*.example.com]:2222", port),
		line("@cert-authority [*.example.com]:*", portWild),
		line("@cert-authority *.UPPER.example.com", upper),
		line("@cert-authority !neg.example.com,*.example.com,!x.neg.example.com", neg),
		line("@cert-authority "+hashed(t, "hash.example.com"), hash),
		line("@cert-authority "+hashed(t, "[hash.example.com]:2200"), hashPort),
		line("@cert-authority 10.0.0.?", ip),
		line("@cert-authority *", revokedCA),
		line("@revoked other.example.com", revokedCA),
		line("plain.example.com", plain),
		// A CA line whose key is a certificate is skipped.
		line("@cert-authority *", hostCert(t, certCA)),
		line("@cert-authority *.n.test,!NEG.n.test", negCase),
		line("@cert-authority [*.n.test]:2222,![h.n.test]:2222", negPort),
		// A negated hashed name is a pattern that never matches.
		line("@cert-authority !"+hashed(t, "a.n.test")+",*.n.test", negHash),
		// A name field that starts with a hashed name is one hash. It
		// never matches when it has more names.
		line("@cert-authority "+hashed(t, "a.n.test")+",b.n.test", mixedHash),
		// After a plain name, a hashed name is a pattern that never matches.
		line("@cert-authority b.n.test,"+hashed(t, "a.n.test"), plainHash),
		line("@cert-authority c.n.test,!c.n.test", negAfter),
		// The Kelvin sign is not an upper case k. Only ASCII is lowered.
		line("@cert-authority \u212A.n.test", kelvin),
		line("\u212A.n.test", kelvinPlain),
	)
	tests := []struct {
		host string
		cas  []ssh.PublicKey
	}{
		{"u@named.example.com", []ssh.PublicKey{wild, star, named, neg}},
		{"u@NAMED.Example.COM", []ssh.PublicKey{wild, star, named, neg}},
		{"u@a.b.example.com", []ssh.PublicKey{wild, star, neg}},
		{"u@h.upper.example.com", []ssh.PublicKey{wild, star, upper, neg}},
		{"u@neg.example.com", []ssh.PublicKey{wild, star}},
		{"u@x.neg.example.com", []ssh.PublicKey{wild, star}},
		{"u@h.example.com:2222", []ssh.PublicKey{star, port, portWild}},
		{"u@h.example.com:2200", []ssh.PublicKey{star, portWild}},
		{"u@h.example.com:22", []ssh.PublicKey{wild, star, neg}},
		{"u@hash.example.com", []ssh.PublicKey{wild, star, neg, hash}},
		{"u@HASH.example.com:2200", []ssh.PublicKey{star, portWild, hashPort}},
		{"u@10.0.0.1", []ssh.PublicKey{star, ip}},
		{"u@10.0.0.12", []ssh.PublicKey{star}},
		{"u@other.test", []ssh.PublicKey{star}},
		{"u@plain.example.com", []ssh.PublicKey{wild, star, neg}},
		{"u@a.n.test", []ssh.PublicKey{star, negCase, negHash}},
		{"u@b.n.test", []ssh.PublicKey{star, negCase, negHash, plainHash}},
		{"u@neg.n.test", []ssh.PublicKey{star, negHash}},
		{"u@h.n.test:2222", []ssh.PublicKey{star}},
		{"u@a.n.test:2222", []ssh.PublicKey{star, negPort}},
		{"u@c.n.test", []ssh.PublicKey{star, negCase, negHash}},
		{"u@k.n.test", []ssh.PublicKey{star, negCase, negHash}},
	}
	var hosts []config.SSHHost
	for _, tt := range tests {
		hosts = append(hosts, host(t, tt.host))
	}
	got, revoked, errs := loadOne(path, hosts)
	if len(errs) != 0 || len(got) != len(tests) {
		t.Fatalf("got %d hosts, errors: %v", len(got), errs)
	}
	for i, tt := range tests {
		if got[i].Host != hosts[i] || !sameKeys(got[i].CAKeys, tt.cas) {
			t.Errorf("%s: got %d CA keys, want %d", tt.host, len(got[i].CAKeys), len(tt.cas))
		}
		wantKeys := 0
		if tt.host == "u@plain.example.com" {
			wantKeys = 1
		}
		if len(got[i].Keys) != wantKeys {
			t.Errorf("%s: got %d keys", tt.host, len(got[i].Keys))
		}
	}
	if !sameKeys(revoked, []ssh.PublicKey{revokedCA}) {
		t.Errorf("revoked: %d keys", len(revoked))
	}
}

// A host with only a CA key is usable at start. The CA lines do not
// count as plain keys, and plain lines do not count as CA keys.
func TestKnownHostsLookupCAOnly(t *testing.T) {
	ca, plain := edKey(t), edKey(t)
	path := writeKnownHosts(t,
		line("@cert-authority ca.example.com", ca),
		line("plain.example.com", plain),
	)
	got, _, errs := loadOne(path, []config.SSHHost{host(t, "u@ca.example.com"), host(t, "u@plain.example.com")})
	if len(errs) != 0 || len(got) != 2 {
		t.Fatalf("got %d hosts, errors %v", len(got), errs)
	}
	if len(got[0].Keys) != 0 || !sameKeys(got[0].CAKeys, []ssh.PublicKey{ca}) {
		t.Errorf("CA host: %d keys, %d CA keys", len(got[0].Keys), len(got[0].CAKeys))
	}
	if !sameKeys(got[1].Keys, []ssh.PublicKey{plain}) || len(got[1].CAKeys) != 0 {
		t.Errorf("plain host: %d keys, %d CA keys", len(got[1].Keys), len(got[1].CAKeys))
	}
}

func TestKnownHostsLookupRevoked(t *testing.T) {
	k1, k2, ca, inCert, plain := edKey(t), edKey(t), edKey(t), edKey(t), edKey(t)
	cert := hostCert(t, inCert)
	path := writeKnownHosts(t,
		line("h.example.com", k1),
		line("h.example.com", k2),
		line("h.example.com", inCert),
		line("h.example.com", plain),
		// A plain line whose key is a certificate is skipped.
		line("h.example.com", hostCert(t, edKey(t))),
		line("@cert-authority *", ca),
		// The names on an @revoked line do not matter.
		line("@revoked other.example.com", k2),
		line("@revoked !h.example.com", ca),
		line("@revoked *", k2),
		// A revoked certificate revokes the plain key inside it.
		line("@revoked h.example.com", cert),
		line("@revoked *", inCert),
		line("@revoked *", k1)+" comment",
		"@revoked * ssh-ed25519",
	)
	got, revoked, errs := loadOne(path, []config.SSHHost{host(t, "u@h.example.com")})
	if len(errs) != 0 || len(got) != 1 {
		t.Fatalf("got %d hosts, errors %v", len(got), errs)
	}
	if !sameKeys(got[0].Keys, []ssh.PublicKey{plain}) || len(got[0].CAKeys) != 0 {
		t.Errorf("got %d keys, %d CA keys", len(got[0].Keys), len(got[0].CAKeys))
	}
	if !sameKeys(revoked, []ssh.PublicKey{k2, ca, inCert, k1}) {
		t.Errorf("revoked: %d keys", len(revoked))
	}
}

func TestLoadKnownHostsSeveralFiles(t *testing.T) {
	k1, k2, k3, ca := edKey(t), edKey(t), edKey(t), edKey(t)
	user := writeKnownHosts(t, line("h.example.com", k1), line("h.example.com", k2))
	// A key in several files counts once.
	global := writeKnownHosts(t, line("h.example.com", k2), line("h.example.com", k3), line("@cert-authority *", ca))
	global2 := writeKnownHosts(t, line("@cert-authority *.example.com", ca))
	got, revoked, errs := LoadKnownHosts([]HostFiles{{Host: host(t, "u@h.example.com"), Paths: []string{user, global, global2}}}, nil)
	if len(errs) != 0 || len(got) != 1 || len(revoked) != 0 {
		t.Fatalf("got %d hosts, %d revoked, errors %v", len(got), len(revoked), errs)
	}
	if !sameKeys(got[0].Keys, []ssh.PublicKey{k1, k2, k3}) || !sameKeys(got[0].CAKeys, []ssh.PublicKey{ca}) {
		t.Errorf("got %d keys, %d CA keys", len(got[0].Keys), len(got[0].CAKeys))
	}
}

// A file read only for another entry gives no keys to this entry.
func TestLoadKnownHostsOtherEntryFile(t *testing.T) {
	ka, kb := edKey(t), edKey(t)
	fa := writeKnownHosts(t, line("a.example.com", ka))
	fb := writeKnownHosts(t, line("a.example.com", kb), line("b.example.com", kb))
	a, b := host(t, "u@a.example.com"), host(t, "u@b.example.com")
	got, _, errs := LoadKnownHosts([]HostFiles{{Host: a, Paths: []string{fa}}, {Host: b, Paths: []string{fb}}}, nil)
	if len(errs) != 0 || len(got) != 2 {
		t.Fatalf("got %d hosts, errors %v", len(got), errs)
	}
	if !sameKeys(got[0].Keys, []ssh.PublicKey{ka}) || !sameKeys(got[1].Keys, []ssh.PublicKey{kb}) {
		t.Errorf("keys: %d, %d", len(got[0].Keys), len(got[1].Keys))
	}
	// Without its own file the entry has no key.
	got, _, errs = LoadKnownHosts([]HostFiles{{Host: a, Paths: []string{fa}}, {Host: b, Paths: []string{fa}}}, nil)
	if len(got) != 1 || len(errs) != 1 || !strings.Contains(errs[0].Error(), b.String()) {
		t.Errorf("got %d hosts, errors %v", len(got), errs)
	}
}

// The @revoked keys of every file apply to every entry.
func TestLoadKnownHostsRevokedAcrossEntries(t *testing.T) {
	k1, k2, ca1, ca2, inCert := edKey(t), edKey(t), edKey(t), edKey(t), edKey(t)
	fa := writeKnownHosts(t,
		line("a.example.com", k1),
		line("a.example.com", k2),
		line("a.example.com", inCert),
		line("@cert-authority *", ca1),
		line("@cert-authority *", ca2),
		line("@revoked *", k2),
	)
	fb := writeKnownHosts(t,
		line("b.example.com", edKey(t)),
		line("@revoked other.example.com", k1),
		line("@revoked *", ca1),
		line("@revoked *", hostCert(t, inCert)),
		line("@revoked *", k2),
	)
	got, revoked, errs := LoadKnownHosts([]HostFiles{
		{Host: host(t, "u@a.example.com"), Paths: []string{fa}},
		{Host: host(t, "u@b.example.com"), Paths: []string{fb}},
	}, nil)
	if len(errs) != 0 || len(got) != 2 {
		t.Fatalf("got %d hosts, errors %v", len(got), errs)
	}
	if len(got[0].Keys) != 0 || !sameKeys(got[0].CAKeys, []ssh.PublicKey{ca2}) {
		t.Errorf("got %d keys, %d CA keys", len(got[0].Keys), len(got[0].CAKeys))
	}
	if !sameKeys(revoked, []ssh.PublicKey{k2, k1, ca1, inCert}) {
		t.Errorf("revoked: %d keys", len(revoked))
	}
}

func TestLoadKnownHostsMissingFiles(t *testing.T) {
	k := edKey(t)
	dir := t.TempDir()
	user := filepath.Join(dir, "known_hosts")
	user2 := filepath.Join(dir, "known_hosts2")
	global := writeKnownHosts(t, line("h.example.com", k))
	global2 := filepath.Join(dir, "ssh_known_hosts2")
	h := host(t, "u@h.example.com")
	// A missing user file with a usable global file.
	got, _, errs := LoadKnownHosts([]HostFiles{{Host: h, Paths: []string{user, user2, global, global2}}}, nil)
	if len(errs) != 0 || len(got) != 1 || !sameKeys(got[0].Keys, []ssh.PublicKey{k}) {
		t.Fatalf("got %d hosts, errors %v", len(got), errs)
	}
	// A usable user file with a missing global file.
	usableUser := writeKnownHosts(t, line("h.example.com", k))
	got, _, errs = LoadKnownHosts([]HostFiles{{Host: h, Paths: []string{usableUser, global2}}}, nil)
	if len(errs) != 0 || len(got) != 1 || !sameKeys(got[0].Keys, []ssh.PublicKey{k}) {
		t.Fatalf("got %d hosts, errors %v", len(got), errs)
	}
	// No key: the line names every file and marks the missing ones.
	empty := writeKnownHosts(t, "# empty")
	_, _, errs = LoadKnownHosts([]HostFiles{{Host: host(t, "deploy@build.example.com"), Paths: []string{user, user2, empty, global2}}}, nil)
	want := "ssh host deploy@build.example.com: no usable host key or CA key in " + user + " (missing), " + user2 + " (missing), " +
		empty + ", " + global2 + " (missing). Connect once on the host to add it"
	if len(errs) != 1 || errs[0].Error() != want {
		t.Errorf("errors %v, want %q", errs, want)
	}
}

// A path named by several entries, also in another spelling, is read once.
func TestLoadKnownHostsReadOnce(t *testing.T) {
	k := edKey(t)
	f := writeKnownHosts(t, line("a.example.com,b.example.com", k), line("@revoked *", edKey(t)))
	other := filepath.Join(filepath.Dir(f), ".", "known_hosts")
	dir := t.TempDir()
	got, _, errs := LoadKnownHosts([]HostFiles{
		{Host: host(t, "u@a.example.com"), Paths: []string{f, dir}},
		{Host: host(t, "u@b.example.com"), Paths: []string{other, dir + "/"}},
	}, nil)
	if len(got) != 2 {
		t.Fatalf("got %d hosts", len(got))
	}
	// One error for the directory, not one per entry.
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), dir) || !strings.Contains(errs[0].Error(), "not a regular file") {
		t.Errorf("errors %v", errs)
	}
}

func TestLoadKnownHostsNotRegular(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	ok := writeKnownHosts(t, line("b.example.com", edKey(t)))
	got, _, errs := LoadKnownHosts([]HostFiles{
		{Host: host(t, "u@a.example.com"), Paths: []string{dir}},
		{Host: host(t, "u@b.example.com"), Paths: []string{link, ok}},
	}, nil)
	if len(got) != 1 {
		t.Errorf("got %d hosts", len(got))
	}
	// File errors first, in entry order, then the entry without a key.
	if len(errs) != 3 || !strings.Contains(errs[0].Error(), dir+": not a regular file") ||
		!strings.Contains(errs[1].Error(), link+": not a regular file") || !strings.Contains(errs[2].Error(), "ssh host u@a.example.com") {
		t.Errorf("errors %v", errs)
	}
}

func TestLoadKnownHostsDevNull(t *testing.T) {
	if _, err := os.Stat("/dev/null"); err != nil {
		t.Skip("no /dev/null")
	}
	link := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.Symlink("/dev/null", link); err != nil {
		t.Fatal(err)
	}
	k := edKey(t)
	f := writeKnownHosts(t, line("h.example.com", k))
	got, _, errs := LoadKnownHosts([]HostFiles{{Host: host(t, "u@h.example.com"), Paths: []string{"/dev/null", link, f}}}, nil)
	if len(errs) != 0 || len(got) != 1 || !sameKeys(got[0].Keys, []ssh.PublicKey{k}) {
		t.Fatalf("got %d hosts, errors %v", len(got), errs)
	}
	// /dev/null reads as empty and is not missing.
	_, _, errs = LoadKnownHosts([]HostFiles{{Host: host(t, "u@h.example.com"), Paths: []string{"/dev/null"}}}, nil)
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "in /dev/null. Connect") {
		t.Errorf("errors %v", errs)
	}
}

func TestLoadKnownHostsUnreadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read any file")
	}
	path := writeKnownHosts(t, "# x")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	ok := writeKnownHosts(t, line("a.example.com", edKey(t)), line("b.example.com", edKey(t)))
	got, _, errs := LoadKnownHosts([]HostFiles{
		{Host: host(t, "u@a.example.com"), Paths: []string{path, ok}},
		{Host: host(t, "u@b.example.com"), Paths: []string{ok, path}},
	}, nil)
	if len(got) != 2 || len(errs) != 1 || !strings.Contains(errs[0].Error(), path) {
		t.Fatalf("got %d hosts, errors %v", len(got), errs)
	}
}

// Revoked keys the session already has never count as a key of an entry
// read later. They are not in the result.
func TestLoadKnownHostsKnownRevoked(t *testing.T) {
	k, ca, other := edKey(t), edKey(t), edKey(t)
	f := writeKnownHosts(t,
		line("h.example.com", k),
		line("@cert-authority *.example.com", ca),
		line("g.example.com", other),
	)
	got, revoked, errs := LoadKnownHosts([]HostFiles{
		{Host: host(t, "u@h.example.com"), Paths: []string{f}},
		{Host: host(t, "u@g.example.com"), Paths: []string{f}},
	}, []ssh.PublicKey{k, ca})
	if len(errs) != 1 {
		t.Fatalf("errors %v", errs)
	}
	var nk *NoUsableKeyError
	if !errors.As(errs[0], &nk) || nk.Host != host(t, "u@h.example.com") || !reflect.DeepEqual(nk.Files, []string{f}) {
		t.Errorf("error %v", errs[0])
	}
	if len(got) != 1 || !sameKeys(got[0].Keys, []ssh.PublicKey{other}) || len(got[0].CAKeys) != 0 {
		t.Errorf("got %+v", got)
	}
	if len(revoked) != 0 {
		t.Errorf("revoked %v", revoked)
	}
}
