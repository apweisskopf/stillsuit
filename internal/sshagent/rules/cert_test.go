package rules

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// The files in testdata come from real ssh-keygen, see testdata/gen.sh.
// The host key in all certificates but host2-cert.pub is testdata/host.
// Unless gen.sh says otherwise, a certificate is valid forever for the
// principal build.example.com.

// readPub reads a public key or certificate from testdata.
func readPub(t *testing.T, name string) ssh.PublicKey {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey(b)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return k
}

// readCert reads a certificate from testdata.
func readCert(t *testing.T, name string) *ssh.Certificate {
	t.Helper()
	return readPub(t, name+"-cert.pub").(*ssh.Certificate)
}

// readHost reads a host private key from testdata.
func readHost(t *testing.T, name string) hostKey {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.ParsePrivateKey(b)
	if err != nil {
		t.Fatal(err)
	}
	return hostKey{s: s.(ssh.AlgorithmSigner), algo: ssh.KeyAlgoED25519}
}

// caBlob returns the blob of a CA public key from testdata.
func caBlob(t *testing.T, name string) []byte {
	t.Helper()
	return readPub(t, name+".pub").Marshal()
}

// bindBlob builds a session-bind with the host key blob hk, signed by h.
func bindBlob(t *testing.T, h hostKey, hk, sid []byte, fwd bool) []byte {
	t.Helper()
	return msg(msgExtension, extSessionBind, hk, sid, h.sig(t, sid), fwd)
}

