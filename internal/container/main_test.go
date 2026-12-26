package container

import (
	"os"
	"testing"

	"stillsuit/internal/testenv"
)

func TestMain(m *testing.M) {
	// Inside a git hook, or wherever GIT_DIR is exported, it points to a real repo
	// and wins over -C. Clear all GIT_ vars, or tests write there.
	testenv.ClearGit()
	os.Exit(m.Run())
}
