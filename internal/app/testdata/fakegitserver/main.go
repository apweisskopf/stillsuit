// Command fakegitserver is the fake git server of the GitLab git
// integration test. It runs in a test container and serves the bare repos
// under GIT_PROJECT_ROOT through git http-backend. It listens on 443 and
// 8443 with TLS and on 80 without. A request needs Basic auth with user
// oauth2 and the password TOKEN, else it gets a 401 that asks for it.
// A path with a /moved/ segment, for example /moved/... or /git/moved/...,
// gets a redirect to REDIRECT_TO plus the rest of the path after it.
//
// It prints one line per request to stdout:
//
//	req port=443 host=gitlab.example.test path=/group/repo.git/info/refs auth=ok
//
// auth is none, ok or bad. The token is never printed.
package main

import (
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"strings"
	"sync"
	"time"
)

func main() {
	token := os.Getenv("TOKEN")
	var certs []tls.Certificate
	for i := 0; os.Getenv(fmt.Sprintf("CERT_%d", i)) != ""; i++ {
		c, err := tls.X509KeyPair([]byte(os.Getenv(fmt.Sprintf("CERT_%d", i))), []byte(os.Getenv(fmt.Sprintf("KEY_%d", i))))
		if err != nil {
			log.Fatal(err)
		}
		certs = append(certs, c)
	}
	backend := &cgi.Handler{
		Path: "/usr/lib/git-core/git-http-backend",
		Env:  []string{"GIT_PROJECT_ROOT=" + os.Getenv("GIT_PROJECT_ROOT"), "GIT_HTTP_EXPORT_ALL=1"},
	}
	var mu sync.Mutex
	handler := func(port string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth := "none"
			if u, p, ok := r.BasicAuth(); ok {
				auth = "bad"
				if u == "oauth2" && p == token {
					auth = "ok"
				}
			} else if r.Header.Get("Authorization") != "" {
				auth = "bad"
			}
			host, _, err := net.SplitHostPort(r.Host)
			if err != nil {
				host = r.Host
			}
			mu.Lock()
			fmt.Printf("req port=%s host=%s path=%s auth=%s\n", port, host, r.URL.Path, auth)
			mu.Unlock()
			if auth != "ok" {
				w.Header().Set("WWW-Authenticate", `Basic realm="fake"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if i := strings.Index(r.URL.Path, "/moved/"); i >= 0 {
				to := os.Getenv("REDIRECT_TO") + r.URL.Path[i+len("/moved/"):]
				if r.URL.RawQuery != "" {
					to += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, to, http.StatusFound)
				return
			}
			backend.ServeHTTP(w, r)
		})
	}
	for _, port := range []string{"443", "8443", "80"} {
		ln, err := net.Listen("tcp", ":"+port)
		if err != nil {
			log.Fatal(err)
		}
		if port != "80" {
			ln = tls.NewListener(ln, &tls.Config{Certificates: certs})
		}
		srv := &http.Server{Handler: handler(port), ReadHeaderTimeout: 10 * time.Second}
		go func() { log.Fatal(srv.Serve(ln)) }()
	}
	fmt.Println("ready")
	select {}
}