// clock returns a clock fixed at t.
func clock(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

// caHost allows user on name through the CA key ca only.
func caHost(user, name string, ca []byte) Host {
	return Host{User: user, Name: name, Host: name, CAKeys: [][]byte{ca}}
}

// goCA is a CA made in Go, for certificates ssh-keygen cannot make.
type goCA struct {
	s ssh.Signer
}

func newGoCA(t *testing.T) goCA {
	return goCA{s: signer(t, "ed25519")}
}

func (ca goCA) blob() []byte {
	return ca.s.PublicKey().Marshal()
}

// cert signs a host certificate for h. It is valid forever for
// build.example.com, mod changes it before signing. It does not use
// SignCert, which refuses a certificate without principals.
func (ca goCA) cert(t *testing.T, h hostKey, mod func(*ssh.Certificate)) []byte {
	t.Helper()
	c := &ssh.Certificate{
		Nonce:           make([]byte, 32),
		Key:             h.s.PublicKey(),
		CertType:        ssh.HostCert,
		ValidPrincipals: []string{"build.example.com"},
		ValidBefore:     ssh.CertTimeInfinity,
		SignatureKey:    ca.s.PublicKey(),
		Signature:       &ssh.Signature{},
	}
	if mod != nil {
		mod(c)
	}
	sig, err := ca.s.Sign(rand.Reader, signedPart(c))
	if err != nil {
		t.Fatal(err)
	}
	c.Signature = sig
	return c.Marshal()
}

// signedPart returns the data a CA signs: the certificate up to the
// signature field.
func signedPart(c *ssh.Certificate) []byte {
	b := c.Marshal()
	return b[:len(b)-4-len(ssh.Marshal(c.Signature))]
}

func TestCertAccepted(t *testing.T) {
	h := readHost(t, "host")
	for _, tc := range []struct {
		cert, ca string
	}{
		{"ed25519", "ca_ed25519"},
		{"p256", "ca_p256"},
		{"p384", "ca_p384"},
		{"p521", "ca_p521"},
		{"rsa-sha2-512", "ca_rsa"},
		{"rsa-sha2-256", "ca_rsa"},
		// 1024 bits is the smallest RSA CA key.
		{"rsa1024", "ca_rsa1024"},
		// Extensions are ignored.
		{"extension", "ca_ed25519"},
	} {
		ca := caBlob(t, tc.ca)
		al := NewAllowlist()
		al.Add(caHost("deploy", "build.example.com", ca))
		c := NewConn(al, testNow)
		d := c.Decide(bindBlob(t, h, readCert(t, tc.cert).Marshal(), sid(1), false))
		want(t, tc.cert, d, PassBind, "")
		w := "allow bind build.example.com fwd=no key=" + fingerprint(h.blob()) + " ca=" + fingerprint(ca)
		if d.String() != w {
			t.Errorf("%s: got %q, want %q", tc.cert, d.String(), w)
		}
		want(t, tc.cert+" sign", c.Decide(userSign(sid(1), "deploy")), Pass, "")
	}
}

// An ssh-mldsa44-ed25519 CA is trusted, and its signature is checked.
func TestCertMLDSA44Ed25519CA(t *testing.T) {
	h := readHost(t, "host")
	key, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	ca := goCA{s: s}
	cert := ca.cert(t, h, nil)
	al := NewAllowlist()
	al.Add(caHost("deploy", "build.example.com", ca.blob()))
	want(t, "valid", NewConn(al, testNow).Decide(bindBlob(t, h, cert, sid(1), false)), PassBind, "")

	// One broken byte at the start and at the end of the signature, so
	// in each of its two parts.
	k, err := ssh.ParsePublicKey(cert)
	if err != nil {
		t.Fatal(err)
	}
	sigLen := len(k.(*ssh.Certificate).Signature.Blob)
	for _, i := range []int{len(cert) - sigLen, len(cert) - 1} {
		bad := bytes.Clone(cert)
		bad[i] ^= 1
		certInvalid(t, fmt.Sprintf("bad byte %d", i), bad, ca.blob(), testNow(), CheckCASignature)
	}
	certInvalid(t, "principal", ca.cert(t, h, func(c *ssh.Certificate) {
		c.ValidPrincipals = []string{"other.example.com"}
	}), ca.blob(), testNow(), CheckPrincipal)
}

// userSign builds a sign request for a publickey login of user.
func userSign(s []byte, user string) []byte {
	key := []byte("user key")
	return signMsg(key, userauthData(s, user, ssh.KeyAlgoED25519, key))
}

// certInvalid binds cert on a connection where build.example.com trusts
// ca, and wants cert-invalid with check.
func certInvalid(t *testing.T, name string, cert, ca []byte, now time.Time, check Check) {
	t.Helper()
	h := readHost(t, "host")
	al := NewAllowlist()
	al.Add(caHost("deploy", "build.example.com", ca))
	c := NewConn(al, clock(now))
	d := c.Decide(bindBlob(t, h, cert, sid(1), false))
	want(t, name, d, Deny, ReasonCertInvalid)
	w := "deny bind key=" + fingerprint(h.blob()) + " reason=cert-invalid check=" + string(check)
	if d.String() != w {
		t.Errorf("%s: got %q, want %q", name, d.String(), w)
	}
	if len(c.binds) != 0 {
		t.Errorf("%s: bind kept", name)
	}
}

func TestCertChecks(t *testing.T) {
	now := testNow()
	edCA := caBlob(t, "ca_ed25519")
	ed := readCert(t, "ed25519")

	certInvalid(t, "user cert", readCert(t, "user").Marshal(), edCA, now, CheckType)
	certInvalid(t, "ssh-rsa", readCert(t, "ssh-rsa").Marshal(), caBlob(t, "ca_rsa"), now, CheckCAAlgorithm)
	for _, algo := range []string{"webauthn-sk-ecdsa-sha2-nistp256@openssh.com", ssh.KeyAlgoMLDSA44, ssh.KeyAlgoRSA, "rsa-sha2-512@example.com"} {
		c := *ed
		sig := *c.Signature
		sig.Format = algo
		c.Signature = &sig
		certInvalid(t, algo, c.Marshal(), edCA, now, CheckCAAlgorithm)
	}

	// An RSA CA key under 1024 bits. The check comes before the
	// signature, so the signature does not matter.
	for _, bits := range []uint{512, 1023} {
		n := new(big.Int).Lsh(big.NewInt(1), bits-1)
		n.Add(n, big.NewInt(1))
		small, err := ssh.NewPublicKey(&rsa.PublicKey{N: n, E: 65537})
		if err != nil {
			t.Fatal(err)
		}
		c := *ed
		c.SignatureKey = small
		c.Signature = &ssh.Signature{Format: ssh.KeyAlgoRSASHA512, Blob: make([]byte, 64)}
		certInvalid(t, fmt.Sprintf("rsa %d", bits), c.Marshal(), small.Marshal(), now, CheckCAKey)
	}

	// A broken signature, and a certificate from another CA that claims
	// the trusted CA key.
	broken := *ed
	sig := *broken.Signature
	sig.Blob = append([]byte{}, sig.Blob...)
	sig.Blob[3] ^= 1
	broken.Signature = &sig
	certInvalid(t, "broken signature", broken.Marshal(), edCA, now, CheckCASignature)
	swapped := *readCert(t, "other-ca")
	swapped.SignatureKey = readPub(t, "ca_ed25519.pub")
	certInvalid(t, "other CA", swapped.Marshal(), edCA, now, CheckCASignature)
	// The wrong algorithm for the CA key.
	wrongAlgo := *readCert(t, "rsa-sha2-512")
	sig = *wrongAlgo.Signature
	sig.Format = ssh.KeyAlgoRSASHA256
	wrongAlgo.Signature = &sig
	certInvalid(t, "wrong rsa algorithm", wrongAlgo.Marshal(), caBlob(t, "ca_rsa"), now, CheckCASignature)

	// ed25519 is valid from 2025-01-01 to 2035-01-01 UTC.
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC)
	certInvalid(t, "not yet valid", ed.Marshal(), edCA, start.Add(-time.Second), CheckNotYetValid)
	certInvalid(t, "expired", ed.Marshal(), edCA, end, CheckExpired)
	certInvalid(t, "long expired", ed.Marshal(), edCA, end.Add(1000*time.Hour), CheckExpired)
	for name, at := range map[string]time.Time{"start": start, "last second": end.Add(-time.Second)} {
		al := NewAllowlist()
		al.Add(caHost("deploy", "build.example.com", edCA))
		d := NewConn(al, clock(at)).Decide(bindBlob(t, readHost(t, "host"), ed.Marshal(), sid(1), false))
		want(t, name, d, PassBind, "")
	}
	// Valid before from 2^63 that is not forever counts as expired.
	certInvalid(t, "valid before 2^63", readCert(t, "far").Marshal(), edCA, now, CheckExpired)
	// Forever is forever.
	al := NewAllowlist()
	al.Add(caHost("deploy", "build.example.com", edCA))
	d := NewConn(al, clock(time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC))).Decide(bindBlob(t, readHost(t, "host"), readCert(t, "extension").Marshal(), sid(1), false))
	want(t, "forever", d, PassBind, "")

	certInvalid(t, "no principals", readCert(t, "no-principals").Marshal(), edCA, now, CheckNoPrincipals)
	certInvalid(t, "principal case", readCert(t, "upper").Marshal(), edCA, now, CheckPrincipal)
	certInvalid(t, "critical option", readCert(t, "critical").Marshal(), edCA, now, CheckCriticalOption)

	// The first failed check wins: a user certificate that is expired
	// and has no principals fails on its type.
	ca := newGoCA(t)
	h := readHost(t, "host")
	first := ca.cert(t, h, func(c *ssh.Certificate) {
		c.CertType = ssh.UserCert
		c.ValidPrincipals = nil
		c.ValidBefore = 1
		c.CriticalOptions = map[string]string{"force-command": "true"}
	})
	certInvalid(t, "type first", first, ca.blob(), now, CheckType)
	expiredNoPrincipals := ca.cert(t, h, func(c *ssh.Certificate) {
		c.ValidPrincipals = nil
		c.ValidBefore = 1
	})
	certInvalid(t, "time before principals", expiredNoPrincipals, ca.blob(), now, CheckExpired)
	// A valid after of 2^63 or more is never reached.
	certInvalid(t, "valid after 2^63", ca.cert(t, h, func(c *ssh.Certificate) { c.ValidAfter = 1 << 63 }), ca.blob(), now, CheckNotYetValid)
}

