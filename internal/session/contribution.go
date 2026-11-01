package session

import "fmt"

// Mount is one bind mount into the container.
type Mount struct {
	Host      string
	Container string
	ReadOnly  bool
}

// Contribution is what one package adds to the container. internal/app merges all
// contributions and passes the result to the container package.
type Contribution struct {
	Mounts []Mount
	// Env maps var name to value. Values may be secret, so never log them.
	Env map[string]string
	// ClaudeArgs go to claude in front of the developer's claude args.
	ClaudeArgs []string
	// GitConfig are git config entries for the container, in order. A key
	// may repeat. The container package passes them through GIT_CONFIG_*
	// after its own entries.
	GitConfig []GitConfigEntry
}

// GitConfigEntry is one git config key and value.
type GitConfigEntry struct {
	Key   string
	Value string
}

// Merge combines contributions in order. Git config entries are appended
// in order. It fails if two contributions set the same env var to different
// values, or mount to the same container path. Mounts at nested paths are
// allowed, for example a file inside a mounted dir.
func Merge(cs ...Contribution) (Contribution, error) {
	var out Contribution
	paths := map[string]bool{}
	for _, c := range cs {
		for _, m := range c.Mounts {
			if paths[m.Container] {
				return Contribution{}, fmt.Errorf("two mounts at %s", m.Container)
			}
			paths[m.Container] = true
			out.Mounts = append(out.Mounts, m)
		}
		for k, v := range c.Env {
			if old, ok := out.Env[k]; ok && old != v {
				return Contribution{}, fmt.Errorf("env %s set twice", k)
			}
			if out.Env == nil {
				out.Env = map[string]string{}
			}
			out.Env[k] = v
		}
		out.ClaudeArgs = append(out.ClaudeArgs, c.ClaudeArgs...)
		out.GitConfig = append(out.GitConfig, c.GitConfig...)
	}
	return out, nil
}
