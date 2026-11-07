//go:build integration

package awscreds

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"stillsuit/internal/session"
)

// Needs a real SSO profile in STILLSUIT_TEST_AWS_PROFILE and a valid login
// (or a terminal for aws sso login).
func TestRealProfile(t *testing.T) {
	name := os.Getenv("STILLSUIT_TEST_AWS_PROFILE")
	if name == "" {
		t.Skip("STILLSUIT_TEST_AWS_PROFILE not set")
	}
	s, err := session.New(t.TempDir(), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c, _, err := Write(context.Background(), s, []string{name})
	if err != nil {
		t.Fatal(err)
	}
	dir := c.Mounts[0].Host
	cmd := exec.Command("aws", "sts", "get-caller-identity", "--profile", name)
	// Only the written files, not the host ~/.aws.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"AWS_SHARED_CREDENTIALS_FILE=" + filepath.Join(dir, "credentials"),
		"AWS_CONFIG_FILE=" + filepath.Join(dir, "config"),
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sts failed: %v\n%s", err, out)
	}
}
