// Package proxyenv holds proxy URL helpers shared by the container, image,
// ghproxy and gitlab packages.
package proxyenv

import (
	"net"
	"net/url"
	"strings"
)

// HostName is how a container reaches the host. Podman provides it.
const HostName = "host.containers.internal"

// RewriteProxyURL replaces a loopback host (localhost, any 127.0.0.0/8
// address, 0.0.0.0, ::1) with host.containers.internal. Scheme, userinfo,
// port and path stay. A value without a scheme, like "localhost:3128", is
// handled too. Other values are returned unchanged.
func RewriteProxyURL(s string) string {
	raw, bare := s, false
	if !strings.Contains(s, "://") {
		raw, bare = "http://"+s, true
	}
	u, err := url.Parse(raw)
	if err != nil || !isLoopback(u.Hostname()) {
		return s
	}
	port := u.Port()
	u.Host = HostName
	if port != "" {
		u.Host += ":" + port
	}
	out := u.String()
	if bare {
		out = strings.TrimPrefix(out, "http://")
	}
	return out
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}
