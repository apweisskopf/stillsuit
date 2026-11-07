package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// SSHHost is one ssh_hosts entry or --ssh-host value.
type SSHHost struct {
	// User is compared exactly.
	User string
	// Host is a DNS name or an IPv4 address, as written. It is compared
	// without case.
	Host string
	// Port is 0 when the entry has no port.
	Port int
}

// String returns the entry in the form it was written.
func (h SSHHost) String() string {
	if h.Port == 0 {
		return h.User + "@" + h.Host
	}
	return h.User + "@" + h.Host + ":" + strconv.Itoa(h.Port)
}

// key is equal for two duplicate entries. A missing port counts as 22.
func (h SSHHost) key() string {
	port := h.Port
	if port == 0 {
		port = 22
	}
	return h.User + "@" + strings.ToLower(h.Host) + ":" + strconv.Itoa(port)
}

// Same reports whether h and o are duplicates: the same user, the same
// host without case and the same port, with a missing port as 22.
func (h SSHHost) Same(o SSHHost) bool {
	return h.key() == o.key()
}

// ParseSSHHost parses "user@host" or "user@host:port". The error does not
// name the whole value, the caller adds it with the config key or the flag.
func ParseSSHHost(s string) (SSHHost, error) {
	user, rest, ok := strings.Cut(s, "@")
	if !ok || strings.Contains(rest, "@") {
		return SSHHost{}, errors.New("want user@host or user@host:port with exactly one @")
	}
	if err := checkSSHUser(user); err != nil {
		return SSHHost{}, err
	}
	if strings.ContainsAny(rest, "[]") || strings.Count(rest, ":") > 1 {
		return SSHHost{}, errors.New("brackets and IPv6 addresses are not allowed, only DNS names and IPv4 addresses")
	}
	host, port, hasPort := strings.Cut(rest, ":")
	if err := checkSSHHostName(host); err != nil {
		return SSHHost{}, err
	}
	h := SSHHost{User: user, Host: host}
	if hasPort {
		p, err := parsePort(port)
		if err != nil {
			return SSHHost{}, err
		}
		h.Port = p
	}
	return h, nil
}

// DedupSSHHosts drops later duplicates and keeps the order.
func DedupSSHHosts(hs []SSHHost) []SSHHost {
	var out []SSHHost
	seen := map[string]bool{}
	for _, h := range hs {
		if seen[h.key()] {
			continue
		}
		seen[h.key()] = true
		out = append(out, h)
	}
	return out
}

// checkSSHUser accepts letters, digits, ".", "_" and "-", not "-" first.
func checkSSHUser(u string) error {
	if u == "" {
		return errors.New("empty user")
	}
	if u[0] == '-' {
		return fmt.Errorf("user %q starts with -", u)
	}
	for _, ch := range u {
		if !isAlnum(ch) && ch != '.' && ch != '_' && ch != '-' {
			return fmt.Errorf("user %q has the character %q, only letters, digits, ., _ and - are allowed", u, ch)
		}
	}
	return nil
}

// checkSSHHostName accepts a DNS name or an IPv4 address. A name whose
// labels are all digits is an IPv4 address, never a DNS name.
func checkSSHHostName(h string) error {
	if h == "" {
		return errors.New("empty host")
	}
	if strings.ContainsAny(h, "*?!") {
		return fmt.Errorf("host %q has a wildcard, write out each host", h)
	}
	labels := strings.Split(h, ".")
	allDigits := true
	for _, l := range labels {
		if l == "" {
			return fmt.Errorf("host %q has an empty label or a trailing dot", h)
		}
		if l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("host %q has a label that starts or ends with -", h)
		}
		for _, ch := range l {
			if !isAlnum(ch) && ch != '-' {
				return fmt.Errorf("host %q has the character %q, only letters, digits, - and . are allowed", h, ch)
			}
			if ch < '0' || ch > '9' {
				allDigits = false
			}
		}
	}
	if !allDigits {
		return nil
	}
	if len(labels) != 4 {
		return fmt.Errorf("host %q is not an IPv4 address with four parts", h)
	}
	for _, l := range labels {
		if len(l) > 1 && l[0] == '0' {
			return fmt.Errorf("host %q has a part with a leading zero", h)
		}
		if n, err := strconv.Atoi(l); err != nil || n > 255 {
			return fmt.Errorf("host %q has a part above 255", h)
		}
	}
	return nil
}

// parsePort accepts digits from 1 to 65535 with no leading zero.
func parsePort(p string) (int, error) {
	if p == "" {
		return 0, errors.New("empty port")
	}
	for _, ch := range p {
		if ch < '0' || ch > '9' {
			return 0, fmt.Errorf("port %q is not a number", p)
		}
	}
	if p[0] == '0' {
		return 0, fmt.Errorf("port %q has a leading zero or is 0", p)
	}
	n, err := strconv.Atoi(p)
	if err != nil || n > 65535 {
		return 0, fmt.Errorf("port %q is above 65535", p)
	}
	return n, nil
}

func isAlnum(ch rune) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9'
}

// parseSSHHosts reads the ssh_hosts list. A duplicate is an error here,
// unlike for flags.
func parseSSHHosts(raw json.RawMessage) ([]SSHHost, error) {
	if string(raw) == "null" {
		return nil, errors.New("ssh_hosts must be a list of strings, not null")
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("ssh_hosts must be a list of strings: %w", err)
	}
	var hosts []SSHHost
	seen := map[string]string{}
	for i, item := range list {
		var s string
		if string(item) == "null" {
			return nil, fmt.Errorf("ssh_hosts entry %d must be a string, not null", i+1)
		}
		if err := json.Unmarshal(item, &s); err != nil {
			return nil, fmt.Errorf("ssh_hosts entry %d must be a string: %w", i+1, err)
		}
		h, err := ParseSSHHost(s)
		if err != nil {
			return nil, fmt.Errorf("ssh_hosts entry %q: %w", s, err)
		}
		if first, ok := seen[h.key()]; ok {
			return nil, fmt.Errorf("ssh_hosts lists %q and %q, they are the same", first, s)
		}
		seen[h.key()] = s
		hosts = append(hosts, h)
	}
	return hosts, nil
}