func TestCertPrincipals(t *testing.T) {
	h := readHost(t, "host")
	ca := newGoCA(t)
	many := func(n int) []byte {
		return ca.cert(t, h, func(c *ssh.Certificate) {
			c.ValidPrincipals = nil
			for i := range n - 1 {
				c.ValidPrincipals = append(c.ValidPrincipals, fmt.Sprintf("h%d.example.com", i))
			}
			c.ValidPrincipals = append(c.ValidPrincipals, "build.example.com")
		})
	}
	al := NewAllowlist()
	al.Add(caHost("deploy", "build.example.com", ca.blob()))
	want(t, "256 principals", NewConn(al, testNow).Decide(bindBlob(t, h, many(maxPrincipals), sid(1), false)), PassBind, "")
	// More than 256 do not parse, also with the plain key listed.
	al.Add(Host{User: "deploy", Name: "build.example.com", Keys: [][]byte{h.blob()}})
	d := NewConn(al, testNow).Decide(bindBlob(t, h, many(maxPrincipals+1), sid(1), false))
	want(t, "257 principals", d, Deny, ReasonParse)

	edCA := caBlob(t, "ca_ed25519")
	for _, tc := range []struct {
		cert, host string
		ok         bool
	}{
		// The host is compared in lowercase, the principal with case.
		{"ed25519", "Build.Example.COM", true},
		{"upper", "BUILD.example.com", false},
		{"multi", "web.example.com", true},
		{"multi", "other.example.com", false},
		{"star", "anything.example.org", true},
		{"star", "10.0.0.1", true},
		{"wildcard", "a.example.com", true},
		{"wildcard", "a.b.example.com", true},
		{"wildcard", "example.com", false},
		{"wildcard", "a.example.com.evil", false},
		{"wildcard", "build.test.example.org", false},
		{"wildcard", "a.example.org", false},
	} {
		al := NewAllowlist()
		al.Add(caHost("deploy", tc.host, edCA))
		d := NewConn(al, testNow).Decide(bindBlob(t, h, readCert(t, tc.cert).Marshal(), sid(1), false))
		if tc.ok {
			want(t, tc.cert+" "+tc.host, d, PassBind, "")
		} else {
			want(t, tc.cert+" "+tc.host, d, Deny, ReasonCertInvalid)
		}
	}

	// The port plays no part.
	al = NewAllowlist()
	al.Add(Host{User: "git", Name: "[build.example.com]:2222", Host: "build.example.com", CAKeys: [][]byte{edCA}})
	d = NewConn(al, testNow).Decide(bindBlob(t, h, readCert(t, "ed25519").Marshal(), sid(1), false))
	want(t, "port", d, PassBind, "")
	if d.Host != "[build.example.com]:2222" {
		t.Errorf("port: host %q", d.Host)
	}
}

