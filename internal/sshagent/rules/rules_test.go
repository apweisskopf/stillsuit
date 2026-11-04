package rules

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/binary"
	"math/big"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// testNow is the host clock in tests, inside the validity window of the
// test certificates.
func testNow() time.Time {
	return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
}

// msg builds SSH wire data. Each part is a byte, a uint32, a bool or a
// string. []byte and string parts are written as length-prefixed strings.
func msg(parts ...any) []byte {
	var b []byte
	for _, p := range parts {
		switch v := p.(type) {
		case byte:
			b = append(b, v)
		case int:
			b = append(b, byte(v))
		case uint32:
			b = binary.BigEndian.AppendUint32(b, v)
		case bool:
			if v {
				b = append(b, 1)
			} else {
				b = append(b, 0)
			}
		case string:
			b = binary.BigEndian.AppendUint32(b, uint32(len(v)))
			b = append(b, v...)
		case []byte:
			b = binary.BigEndian.AppendUint32(b, uint32(len(v)))
			b = append(b, v...)
		case raw:
			b = append(b, v...)
		default:
			panic("msg: bad part")
		}
	}
	return b
}

// raw is written as it is, without a length prefix.
type raw []byte

func signer(t *testing.T, kind string) ssh.AlgorithmSigner {
	t.Helper()
	var key any
	var err error
	switch kind {
	case "ed25519":
		_, key, err = ed25519.GenerateKey(rand.Reader)
	case "p256":
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "p384":
		key, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	case "p521":
		key, err = ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	case "rsa":
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		t.Fatalf("unknown key kind %s", kind)
	}
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return s.(ssh.AlgorithmSigner)
}

// hostKey is a test host with its signer.
type hostKey struct {
	s    ssh.AlgorithmSigner
	algo string
}

func (h hostKey) blob() []byte {
	return h.s.PublicKey().Marshal()
}

// sig signs sid with the host key and returns the signature blob.
func (h hostKey) sig(t *testing.T, sid []byte) []byte {
	t.Helper()
	s, err := h.s.SignWithAlgorithm(rand.Reader, sid, h.algo)
	if err != nil {
		t.Fatal(err)
	}
	return ssh.Marshal(s)
}

func newHost(t *testing.T) hostKey {
	return hostKey{s: signer(t, "ed25519"), algo: ssh.KeyAlgoED25519}
}

// bindMsg builds a valid session-bind for h and sid.
func bindMsg(t *testing.T, h hostKey, sid []byte, fwd bool) []byte {
	t.Helper()
	return msg(msgExtension, extSessionBind, h.blob(), sid, h.sig(t, sid), fwd)
}

// userauthData builds the data a client signs for a publickey login.
func userauthData(sid []byte, user, algo string, key []byte) []byte {
	return msg(sid, msgUserauthRequest, user, serviceConnection, methodPublickey, true, algo, key)
}

func signMsg(key, data []byte) []byte {
	return msg(msgSignRequest, key, data, uint32(0))
}

func sid(n byte) []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = n
	}
	return b
}

func want(t *testing.T, name string, d Decision, a Action, r Reason) {
	t.Helper()
	if d.Action != a || d.Reason != r {
		t.Errorf("%s: got action %d reason %q, want %d %q", name, d.Action, d.Reason, a, r)
	}
}

func TestDecideMessages(t *testing.T) {
	al := NewAllowlist()
	al.Add(Host{User: "deploy", Name: "h.example.com", Keys: [][]byte{newHost(t).blob()}})
	c := NewConn(al, testNow)
	for name, tc := range map[string]struct {
		msg    []byte
		action Action
		reason Reason
		kind   string
	}{
		"list":                 {[]byte{11}, Pass, "", "list"},
		"list left over":       {[]byte{11, 0}, Deny, ReasonParse, "list"},
		"empty":                {nil, Deny, ReasonParse, "empty"},
		"add":                  {[]byte{17, 1, 2}, Deny, ReasonMessage, "add-identity"},
		"add constrained":      {[]byte{25}, Deny, ReasonMessage, "add-constrained"},
		"remove":               {[]byte{18}, Deny, ReasonMessage, "remove-identity"},
		"remove all":           {[]byte{19}, Deny, ReasonMessage, "remove-all"},
		"add smartcard":        {[]byte{20}, Deny, ReasonMessage, "add-smartcard"},
		"add smartcard constr": {[]byte{26}, Deny, ReasonMessage, "add-smartcard-constrained"},
		"remove smartcard":     {[]byte{21}, Deny, ReasonMessage, "remove-smartcard"},
		"lock":                 {msg(22, "pw"), Deny, ReasonMessage, "lock"},
		"unlock":               {msg(23, "pw"), Deny, ReasonMessage, "unlock"},
		"protocol 1 list":      {[]byte{1}, Deny, ReasonMessage, "type-1"},
		"unknown":              {[]byte{99}, Deny, ReasonMessage, "type-99"},
		"reply type":           {[]byte{MsgSuccess}, Deny, ReasonMessage, "type-6"},
		"other extension":      {msg(msgExtension, "query"), Deny, ReasonMessage, "extension"},
		"bind name case":       {msg(msgExtension, "Session-Bind@openssh.com"), Deny, ReasonMessage, "extension"},
		"extension no name":    {[]byte{msgExtension}, Deny, ReasonParse, "extension"},
		"extension short name": {[]byte{msgExtension, 0, 0, 0, 9, 'a'}, Deny, ReasonParse, "extension"},
	} {
		d := c.Decide(tc.msg)
		want(t, name, d, tc.action, tc.reason)
		if d.Kind != tc.kind {
			t.Errorf("%s: kind %q, want %q", name, d.Kind, tc.kind)
		}
	}
	if len(c.binds) != 0 {
		t.Error("binds changed")
	}
}

