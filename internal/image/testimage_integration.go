//go:build integration

package image

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"stillsuit/internal/ca"
)

var (
	testImageOnce sync.Once
	testImageTag  string
	testImageCA   *ca.CA
	testImageErr  error
)

// testDir returns the dir of the test CAs. It outlasts the run, so all
// packages of a run and the next run get the same CAs and so the same tag.
// STILLSUIT_TEST_CA_DIR sets the dir. It must be absolute, because go test
// runs each package in its own dir. The default is stillsuit-test/ca in the
// user cache dir. `mise run test-clean` removes it.
func testDir() (string, error) {
	if dir := os.Getenv("STILLSUIT_TEST_CA_DIR"); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", fmt.Errorf("STILLSUIT_TEST_CA_DIR %q must be an absolute path", dir)
		}
		return dir, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "stillsuit-test", "ca"), nil
}

// TestCA returns the stillsuit CA of the test images.
func TestCA() (*ca.CA, error) {
	dir, err := testDir()
	if err != nil {
		return nil, err
	}
	return ca.LoadOrCreate(filepath.Join(dir, "stillsuit"))
}

// TestProxyCA returns the fixed test proxy CA. The shared test image does
// not have it, only the image of the proxy CA test.
func TestProxyCA() (*ca.CA, error) {
	dir, err := testDir()
	if err != nil {
		return nil, err
	}
	return ca.LoadOrCreate(filepath.Join(dir, "proxy"))
}

// TestImage returns the shared test image and its stillsuit CA, with the
// proxy CA from STILLSUIT_TEST_PROXY_CA_FILE, if set. It builds the image
// if the tag does not exist, once per test binary. The tag is a hash of the
// embedded files and the CAs, so an image built from other files is never
// reused. The image stays after the run, so the next package and the next
// run reuse it.
func TestImage(ctx context.Context) (string, *ca.CA, error) {
	testImageOnce.Do(func() {
		testImageCA, testImageErr = TestCA()
		if testImageErr != nil {
			return
		}
		var proxyCA []byte
		_, proxyCA, testImageErr = HostProxyCA()
		if testImageErr != nil {
			return
		}
		// The error carries the tail of the build output.
		testImageTag, testImageErr = Ensure(ctx, Options{CACertPEM: testImageCA.CertPEM(), ProxyCAPEM: proxyCA})
	})
	return testImageTag, testImageCA, testImageErr
}
