// Package sshagent serves the SSH agent filter. This file reads the host
// keys of the allowed hosts from known_hosts files.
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
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/config"
	"stillsuit/internal/sshagent/rules"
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

// HostFiles are the known_hosts files of one allowed host. Paths are
// absolute, user files first, then global files, in the order ssh -G
// prints them.
type HostFiles struct {
	Host  config.SSHHost
	Paths []string
}

// knownHostsFile is one read known_hosts file.
type knownHostsFile struct {
	kh      *knownHosts
	missing bool
}

// LoadKnownHosts reads each file once, also when several entries name it,
// and looks up each entry in its own files together. It also returns the
// keys of all @revoked lines of all files, with the plain key for a
// certificate, without duplicates. A revoked key is never a key or CA key
// of any entry. A missing file is skipped. A path that is not a regular
// file, other than /dev/null, and a file that cannot be read give one
// error per file. Then follows one error per entry without a usable key
// or CA key, which names every file of the entry and marks the missing
// ones, see NoUsableKeyError.
//
// known are revoked keys from files read before, at the start or at an
// earlier add. They never count as a key or CA key either. They are not
// in the result unless a file read now has them too.
func LoadKnownHosts(entries []HostFiles, known []ssh.PublicKey) ([]HostKeys, []ssh.PublicKey, []error) {
	files := map[string]*knownHostsFile{}
	revoked := map[string]bool{}
	for _, k := range known {
		revoked[string(k.Marshal())] = true
	}
	seenRevoked := map[string]bool{}
	var revokedKeys []ssh.PublicKey
	var errs []error
	for _, e := range entries {
		for _, p := range e.Paths {
			c := filepath.Clean(p)
			if files[c] != nil {
				continue
			}
			f, err := readKnownHostsFile(p)
			if err != nil {
				errs = append(errs, err)
			}
			files[c] = f
			for _, k := range f.kh.revokedKeys {
				blob := string(k.Marshal())
				revoked[blob] = true
				if !seenRevoked[blob] {
					seenRevoked[blob] = true
					revokedKeys = append(revokedKeys, k)
				}
			}
		}
	}
	var out []HostKeys
	for _, e := range entries {
		kh := &knownHosts{revoked: revoked}
		var names []string
		seen := map[string]bool{}
		for _, p := range e.Paths {
			c := filepath.Clean(p)
			f := files[c]
			if f.missing {
				names = append(names, p+" (missing)")
			} else {
				names = append(names, p)
			}
			if !seen[c] {
				seen[c] = true
				kh.lines = append(kh.lines, f.kh.lines...)
			}
		}
		name := KnownHostsName(e.Host)
		keys, cas := kh.lookup(name, false), kh.lookup(name, true)
		if len(keys) == 0 && len(cas) == 0 {
			errs = append(errs, &NoUsableKeyError{Host: e.Host, Files: names})
			continue
		}
		out = append(out, HostKeys{Host: e.Host, Keys: keys, CAKeys: cas})
	}
	return out, revokedKeys, errs
}

// NoUsableKeyError is an entry without a usable key or CA key in its
// files. Files are the paths read for it, a missing one marked
// "(missing)".
type NoUsableKeyError struct {
	Host  config.SSHHost
	Files []string
}

func (e *NoUsableKeyError) Error() string {
	return fmt.Sprintf("ssh host %s: no usable host key or CA key in %s. Connect once on the host to add it", e.Host, strings.Join(e.Files, ", "))
}

// readKnownHostsFile reads and parses the file at path. A missing file and
// /dev/null, also through a symlink, read as empty. On an error the file
// reads as empty too.
func readKnownHostsFile(path string) (*knownHostsFile, error) {
	empty := &knownHostsFile{kh: parseKnownHosts(nil)}
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		empty.missing = true
		return empty, nil
	}
	if err != nil {
		return empty, fmt.Errorf("known_hosts %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		if r, err := filepath.EvalSymlinks(path); err == nil && r == "/dev/null" {
			return empty, nil
		}
		return empty, fmt.Errorf("known_hosts %s: not a regular file", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return empty, fmt.Errorf("known_hosts %s: %w", path, err)
	}
	return &knownHostsFile{kh: parseKnownHosts(b)}, nil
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
		if !matchesNames(l.names, name, ca) {
			continue
		}
		seen[blob] = true
		keys = append(keys, l.key)
	}
	return keys
}

// matchesNames matches the names of a line against a name form like
// OpenSSH. When the name field starts with "|", the whole field is one
// hashed name. Else each name is a pattern. A name with a leading "!" is a
// negated pattern. A matching negated pattern rules the line out. Else the
// line needs one matching pattern without "!". Patterns are compared
// without ASCII case.
//
// wild is set for @cert-authority lines. Without it, as on plain lines, a
// pattern without "!" matches only when it equals the name form, and one
// with "*", "?", "!" or "|" never matches. Negated patterns always use
// "*" and "?", so they can only rule a plain line out.
func matchesNames(names []string, name string, wild bool) bool {
	if len(names) > 0 && strings.HasPrefix(names[0], "|") {
		if len(names) != 1 {
			return false
		}
		match, _ := matchHashed(names[0], name)
		return match
	}
	name = rules.LowerASCII(name)
	found := false
	for _, n := range names {
		if p, neg := strings.CutPrefix(n, "!"); neg {
			if rules.MatchPattern(rules.LowerASCII(p), name) {
				return false
			}
			continue
		}
		if wild {
			found = found || rules.MatchPattern(rules.LowerASCII(n), name)
		} else {
			found = found || !strings.ContainsAny(n, "*?!|") && rules.LowerASCII(n) == name
		}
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
	mac.Write([]byte(rules.LowerASCII(name)))
	return hmac.Equal(mac.Sum(nil), hash), true
}