func TestBindAlgorithms(t *testing.T) {
	for _, tc := range []struct {
		kind, algo string
	}{
		{"ed25519", ssh.KeyAlgoED25519},
		{"p256", ssh.KeyAlgoECDSA256},
		{"p384", ssh.KeyAlgoECDSA384},
		{"p521", ssh.KeyAlgoECDSA521},
		{"rsa", ssh.KeyAlgoRSASHA256},
		{"rsa", ssh.KeyAlgoRSASHA512},
		{"rsa", ssh.KeyAlgoRSA},
	} {
		h := hostKey{s: signer(t, tc.kind), algo: tc.algo}
		a := NewAllowlist()
		a.Add(Host{User: "u", Name: "h.example.com", Keys: [][]byte{h.blob()}})
		d := NewConn(a, testNow).Decide(bindMsg(t, h, sid(1), false))
		want(t, tc.algo, d, PassBind, "")
	}
}

func TestBindParseAndSignature(t *testing.T) {
	h := newHost(t)
	p256 := hostKey{s: signer(t, "p256"), algo: ssh.KeyAlgoECDSA256}
	a := NewAllowlist()
	a.Add(Host{User: "u", Name: "h.example.com", Keys: [][]byte{h.blob(), p256.blob()}})
	s := sid(1)
	good := h.sig(t, s)
	long := make([]byte, maxSessionID+1)
	otherSig, err := newHost(t).s.SignWithAlgorithm(rand.Reader, s, ssh.KeyAlgoED25519)
	if err != nil {
		t.Fatal(err)
	}
	p256Sig := p256.sig(t, s)
	// An ECDSA signature whose format claims another curve.
	var wrongCurve ssh.Signature
	if err := ssh.Unmarshal(p256Sig, &wrongCurve); err != nil {
		t.Fatal(err)
	}
	wrongCurve.Format = ssh.KeyAlgoECDSA384

	for name, tc := range map[string]struct {
		msg    []byte
		reason Reason
	}{
		"left over":       {append(msg(msgExtension, extSessionBind, h.blob(), s, good, false), 0), ReasonParse},
		"no fwd flag":     {msg(msgExtension, extSessionBind, h.blob(), s, good), ReasonParse},
		"bad fwd flag":    {msg(msgExtension, extSessionBind, h.blob(), s, good, 2), ReasonParse},
		"cut":             {msg(msgExtension, extSessionBind, h.blob(), s), ReasonParse},
		"long session id": {msg(msgExtension, extSessionBind, h.blob(), long, h.sig(t, long), false), ReasonParse},
		"bad host key":    {msg(msgExtension, extSessionBind, h.blob()[:20], s, good, false), ReasonParse},
		"sig left over":   {msg(msgExtension, extSessionBind, h.blob(), s, append(good, 0), false), ReasonParse},
		"sig cut":         {msg(msgExtension, extSessionBind, h.blob(), s, good[:10], false), ReasonParse},
		"other data":      {msg(msgExtension, extSessionBind, h.blob(), s, h.sig(t, sid(2)), false), ReasonBindSignature},
		"other key":       {msg(msgExtension, extSessionBind, h.blob(), s, ssh.Marshal(otherSig), false), ReasonBindSignature},
		"wrong format":    {msg(msgExtension, extSessionBind, p256.blob(), s, good, false), ReasonBindSignature},
		"wrong curve":     {msg(msgExtension, extSessionBind, p256.blob(), s, ssh.Marshal(wrongCurve), false), ReasonBindSignature},
		"empty sig":       {msg(msgExtension, extSessionBind, h.blob(), s, msg("", ""), false), ReasonBindSignature},
	} {
		c := NewConn(a, testNow)
		d := c.Decide(tc.msg)
		want(t, name, d, Deny, tc.reason)
		if d.Kind != "bind" || d.Host != "" {
			t.Errorf("%s: got %+v", name, d)
		}
		if len(c.binds) != 0 {
			t.Errorf("%s: bind kept", name)
		}
	}

	// 128 bytes is fine.
	max := make([]byte, maxSessionID)
	want(t, "max session id", NewConn(a, testNow).Decide(bindMsg(t, h, max, false)), PassBind, "")
	// The signature comes before the host: a bad signature from an
	// unknown host is bind-signature.
	u := newHost(t)
	d := NewConn(a, testNow).Decide(msg(msgExtension, extSessionBind, u.blob(), s, u.sig(t, sid(9)), false))
	want(t, "unknown host bad sig", d, Deny, ReasonBindSignature)
}

