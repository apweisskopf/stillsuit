package rules

import (
	"bytes"

	"golang.org/x/crypto/ssh"
)

// User auth request fields, see RFC 4252.
const (
	msgUserauthRequest = 50
	serviceConnection  = "ssh-connection"
	methodPublickey    = "publickey"
	methodHostbound    = "publickey-hostbound-v00@openssh.com"
)

// bind checks a session-bind. r is past the extension name. The checks
// run in the order of the spec, the first that fails denies.
func (c *Conn) bind(r *reader) Decision {
	d := Decision{Kind: "bind"}

	// 1. It parses with nothing left over.
	hostKey := r.string()
	sessionID := r.string()
	sigBlob := r.string()
	fwd := r.bool()
	if r.ok {
		d.Key = fingerprint(hostKey)
	}
	if !r.done() || len(sessionID) > maxSessionID {
		d.Reason = ReasonParse
		return d
	}
	d.Fwd = fwd
	key, plain, ok := plainHostKey(hostKey)
	if !ok {
		d.Reason = ReasonParse
		return d
	}
	// From here on the host key is the plain key, also for a
	// certificate.
	hostKey = plain
	d.Key = fingerprint(hostKey)
	sr := newReader(sigBlob)
	sig := &ssh.Signature{Format: string(sr.string()), Blob: sr.string()}
	if !sr.done() {
		d.Reason = ReasonParse
		return d
	}

	// 2. The signature verifies, with any algorithm x/crypto accepts for
	// the key type.
	if key.Verify(sessionID, sig) != nil {
		d.Reason = ReasonBindSignature
		return d
	}

	// 3. The host key is allowed.
	ak := c.allow.keys[string(hostKey)]
	if ak == nil {
		d.Reason = ReasonHostUnknown
		return d
	}
	d.Host = ak.name

	// 4. No earlier bind is for login, also not an equal one.
	for _, b := range c.binds {
		if !b.fwd {
			d.Reason = ReasonBindAfterLogin
			return d
		}
	}

	// 5. An equal bind changes nothing and is not passed on.
	for _, b := range c.binds {
		if bytes.Equal(b.sessionID, sessionID) && bytes.Equal(b.hostKey, hostKey) {
			d.Action = Success
			return d
		}
	}

	// 6. A known session id with another host key.
	for _, b := range c.binds {
		if bytes.Equal(b.sessionID, sessionID) {
			d.Reason = ReasonBindConflict
			return d
		}
	}

	// 7. The limit.
	if len(c.binds) >= maxBinds {
		d.Reason = ReasonBindLimit
		return d
	}

	c.binds = append(c.binds, bind{
		hostKey:   bytes.Clone(hostKey),
		sessionID: bytes.Clone(sessionID),
		fwd:       fwd,
		host:      ak.name,
	})
	d.Action = PassBind
	return d
}

// sign checks a sign request. b is the payload after the type byte.
func (c *Conn) sign(b []byte) Decision {
	d := Decision{Kind: "sign"}
	// The host is known from the binds, so a sign line names it when there is a bind.
	var last bind
	if len(c.binds) > 0 {
		last = c.binds[len(c.binds)-1]
		d.Host = last.host
		for _, h := range c.binds[:len(c.binds)-1] {
			d.Via = append(d.Via, h.host)
		}
	}

	r := newReader(b)
	keyBlob := r.string()
	data := r.string()
	r.uint32() // flags pass unchanged
	if r.ok {
		d.Key = fingerprint(keyBlob)
	}
	if !r.done() {
		d.Reason = ReasonParse
		return d
	}

	if len(c.binds) == 0 {
		d.Reason = ReasonNoBind
		return d
	}
	if last.fwd {
		d.Reason = ReasonForwardingHop
		return d
	}

	u, ok := parseUserauth(data)
	if !ok {
		d.Reason = ReasonNotUserauth
		return d
	}
	d.User, d.HasUser = u.user, true
	if !bytes.Equal(u.sessionID, last.sessionID) {
		d.Reason = ReasonSessionMatch
		return d
	}
	if u.method == methodHostbound {
		_, hk, ok := plainHostKey(u.hostKey)
		if !ok || !bytes.Equal(hk, last.hostKey) {
			d.Reason = ReasonSessionMatch
			return d
		}
	}
	if !c.allow.keys[string(last.hostKey)].users[u.user] {
		d.Reason = ReasonUserNotAllowed
		return d
	}
	d.Action = Pass
	return d
}

// plainHostKey parses a host key blob and returns the key and its blob.
// A plain key keeps its exact blob. For a host certificate it returns the
// key inside it and the blob of that key. No field of the certificate is
// checked. It grants nothing, the plain key must be allowed on its own.
func plainHostKey(blob []byte) (ssh.PublicKey, []byte, bool) {
	key, err := ssh.ParsePublicKey(blob)
	if err != nil {
		return nil, nil, false
	}
	cert, ok := key.(*ssh.Certificate)
	if !ok {
		return key, blob, true
	}
	key = cert.Key
	if _, nested := key.(*ssh.Certificate); nested {
		return nil, nil, false
	}
	return key, key.Marshal(), true
}

// userauth is the data of a publickey user auth request.
type userauth struct {
	sessionID []byte
	user      string
	method    string
	// hostKey is set for the hostbound method only.
	hostKey []byte
}

// parseUserauth reads the data a client signs for a publickey login. It
// reports false for anything else and for data left over.
func parseUserauth(data []byte) (userauth, bool) {
	var u userauth
	r := newReader(data)
	u.sessionID = r.string()
	if r.byte() != msgUserauthRequest {
		return u, false
	}
	u.user = string(r.string())
	if string(r.string()) != serviceConnection {
		return u, false
	}
	u.method = string(r.string())
	if u.method != methodPublickey && u.method != methodHostbound {
		return u, false
	}
	if !r.bool() {
		return u, false
	}
	r.string() // algorithm, left to the client and the server
	r.string() // key, left to the client and the server
	if u.method == methodHostbound {
		u.hostKey = r.string()
	}
	return u, r.done()
}