// swapString replaces the SSH string old in blob with the SSH string new.
func swapString(t *testing.T, blob, old, new []byte) []byte {
	t.Helper()
	o := ssh.Marshal(struct{ B []byte }{old})
	i := bytes.Index(blob, o)
	if i < 0 {
		t.Fatal("string not found")
	}
	return slices.Concat(blob[:i], ssh.Marshal(struct{ B []byte }{new}), blob[i+len(o):])
}

// A certificate with a CA key or CA signature x/crypto does not support
// does not parse. It is denied with parse, also with its plain key
// listed.
func TestCertUnsupportedCA(t *testing.T) {
	h := readHost(t, "host")
	p256 := readCert(t, "p256")
	webauthn := ssh.Marshal(struct {
		Format     string
		Blob       []byte
		Flags      byte
		Counter    uint32
		Origin     string
		ClientData []byte
		Extensions []byte
	}{"webauthn-sk-ecdsa-sha2-nistp256@openssh.com", p256.Signature.Blob, 1, 1, "https://example.com", []byte("{}"), nil})
	al := NewAllowlist()
	al.Add(Host{User: "deploy", Name: "build.example.com", Host: "build.example.com", Keys: [][]byte{h.blob()}, CAKeys: [][]byte{caBlob(t, "ca_p256")}})
	cert := p256.Marshal()
	want(t, "unchanged", NewConn(al, testNow).Decide(bindBlob(t, h, cert, sid(1), false)), PassBind, "")
	cert = swapString(t, cert, ssh.Marshal(p256.Signature), webauthn)
	want(t, "webauthn CA signature", NewConn(al, testNow).Decide(bindBlob(t, h, cert, sid(1), false)), Deny, ReasonParse)
	dsa := msg("ssh-dss", []byte{1}, []byte{1}, []byte{1}, []byte{1})
	cert = swapString(t, p256.Marshal(), p256.SignatureKey.Marshal(), dsa)
	want(t, "DSA CA key", NewConn(al, testNow).Decide(bindBlob(t, h, cert, sid(1), false)), Deny, ReasonParse)
}

