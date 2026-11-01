package ghproxy

import (
	"fmt"
	"strings"
	"testing"

	"stillsuit/internal/session"
)

// sessionGuard returns an error when the tests run inside a stillsuit
// session. There the gh wrapper sets HTTPS_PROXY to the session proxy, which
// holds the real token. That overrides the test proxy, so gh would reach the
// real GitHub. The integration tests call it from TestMain.
func sessionGuard(getenv func(string) string) error {
	if getenv(session.EnvGitHubProxy) == "" {
		return nil
	}
	return fmt.Errorf("ghproxy integration tests refuse to run inside a stillsuit session (%s is set): "+
		"the session gh wrapper would send requests to the real GitHub with the real token, run them on the host",
		session.EnvGitHubProxy)
}

func TestSessionGuard(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	if err := sessionGuard(env(nil)); err != nil {
		t.Errorf("no session: %v", err)
	}
	err := sessionGuard(env(map[string]string{session.EnvGitHubProxy: "http://p:1"}))
	if err == nil || !strings.Contains(err.Error(), session.EnvGitHubProxy) || !strings.Contains(err.Error(), "on the host") {
		t.Errorf("in session: %v", err)
	}
}
