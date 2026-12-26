// Package testenv holds helpers for tests only.
package testenv

import (
	"os"
	"strings"
)

// ClearGit unsets every inherited GIT_* variable. A TestMain calls it in each
// package whose tests run git. Without it, GIT_DIR from `git rebase --exec`
// or GIT_CONFIG_COUNT from a session sends the tests to the wrong repo or
// config. Tests that need a variable set it again with t.Setenv.
func ClearGit() {
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GIT_") {
			os.Unsetenv(k)
		}
	}
}