// skCert makes a host certificate for h signed by a security key CA. kind
// is "ed25519" or "ecdsa", flags the authenticator flags of the CA
// signature. mod changes the certificate before signing. bad breaks the
// signature.
func skCert(t *testing.T, h hostKey, kind string, flags byte, bad bool, mod func(*ssh.Certificate)) (cert, ca []byte) {
	t.Helper()
	const app = "ssh:"
	var caKey ssh.PublicKey
	var algo string
	var sign func(msg []byte) []byte
	var err error
	switch kind {
	case "ed25519":
		pub, priv, _ := ed25519.GenerateKey(rand.Reader)
		algo = ssh.KeyAlgoSKED25519
		caKey, err = ssh.ParsePublicKey(msg(algo, []byte(pub), app))
		sign = func(m []byte) []byte { return ed25519.Sign(priv, m) }
	case "ecdsa":
		priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		point, _ := priv.PublicKey.Bytes()
		algo = ssh.KeyAlgoSKECDSA256
		caKey, err = ssh.ParsePublicKey(msg(algo, "nistp256", point, app))
		sign = func(m []byte) []byte {
			sum := sha256.Sum256(m)
			r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
			if err != nil {
				t.Fatal(err)
			}
			return ssh.Marshal(struct{ R, S *big.Int }{r, s})
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	c := &ssh.Certificate{
		Nonce:           make([]byte, 32),
		Key:             h.s.PublicKey(),
		CertType:        ssh.HostCert,
		ValidPrincipals: []string{"build.example.com"},
		ValidBefore:     ssh.CertTimeInfinity,
		SignatureKey:    caKey,
		Signature:       &ssh.Signature{Format: algo},
	}
	if mod != nil {
		mod(c)
	}
	appSum := sha256.Sum256([]byte(app))
	dataSum := sha256.Sum256(signedPart(c))
	rest := binary.BigEndian.AppendUint32([]byte{flags}, 7)
	m := append(append(append([]byte{}, appSum[:]...), rest...), dataSum[:]...)
	sig := sign(m)
	if bad {
		sig[len(sig)-1] ^= 1
	}
	c.Signature = &ssh.Signature{Format: algo, Blob: sig, Rest: rest}
	return c.Marshal(), caKey.Marshal()
}

// Security key CAs need no user presence flag, like in OpenSSH.
func TestCertSecurityKeyCA(t *testing.T) {
	h := readHost(t, "host")
	for _, kind := range []string{"ed25519", "ecdsa"} {
		for _, flags := range []byte{0, 1, 5} {
			name := fmt.Sprintf("%s flags %d", kind, flags)
			cert, ca := skCert(t, h, kind, flags, false, nil)
			al := NewAllowlist()
			al.Add(caHost("deploy", "build.example.com", ca))
			want(t, name, NewConn(al, testNow).Decide(bindBlob(t, h, cert, sid(1), false)), PassBind, "")

			cert, ca = skCert(t, h, kind, flags, true, nil)
			certInvalid(t, name+" bad", cert, ca, testNow(), CheckCASignature)

			// Without the flag the later checks still apply.
			cert, ca = skCert(t, h, kind, flags, false, func(c *ssh.Certificate) {
				c.ValidPrincipals = []string{"other.example.com"}
				c.ValidAfter = 100
				c.ValidBefore = uint64(testNow().Unix()) + 1
				c.CriticalOptions = map[string]string{"x": ""}
			})
			certInvalid(t, name+" principal", cert, ca, testNow(), CheckPrincipal)
			certInvalid(t, name+" expired", cert, ca, testNow().Add(time.Second), CheckExpired)
			cert, ca = skCert(t, h, kind, flags, false, func(c *ssh.Certificate) { c.ValidPrincipals = nil })
			certInvalid(t, name+" no principals", cert, ca, testNow(), CheckNoPrincipals)
		}
	}
	// With no time in the window and no flag the signature is not known.
	// The time check denies the certificate anyway.
	cert, ca := skCert(t, h, "ed25519", 0, true, func(c *ssh.Certificate) {
		c.ValidAfter = 10
		c.ValidBefore = 5
	})
	certInvalid(t, "empty window", cert, ca, testNow(), CheckExpired)
}

// A certificate that fails a check or has an unknown CA falls back to
// its plain key.
func TestCertPlainKeyFallback(t *testing.T) {
	h := readHost(t, "host")
	edCA := caBlob(t, "ca_ed25519")
	for _, name := range []string{"user", "ssh-rsa", "no-principals", "upper", "critical", "far", "other-ca"} {
		al := NewAllowlist()
		al.Add(caHost("root", "build.example.com", edCA))
		al.Add(Host{User: "deploy", Name: "plain.example.com", Host: "plain.example.com", Keys: [][]byte{h.blob()}})
		c := NewConn(al, testNow)
		d := c.Decide(bindBlob(t, h, readCert(t, name).Marshal(), sid(1), false))
		want(t, name, d, PassBind, "")
		if w := "allow bind plain.example.com fwd=no key=" + fingerprint(h.blob()); d.String() != w {
			t.Errorf("%s: got %q, want %q", name, d.String(), w)
		}
		want(t, name+" key host user", c.Decide(userSign(sid(1), "deploy")), Pass, "")
		want(t, name+" CA host user", c.Decide(userSign(sid(1), "root")), Deny, ReasonUserNotAllowed)
	}
}

func TestCertRevoked(t *testing.T) {
	h := readHost(t, "host")
	edCA := caBlob(t, "ca_ed25519")
	cert := readCert(t, "ed25519").Marshal()
	for _, tc := range []struct {
		name    string
		revoked []byte
		hosts   []Host
	}{
		{"plain key listed", h.blob(), []Host{{User: "u", Name: "build.example.com", Keys: [][]byte{h.blob()}}}},
		{"plain key, CA trusted", h.blob(), []Host{caHost("u", "build.example.com", edCA)}},
		{"plain key, nothing listed", h.blob(), nil},
		{"CA key, plain listed", edCA, []Host{{User: "u", Name: "build.example.com", Keys: [][]byte{h.blob()}}}},
		{"CA key, CA trusted", edCA, []Host{caHost("u", "build.example.com", edCA)}},
		{"CA key, nothing listed", edCA, nil},
	} {
		al := NewAllowlist()
		for _, x := range tc.hosts {
			al.Add(x)
		}
		al.Revoke([][]byte{tc.revoked})
		c := NewConn(al, testNow)
		d := c.Decide(bindBlob(t, h, cert, sid(1), false))
		want(t, tc.name, d, Deny, ReasonCertRevoked)
		if w := "deny bind key=" + fingerprint(h.blob()) + " reason=cert-revoked"; d.String() != w {
			t.Errorf("%s: got %q, want %q", tc.name, d.String(), w)
		}
		if len(c.binds) != 0 {
			t.Errorf("%s: bind kept", tc.name)
		}
	}

	// A revoked plain key is no host key, also without a certificate.
	al := NewAllowlist()
	al.Add(Host{User: "u", Name: "build.example.com", Keys: [][]byte{h.blob()}})
	al.Revoke([][]byte{h.blob()})
	want(t, "plain bind", NewConn(al, testNow).Decide(bindMsg(t, h, sid(1), false)), Deny, ReasonHostUnknown)
	// Another revoked key does not matter.
	al = NewAllowlist()
	al.Add(caHost("u", "build.example.com", edCA))
	al.Revoke([][]byte{caBlob(t, "ca_other"), readPub(t, "host2.pub").Marshal()})
	want(t, "other revoked", NewConn(al, testNow).Decide(bindBlob(t, h, cert, sid(1), false)), PassBind, "")
}

func TestCertNoCAHost(t *testing.T) {
	h := readHost(t, "host")
	al := NewAllowlist()
	al.Add(caHost("u", "build.example.com", caBlob(t, "ca_ed25519")))
	// The CA of other-ca is trusted nowhere: host-unknown, not
	// cert-invalid.
	d := NewConn(al, testNow).Decide(bindBlob(t, h, readCert(t, "other-ca").Marshal(), sid(1), false))
	want(t, "other CA", d, Deny, ReasonHostUnknown)
	if d.Check != "" || d.Host != "" {
		t.Errorf("other CA: %+v", d)
	}
	// A CA trusted only for a host the principal does not name.
	al = NewAllowlist()
	al.Add(caHost("u", "web.example.com", caBlob(t, "ca_ed25519")))
	d = NewConn(al, testNow).Decide(bindBlob(t, h, readCert(t, "ed25519").Marshal(), sid(1), false))
	want(t, "other host", d, Deny, ReasonCertInvalid)
	if d.Check != CheckPrincipal {
		t.Errorf("other host: check %q", d.Check)
	}
}

// cert-invalid shows the first failed check for the first host in config
// order that has the CA key.
func TestCertInvalidFirstHost(t *testing.T) {
	h := readHost(t, "host")
	edCA := caBlob(t, "ca_ed25519")
	cert := readCert(t, "critical").Marshal()
	for _, tc := range []struct {
		hosts []string
		check Check
	}{
		{[]string{"other.example.com", "build.example.com"}, CheckPrincipal},
		{[]string{"build.example.com", "other.example.com"}, CheckCriticalOption},
	} {
		al := NewAllowlist()
		// A host without the CA key does not count.
		al.Add(Host{User: "u", Name: "plain.example.com", Host: "plain.example.com", CAKeys: [][]byte{caBlob(t, "ca_other")}})
		for _, n := range tc.hosts {
			al.Add(caHost("u", n, edCA))
		}
		d := NewConn(al, testNow).Decide(bindBlob(t, h, cert, sid(1), false))
		want(t, tc.hosts[0], d, Deny, ReasonCertInvalid)
		if d.Check != tc.check {
			t.Errorf("%v: check %q, want %q", tc.hosts, d.Check, tc.check)
		}
	}
}

func TestCertUserOnAllHosts(t *testing.T) {
	h := readHost(t, "host")
	edCA := caBlob(t, "ca_ed25519")
	multi := readCert(t, "multi").Marshal()
	// Config order differs from the principal order.
	al := NewAllowlist()
	al.Add(caHost("web", "web.example.com", edCA))
	al.Add(caHost("all", "web.example.com", edCA))
	al.Add(caHost("deploy", "build.example.com", edCA))
	al.Add(caHost("all", "Build.example.com", edCA))
	al.Add(caHost("all", "test.example.com", edCA))
	al.Add(caHost("deploy", "other.example.com", edCA))
	c := NewConn(al, testNow)
	d := c.Decide(bindBlob(t, h, multi, sid(1), false))
	want(t, "bind", d, PassBind, "")
	if w := "allow bind web.example.com fwd=no key=" + fingerprint(h.blob()) + " ca=" + fingerprint(edCA); d.String() != w {
		t.Errorf("bind: got %q, want %q", d.String(), w)
	}
	want(t, "all", c.Decide(userSign(sid(1), "all")), Pass, "")
	d = c.Decide(userSign(sid(1), "deploy"))
	want(t, "deploy", d, Deny, ReasonUserNotOnAll)
	if w := "deny sign deploy@web.example.com key=" + fingerprint([]byte("user key")) + " reason=user-not-on-all-hosts missing=web.example.com,test.example.com"; d.String() != w {
		t.Errorf("deploy: got %q, want %q", d.String(), w)
	}
	d = c.Decide(userSign(sid(1), "web"))
	want(t, "web", d, Deny, ReasonUserNotOnAll)
	if strings.Join(d.Missing, ",") != "build.example.com,test.example.com" {
		t.Errorf("web: missing %v", d.Missing)
	}
	// A user on no CA host, also one allowed on a host the certificate
	// is not valid for.
	for _, u := range []string{"root", ""} {
		d = c.Decide(userSign(sid(1), u))
		want(t, "user "+u, d, Deny, ReasonUserNotAllowed)
		if d.Missing != nil {
			t.Errorf("%q: missing %v", u, d.Missing)
		}
	}
	al = NewAllowlist()
	al.Add(caHost("deploy", "build.example.com", edCA))
	al.Add(caHost("other", "other.example.com", edCA))
	c = NewConn(al, testNow)
	want(t, "bind 2", c.Decide(bindBlob(t, h, multi, sid(1), false)), PassBind, "")
	want(t, "only valid host", c.Decide(userSign(sid(1), "deploy")), Pass, "")
	want(t, "invalid host", c.Decide(userSign(sid(1), "other")), Deny, ReasonUserNotAllowed)

	// A "*" principal makes the certificate valid for every CA host.
	al = NewAllowlist()
	al.Add(caHost("deploy", "build.example.com", edCA))
	al.Add(caHost("git", "[git.example.com]:2222", edCA))
	c = NewConn(al, testNow)
	want(t, "star bind", c.Decide(bindBlob(t, h, readCert(t, "star").Marshal(), sid(1), false)), PassBind, "")
	d = c.Decide(userSign(sid(1), "deploy"))
	want(t, "star deploy", d, Deny, ReasonUserNotOnAll)
	if strings.Join(d.Missing, ",") != "[git.example.com]:2222" {
		t.Errorf("star: missing %v", d.Missing)
	}
}

// A host can be a key host and a CA host. The user needs one key host or
// every CA host.
func TestCertKeyAndCAHosts(t *testing.T) {
	h := readHost(t, "host")
	edCA := caBlob(t, "ca_ed25519")
	al := NewAllowlist()
	al.Add(caHost("ca", "web.example.com", edCA))
	al.Add(Host{User: "both", Name: "build.example.com", Host: "build.example.com", Keys: [][]byte{h.blob()}, CAKeys: [][]byte{edCA}})
	al.Add(Host{User: "key", Name: "plain.example.com", Host: "plain.example.com", Keys: [][]byte{h.blob()}})
	al.Add(caHost("test", "test.example.com", edCA))
	c := NewConn(al, testNow)
	d := c.Decide(bindBlob(t, h, readCert(t, "multi").Marshal(), sid(1), false))
	want(t, "bind", d, PassBind, "")
	if d.Host != "web.example.com" || d.CA != fingerprint(edCA) {
		t.Errorf("bind: %q", d.String())
	}
	for user, w := range map[string]Reason{
		// On a key host.
		"both": "",
		"key":  "",
		// On some CA hosts only.
		"ca":   ReasonUserNotOnAll,
		"test": ReasonUserNotOnAll,
		"x":    ReasonUserNotAllowed,
	} {
		d := c.Decide(userSign(sid(1), user))
		if w == "" {
			want(t, user, d, Pass, "")
		} else {
			want(t, user, d, Deny, w)
		}
	}
	d = c.Decide(userSign(sid(1), "test"))
	if strings.Join(d.Missing, ",") != "web.example.com,build.example.com" {
		t.Errorf("test: missing %v", d.Missing)
	}

	// A user on every CA host passes without a key host.
	al = NewAllowlist()
	al.Add(Host{User: "key", Name: "plain.example.com", Host: "plain.example.com", Keys: [][]byte{h.blob()}})
	al.Add(caHost("ca", "build.example.com", edCA))
	c = NewConn(al, testNow)
	d = c.Decide(bindBlob(t, h, readCert(t, "ed25519").Marshal(), sid(1), false))
	if d.Host != "plain.example.com" || d.CA == "" {
		t.Errorf("bind 2: %q", d.String())
	}
	want(t, "ca user", c.Decide(userSign(sid(1), "ca")), Pass, "")
	want(t, "key user", c.Decide(userSign(sid(1), "key")), Pass, "")
}

// An equal bind keeps the hosts of the earlier bind, also when its
// certificate is valid for other hosts.
func TestCertEqualBind(t *testing.T) {
	h := readHost(t, "host")
	edCA := caBlob(t, "ca_ed25519")
	al := NewAllowlist()
	al.Add(caHost("deploy", "build.example.com", edCA))
	al.Add(caHost("web", "web.example.com", edCA))
	c := NewConn(al, testNow)
	want(t, "first", c.Decide(bindBlob(t, h, readCert(t, "ed25519").Marshal(), sid(1), true)), PassBind, "")
	d := c.Decide(bindBlob(t, h, readCert(t, "star").Marshal(), sid(1), true))
	want(t, "equal star", d, Success, "")
	if w := "allow bind build.example.com fwd=yes key=" + fingerprint(h.blob()) + " ca=" + fingerprint(edCA); d.String() != w {
		t.Errorf("equal: got %q, want %q", d.String(), w)
	}
	want(t, "equal cert", c.Decide(bindBlob(t, h, readCert(t, "ed25519").Marshal(), sid(1), true)), Success, "")
	// The plain key alone is no host key here.
	want(t, "equal plain", c.Decide(bindMsg(t, h, sid(1), true)), Deny, ReasonHostUnknown)
	if len(c.binds) != 1 {
		t.Fatalf("binds changed: %+v", c.binds)
	}
	if _, ch, _, _ := al.hostsOf(&c.binds[0]); len(ch) != 1 || ch[0].name != "build.example.com" {
		t.Fatalf("CA hosts changed: %+v", ch)
	}

	// An equal login bind keeps one CA host, so deploy may log in.
	c = NewConn(al, testNow)
	want(t, "login", c.Decide(bindBlob(t, h, readCert(t, "ed25519").Marshal(), sid(2), false)), PassBind, "")
	want(t, "sign", c.Decide(userSign(sid(2), "deploy")), Pass, "")
}

// The clock is read when the bind arrives. An accepted bind stays when
// the certificate expires.
func TestCertClockAtBind(t *testing.T) {
	h := readHost(t, "host")
	al := NewAllowlist()
	al.Add(caHost("deploy", "build.example.com", caBlob(t, "ca_ed25519")))
	now := time.Date(2034, 12, 31, 23, 59, 59, 0, time.UTC)
	c := NewConn(al, func() time.Time { return now })
	want(t, "bind", c.Decide(bindBlob(t, h, readCert(t, "ed25519").Marshal(), sid(1), false)), PassBind, "")
	now = now.Add(time.Hour)
	want(t, "sign after expiry", c.Decide(userSign(sid(1), "deploy")), Pass, "")
	want(t, "new bind", NewConn(al, func() time.Time { return now }).Decide(bindBlob(t, h, readCert(t, "ed25519").Marshal(), sid(1), false)), Deny, ReasonCertInvalid)
}

// A certificate for another host key, trusted through the CA only.
func TestCertOtherHostKey(t *testing.T) {
	h2 := readHost(t, "host2")
	edCA := caBlob(t, "ca_ed25519")
	al := NewAllowlist()
	al.Add(caHost("deploy", "build.example.com", edCA))
	c := NewConn(al, testNow)
	d := c.Decide(bindBlob(t, h2, readCert(t, "host2").Marshal(), sid(1), false))
	want(t, "host2", d, PassBind, "")
	if d.Key != fingerprint(h2.blob()) {
		t.Errorf("key %s", d.Key)
	}
	// The bind signature is still by the key inside the certificate.
	h := readHost(t, "host")
	want(t, "wrong signer", NewConn(al, testNow).Decide(msg(msgExtension, extSessionBind, readCert(t, "host2").Marshal(), sid(1), h.sig(t, sid(1)), false)), Deny, ReasonBindSignature)
}

func TestDecisionStringCert(t *testing.T) {
	for _, tc := range []struct {
		d    Decision
		want string
	}{
		{Decision{Action: PassBind, Kind: "bind", Host: "h", Key: "SHA256:k", CA: "SHA256:c"}, "allow bind h fwd=no key=SHA256:k ca=SHA256:c"},
		{Decision{Kind: "bind", Key: "SHA256:k", Reason: ReasonCertInvalid, Check: CheckExpired}, "deny bind key=SHA256:k reason=cert-invalid check=expired"},
		{Decision{Kind: "bind", Key: "SHA256:k", Reason: ReasonCertRevoked}, "deny bind key=SHA256:k reason=cert-revoked"},
		{Decision{Kind: "sign", Host: "h", User: "u", HasUser: true, Key: "SHA256:k", Via: []string{"a"}, Reason: ReasonUserNotOnAll, Missing: []string{"x", "y"}}, "deny sign u@h key=SHA256:k via=a reason=user-not-on-all-hosts missing=x,y"},
	} {
		if got := tc.d.String(); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}
