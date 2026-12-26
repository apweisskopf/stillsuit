package testenv

import (
	"os"
	"testing"
)

func TestClearGit(t *testing.T) {
	t.Setenv("GIT_DIR", "/decoy")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GITX", "keep")
	ClearGit()
	for _, k := range []string{"GIT_DIR", "GIT_CONFIG_COUNT"} {
		if _, ok := os.LookupEnv(k); ok {
			t.Errorf("%s still set", k)
		}
	}
	if os.Getenv("GITX") != "keep" {
		t.Error("GITX was cleared")
	}
}
