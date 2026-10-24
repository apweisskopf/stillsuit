package proxyenv

import "testing"

func TestRewriteProxyURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://localhost:3128":           "http://host.containers.internal:3128",
		"http://127.0.0.1:8080/":          "http://host.containers.internal:8080/",
		"http://127.0.0.2:8080":           "http://host.containers.internal:8080",
		"http://127.1.2.3":                "http://host.containers.internal",
		"http://0.0.0.0:80":               "http://host.containers.internal:80",
		"http://[::1]:8080":               "http://host.containers.internal:8080",
		"http://[::]:8080":                "http://host.containers.internal:8080",
		"https://u:p%40w@LOCALHOST:1":     "https://u:p%40w@host.containers.internal:1",
		"http://localhost":                "http://host.containers.internal",
		"localhost:3128":                  "host.containers.internal:3128",
		"127.0.0.5:3128":                  "host.containers.internal:3128",
		"http://localhost:1/a%20b/c?d=e":  "http://host.containers.internal:1/a%20b/c?d=e",
		"http://proxy.example.com:3128":   "http://proxy.example.com:3128",
		"http://localhost.example.com:80": "http://localhost.example.com:80",
		"http://128.0.0.1:80":             "http://128.0.0.1:80",
		"socks5://127.0.0.1:1080":         "socks5://host.containers.internal:1080",
		"":                                "",
	} {
		if got := RewriteProxyURL(in); got != want {
			t.Errorf("RewriteProxyURL(%q) = %q, want %q", in, got, want)
		}
	}
}
