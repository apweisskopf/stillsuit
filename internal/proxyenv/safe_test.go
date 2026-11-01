package proxyenv

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestSafeProxyForError(t *testing.T) {
	f := SafeProxyFor(func(*url.URL) (*url.URL, error) {
		return nil, errors.New(`invalid proxy address "http://puser:s3cret@proxy.example:3128"`)
	})
	pu, err := f(&url.URL{Scheme: "https", Host: "example.com:443"})
	if pu != nil || !errors.Is(err, ErrBadProxy) || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("got %v, %v", pu, err)
	}
}

func TestSafeProxyForScheme(t *testing.T) {
	for raw, ok := range map[string]bool{
		"http://proxy.example:3128":         true,
		"https://proxy.example:3128":        true,
		"socks5://u:s3cret@127.0.0.1:1080":  false,
		"ftp://127.0.0.1:21":                false,
		"x\x01y://u:s3cret@proxy.example:1": false,
	} {
		want := &url.URL{Scheme: raw[:strings.Index(raw, "://")], Host: "proxy.example"}
		f := SafeProxyFor(func(*url.URL) (*url.URL, error) { return want, nil })
		pu, err := f(&url.URL{Scheme: "https", Host: "example.com:443"})
		if ok && (err != nil || pu != want) {
			t.Errorf("%q: got %v, %v", raw, pu, err)
		}
		if !ok && (err == nil || pu != nil || !strings.Contains(err.Error(), "use http or https") || strings.Contains(err.Error(), "\x01")) {
			t.Errorf("%q: got %v, %v", raw, pu, err)
		}
	}
}

func TestSafeProxyForDirect(t *testing.T) {
	f := SafeProxyFor(func(*url.URL) (*url.URL, error) { return nil, nil })
	if pu, err := f(&url.URL{Scheme: "https", Host: "example.com:443"}); pu != nil || err != nil {
		t.Errorf("got %v, %v", pu, err)
	}
}
