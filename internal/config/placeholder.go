package config

import (
	"fmt"
	"slices"
	"strings"
)

// The placeholders of a rule match. Each stands for the repos behind
// remotes of the current dir, see docs/spec/current-repo.md.
const (
	// PlaceholderOrigin stands for the repos behind the remote origin.
	PlaceholderOrigin = "@origin"
	// PlaceholderRemotes stands for the repos behind every remote.
	PlaceholderRemotes = "@remotes"
)

// Placeholders lists every placeholder, in the order of the log lines.
var Placeholders = []string{PlaceholderOrigin, PlaceholderRemotes}

// IsPlaceholder reports whether a match is a placeholder. A checked
// match that starts with "@" always is one.
func IsPlaceholder(match string) bool {
	return strings.HasPrefix(match, "@")
}

// checkPlaceholder accepts a known placeholder as the whole match. Names
// compare exactly, so "@Origin" is unknown.
func checkPlaceholder(m string) error {
	if !slices.Contains(Placeholders, m) {
		return fmt.Errorf("unknown placeholder %q", m)
	}
	return nil
}
