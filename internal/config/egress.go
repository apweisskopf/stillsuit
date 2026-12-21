package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// EgressEntry is one egress entry, host or host:port.
type EgressEntry struct {
	// Host is a DNS name in lower case or an IPv4 address.
	Host string
	// Port is 0 when the entry has no port. A loopback entry always has one.
	Port int
	// Loopback is true for localhost and 127.0.0.0/8. Such an entry means
	// that port on the host loopback.
	Loopback bool
}

// Key is equal for two duplicate entries. All loopback entries with the
// same port are one entry.
func (e EgressEntry) Key() string {
	if e.Loopback {
		return "loopback:" + strconv.Itoa(e.Port)
	}
	return e.Host + ":" + strconv.Itoa(e.Port)
}

// ParseEgressEntry parses "host" or "host:port". The host follows the SSH
// host rules. A loopback entry needs a port. Link-local, unspecified and
// multicast addresses are refused. The error does not name the whole
// value, the caller adds it.
func ParseEgressEntry(s string) (EgressEntry, error) {
	if s == "*" {
		return EgressEntry{}, errors.New(`it opens all network access, so it works only as the single entry of "egress" in the config file`)
	}
	if strings.ContainsAny(s, "[]") || strings.Count(s, ":") > 1 {
		return EgressEntry{}, errors.New("brackets and IPv6 addresses are not allowed, only DNS names and IPv4 addresses")
	}
	host, port, hasPort := strings.Cut(s, ":")
	if err := checkSSHHostName(host); err != nil {
		return EgressEntry{}, err
	}
	e := EgressEntry{Host: strings.ToLower(host), Loopback: strings.EqualFold(host, "localhost")}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			return EgressEntry{}, fmt.Errorf("host %q is a link-local, unspecified or multicast address", host)
		}
		e.Loopback = ip.IsLoopback()
	}
	if hasPort {
		p, err := parsePort(port)
		if err != nil {
			return EgressEntry{}, err
		}
		e.Port = p
	}
	if e.Loopback && e.Port == 0 {
		return EgressEntry{}, fmt.Errorf("loopback host %q needs a port", host)
	}
	return e, nil
}

// parseEgress reads the egress list. A duplicate is an error. open is true
// for the list ["*"].
func parseEgress(raw json.RawMessage) (entries []EgressEntry, open bool, err error) {
	var list []string
	if string(raw) == "null" || json.Unmarshal(raw, &list) != nil {
		return nil, false, errors.New("egress must be a list of strings")
	}
	if len(list) == 1 && list[0] == "*" {
		return nil, true, nil
	}
	seen := map[string]string{}
	for _, s := range list {
		e, err := ParseEgressEntry(s)
		if err != nil {
			return nil, false, fmt.Errorf("egress entry %q: %w", s, err)
		}
		if first, ok := seen[e.Key()]; ok {
			return nil, false, fmt.Errorf("egress lists %q and %q, they are the same", first, s)
		}
		seen[e.Key()] = s
		entries = append(entries, e)
	}
	return entries, false, nil
}
