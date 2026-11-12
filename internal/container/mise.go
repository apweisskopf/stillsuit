package container

import (
	"os"
	"path/filepath"
)

// ExitMise is the exit code of SSHStartScript when `mise install` fails.
// A mise exit code above 128 passes through instead. RunInstall maps a
// failed install step to it too.
const ExitMise = 123

// MiseConfigFiles are the mise config files that make SSHStartScript run
// `mise install`, relative to the project dir. The start script checks the
// same list.
var MiseConfigFiles = []string{
	"mise.toml",
	"mise.local.toml",
	".mise.toml",
	".mise.local.toml",
	"mise/config.toml",
	".mise/config.toml",
	".config/mise.toml",
	".config/mise/config.toml",
	".config/mise/mise.toml",
	".tool-versions",
}

// HasMiseConfig reports whether dir holds one of MiseConfigFiles as a
// regular file. Symlinks are followed, like the `-f` test of the start
// script. Parent dirs are not checked.
func HasMiseConfig(dir string) bool {
	for _, f := range MiseConfigFiles {
		if st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(f))); err == nil && st.Mode().IsRegular() {
			return true
		}
	}
	return false
}
