//go:build integration

package app

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"stillsuit/internal/config"
	"stillsuit/internal/container"
	"stillsuit/internal/ghproxy/fakegithub"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/session"
	"stillsuit/internal/sshagent"
)

// sshdContainerfile is a test sshd. The users alice and bob have no
// password and log in with a key only.
const sshdContainerfile = `FROM docker.io/library/debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends openssh-server \
    && rm -rf /var/lib/apt/lists/* \
    && useradd -m -p '*' -s /bin/sh alice \
    && useradd -m -p '*' -s /bin/sh bob
`

// sshdScript writes the host key, the optional host certificate, the
// authorized keys and the known hosts for logins from this host, then
// runs sshd.
const sshdScript = `set -e
printf '%s\n' "$HOST_KEY" > /etc/ssh/test_host_key
chmod 600 /etc/ssh/test_host_key
cert_opt=
if [ -n "$HOST_CERT" ]; then
  printf '%s\n' "$HOST_CERT" > /etc/ssh/test_host_key-cert.pub
  cert_opt=-oHostCertificate=/etc/ssh/test_host_key-cert.pub
fi
for u in alice bob; do
  mkdir -p /home/$u/.ssh
  printf '%s\n' "$AUTH_KEYS" > /home/$u/.ssh/authorized_keys
  chown -R $u:$u /home/$u/.ssh
  chmod 700 /home/$u/.ssh
  chmod 600 /home/$u/.ssh/authorized_keys
done
printf '%s\n' "$KNOWN_HOSTS" > /etc/ssh/ssh_known_hosts
mkdir -p /run/sshd
exec /usr/sbin/sshd -D -e -o HostKey=/etc/ssh/test_host_key -o UsePAM=no \
  -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no -o AllowAgentForwarding=yes $cert_opt
`

// signScript makes a host certificate for HOST_PUB with the CA key
// CA_KEY, valid for the principal PRINCIPAL in the window VALIDITY, and
// prints it.
const signScript = `set -e
umask 077
printf '%s\n' "$CA_KEY" > /tmp/ca
printf '%s\n' "$HOST_PUB" > /tmp/host.pub
ssh-keygen -q -s /tmp/ca -I test -h -n "$PRINCIPAL" -V "$VALIDITY" /tmp/host.pub
cat /tmp/host-cert.pub
`

// sshd is a running test sshd.
type sshd struct {
	alias string
	priv  ed25519.PrivateKey
	key   ssh.Signer
	// cert is the host certificate in authorized_keys form, or empty.
	cert string
	// port is the published port on the host 127.0.0.1.
	port int
}

