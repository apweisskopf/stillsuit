//go:build integration

package image

// Integration tests build images named stillsuit-test:<hash>. So a test
// never replaces or removes an image of a real run.
func init() { repo = "stillsuit-test" }