func TestBindChain(t *testing.T) {
	a1, a2, b, unknown := newHost(t), newHost(t), newHost(t), newHost(t)
	al := NewAllowlist()
	al.Add(Host{User: "u", Name: "a.example.com", Keys: [][]byte{a1.blob(), a2.blob()}})
	al.Add(Host{User: "u", Name: "b.example.com", Keys: [][]byte{b.blob()}})

	c := NewConn(al, testNow)
	d := c.Decide(bindMsg(t, unknown, sid(1), true))
	want(t, "unknown", d, Deny, ReasonHostUnknown)
	if d.Key != fingerprint(unknown.blob()) || d.String() != "deny bind key="+d.Key+" reason=host-unknown" {
		t.Errorf("unknown: got %+v, %q", d, d.String())
	}

	d = c.Decide(bindMsg(t, a1, sid(1), true))
	want(t, "fwd a", d, PassBind, "")
	if d.Host != "a.example.com" || !d.Fwd || d.String() != "allow bind a.example.com fwd=yes key="+fingerprint(a1.blob()) {
		t.Errorf("fwd a: got %+v, %q", d, d.String())
	}
	// Equal to an earlier one: success, not passed on, no change.
	want(t, "dup fwd", c.Decide(bindMsg(t, a1, sid(1), true)), Success, "")
	// Same session id, other key.
	want(t, "conflict", c.Decide(bindMsg(t, a2, sid(1), true)), Deny, ReasonBindConflict)
	// A new session id with a known key is fine.
	want(t, "same key new sid", c.Decide(bindMsg(t, a1, sid(2), true)), PassBind, "")
	if len(c.binds) != 2 {
		t.Fatalf("binds: %d", len(c.binds))
	}

	d = c.Decide(bindMsg(t, b, sid(3), false))
	want(t, "login b", d, PassBind, "")
	if d.String() != "allow bind b.example.com fwd=no key="+fingerprint(b.blob()) {
		t.Errorf("login b: %q", d.String())
	}
	// After a login bind every bind is denied, also an equal one, an
	// unknown session id and a conflict.
	want(t, "after login", c.Decide(bindMsg(t, a1, sid(4), true)), Deny, ReasonBindAfterLogin)
	want(t, "dup login", c.Decide(bindMsg(t, b, sid(3), false)), Deny, ReasonBindAfterLogin)
	want(t, "dup fwd after login", c.Decide(bindMsg(t, a1, sid(1), true)), Deny, ReasonBindAfterLogin)
	want(t, "conflict after login", c.Decide(bindMsg(t, a2, sid(3), false)), Deny, ReasonBindAfterLogin)
	// host-unknown comes before bind-after-login.
	want(t, "unknown after login", c.Decide(bindMsg(t, unknown, sid(5), false)), Deny, ReasonHostUnknown)
	if len(c.binds) != 3 {
		t.Errorf("binds: %d", len(c.binds))
	}
}

func TestBindLimit(t *testing.T) {
	h, other := newHost(t), newHost(t)
	al := NewAllowlist()
	al.Add(Host{User: "u", Name: "h.example.com", Keys: [][]byte{h.blob(), other.blob()}})
	c := NewConn(al, testNow)
	for i := range maxBinds {
		want(t, "fill", c.Decide(bindMsg(t, h, sid(byte(i)), true)), PassBind, "")
	}
	want(t, "limit", c.Decide(bindMsg(t, h, sid(100), true)), Deny, ReasonBindLimit)
	want(t, "limit login", c.Decide(bindMsg(t, h, sid(100), false)), Deny, ReasonBindLimit)
	// An equal bind and a conflict come before the limit.
	want(t, "dup at limit", c.Decide(bindMsg(t, h, sid(3), true)), Success, "")
	want(t, "conflict at limit", c.Decide(bindMsg(t, other, sid(3), true)), Deny, ReasonBindConflict)
	if len(c.binds) != maxBinds {
		t.Errorf("binds: %d", len(c.binds))
	}
}

