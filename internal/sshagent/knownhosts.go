// Package sshagent serves the SSH agent filter. This file reads the host
// keys of the allowed hosts from a known_hosts file.
package sshagent

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/config"
)

// HostKeys are the usable keys of one allowed host.
type HostKeys struct {
	Host config.SSHHost
	// Keys has no duplicates and is in file order.
	Keys []ssh.PublicKey
}

// KnownHostsName returns the name that ssh writes to known_hosts for h:
// the host for port 22 or no port, else "[host]:port".
func KnownHostsName(h config.SSHHost) string {
	if h.Port == 0 || h.Port == 22 {
		return h.Host
	}
	return "[" + h.Host + "]:" + strconv.Itoa(h.Port)
}

// LoadHostKeys reads the known_hosts file at path once and looks up each
// host. It returns one error per host without a usable key. A missing file
// gives that same error for every host. Any other read error is a single
// error that names the file.
func LoadHostKeys(path string, hosts []config.SSHHost) ([]HostKeys, []error) {
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, []error{fmt.Errorf("known_hosts %s: %w", path, err)}
	}
	kh := parseKnownHosts(b)
	var out []HostKeys
	var errs []error
	for _, h := range hosts {
		keys := kh.lookup(KnownHostsName(h))
		if len(keys) == 0 {
			errs = append(errs, fmt.Errorf("ssh host %s: no usable host key in %s. Connect once on the host to add it", h, path))
			continue
		}
		out = append(out, HostKeys{Host: h, Keys: keys})
	}
	return out, errs
}

// knownHosts holds the lines that can match a host.
type knownHosts struct {
	lines []knownHostsLine
	// revoked holds the blobs of @revoked keys.
	revoked map[string]bool
}

type knownHostsLine struct {
	names []string
	key   ssh.PublicKey
}

// parseKnownHosts keeps the plain lines and the @revoked keys. Comments,
// blank lines, @cert-authority lines and lines that do not parse are
// skipped, like ssh does.
func parseKnownHosts(b []byte) *knownHosts {
	kh := &knownHosts{revoked: map[string]bool{}}
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		marker, names, key, _, _, err := ssh.ParseKnownHosts(line)
		if err != nil {
			continue
		}
		switch marker {
		case "revoked":
			kh.revoked[string(key.Marshal())] = true
		case "":
			kh.lines = append(kh.lines, knownHostsLine{names: names, key: key})
		}
	}
	return kh
}

// lookup returns the keys of the lines that name the given name form,
// without revoked keys and without duplicates.
func (kh *knownHosts) lookup(name string) []ssh.PublicKey {
	var keys []ssh.PublicKey
	seen := map[string]bool{}
	for _, l := range kh.lines {
		blob := string(l.key.Marshal())
		if kh.revoked[blob] || seen[blob] || !matchesAny(l.names, name) {
			continue
		}
		seen[blob] = true
		keys = append(keys, l.key)
	}
	return keys
}

func matchesAny(names []string, name string) bool {
	for _, n := range names {
		if matchName(n, name) {
			return true
		}
	}
	return false
}

// matchName compares one known_hosts name with a name form. A plain name
// is compared without case. A hashed name "|1|salt|hash" matches when
// the hash of the lowercase name form equals it. Names with "*", "?" or
// "!" never match.
func matchName(n, name string) bool {
	if rest, ok := strings.CutPrefix(n, "|1|"); ok {
		salt64, hash64, ok := strings.Cut(rest, "|")
		if !ok {
			return false
		}
		salt, err1 := base64.StdEncoding.DecodeString(salt64)
		hash, err2 := base64.StdEncoding.DecodeString(hash64)
		if err1 != nil || err2 != nil {
			return false
		}
		mac := hmac.New(sha1.New, salt)
		mac.Write([]byte(strings.ToLower(name)))
		return hmac.Equal(mac.Sum(nil), hash)
	}
	if strings.ContainsAny(n, "*?!") {
		return false
	}
	return strings.EqualFold(n, name)
}
