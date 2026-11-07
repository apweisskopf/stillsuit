package rules

import (
	"testing"

	"golang.org/x/crypto/ssh"
)

// list builds an allowlist from hosts and revoked keys.
func list(revoked [][]byte, hosts ...Host) *Allowlist {
	a := NewAllowlist()
	a.Revoke(revoked)
	for _, h := range hosts {
		a.Add(h)
	}
	return a
}

// An added host can be bound and signed for at once, also on a
// connection that was open before the add.
func TestLiveAdd(t *testing.T) {
	h := newHost(t)
	key := signer(t, "ed25519").PublicKey().Marshal()
	l := NewLive(NewAllowlist())
	c := NewLiveConn(l, testNow)
	want(t, "list empty", c.Decide([]byte{msgRequestIdentities}), Deny, ReasonNoHosts)
	want(t, "bind before", c.Decide(bindMsg(t, h, sid(1), false)), Deny, ReasonHostUnknown)

	l.Store(list(nil, Host{User: "deploy", Name: "h.example.com", Keys: [][]byte{h.blob()}}))
	want(t, "list", c.Decide([]byte{msgRequestIdentities}), Pass, "")
	want(t, "bind", c.Decide(bindMsg(t, h, sid(1), false)), PassBind, "")
	want(t, "sign", c.Decide(signMsg(key, userauthData(sid(1), "deploy", ssh.KeyAlgoED25519, key))), Pass, "")
}

// A remove denies the next sign on a connection that is already bound.
// Another user on the same host keeps working.
func TestLiveRemove(t *testing.T) {
	h, other := newHost(t), newHost(t)
	key := signer(t, "ed25519").PublicKey().Marshal()
	sign := func(user string) []byte {
		return signMsg(key, userauthData(sid(1), user, ssh.KeyAlgoED25519, key))
	}
	deploy := Host{User: "deploy", Name: "h.example.com", Keys: [][]byte{h.blob()}}
	git := Host{User: "git", Name: "h.example.com", Keys: [][]byte{h.blob()}}
	elsewhere := Host{User: "deploy", Name: "other.example.com", Keys: [][]byte{other.blob()}}
	l := NewLive(list(nil, deploy, git, elsewhere))
	c := NewLiveConn(l, testNow)
	want(t, "bind", c.Decide(bindMsg(t, h, sid(1), false)), PassBind, "")
	want(t, "deploy before", c.Decide(sign("deploy")), Pass, "")
	want(t, "git before", c.Decide(sign("git")), Pass, "")

	// deploy@h goes, git@h stays.
	l.Store(list(nil, git, elsewhere))
	want(t, "deploy after", c.Decide(sign("deploy")), Deny, ReasonUserNotAllowed)
	want(t, "git after", c.Decide(sign("git")), Pass, "")

	// The whole host goes. The bind belongs to no host now.
	l.Store(list(nil, elsewhere))
	d := c.Decide(sign("git"))
	want(t, "git gone", d, Deny, ReasonHostUnknown)
	if w := "deny sign git@h.example.com key=" + fingerprint(key) + " reason=host-unknown"; d.String() != w {
		t.Errorf("got %q, want %q", d.String(), w)
	}
	// The user on the other host has the same name, it plays no part.
	want(t, "deploy gone", c.Decide(sign("deploy")), Deny, ReasonHostUnknown)

	// Adding the host again makes the bind count again.
	l.Store(list(nil, elsewhere, git))
	want(t, "git back", c.Decide(sign("git")), Pass, "")
}

// A key revoked after the bind denies the sign.
func TestLiveRevokedAfterBind(t *testing.T) {
	h := newHost(t)
	key := signer(t, "ed25519").PublicKey().Marshal()
	host := Host{User: "deploy", Name: "h.example.com", Keys: [][]byte{h.blob()}}
	l := NewLive(list(nil, host))
	c := NewLiveConn(l, testNow)
	want(t, "bind", c.Decide(bindMsg(t, h, sid(1), false)), PassBind, "")
	l.Store(list([][]byte{h.blob()}, host))
	want(t, "sign", c.Decide(signMsg(key, userauthData(sid(1), "deploy", ssh.KeyAlgoED25519, key))), Deny, ReasonHostUnknown)
}

// A forwarding hop that is removed denies the sign at the end of the
// chain. The line names the hop as it was at bind time.
func TestLiveRemoveHop(t *testing.T) {
	a, target := newHost(t), newHost(t)
	key := signer(t, "ed25519").PublicKey().Marshal()
	hop := Host{User: "deploy", Name: "a.example.com", Keys: [][]byte{a.blob()}}
	dst := Host{User: "deploy", Name: "target.example.com", Keys: [][]byte{target.blob()}}
	l := NewLive(list(nil, hop, dst))
	c := NewLiveConn(l, testNow)
	want(t, "fwd", c.Decide(bindMsg(t, a, sid(1), true)), PassBind, "")
	want(t, "login", c.Decide(bindMsg(t, target, sid(2), false)), PassBind, "")
	sign := signMsg(key, userauthData(sid(2), "deploy", ssh.KeyAlgoED25519, key))
	want(t, "before", c.Decide(sign), Pass, "")

	l.Store(list(nil, dst))
	d := c.Decide(sign)
	want(t, "after", d, Deny, ReasonHostUnknown)
	if w := "deny sign deploy@target.example.com key=" + fingerprint(key) + " via=a.example.com reason=host-unknown"; d.String() != w {
		t.Errorf("got %q, want %q", d.String(), w)
	}
}

// The CA host rule uses the current list: a host added with the same CA
// key joins the CA hosts of a bind made before.
func TestLiveCAHosts(t *testing.T) {
	h := readHost(t, "host")
	edCA := caBlob(t, "ca_ed25519")
	build := caHost("deploy", "build.example.com", edCA)
	web := caHost("web", "web.example.com", edCA)
	l := NewLive(list(nil, build))
	c := NewLiveConn(l, testNow)
	want(t, "bind", c.Decide(bindBlob(t, h, readCert(t, "star").Marshal(), sid(1), false)), PassBind, "")
	want(t, "deploy", c.Decide(userSign(sid(1), "deploy")), Pass, "")

	l.Store(list(nil, build, web))
	d := c.Decide(userSign(sid(1), "deploy"))
	want(t, "deploy with web", d, Deny, ReasonUserNotOnAll)
	if len(d.Missing) != 1 || d.Missing[0] != "web.example.com" {
		t.Errorf("missing %v", d.Missing)
	}

	l.Store(list(nil, web))
	want(t, "deploy without build", c.Decide(userSign(sid(1), "deploy")), Deny, ReasonUserNotAllowed)
	d = c.Decide(userSign(sid(1), "web"))
	want(t, "web", d, Pass, "")
	if d.Host != "web.example.com" {
		t.Errorf("host %q", d.Host)
	}

	// A CA key revoked after the bind denies it.
	l.Store(list([][]byte{edCA}, web))
	want(t, "revoked CA", c.Decide(userSign(sid(1), "web")), Deny, ReasonHostUnknown)
}