// signSetup is a connection with a login bind to h.example.com, where
// "deploy" is allowed, and a user key.
type signSetup struct {
	c    *Conn
	host hostKey
	sid  []byte
	key  []byte
}

func newSignSetup(t *testing.T, key []byte) signSetup {
	t.Helper()
	h := newHost(t)
	al := NewAllowlist()
	al.Add(Host{User: "deploy", Name: "h.example.com", Keys: [][]byte{h.blob()}})
	c := NewConn(al, testNow)
	s := sid(7)
	want(t, "setup bind", c.Decide(bindMsg(t, h, s, false)), PassBind, "")
	return signSetup{c: c, host: h, sid: s, key: key}
}

func TestSign(t *testing.T) {
	key := signer(t, "ed25519").PublicKey().Marshal()
	other := signer(t, "ed25519").PublicKey().Marshal()
	st := newSignSetup(t, key)
	s := st.sid
	algo := ssh.KeyAlgoED25519
	hostbound := func(sid []byte, hk []byte) []byte {
		return msg(sid, msgUserauthRequest, "deploy", serviceConnection, methodHostbound, true, algo, key, hk)
	}
	for name, tc := range map[string]struct {
		msg    []byte
		action Action
		reason Reason
	}{
		"allow":           {signMsg(key, userauthData(s, "deploy", algo, key)), Pass, ""},
		"allow flags":     {msg(msgSignRequest, key, userauthData(s, "deploy", algo, key), uint32(4)), Pass, ""},
		"allow hostbound": {signMsg(key, hostbound(s, st.host.blob())), Pass, ""},
		"left over":       {append(signMsg(key, userauthData(s, "deploy", algo, key)), 0), Deny, ReasonParse},
		"no flags":        {msg(msgSignRequest, key, userauthData(s, "deploy", algo, key)), Deny, ReasonParse},
		"msg number":      {signMsg(key, msg(s, 51, "deploy", serviceConnection, methodPublickey, true, algo, key)), Deny, ReasonNotUserauth},
		"service":         {signMsg(key, msg(s, msgUserauthRequest, "deploy", "ssh-userauth", methodPublickey, true, algo, key)), Deny, ReasonNotUserauth},
		"method":          {signMsg(key, msg(s, msgUserauthRequest, "deploy", serviceConnection, "password", true, algo, key)), Deny, ReasonNotUserauth},
		"no sig flag":     {signMsg(key, msg(s, msgUserauthRequest, "deploy", serviceConnection, methodPublickey, false, algo, key)), Deny, ReasonNotUserauth},
		"sig flag 2":      {signMsg(key, msg(s, msgUserauthRequest, "deploy", serviceConnection, methodPublickey, 2, algo, key)), Deny, ReasonNotUserauth},
		"data left over":  {signMsg(key, append(userauthData(s, "deploy", algo, key), 0)), Deny, ReasonNotUserauth},
		"data cut":        {signMsg(key, userauthData(s, "deploy", algo, key)[:60]), Deny, ReasonNotUserauth},
		"hostbound cut":   {signMsg(key, msg(s, msgUserauthRequest, "deploy", serviceConnection, methodHostbound, true, algo, key)), Deny, ReasonNotUserauth},
		"publickey extra": {signMsg(key, msg(s, msgUserauthRequest, "deploy", serviceConnection, methodPublickey, true, algo, key, st.host.blob())), Deny, ReasonNotUserauth},
		"sshsig":          {signMsg(key, msg(raw("SSHSIG"), "git", "", "sha512", make([]byte, 64))), Deny, ReasonNotUserauth},
		"empty data":      {signMsg(key, nil), Deny, ReasonNotUserauth},
		"other sid":       {signMsg(key, userauthData(sid(8), "deploy", algo, key)), Deny, ReasonSessionMatch},
		"hostbound other": {signMsg(key, hostbound(s, newHost(t).blob())), Deny, ReasonSessionMatch},
		// The key, the algorithm and the flags are left to the client and
		// the server.
		"other key":   {signMsg(key, userauthData(s, "deploy", algo, other)), Pass, ""},
		"other algo":  {signMsg(key, userauthData(s, "deploy", ssh.KeyAlgoRSA, key)), Pass, ""},
		"key not ssh": {signMsg(key[:10], userauthData(s, "deploy", algo, key)), Pass, ""},
		"other user":  {signMsg(key, userauthData(s, "root", algo, key)), Deny, ReasonUserNotAllowed},
		"user case":   {signMsg(key, userauthData(s, "Deploy", algo, key)), Deny, ReasonUserNotAllowed},
		"user empty":  {signMsg(key, userauthData(s, "", algo, key)), Deny, ReasonUserNotAllowed},
		// The first failing check wins.
		"sid before user": {signMsg(key, userauthData(sid(8), "root", algo, key)), Deny, ReasonSessionMatch},
	} {
		d := st.c.Decide(tc.msg)
		want(t, name, d, tc.action, tc.reason)
		if d.Kind != "sign" {
			t.Errorf("%s: kind %q", name, d.Kind)
		}
	}

	d := st.c.Decide(signMsg(key, userauthData(s, "deploy", algo, key)))
	if got, w := d.String(), "allow sign deploy@h.example.com key="+fingerprint(key); got != w {
		t.Errorf("got %q, want %q", got, w)
	}
	d = st.c.Decide(signMsg(key, userauthData(s, "root", algo, key)))
	if got, w := d.String(), "deny sign root@h.example.com key="+fingerprint(key)+" reason=user-not-allowed"; got != w {
		t.Errorf("got %q, want %q", got, w)
	}
	// A denied sign names the host also before the user is read.
	d = st.c.Decide(signMsg(key, userauthData(s, "x", "y", key)[:30]))
	if got, w := d.String(), "deny sign h.example.com key="+fingerprint(key)+" reason=not-userauth"; got != w {
		t.Errorf("got %q, want %q", got, w)
	}
	d = st.c.Decide(append(signMsg(key, userauthData(s, "deploy", algo, key)), 0))
	if got, w := d.String(), "deny sign h.example.com key="+fingerprint(key)+" reason=parse"; got != w {
		t.Errorf("got %q, want %q", got, w)
	}
}