// testSSHSession runs sessions with SSH hosts against local sshd
// containers. No real host is contacted. The keys of the users are in a
// fake host agent on a unix socket. Three sshds share a podman network:
// hop and target are allowed, other is not. The session container reaches
// hop and other through ports published on the host loopback. target is
// reached only from hop, by its network alias.
//
// Three more sshds offer a host certificate made by ssh-keygen -s. The
// host known_hosts has only an @cert-authority line for them. The
// certificate of certok is valid, the one of certold has expired and the
// one of certrev is in an @revoked line.
func testSSHSession(t *testing.T, h *sessionHarness) {
	suffix := randHex(t)
	tag := "localhost/stillsuit-test-sshd:" + suffix
	buildSSHD(t, tag)
	network := "stillsuit-test-ssh-" + suffix
	podmanOK(t, "network", "create", network)
	t.Cleanup(func() { exec.Command("podman", "network", "rm", "-f", network).Run() })

	// The fake host agent holds the user key.
	_, userPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyring := agent.NewKeyring()
	if err := keyring.Add(agent.AddedKey{PrivateKey: userPriv, Comment: "test user key"}); err != nil {
		t.Fatal(err)
	}
	userSigner, err := ssh.NewSignerFromKey(userPriv)
	if err != nil {
		t.Fatal(err)
	}
	socket := serveAgent(t, keyring)

	hop, target, other := newSSHD(t, "hop"), newSSHD(t, "target"), newSSHD(t, "other")
	certOK, certOld, certRev := newSSHD(t, "certok"), newSSHD(t, "certold"), newSSHD(t, "certrev")
	_, caPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := ssh.NewSignerFromKey(caPriv)
	if err != nil {
		t.Fatal(err)
	}
	certOK.cert = signHostCert(t, tag, caPriv, certOK, "-1h:+1d")
	certOld.cert = signHostCert(t, tag, caPriv, certOld, "20200101:20200102")
	certRev.cert = signHostCert(t, tag, caPriv, certRev, "-1h:+1d")
	// hop knows target and other, so its ssh gets as far as the bind.
	var hopKnown strings.Builder
	for _, s := range []*sshd{target, other} {
		hopKnown.WriteString(s.alias + " " + string(ssh.MarshalAuthorizedKey(s.key.PublicKey())))
	}
	authKeys := string(ssh.MarshalAuthorizedKey(userSigner.PublicKey()))
	for _, s := range []*sshd{hop, target, other, certOK, certOld, certRev} {
		startSSHD(t, tag, network, s, authKeys, hopKnown.String())
	}

	// The allowlist. The host keys go through the real known_hosts lookup.
	hopHost := config.SSHHost{User: "alice", Host: "host.containers.internal", Port: hop.port}
	targetHost := config.SSHHost{User: "alice", Host: target.alias}
	hosts := []config.SSHHost{hopHost, targetHost}
	var certNames []string
	for _, s := range []*sshd{certOK, certOld, certRev} {
		ch := config.SSHHost{User: "alice", Host: "host.containers.internal", Port: s.port}
		hosts = append(hosts, ch)
		certNames = append(certNames, sshagent.KnownHostsName(ch))
	}
	// The plain keys are in a user file, the CA key and the revoked
	// certificate in a global file. A fake ssh -G names both, so neither
	// the real ssh config nor the real known_hosts files are read.
	khHome, khGlobal := t.TempDir(), t.TempDir()
	userFile := filepath.Join(khHome, ".ssh", "known_hosts")
	globalFile := filepath.Join(khGlobal, "ssh_known_hosts")
	if err := os.MkdirAll(filepath.Dir(userFile), 0o700); err != nil {
		t.Fatal(err)
	}
	userKH := sshagent.KnownHostsName(hopHost) + " " + string(ssh.MarshalAuthorizedKey(hop.key.PublicKey())) +
		target.alias + " " + string(ssh.MarshalAuthorizedKey(target.key.PublicKey()))
	globalKH := "@cert-authority " + strings.Join(certNames, ",") + " " + string(ssh.MarshalAuthorizedKey(ca.PublicKey())) +
		"@revoked * " + certRev.cert + "\n"
	if err := os.WriteFile(userFile, []byte(userKH), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(globalFile, []byte(globalKH), 0o600); err != nil {
		t.Fatal(err)
	}
	// The filter opens the published ports. The deny of other comes from
	// the agent filter.
	for _, s := range []*sshd{hop, other, certOK, certOld, certRev} {
		h.egress = append(h.egress, egressList(t, "localhost:"+strconv.Itoa(s.port))...)
	}
	// The SSH part of the real preflight: the real known_hosts resolver
	// and loader, and the real check of the fake host agent. The other
	// host checks pass.
	e := env{
		lookPath: func(n string) (string, error) { return "/fake/bin/" + n, nil },
		run:      func(context.Context, string, ...string) (string, error) { return "true 5.7.0", nil },
		stat:     func(string) (os.FileInfo, error) { return nil, nil },
		getenv: func(k string) string {
			if k == "SSH_AUTH_SOCK" {
				return socket
			}
			return ""
		},
		checkAgent: sshagent.CheckHostAgent,
		sshG: func(_ context.Context, dir string, args ...string) (string, string, error) {
			if dir != khHome || len(args) != 7 || args[0] != "-G" {
				return "", "unexpected call", fmt.Errorf("ssh -G in %s with %q", dir, args)
			}
			return "userknownhostsfile " + userFile + "\nglobalknownhostsfile " + globalFile + "\n", "", nil
		},
		loadHostKeys: sshagent.LoadKnownHosts,
	}
	setup, _, err := preflight(t.Context(), e, Options{Egress: h.egress, Home: khHome, SSHHosts: hosts}, nil, []string{t.TempDir()})
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if len(setup.hostKeys) != len(hosts) || len(setup.revoked) != 1 {
		t.Fatalf("got %d hosts and %d revoked keys", len(setup.hostKeys), len(setup.revoked))
	}
	h.sshHosts = hosts
	h.ssh = setup
	defer func() { h.sshHosts, h.ssh, h.egress = nil, sshSetup{}, nil }()

	t.Run("logins", func(t *testing.T) {
		fake := fakegithub.New(t)
		hp := strconv.Itoa(hop.port)
		op := strconv.Itoa(other.port)
		sshCmd := "ssh -o BatchMode=yes -o ConnectTimeout=10"
		// noKnown skips the known_hosts check in the container, so the
		// login reaches the filter.
		noKnown := " -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"
		script := `
echo "== dir"
ls -A ` + sshagent.ContainerDir + ` | tr '\n' ' '; echo
cmp ` + sshagent.ContainerConfig + ` ` + sshagent.ContainerDir + `/config && echo config_same
[ -e "$HOME/.ssh" ] && echo home_ssh_exists
echo "sock=$SSH_AUTH_SOCK"
ssh-add -l
echo "== allowed"
` + sshCmd + ` -p ` + hp + ` alice@host.containers.internal 'echo HOP_OK'
echo "allowed=$?"
echo "== other user"
` + sshCmd + ` -p ` + hp + ` bob@host.containers.internal 'echo BOB_OK' 2>&1
echo "bob=$?"
echo "== unknown host"
` + sshCmd + ` -p ` + op + ` alice@host.containers.internal 'echo OTHER_OK' 2>&1
echo "other_plain=$?"
` + sshCmd + noKnown + ` -p ` + op + ` alice@host.containers.internal 'echo OTHER_OK' 2>&1
echo "other_override=$?"
echo "== forwarding"
` + sshCmd + ` -A -p ` + hp + ` alice@host.containers.internal '
  ssh -o BatchMode=yes -o ConnectTimeout=5 alice@target "echo TARGET_OK"; echo "fwd_target=$?"
  ssh -o BatchMode=yes -o ConnectTimeout=5 alice@other "echo FWD_OTHER_OK" 2>&1; echo "fwd_other=$?"'
echo "== certificates"
` + sshCmd + ` -p ` + strconv.Itoa(certOK.port) + ` alice@host.containers.internal 'echo CERT_OK'
echo "cert_ok=$?"
` + sshCmd + ` -p ` + strconv.Itoa(certOld.port) + ` alice@host.containers.internal 'echo CERT_OLD_OK' 2>&1
echo "cert_old=$?"
` + sshCmd + noKnown + ` -p ` + strconv.Itoa(certOld.port) + ` alice@host.containers.internal 'echo CERT_OLD_OK' 2>&1
echo "cert_old_override=$?"
` + sshCmd + ` -p ` + strconv.Itoa(certRev.port) + ` alice@host.containers.internal 'echo CERT_REV_OK' 2>&1
echo "cert_rev=$?"
` + sshCmd + noKnown + ` -p ` + strconv.Itoa(certRev.port) + ` alice@host.containers.internal 'echo CERT_REV_OK' 2>&1
echo "cert_rev_override=$?"
echo "== add"
ssh-keygen -q -t ed25519 -N "" -f "$HOME/newkey" && ssh-add "$HOME/newkey"
echo "add=$?"
`
		out, logData, _ := h.run(t, fake, rules.Config{}, script)

		for _, want := range []string{
			"== dir\nconfig known_hosts \nconfig_same\n", "sock=" + container.SSHAuthSock, ssh.FingerprintSHA256(userSigner.PublicKey()),
			"HOP_OK", "allowed=0", "TARGET_OK", "fwd_target=0", "CERT_OK", "cert_ok=0",
			// ssh in the container checks the certificates too.
			"Certificate invalid: expired", "REVOKED HOST KEY",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q", want)
			}
		}
		for _, bad := range []string{
			"BOB_OK", "bob=0", "OTHER_OK", "other_plain=0", "other_override=0",
			"FWD_OTHER_OK", "fwd_other=0", "add=0", "home_ssh_exists",
			"CERT_OLD_OK", "cert_old=0", "cert_old_override=0", "CERT_REV_OK", "cert_rev=0", "cert_rev_override=0",
		} {
			if strings.Contains(out, bad) {
				t.Errorf("output has %q", bad)
			}
		}
		// The messages show that the guard or the filter stopped the
		// logins, not some other failure. The denied logins are bob, the
		// overridden host key check and the hop to other.
		if !strings.Contains(out, "Host key verification failed") {
			t.Error("output lacks the known_hosts guard message")
		}
		if !strings.Contains(out, "agent refused operation") {
			t.Error("output lacks the agent refusal message")
		}
		hopName := sshagent.KnownHostsName(hopHost)
		certOKName := certNames[0]
		hostFP := func(s *sshd) string { return ssh.FingerprintSHA256(s.key.PublicKey()) }
		for _, want := range []string{
			"sshagent: host " + hopName + " keys=1 cas=0",
			"sshagent: host target keys=1 cas=0",
			"sshagent: host " + certOKName + " keys=0 cas=1",
			"sshagent: allow bind " + certOKName + " fwd=no key=" + hostFP(certOK) + " ca=" + ssh.FingerprintSHA256(ca.PublicKey()),
			"sshagent: allow sign alice@" + certOKName,
			"sshagent: deny bind key=" + hostFP(certOld) + " reason=cert-invalid check=expired",
			"sshagent: deny bind key=" + hostFP(certRev) + " reason=cert-revoked",
			"sshagent: allow sign alice@" + hopName,
			"sshagent: deny sign bob@" + hopName,
			"reason=user-not-allowed",
			"reason=host-unknown",
			"sshagent: allow sign alice@target",
			"via=" + hopName,
			"reason=forwarding-hop",
			"sshagent: deny add-identity reason=message",
		} {
			if !strings.Contains(logData, want) {
				t.Errorf("log lacks %q", want)
			}
		}
		if keys, err := keyring.List(); err != nil || len(keys) != 1 {
			t.Errorf("host agent keys: %d, %v", len(keys), err)
		}
	})

	t.Run("relay fails", func(t *testing.T) {
		fake := fakegithub.New(t)
		// The relay exits at once without a usable filter address, so its
		// socket never shows up.
		h.editSpec = func(s *container.Spec) {
			s.Contribution.Env[session.EnvSSHAgent] = "no-port"
		}
		h.wantCode = container.ExitSSHRelay
		defer func() { h.editSpec, h.wantCode = nil, 0 }()
		out, _, _ := h.run(t, fake, rules.Config{}, `echo claude_ran`)
		if strings.Contains(out, "claude_ran") {
			t.Error("the command ran without a relay")
		}
		if !strings.Contains(out+h.stderr, "SSH relay did not start") {
			t.Errorf("no relay message\nstdout:\n%s\nstderr:\n%s", tail(out), tail(h.stderr))
		}
		if h.runErr == nil || !strings.Contains(h.runErr.Error(), "SSH relay in the container did not start") {
			t.Errorf("err = %v", h.runErr)
		}
	})
}

