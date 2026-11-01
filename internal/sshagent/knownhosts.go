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
	// CAKeys are the keys of the @cert-authority lines that name the host.
	// Revoked keys are left out. No duplicates, in file order.
	CAKeys []ssh.PublicKey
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
// host. It also returns the keys of all @revoked lines, with the plain key
// for a certificate, without duplicates and in file order. It returns one
// error per host without a usable key or CA key. A missing file gives that
// same error for every host. Any other read error is a single error that
// names the file.
func LoadHostKeys(path string, hosts []config.SSHHost) ([]HostKeys, []ssh.PublicKey, []error) {
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, []error{fmt.Errorf("known_hosts %s: %w", path, err)}
	}
	kh := parseKnownHosts(b)
	var out []HostKeys
	var errs []error
	for _, h := range hosts {
		name := KnownHostsName(h)
		keys, cas := kh.lookup(name, false), kh.lookup(name, true)
		if len(keys) == 0 && len(cas) == 0 {
			errs = append(errs, fmt.Errorf("ssh host %s: no usable host key or CA key in %s. Connect once on the host to add it", h, path))
			continue
		}
		out = append(out, HostKeys{Host: h, Keys: keys, CAKeys: cas})
	}
	return out, kh.revokedKeys, errs
}

// knownHosts holds the lines that can match a host.
type knownHosts struct {
	lines []knownHostsLine
	// revoked holds the blobs of @revoked keys.
	revoked map[string]bool
	// revokedKeys are the @revoked keys in file order.
	revokedKeys []ssh.PublicKey
}

type knownHostsLine struct {
	names []string
	key   ssh.PublicKey
	// ca is set for an @cert-authority line.
	ca bool
}

// parseKnownHosts keeps the plain lines, the @cert-authority lines and the
// @revoked keys. An @revoked certificate revokes the plain key inside it.
// Comments, blank lines, unknown markers, lines that do not parse and plain
// or CA lines whose key is a certificate are skipped, like ssh does.
func parseKnownHosts(b []byte) *knownHosts {
	kh := &knownHosts{revoked: map[string]bool{}}
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		marker, names, key, _, _, err := ssh.ParseKnownHosts(line)
		if err != nil {
			continue
		}
		cert, isCert := key.(*ssh.Certificate)
		switch marker {
		case "revoked":
			if isCert {
				key = cert.Key
			}
			if blob := string(key.Marshal()); !kh.revoked[blob] {
				kh.revoked[blob] = true
				kh.revokedKeys = append(kh.revokedKeys, key)
			}
		case "", "cert-authority":
			if !isCert {
				kh.lines = append(kh.lines, knownHostsLine{names: names, key: key, ca: marker != ""})
			}
		}
	}
	return kh
}

// lookup returns the keys of the plain lines, or of the CA lines when ca
// is set, that name the given name form. Revoked keys and duplicates are
// left out.
func (kh *knownHosts) lookup(name string, ca bool) []ssh.PublicKey {
	var keys []ssh.PublicKey
	seen := map[string]bool{}
	for _, l := range kh.lines {
		if l.ca != ca {
			continue
		}
		blob := string(l.key.Marshal())
		if kh.revoked[blob] || seen[blob] {
			continue
		}
		if ca && !matchesPatterns(l.names, name) || !ca && !matchesAny(l.names, name) {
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
// is compared without ASCII case. A hashed name "|1|salt|hash" matches when
// the hash of the lowercase name form equals it. Names with "*", "?" or
// "!" never match.
func matchName(n, name string) bool {
	if match, ok := matchHashed(n, name); ok {
		return match
	}
	if strings.ContainsAny(n, "*?!") {
		return false
	}
	return lowerASCII(n) == lowerASCII(name)
}

// matchesPatterns matches the names of an @cert-authority line against a
// name form like OpenSSH. When the name field starts with "|", the whole
// field is one hashed name. Else each name is a pattern. A name with a
// leading "!" is a negated pattern. A matching negated pattern rules the
// line out. Else the line needs one matching pattern.
func matchesPatterns(names []string, name string) bool {
	if len(names) > 0 && strings.HasPrefix(names[0], "|") {
		if len(names) != 1 {
			return false
		}
		match, _ := matchHashed(names[0], name)
		return match
	}
	name = lowerASCII(name)
	found := false
	for _, n := range names {
		if p, neg := strings.CutPrefix(n, "!"); neg {
			if matchPattern(lowerASCII(p), name) {
				return false
			}
			continue
		}
		found = found || matchPattern(lowerASCII(n), name)
	}
	return found
}

// matchHashed compares a hashed name "|1|salt|hash" with a name form. ok
// is false when n is not a hashed name. The hash is of the lowercase name
// form.
func matchHashed(n, name string) (match, ok bool) {
	rest, ok := strings.CutPrefix(n, "|1|")
	if !ok {
		return false, false
	}
	salt64, hash64, ok := strings.Cut(rest, "|")
	if !ok {
		return false, true
	}
	salt, err1 := base64.StdEncoding.DecodeString(salt64)
	hash, err2 := base64.StdEncoding.DecodeString(hash64)
	if err1 != nil || err2 != nil {
		return false, true
	}
	mac := hmac.New(sha1.New, salt)
	mac.Write([]byte(lowerASCII(name)))
	return hmac.Equal(mac.Sum(nil), hash), true
}

// lowerASCII lowers the ASCII letters of s and keeps all other bytes, like
// OpenSSH does.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// matchPattern matches s against the whole of pattern p. "*" matches any
// run of characters, "?" matches one character. Everything else matches
// only itself, byte by byte.
func matchPattern(p, s string) bool {
	// star is the position in p after the last "*", and from the position
	// in s it was tried at. On a mismatch the "*" takes one more byte.
	star, from := -1, 0
	i, j := 0, 0
	for j < len(s) {
		switch {
		case i < len(p) && p[i] == '*':
			i++
			star, from = i, j
		case i < len(p) && (p[i] == '?' || p[i] == s[j]):
			i++
			j++
		case star >= 0:
			from++
			i, j = star, from
		default:
			return false
		}
	}
	for i < len(p) && p[i] == '*' {
		i++
	}
	return i == len(p)
}
