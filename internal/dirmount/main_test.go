package dirmount

import (
	"os"
	"testing"
)

// TestMain lets the test binary act as the helper, as the stillsuit binary
// does in cmd/stillsuit. The runner starts the test binary, passed as fd 3.
func TestMain(m *testing.M) {
	if os.Getenv(EnvHelper) == "1" {
		os.Exit(HelperMain(os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}
