// Package rules decides on ssh-agent requests from the container. It has
// no I/O, so it is easy to test.
//
// A Conn holds the state of one client connection: the binds it has
// accepted. Decide takes one agent message without its length prefix and
// says what to do with it. Only list requests, binds and sign requests
// for allowed user@host pairs get through. Everything else is denied.
package rules

import (
	"crypto/sha256"
	"encoding/base64"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// MaxMessage is the largest agent message, the limit of OpenSSH's own
	// agent. A longer one closes the connection.
	MaxMessage = 256 << 10

	// maxSessionID is the longest session id in a bind, as in OpenSSH.
	maxSessionID = 128
	// maxBinds is the number of binds one connection can hold.
	maxBinds = 16

	// extSessionBind is the name of the bind extension.
	extSessionBind = "session-bind@openssh.com"

	// maxLogUser is the length the user name is cut to in the log.
	maxLogUser = 64
)

// Replies the filter sends itself.
const (
	MsgFailure byte = 5
	MsgSuccess byte = 6
)

// Request message types of the agent protocol.
const (
	msgRequestIdentities       = 11
	msgSignRequest             = 13
	msgAddIdentity             = 17
	msgRemoveIdentity          = 18
	msgRemoveAllIdentities     = 19
	msgAddSmartcardKey         = 20
	msgRemoveSmartcardKey      = 21
	msgLock                    = 22
	msgUnlock                  = 23
	msgAddIDConstrained        = 25
	msgAddSmartcardConstrained = 26
	msgExtension               = 27
)

// kinds name the message types in the log.
var kinds = map[byte]string{
	msgRequestIdentities:       "list",
	msgSignRequest:             "sign",
	msgAddIdentity:             "add-identity",
	msgRemoveIdentity:          "remove-identity",
	msgRemoveAllIdentities:     "remove-all",
	msgAddSmartcardKey:         "add-smartcard",
	msgRemoveSmartcardKey:      "remove-smartcard",
	msgLock:                    "lock",
	msgUnlock:                  "unlock",
	msgAddIDConstrained:        "add-constrained",
	msgAddSmartcardConstrained: "add-smartcard-constrained",
	msgExtension:               "extension",
}

// Action says what the caller does with a message.
type Action int

const (
	// Deny replies MsgFailure. The message does not reach the host agent.
	// It is the zero value, so a forgotten case denies.
	Deny Action = iota
	// Pass sends the message to the host agent and its reply back to the
	// client unchanged.
	Pass
	// PassBind sends the bind to the host agent and replies MsgSuccess,
	// whatever the host agent answers. A failure from the host agent gets
	// an agent-bind-fail line.
	PassBind
	// Success replies MsgSuccess. The message does not reach the host
	// agent.
	Success
)

// Reason says why a message was denied.
type Reason string

const (
	ReasonMessage        Reason = "message"
	ReasonTooLong        Reason = "too-long"
	ReasonParse          Reason = "parse"
	ReasonBindSignature  Reason = "bind-signature"
	ReasonHostUnknown    Reason = "host-unknown"
	ReasonCertRevoked    Reason = "cert-revoked"
	ReasonCertInvalid    Reason = "cert-invalid"
	ReasonBindLimit      Reason = "bind-limit"
	ReasonBindAfterLogin Reason = "bind-after-login"
	ReasonBindConflict   Reason = "bind-conflict"
	ReasonNoBind         Reason = "no-bind"
	ReasonForwardingHop  Reason = "forwarding-hop"
	ReasonNotUserauth    Reason = "not-userauth"
	ReasonSessionMatch   Reason = "session-mismatch"
	ReasonUserNotAllowed Reason = "user-not-allowed"
	ReasonUserNotOnAll   Reason = "user-not-on-all-hosts"
	ReasonNoHosts        Reason = "no-hosts"
)

// Decision is the result of Decide. The fields after Action are for the
// log line, see String.
type Decision struct {
	Action Action
	// Reason is empty unless Action is Deny.
	Reason Reason
	// Kind names the message, like "sign" or "add-identity".
	Kind string
	// Host is the first allowed host, in list order, that the bound
	// host key belongs to. For a bind it is empty when the key is not
	// allowed. For a sign it is the host of the last bind in the current
	// list, or the host it had at bind time when it belongs to no
	// allowed host now.
	Host string
	// User is the user in the sign data. HasUser is false when the data
	// was not read that far.
	User    string
	HasUser bool
	// Fwd is the forwarding flag of a bind.
	Fwd bool
	// Key is the SHA256 fingerprint of the host key of a bind or of the
	// key of a sign request. Empty when the message did not get that far.
	Key string
	// CA is the SHA256 fingerprint of the CA key of a bind accepted
	// through that CA.
	CA string
	// Via are the forwarding hops before the last bind, for a sign.
	Via []string
	// Check is the first failed host certificate check, for
	// ReasonCertInvalid.
	Check Check
	// Missing are the CA hosts where the user is not allowed, in list
	// order, for ReasonUserNotOnAll.
	Missing []string
}

