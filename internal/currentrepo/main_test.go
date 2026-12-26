package currentrepo

import (
	"os"
	"testing"

	"stillsuit/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.ClearGit()
	os.Exit(m.Run())
}
