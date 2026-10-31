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
	"strconv"
	"strings"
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
	ReasonBindLimit      Reason = "bind-limit"
	ReasonBindAfterLogin Reason = "bind-after-login"
	ReasonBindConflict   Reason = "bind-conflict"
	ReasonNoBind         Reason = "no-bind"
	ReasonForwardingHop  Reason = "forwarding-hop"
	ReasonNotUserauth    Reason = "not-userauth"
	ReasonSessionMatch   Reason = "session-mismatch"
	ReasonUserNotAllowed Reason = "user-not-allowed"
)

// Decision is the result of Decide. The fields after Action are for the
// log line, see String.
type Decision struct {
	Action Action
	// Reason is empty unless Action is Deny.
	Reason Reason
	// Kind names the message, like "sign" or "add-identity".
	Kind string
	// Host is the allowed name of the bound host key. For a bind it is
	// empty when the key is not allowed. For a sign it is the host of the
	// last bind.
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
	// Via are the forwarding hops before the last bind, for a sign.
	Via []string
}

// Allowlist maps host key blobs to the allowed host. Build it before the
// first Conn and do not change it after.
type Allowlist struct {
	keys map[string]*allowedKey
}

type allowedKey struct {
	// name is the first host name added for the key.
	name  string
	users map[string]bool
}

// NewAllowlist returns an empty Allowlist. It allows nothing.
func NewAllowlist() *Allowlist {
	return &Allowlist{keys: map[string]*allowedKey{}}
}

// Add allows user on host, known by the given host key blobs. Call it in
// config order, the first host added for a key names it in the log. A key
// shared by two hosts counts as one host: a user allowed for one is
// allowed for both.
func (a *Allowlist) Add(user, host string, keys [][]byte) {
	for _, k := range keys {
		ak := a.keys[string(k)]
		if ak == nil {
			ak = &allowedKey{name: host, users: map[string]bool{}}
			a.keys[string(k)] = ak
		}
		ak.users[user] = true
	}
}

// Conn is the state of one client connection. It is not safe for
// concurrent use. The filter handles one request at a time per
// connection anyway.
type Conn struct {
	allow *Allowlist
	binds []bind
}

// bind is an accepted session-bind.
type bind struct {
	// hostKey is the plain key blob, never a certificate.
	hostKey   []byte
	sessionID []byte
	fwd       bool
	// host is the allowed name of hostKey.
	host string
}

// NewConn returns the state for a new client connection.
func NewConn(a *Allowlist) *Conn {
	return &Conn{allow: a}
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
	switch msg[0] {
	case msgRequestIdentities:
		if len(msg) != 1 {
			return Decision{Kind: kind, Reason: ReasonParse}
		}
		return Decision{Kind: kind, Action: Pass}
	case msgSignRequest:
		return c.sign(msg[1:])
	case msgExtension:
		r := newReader(msg[1:])
		name := r.string()
		if !r.ok {
			return Decision{Kind: kind, Reason: ReasonParse}
		}
		if string(name) != extSessionBind {
			return Decision{Kind: kind, Reason: ReasonMessage}
		}
		return c.bind(r)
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
	if len(d.Via) > 0 {
		b.WriteString(" via=" + strings.Join(d.Via, ","))
	}
	if d.Reason != "" {
		b.WriteString(" reason=" + string(d.Reason))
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