// Allowlist holds the allowed hosts in list order, with their keys,
// CA keys and users, and the revoked keys. It is one snapshot of the
// list. Build it with Add and Revoke before the first Conn or before
// Live.Store, and do not change it after.
type Allowlist struct {
	hosts   []*allowedHost
	revoked map[string]bool
}

// allowedHost is one allowed name form with all users allowed on it.
type allowedHost struct {
	// name is the name form as first added. It names the host in the
	// log.
	name string
	// host is the host name in lowercase, for principals.
	host  string
	users map[string]bool
	keys  map[string]bool
	cas   map[string]bool
}

// Host is an allowed user@host pair for Add.
type Host struct {
	User string
	// Name is the name form, "host" or "[host]:port".
	Name string
	// Host is the host name without port. Host certificate principals
	// are matched against it.
	Host string
	// Keys are the host key blobs. CAKeys are the blobs of the CA keys
	// from @cert-authority lines, as Marshal returns them.
	Keys   [][]byte
	CAKeys [][]byte
}

// NewAllowlist returns an empty Allowlist. It allows nothing.
func NewAllowlist() *Allowlist {
	return &Allowlist{revoked: map[string]bool{}}
}

// Live holds the current Allowlist of a session. Store swaps it at once
// for every Conn made with NewLiveConn. Each Decide reads the current
// snapshot once and decides on it alone.
type Live struct {
	p atomic.Pointer[Allowlist]
}

// NewLive returns a Live that holds a.
func NewLive(a *Allowlist) *Live {
	l := &Live{}
	l.p.Store(a)
	return l
}

// Load returns the current snapshot.
func (l *Live) Load() *Allowlist { return l.p.Load() }

// Store makes a the current snapshot. a must not change after.
func (l *Live) Store(a *Allowlist) { l.p.Store(a) }

// Add allows h.User on h.Name. Call it in list order, the log names a
// bind by the first host added that it belongs to. Entries with the same
// name form, compared without case, are one host. Two hosts with the same
// host key also count as one host: a user allowed for one is allowed for
// both.
func (a *Allowlist) Add(h Host) {
	var ah *allowedHost
	for _, x := range a.hosts {
		if LowerASCII(x.name) == LowerASCII(h.Name) {
			ah = x
			break
		}
	}
	if ah == nil {
		ah = &allowedHost{
			name:  h.Name,
			host:  LowerASCII(h.Host),
			users: map[string]bool{},
			keys:  map[string]bool{},
			cas:   map[string]bool{},
		}
		a.hosts = append(a.hosts, ah)
	}
	ah.users[h.User] = true
	for _, k := range h.Keys {
		ah.keys[string(k)] = true
	}
	for _, k := range h.CAKeys {
		ah.cas[string(k)] = true
	}
}

// Revoke adds keys from @revoked lines, as Marshal returns them. A
// revoked key is neither a host key nor a CA key of any host. A host
// certificate whose plain key or CA key is revoked is denied.
func (a *Allowlist) Revoke(keys [][]byte) {
	for _, k := range keys {
		a.revoked[string(k)] = true
	}
}

// keyHosts returns the hosts that have the plain host key blob, in
// list order.
func (a *Allowlist) keyHosts(blob []byte) []*allowedHost {
	if a.revoked[string(blob)] {
		return nil
	}
	var hs []*allowedHost
	for _, h := range a.hosts {
		if h.keys[string(blob)] {
			hs = append(hs, h)
		}
	}
	return hs
}

// firstName returns the name of the first host in list order that is
// in one of the lists.
func (a *Allowlist) firstName(lists ...[]*allowedHost) string {
	for _, h := range a.hosts {
		for _, l := range lists {
			if slices.Contains(l, h) {
				return h.name
			}
		}
	}
	return ""
}

// Conn is the state of one client connection. It is not safe for
// concurrent use. The filter handles one request at a time per
// connection anyway.
type Conn struct {
	// current returns the allowlist as it is now.
	current func() *Allowlist
	now     func() time.Time
	binds   []bind
}

// bind is an accepted session-bind. It keeps what the host key proved,
// not the hosts it belonged to. The hosts come from the current
// allowlist at each sign request, see hostsOf.
type bind struct {
	// hostKey is the plain key blob, never a certificate.
	hostKey   []byte
	sessionID []byte
	fwd       bool
	// host names the bind in the log, see Decision.Host. It is the
	// first host at bind time.
	host string
	// ca is the fingerprint of the CA key when the bind was accepted
	// through a CA.
	ca string
	// For a host certificate: caKey is the blob of its CA key and cert
	// the result of its checks at bind time. Both are nil for a plain
	// key.
	caKey []byte
	cert  *certCheck
}

