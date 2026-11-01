package proxyenv

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// ErrBadProxy replaces every error from the proxy lookup. Those errors can
// hold the proxy URL with its password.
var ErrBadProxy = errors.New("bad upstream proxy setting, check HTTPS_PROXY")

// SafeProxyFor wraps a proxy lookup. Every caller gets ErrBadProxy instead
// of the raw error. Proxy schemes other than http and https are refused,
// because tunnels support only those.
func SafeProxyFor(f func(*url.URL) (*url.URL, error)) func(*url.URL) (*url.URL, error) {
	return func(u *url.URL) (*url.URL, error) {
		pu, err := f(u)
		if err != nil {
			return nil, ErrBadProxy
		}
		if pu != nil && pu.Scheme != "http" && pu.Scheme != "https" {
			return nil, fmt.Errorf("upstream proxy scheme %q is not supported, use http or https", clean(pu.Scheme))
		}
		return pu, nil
	}
}

// clean cuts s to 200 bytes and replaces control and non-ASCII bytes with
// "?", so a value from the env is safe to print.
func clean(s string) string {
	if len(s) > 200 {
		s = s[:200]
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			b.WriteByte('?')
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