// An empty allowlist denies every request, also the list of keys.
func TestEmptyAllowlist(t *testing.T) {
	c := NewConn(NewAllowlist(), testNow)
	h := newHost(t)
	key := signer(t, "ed25519").PublicKey().Marshal()
	d := c.Decide([]byte{msgRequestIdentities})
	want(t, "list", d, Deny, ReasonNoHosts)
	if d.String() != "deny list reason=no-hosts" {
		t.Errorf("got %q", d.String())
	}
	want(t, "list left over", c.Decide([]byte{msgRequestIdentities, 0}), Deny, ReasonParse)
	want(t, "bind", c.Decide(bindMsg(t, h, sid(1), false)), Deny, ReasonHostUnknown)
	want(t, "sign", c.Decide(signMsg(key, userauthData(sid(1), "deploy", ssh.KeyAlgoED25519, key))), Deny, ReasonNoBind)
	want(t, "add", c.Decide([]byte{msgAddIdentity}), Deny, ReasonMessage)
	if len(c.binds) != 0 {
		t.Error("binds changed")
	}
}

func TestSignNoBind(t *testing.T) {
	key := signer(t, "ed25519").PublicKey().Marshal()
	al := NewAllowlist()
	al.Add(Host{User: "deploy", Name: "h.example.com", Keys: [][]byte{newHost(t).blob()}})
	c := NewConn(al, testNow)
	d := c.Decide(signMsg(key, userauthData(sid(1), "deploy", ssh.KeyAlgoED25519, key)))
	want(t, "no bind", d, Deny, ReasonNoBind)
	if d.String() != "deny sign key="+fingerprint(key)+" reason=no-bind" {
		t.Errorf("got %q", d.String())
	}
	// A parse error comes first.
	want(t, "parse first", c.Decide(msg(msgSignRequest, key)), Deny, ReasonParse)
}