// NewConn returns the state for a new client connection on a fixed
// allowlist. now is the host clock, read when a bind with a host
// certificate arrives.
func NewConn(a *Allowlist, now func() time.Time) *Conn {
	return &Conn{current: func() *Allowlist { return a }, now: now}
}

// NewLiveConn returns the state for a new client connection on the
// current allowlist of l. Every request is decided on the snapshot that
// is current when it arrives, also for binds accepted before.
func NewLiveConn(l *Live, now func() time.Time) *Conn {
	return &Conn{current: l.Load, now: now}
}

// Decide decides on one agent message: the type byte and the payload,
// without the length prefix. An accepted bind changes the state of c.
func (c *Conn) Decide(msg []byte) Decision {
	if len(msg) == 0 {
		return Decision{Kind: "empty", Reason: ReasonParse}
	}
	kind, ok := kinds[msg[0]]
	if !ok {
		kind = "type-" + strconv.Itoa(int(msg[0]))
	}
	// One snapshot for the whole request.
	a := c.current()
	switch msg[0] {
	case msgRequestIdentities:
		if len(msg) != 1 {
			return Decision{Kind: kind, Reason: ReasonParse}
		}
		// With no allowed host the container learns no key.
		if len(a.hosts) == 0 {
			return Decision{Kind: kind, Reason: ReasonNoHosts}
		}
		return Decision{Kind: kind, Action: Pass}
	case msgSignRequest:
		return c.sign(a, msg[1:])
	case msgExtension:
		r := newReader(msg[1:])
		name := r.string()
		if !r.ok {
			return Decision{Kind: kind, Reason: ReasonParse}
		}
		if string(name) != extSessionBind {
			return Decision{Kind: kind, Reason: ReasonMessage}
		}
		return c.bind(a, r)
	}
	return Decision{Kind: kind, Reason: ReasonMessage}
}

// String formats d for the session log, without the "sshagent: " prefix.
// The user is quoted when needed, see quoteUser. Keys show as
// fingerprints. Nothing secret is in d.
func (d Decision) String() string {
	var b strings.Builder
	if d.Action == Deny {
		b.WriteString("deny ")
	} else {
		b.WriteString("allow ")
	}
	b.WriteString(d.Kind)
	switch {
	case d.Kind == "bind" && d.Host != "":
		b.WriteString(" " + d.Host + " fwd=" + yesNo(d.Fwd))
	case d.Kind == "sign" && d.HasUser:
		b.WriteString(" " + quoteUser(d.User) + "@" + d.Host)
	case d.Kind == "sign" && d.Host != "":
		b.WriteString(" " + d.Host)
	}
	if d.Key != "" {
		b.WriteString(" key=" + d.Key)
	}
	if d.CA != "" {
		b.WriteString(" ca=" + d.CA)
	}
	if len(d.Via) > 0 {
		b.WriteString(" via=" + strings.Join(d.Via, ","))
	}
	if d.Reason != "" {
		b.WriteString(" reason=" + string(d.Reason))
	}
	if d.Check != "" {
		b.WriteString(" check=" + string(d.Check))
	}
	if len(d.Missing) > 0 {
		b.WriteString(" missing=" + strings.Join(d.Missing, ","))
	}
	return b.String()
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// fingerprint returns the SHA256 fingerprint of a key blob, the way
// ssh-keygen -l shows it.
func fingerprint(blob []byte) string {
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// quoteUser makes a user name from the container safe for the log. The
// name is cut to 64 bytes first. A name with only letters, digits, ".",
// "_" and "-" stays as it is. Any other name is put in double quotes,
// with '"', '\', spaces and bytes outside printable ASCII as \xNN. A cut
// name gets "..." right after it, after the closing quote.
func quoteUser(u string) string {
	cut := len(u) > maxLogUser
	if cut {
		u = u[:maxLogUser]
	}
	plain := u != ""
	for i := 0; i < len(u); i++ {
		ch := u[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '.' || ch == '_' || ch == '-') {
			plain = false
			break
		}
	}
	s := u
	if !plain {
		var b strings.Builder
		b.WriteByte('"')
		for i := 0; i < len(u); i++ {
			ch := u[i]
			if ch == '"' || ch == '\\' || ch <= ' ' || ch > '~' {
				b.WriteString(`\x`)
				b.WriteString(strconv.FormatUint(uint64(ch)>>4, 16))
				b.WriteString(strconv.FormatUint(uint64(ch)&0xf, 16))
				continue
			}
			b.WriteByte(ch)
		}
		b.WriteByte('"')
		s = b.String()
	}
	if cut {
		s += "..."
	}
	return s
}