// signHostCert makes a host certificate for s with ssh-keygen -s in the
// sshd image, valid for host.containers.internal in the window validity.
// It returns the certificate in authorized_keys form.
func signHostCert(t *testing.T, tag string, caPriv ed25519.PrivateKey, s *sshd, validity string) string {
	t.Helper()
	block, err := ssh.MarshalPrivateKey(caPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("podman", "run", "--rm",
		"-e", "CA_KEY="+string(pem.EncodeToMemory(block)),
		"-e", "HOST_PUB="+string(ssh.MarshalAuthorizedKey(s.key.PublicKey())),
		"-e", "PRINCIPAL=host.containers.internal",
		"-e", "VALIDITY="+validity,
		tag, "sh", "-c", signScript)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ssh-keygen -s for %s: %v", s.alias, err)
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey(out)
	if err != nil {
		t.Fatalf("certificate for %s: %v\n%s", s.alias, err, out)
	}
	if _, ok := k.(*ssh.Certificate); !ok {
		t.Fatalf("certificate for %s: not a certificate", s.alias)
	}
	return strings.TrimSpace(string(out))
}

func randHex(t *testing.T) string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func podmanOK(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("podman", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("podman %s: %v\n%s", strings.Join(args, " "), err, tail(string(out)))
	}
	return strings.TrimSpace(string(out))
}

func buildSSHD(t *testing.T, tag string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Containerfile"), []byte(sshdContainerfile), 0o600); err != nil {
		t.Fatal(err)
	}
	podmanOK(t, "build", "-t", tag, dir)
	t.Cleanup(func() { exec.Command("podman", "rmi", "-f", tag).Run() })
}