func TestForwarding(t *testing.T) {
	a, b, target, unknown := newHost(t), newHost(t), newHost(t), newHost(t)
	key := signer(t, "ed25519").PublicKey().Marshal()
	al := NewAllowlist()
	al.Add(Host{User: "deploy", Name: "a.example.com", Keys: [][]byte{a.blob()}})
	al.Add(Host{User: "jump", Name: "b.example.com", Keys: [][]byte{b.blob()}})
	al.Add(Host{User: "deploy", Name: "target.example.com", Keys: [][]byte{target.blob()}})
	data := func(s []byte, user string) []byte {
		return signMsg(key, userauthData(s, user, ssh.KeyAlgoED25519, key))
	}

	c := NewConn(al, testNow)
	want(t, "fwd a", c.Decide(bindMsg(t, a, sid(1), true)), PassBind, "")
	// A remote client that sends no bind: the last bind is the forwarding
	// bind.
	d := c.Decide(data(sid(1), "deploy"))
	want(t, "sign on fwd", d, Deny, ReasonForwardingHop)
	if d.String() != "deny sign a.example.com key="+fingerprint(key)+" reason=forwarding-hop" {
		t.Errorf("got %q", d.String())
	}
	// A hop to an unknown host is denied and leaves the chain.
	want(t, "unknown hop", c.Decide(bindMsg(t, unknown, sid(2), false)), Deny, ReasonHostUnknown)
	want(t, "still fwd", c.Decide(data(sid(2), "deploy")), Deny, ReasonForwardingHop)

	want(t, "fwd b", c.Decide(bindMsg(t, b, sid(3), true)), PassBind, "")
	want(t, "login target", c.Decide(bindMsg(t, target, sid(4), false)), PassBind, "")
	d = c.Decide(data(sid(4), "deploy"))
	want(t, "sign target", d, Pass, "")
	if got, w := d.String(), "allow sign deploy@target.example.com key="+fingerprint(key)+" via=a.example.com,b.example.com"; got != w {
		t.Errorf("got %q, want %q", got, w)
	}
	// The user must be allowed on the last host, not on a hop.
	d = c.Decide(data(sid(4), "jump"))
	want(t, "hop user", d, Deny, ReasonUserNotAllowed)
	if !strings.HasSuffix(d.String(), " via=a.example.com,b.example.com reason=user-not-allowed") {
		t.Errorf("got %q", d.String())
	}
	// Only the session of the last bind counts.
	want(t, "hop session", c.Decide(data(sid(3), "deploy")), Deny, ReasonSessionMatch)
}

func TestAllowlistSharedKey(t *testing.T) {
	h := newHost(t)
	key := signer(t, "ed25519").PublicKey().Marshal()
	al := NewAllowlist()
	al.Add(Host{User: "deploy", Name: "first.example.com", Keys: [][]byte{h.blob()}})
	al.Add(Host{User: "git", Name: "second.example.com", Keys: [][]byte{h.blob()}})
	c := NewConn(al, testNow)
	d := c.Decide(bindMsg(t, h, sid(1), false))
	if d.Host != "first.example.com" {
		t.Errorf("host %q", d.Host)
	}
	for _, user := range []string{"deploy", "git"} {
		d := c.Decide(signMsg(key, userauthData(sid(1), user, ssh.KeyAlgoED25519, key)))
		want(t, user, d, Pass, "")
		if d.String() != "allow sign "+user+"@first.example.com key="+fingerprint(key) {
			t.Errorf("got %q", d.String())
		}
	}
}

