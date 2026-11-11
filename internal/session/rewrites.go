package session

// GitHubRewrites are the insteadOf entries that send SSH GitHub remotes to
// HTTPS, so they go through the GitHub proxy. The container gets them in
// every session. internal/currentrepo uses the same entries to see the
// remote URLs as git in the container sees them.
func GitHubRewrites() []GitConfigEntry {
	return []GitConfigEntry{
		{Key: "url.https://github.com/.insteadOf", Value: "git@github.com:"},
		{Key: "url.https://github.com/.insteadOf", Value: "ssh://git@github.com/"},
	}
}

// GitLabRewrites are the insteadOf entries that send SSH remotes of the
// GitLab host to base, the HTTPS URL of the host with its context root. The
// container gets them with a gitlab section. host is lowercase.
func GitLabRewrites(base, host string) []GitConfigEntry {
	return []GitConfigEntry{
		{Key: "url." + base + "/.insteadOf", Value: "git@" + host + ":"},
		{Key: "url." + base + "/.insteadOf", Value: "ssh://git@" + host + "/"},
	}
}

// GitLabBase is the HTTPS URL of the GitLab host with its context root, with
// no trailing "/". root is empty when GitLab is served at the top of the
// host.
func GitLabBase(host, root string) string {
	if root == "" {
		return "https://" + host
	}
	return "https://" + host + "/" + root
}
