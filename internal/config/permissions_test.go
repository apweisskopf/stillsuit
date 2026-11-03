package config_test

import (
	"testing"

	"stillsuit/internal/config"
	"stillsuit/internal/gitlab/rules"
)

// Every permission set the config accepts in a gitlab rule must map to
// token permissions, else the mint fails at start.
func TestGitLabPermissionSetsHaveTokenPermissions(t *testing.T) {
	for _, set := range []string{config.PermRead, config.PermWrite} {
		if _, ok := rules.TokenPermissions(set); !ok {
			t.Errorf("permission set %q has no token permissions", set)
		}
	}
}