func TestDecisionString(t *testing.T) {
	for _, tc := range []struct {
		d    Decision
		want string
	}{
		{Decision{Action: Pass, Kind: "list"}, "allow list"},
		{Decision{Kind: "add-identity", Reason: ReasonMessage}, "deny add-identity reason=message"},
		{Decision{Kind: "bind", Reason: ReasonParse}, "deny bind reason=parse"},
		{Decision{Kind: "bind", Host: "h", Key: "SHA256:k", Reason: ReasonBindAfterLogin}, "deny bind h fwd=no key=SHA256:k reason=bind-after-login"},
		{Decision{Action: Success, Kind: "bind", Host: "h", Fwd: true, Key: "SHA256:k"}, "allow bind h fwd=yes key=SHA256:k"},
		{Decision{Kind: "sign", Host: "h", User: "a b", HasUser: true, Key: "SHA256:k", Reason: ReasonUserNotAllowed}, `deny sign "a\x20b"@h key=SHA256:k reason=user-not-allowed`},
		{Decision{Kind: "sign", Host: "h", HasUser: true, Key: "SHA256:k", Reason: ReasonUserNotAllowed}, `deny sign ""@h key=SHA256:k reason=user-not-allowed`},
		{Decision{Kind: "sign", Host: "h", Key: "SHA256:k", Via: []string{"a"}, Reason: ReasonForwardingHop}, "deny sign h key=SHA256:k via=a reason=forwarding-hop"},
		{Decision{Kind: "sign", Key: "SHA256:k", Reason: ReasonNoBind}, "deny sign key=SHA256:k reason=no-bind"},
	} {
		if got := tc.d.String(); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestQuoteUser(t *testing.T) {
	long := strings.Repeat("a", 70)
	for in, want := range map[string]string{
		"deploy":                      "deploy",
		"a.b_c-D9":                    "a.b_c-D9",
		"":                            `""`,
		"a b":                         `"a\x20b"`,
		`a"b`:                         `"a\x22b"`,
		`a\b`:                         `"a\x5cb"`,
		"a\nb":                        `"a\x0ab"`,
		"a\x7fb":                      `"a\x7fb"`,
		"é":                           `"\xc3\xa9"`,
		"a@b":                         `"a@b"`,
		"a=b":                         `"a=b"`,
		long:                          strings.Repeat("a", 64) + "...",
		strings.Repeat("a", 64):       strings.Repeat("a", 64),
		strings.Repeat("a", 63) + "é": `"` + strings.Repeat("a", 63) + `\xc3"...`,
	} {
		if got := quoteUser(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// certBlob returns a host certificate for the key of h, signed by a
// fresh CA. The CA is trusted nowhere.
func certBlob(t *testing.T, h hostKey) []byte {
	t.Helper()
	cert := &ssh.Certificate{
		Key:             h.s.PublicKey(),
		CertType:        ssh.HostCert,
		ValidPrincipals: []string{"h.example.com"},
		ValidBefore:     ssh.CertTimeInfinity,
	}
	if err := cert.SignCert(rand.Reader, signer(t, "ed25519")); err != nil {
		t.Fatal(err)
	}
	return cert.Marshal()
}

// certBindMsg builds a valid session-bind for h that carries a host
// certificate for its key, the way OpenSSH sends it after it negotiated a
// certificate algorithm.
func certBindMsg(t *testing.T, h hostKey, sid []byte, fwd bool) []byte {
	t.Helper()
	return msg(msgExtension, extSessionBind, certBlob(t, h), sid, h.sig(t, sid), fwd)
}

func TestBindHostCert(t *testing.T) {
	h, unknown := newHost(t), newHost(t)
	rsaHost := hostKey{s: signer(t, "rsa"), algo: ssh.KeyAlgoRSASHA512}
	ecHost := hostKey{s: signer(t, "p256"), algo: ssh.KeyAlgoECDSA256}
	al := NewAllowlist()
	al.Add(Host{User: "u", Name: "h.example.com", Keys: [][]byte{h.blob(), rsaHost.blob(), ecHost.blob()}})

	// A certificate for an allowed key passes, as the plain key.
	c := NewConn(al, testNow)
	d := c.Decide(certBindMsg(t, h, sid(1), true))
	want(t, "cert allowed", d, PassBind, "")
	if d.String() != "allow bind h.example.com fwd=yes key="+fingerprint(h.blob()) {
		t.Errorf("cert allowed: %q", d.String())
	}
	want(t, "cert rsa", NewConn(al, testNow).Decide(certBindMsg(t, rsaHost, sid(1), false)), PassBind, "")
	want(t, "cert ecdsa", NewConn(al, testNow).Decide(certBindMsg(t, ecHost, sid(1), false)), PassBind, "")

	// A certificate for an unknown key is denied, whatever it says.
	d = NewConn(al, testNow).Decide(certBindMsg(t, unknown, sid(1), false))
	want(t, "cert unknown", d, Deny, ReasonHostUnknown)
	if d.Key != fingerprint(unknown.blob()) {
		t.Errorf("cert unknown: key %s", d.Key)
	}

	// The signature must be by the key in the certificate.
	cb := certBlob(t, h)
	want(t, "cert other sig", NewConn(al, testNow).Decide(msg(msgExtension, extSessionBind, cb, sid(1), unknown.sig(t, sid(1)), false)), Deny, ReasonBindSignature)
	// A certificate around an unknown key with a signature by an allowed
	// key does not verify either.
	want(t, "cert swap", NewConn(al, testNow).Decide(msg(msgExtension, extSessionBind, certBlob(t, unknown), sid(1), h.sig(t, sid(1)), false)), Deny, ReasonBindSignature)
	// A cut certificate does not parse.
	want(t, "cert cut", NewConn(al, testNow).Decide(msg(msgExtension, extSessionBind, cb[:len(cb)-10], sid(1), h.sig(t, sid(1)), false)), Deny, ReasonParse)

	// The certificate and the plain key are the same host key for the
	// equal bind and conflict checks.
	want(t, "plain after cert", c.Decide(bindMsg(t, h, sid(1), true)), Success, "")
	want(t, "cert again", c.Decide(certBindMsg(t, h, sid(1), true)), Success, "")
	want(t, "cert conflict", c.Decide(certBindMsg(t, rsaHost, sid(1), true)), Deny, ReasonBindConflict)
	if len(c.binds) != 1 {
		t.Errorf("binds: %d", len(c.binds))
	}
}

func TestSignHostCert(t *testing.T) {
	key := signer(t, "ed25519").PublicKey().Marshal()
	algo := ssh.KeyAlgoED25519
	h := newHost(t)
	al := NewAllowlist()
	al.Add(Host{User: "deploy", Name: "h.example.com", Keys: [][]byte{h.blob()}})
	s := sid(7)
	hostbound := func(hk []byte) []byte {
		return signMsg(key, msg(s, msgUserauthRequest, "deploy", serviceConnection, methodHostbound, true, algo, key, hk))
	}

	cb := certBlob(t, h)
	for name, bindFn := range map[string]func(*testing.T, hostKey, []byte, bool) []byte{
		"cert bind":  certBindMsg,
		"plain bind": bindMsg,
	} {
		c := NewConn(al, testNow)
		want(t, name+" setup", c.Decide(bindFn(t, h, s, false)), PassBind, "")
		for sub, tc := range map[string]struct {
			msg    []byte
			action Action
			reason Reason
		}{
			"publickey":           {signMsg(key, userauthData(s, "deploy", algo, key)), Pass, ""},
			"hostbound cert":      {hostbound(certBlob(t, h)), Pass, ""},
			"hostbound plain":     {hostbound(h.blob()), Pass, ""},
			"hostbound other":     {hostbound(certBlob(t, newHost(t))), Deny, ReasonSessionMatch},
			"hostbound bad key":   {hostbound(h.blob()[:20]), Deny, ReasonSessionMatch},
			"hostbound cut cert":  {hostbound(cb[:len(cb)-10]), Deny, ReasonSessionMatch},
			"hostbound other sid": {signMsg(key, msg(sid(8), msgUserauthRequest, "deploy", serviceConnection, methodHostbound, true, algo, key, certBlob(t, h))), Deny, ReasonSessionMatch},
			"other user":          {signMsg(key, msg(s, msgUserauthRequest, "root", serviceConnection, methodHostbound, true, algo, key, certBlob(t, h))), Deny, ReasonUserNotAllowed},
		} {
			want(t, name+" "+sub, c.Decide(tc.msg), tc.action, tc.reason)
		}
	}
}

// No field of the certificate is checked: a user certificate that expired
// long ago, with a broken CA signature, around an allowed key passes.
func TestBindHostCertFieldsIgnored(t *testing.T) {
	h := newHost(t)
	al := NewAllowlist()
	al.Add(Host{User: "u", Name: "h.example.com", Keys: [][]byte{h.blob()}})
	cert := &ssh.Certificate{
		Key:             h.s.PublicKey(),
		CertType:        ssh.UserCert,
		KeyId:           "someone else",
		ValidPrincipals: []string{"other.example.com"},
		ValidAfter:      1,
		ValidBefore:     2,
		Permissions:     ssh.Permissions{CriticalOptions: map[string]string{"force-command": "false"}},
	}
	if err := cert.SignCert(rand.Reader, signer(t, "ed25519")); err != nil {
		t.Fatal(err)
	}
	cert.Signature.Blob[0] ^= 0xff
	m := msg(msgExtension, extSessionBind, cert.Marshal(), sid(1), h.sig(t, sid(1)), false)
	want(t, "fields ignored", NewConn(al, testNow).Decide(m), PassBind, "")
}

// Plain host keys are compared as exact blobs. An RSA key with extra
// leading zero bytes in e and n parses to the allowed key, but its blob
// differs.
func TestBindPlainKeyExactBlob(t *testing.T) {
	h := hostKey{s: signer(t, "rsa"), algo: ssh.KeyAlgoRSASHA512}
	al := NewAllowlist()
	al.Add(Host{User: "u", Name: "h.example.com", Keys: [][]byte{h.blob()}})
	pub := h.s.PublicKey().(ssh.CryptoPublicKey).CryptoPublicKey().(*rsa.PublicKey)
	e := big.NewInt(int64(pub.E)).Bytes()
	padded := msg(ssh.KeyAlgoRSA, append([]byte{0, 0}, e...), append([]byte{0, 0}, pub.N.Bytes()...))
	if _, err := ssh.ParsePublicKey(padded); err != nil {
		t.Fatalf("padded key does not parse: %v", err)
	}
	m := msg(msgExtension, extSessionBind, padded, sid(1), h.sig(t, sid(1)), false)
	want(t, "padded", NewConn(al, testNow).Decide(m), Deny, ReasonHostUnknown)
}
