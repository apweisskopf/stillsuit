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

// bind checks a session-bind on the allowlist a. r is past the extension
// name. The checks run in the order of the spec, the first that fails
// denies.
func (c *Conn) bind(a *Allowlist, r *reader) Decision {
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
	// or for a certificate also through a CA key. A certificate is
	// checked once, here, with the clock at bind time.
	nb := bind{hostKey: bytes.Clone(hostKey)}
	if cert != nil {
		cc := checkCert(cert, certBlob, c.now())
		nb.cert = &cc
		nb.caKey = cert.SignatureKey.Marshal()
	}
	keyHosts, caHosts, revoked, check := a.hostsOf(&nb)
	if revoked {
		d.Reason = ReasonCertRevoked
		return d
	}
	if len(keyHosts) == 0 && len(caHosts) == 0 {
		// cert-invalid when an allowed host has the CA key. The check is
		// the first failed check for the first such host.
		d.Reason, d.Check = ReasonHostUnknown, ""
		if check != "" {
			d.Reason, d.Check = ReasonCertInvalid, check
		}
		return d
	}
	nb.host = a.firstName(keyHosts, caHosts)
	if len(caHosts) > 0 {
		nb.ca = fingerprint(nb.caKey)
	}
	d.Host = nb.host

	// 4. No earlier bind is for login, also not an equal one.
	for _, b := range c.binds {
		if !b.fwd {
			d.Reason = ReasonBindAfterLogin
			return d
		}
	}

	// 5. An equal bind changes nothing and is not passed on. The earlier
	// bind stays as it is, so the line shows its hosts.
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

	nb.sessionID = bytes.Clone(sessionID)
	nb.fwd = fwd
	c.binds = append(c.binds, nb)
	d.CA = nb.ca
	d.Action = PassBind
	return d
}

// hostsOf returns the allowed hosts of a that b belongs to: the key
// hosts, which have the plain host key, and for a host certificate the
// CA hosts, which have its CA key and that the certificate is valid for.
// Both are in list order. A host can be in both. revoked is true for a
// certificate whose plain key or CA key is revoked in a. It then belongs
// to no host. first is the first failed certificate check for the first
// host in list order that has the CA key, when there is no CA host.
func (a *Allowlist) hostsOf(b *bind) (keyHosts, caHosts []*allowedHost, revoked bool, first Check) {
	if b.cert != nil && (a.revoked[string(b.hostKey)] || a.revoked[string(b.caKey)]) {
		return nil, nil, true, ""
	}
	keyHosts = a.keyHosts(b.hostKey)
	if b.cert == nil {
		return keyHosts, nil, false, ""
	}
	for _, h := range a.hosts {
		if !h.cas[string(b.caKey)] {
			continue
		}
		check := b.cert.forHost(h.host)
		if check == "" {
			caHosts = append(caHosts, h)
		} else if first == "" {
			first = check
		}
	}
	if len(caHosts) > 0 {
		first = ""
	}
	return keyHosts, caHosts, false, first
}

// sign checks a sign request on the allowlist a. b is the payload after
// the type byte. The hosts of every bind come from a, so a bind accepted
// before a change counts only for hosts that are allowed now.
func (c *Conn) sign(a *Allowlist, b []byte) Decision {
	d := Decision{Kind: "sign"}
	// The host is known from the binds, so a sign line names it when
	// there is a bind. gone is set when a bind of the chain belongs to no
	// allowed host now.
	var last bind
	var keyHosts, caHosts []*allowedHost
	gone := false
	for i := range c.binds {
		kh, ch, _, _ := a.hostsOf(&c.binds[i])
		name := a.firstName(kh, ch)
		if name == "" {
			gone = true
			name = c.binds[i].host
		}
		if i < len(c.binds)-1 {
			d.Via = append(d.Via, name)
			continue
		}
		last, keyHosts, caHosts = c.binds[i], kh, ch
		d.Host = name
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
	// Every hop and the last bind must belong to an allowed host now.
	if gone {
		d.Reason = ReasonHostUnknown
		return d
	}
	if r, missing := userCheck(keyHosts, caHosts, u.user); r != "" {
		d.Reason, d.Missing = r, missing
		return d
	}
	d.Action = Pass
	return d
}

// userCheck says whether user may log in on a bind with these key hosts
// and CA hosts. The user must be allowed on one key host, or on every CA
// host. When the user is allowed on some CA hosts but not on all, it
// returns ReasonUserNotOnAll and the CA hosts where the user is missing.
func userCheck(keyHosts, caHosts []*allowedHost, user string) (Reason, []string) {
	for _, h := range keyHosts {
		if h.users[user] {
			return "", nil
		}
	}
	var missing []string
	for _, h := range caHosts {
		if !h.users[user] {
			missing = append(missing, h.name)
		}
	}
	switch {
	case len(caHosts) > 0 && len(missing) == 0:
		return "", nil
	case len(missing) < len(caHosts):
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
