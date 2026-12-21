package rules

// The fixed host list of the GitHub proxy, all on port 443. The proxy
// intercepts the first three. It tunnels to the other two without a token,
// because gh follows redirects to them for archives and release assets.
const (
	HostGit           = "github.com"
	HostAPI           = "api.github.com"
	HostUploads       = "uploads.github.com"
	HostCodeload      = "codeload.github.com"
	HostReleaseAssets = "release-assets.githubusercontent.com"
)

// IsTunnelHost reports whether the proxy tunnels to host on port 443. host
// is in lower case.
func IsTunnelHost(host string) bool {
	return host == HostCodeload || host == HostReleaseAssets
}
