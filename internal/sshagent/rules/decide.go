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
	key, plain, cert, ok := parseHostKey(hostKey)
	if !ok {
		d.Reason = ReasonParse
		return d
	}
	// From here on the host key is the plain key, also for a
	// certificate. certBlob is the certificate as sent.
	certBlob := hostKey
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

	// 3. The host key belongs to an allowed host, through the plain key
	// or for a certificate also through a CA key.
	nb := bind{keyHosts: c.allow.keyHosts(hostKey)}
	if cert != nil {
		if r, check := c.certHosts(&nb, cert, certBlob); r != "" {
			d.Reason, d.Check = r, check
			return d
		}
	}
	if len(nb.keyHosts) == 0 && len(nb.caHosts) == 0 {
		d.Reason = ReasonHostUnknown
		return d
	}
	nb.host = c.allow.firstName(nb.keyHosts, nb.caHosts)
	d.Host = nb.host

	// 4. No earlier bind is for login, also not an equal one.
	for _, b := range c.binds {
		if !b.fwd {
			d.Reason = ReasonBindAfterLogin
			return d
		}
	}

	// 5. An equal bind changes nothing and is not passed on. The hosts
	// of the earlier bind stay, so the line shows them.
	for _, b := range c.binds {
		if bytes.Equal(b.sessionID, sessionID) && bytes.Equal(b.hostKey, hostKey) {
			d.Host, d.CA = b.host, b.ca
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

	nb.hostKey = bytes.Clone(hostKey)
	nb.sessionID = bytes.Clone(sessionID)
	nb.fwd = fwd
	c.binds = append(c.binds, nb)
	d.CA = nb.ca
	d.Action = PassBind
	return d
}

// certHosts sets the CA hosts of b for a host certificate. It returns
// ReasonCertRevoked for a revoked certificate. It returns
// ReasonCertInvalid when b has no key host and no CA host, but an
// allowed host has the CA key. The check is then the first failed check
// for the first such host in config order.
func (c *Conn) certHosts(b *bind, cert *ssh.Certificate, blob []byte) (Reason, Check) {
	ca := cert.SignatureKey.Marshal()
	if c.allow.revoked[string(cert.Key.Marshal())] || c.allow.revoked[string(ca)] {
		return ReasonCertRevoked, ""
	}
	var cc *certCheck
	var first Check
	for _, h := range c.allow.hosts {
		if !h.cas[string(ca)] {
			continue
		}
		if cc == nil {
			v := checkCert(cert, blob, c.now())
			cc = &v
		}
		check := cc.forHost(h.host)
		if check == "" {
			b.caHosts = append(b.caHosts, h)
		} else if first == "" {
			first = check
		}
	}
	if len(b.caHosts) > 0 {
		b.ca = fingerprint(ca)
	}
	if len(b.keyHosts) == 0 && len(b.caHosts) == 0 && first != "" {
		return ReasonCertInvalid, first
	}
	return "", ""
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
		_, hk, _, ok := parseHostKey(u.hostKey)
		if !ok || !bytes.Equal(hk, last.hostKey) {
			d.Reason = ReasonSessionMatch
			return d
		}
	}
	if r, missing := last.userCheck(u.user); r != "" {
		d.Reason, d.Missing = r, missing
		return d
	}
	d.Action = Pass
	return d
}

// userCheck says whether user may log in on the hosts of b. The user
// must be allowed on one key host, or on every CA host. When the user is
// allowed on some CA hosts but not on all, it returns
// ReasonUserNotOnAll and the CA hosts where the user is missing.
func (b *bind) userCheck(user string) (Reason, []string) {
	for _, h := range b.keyHosts {
		if h.users[user] {
			return "", nil
		}
	}
	var missing []string
	for _, h := range b.caHosts {
		if !h.users[user] {
			missing = append(missing, h.name)
		}
	}
	switch {
	case len(b.caHosts) > 0 && len(missing) == 0:
		return "", nil
	case len(missing) < len(b.caHosts):
		return ReasonUserNotOnAll, missing
	}
	return ReasonUserNotAllowed, nil
}

// parseHostKey parses a host key blob and returns the plain key and its
// blob. A plain key keeps its exact blob. For a host certificate it
// returns the key inside it and the blob of that key, and the
// certificate. No field of the certificate is checked here. A
// certificate with more than 256 principals does not parse, like in
// OpenSSH.
func parseHostKey(blob []byte) (ssh.PublicKey, []byte, *ssh.Certificate, bool) {
	key, err := ssh.ParsePublicKey(blob)
	if err != nil {
		return nil, nil, nil, false
	}
	cert, ok := key.(*ssh.Certificate)
	if !ok {
		return key, blob, nil, true
	}
	if len(cert.ValidPrincipals) > maxPrincipals {
		return nil, nil, nil, false
	}
	key = cert.Key
	if _, nested := key.(*ssh.Certificate); nested {
		return nil, nil, nil, false
	}
	return key, key.Marshal(), cert, true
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
