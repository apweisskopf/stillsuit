//go:build integration

package image

// Integration tests build images named stillsuit-test:<hash>. So a test
// never replaces or removes an image of a real run. Their builds use a
// fixed refresh value, so the refresh layer comes from the layer cache
// like the others.
func init() {
	repo = "stillsuit-test"
	testRefresh = "stillsuit-test"
}