func newSSHD(t *testing.T, alias string) *sshd {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return &sshd{alias: alias, priv: priv, key: signer}
}

// startSSHD runs s on the network with its port 22 published on the host
// 127.0.0.1 and waits for its banner.
func startSSHD(t *testing.T, tag, network string, s *sshd, authKeys, knownHosts string) {
	t.Helper()
	block, err := ssh.MarshalPrivateKey(s.priv, "")
	if err != nil {
		t.Fatal(err)
	}
	name := "stillsuit-test-sshd-" + s.alias + "-" + randHex(t)
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "--ignore", name).Run() })
	podmanOK(t, "run", "-d", "--name", name, "--network", network, "--network-alias", s.alias,
		"-p", "127.0.0.1::22",
		"-e", "HOST_KEY="+string(pem.EncodeToMemory(block)),
		"-e", "AUTH_KEYS="+authKeys,
		"-e", "HOST_CERT="+s.cert,
		"-e", "KNOWN_HOSTS="+knownHosts,
		tag, "sh", "-c", sshdScript)
	// "127.0.0.1:43211"
	addr := podmanOK(t, "port", name, "22/tcp")
	_, port, err := net.SplitHostPort(strings.Fields(addr)[0])
	if err != nil {
		t.Fatalf("podman port %q: %v", addr, err)
	}
	if s.port, err = strconv.Atoi(port); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if bannerOK(s.port) {
			return
		}
		if time.Now().After(deadline) {
			logs, _ := exec.Command("podman", "logs", name).CombinedOutput()
			t.Fatalf("sshd %s did not start:\n%s", s.alias, tail(string(logs)))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func bannerOK(port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, err := bufio.NewReader(c).ReadString('\n')
	return err == nil && strings.HasPrefix(line, "SSH-2.0-")
}

// serveAgent serves the keyring on a unix socket, as a host ssh-agent
// does, and returns the socket path. The path is short, to stay under the
// unix socket path limit on macOS.
func serveAgent(t *testing.T, keyring agent.Agent) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "stillsuit-agent-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "agent.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				agent.ServeAgent(keyring, c)
			}()
		}
	}()
	return path
}
