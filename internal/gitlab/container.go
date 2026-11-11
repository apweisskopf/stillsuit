package gitlab

import (
	"errors"
	"os"
	"path/filepath"

	"stillsuit/internal/config"
	"stillsuit/internal/session"
)

// Paths in the container.
const (
	// ContainerDir is the mount point of the session gitlab/ dir.
	ContainerDir = "/etc/stillsuit/gitlab"
	// ContainerToken is the token file in ContainerDir.
	ContainerToken = ContainerDir + "/token"
)

// credentialHelper answers git's get with user oauth2 and the token from
// the mounted file, only when the file exists and is not empty. It ignores
// store and erase, so no other helper and no git command learns or drops
// the token through it. Without a token git gets no credential.
const credentialHelper = `!f() { if [ "$1" = get ] && [ -s ` + ContainerToken + ` ]; then printf 'username=oauth2\npassword=%s\n' "$(cat ` + ContainerToken + `)"; fi; }; f`

// Setup creates the empty gitlab/ dir of the session, mode 0700, and
// returns the read-only mount of that dir at ContainerDir, the git config
// for the GitLab of g, session.EnvGitLabHost set to the host name and,
// with a context root, session.EnvGitLabRoot set to the root. The caller
// runs it for every session with a gitlab section, also when nothing is
// minted, because the env of a running container cannot change. Without a
// gitlab section it must not run, so there is no dir, no env var and no
// git config.
//
// The git config scopes the credential helper to <base> on port 443,
// https://<host>/<root> or https://<host> without a root. git matches the
// path of the key by whole segments. The empty helper first resets the
// helpers from the system, global and repo config for that URL. git
// follows no redirects under <base>, and SSH remotes of the host without
// a port go to <base>.
func Setup(s *session.Session, g config.GitLab) (session.Contribution, error) {
	host := g.Host
	if host == "" {
		return session.Contribution{}, errors.New("gitlab: empty host")
	}
	dir, err := s.Subdir("gitlab")
	if err != nil {
		return session.Contribution{}, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return session.Contribution{}, err
	}
	base := "https://" + host
	env := map[string]string{session.EnvGitLabHost: host}
	if g.Root != "" {
		base += "/" + g.Root
		env[session.EnvGitLabRoot] = g.Root
	}
	return session.Contribution{
		Mounts: []session.Mount{{Host: dir, Container: ContainerDir, ReadOnly: true}},
		Env:    env,
		GitConfig: []session.GitConfigEntry{
			{Key: "credential." + base + ".helper", Value: ""},
			{Key: "credential." + base + ".helper", Value: credentialHelper},
			{Key: "http." + base + "/.followRedirects", Value: "false"},
			{Key: "url." + base + "/.insteadOf", Value: "git@" + host + ":"},
			{Key: "url." + base + "/.insteadOf", Value: "ssh://git@" + host + "/"},
		},
	}, nil
}

// WriteToken writes token to <session>/gitlab/token, mode 0600. Setup must
// have created the dir. The file holds only the token and is written
// once, in place. The caller runs it only after a mint.
func WriteToken(s *session.Session, token string) error {
	if !validToken(token) {
		return errors.New("gitlab: session token is empty or has a space or a character outside printable ASCII")
	}
	dir, err := s.Subdir("gitlab")
	if err != nil {
		return err
	}
	return writeOnce(filepath.Join(dir, "token"), []byte(token))
}

// validToken accepts printable ASCII without spaces, 0x21 to 0x7e. Such a
// token can go into the helper output and into a header as is. A newline
// would add lines to the answer git reads.
func validToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// writeOnce creates path with mode 0600. It fails if the file exists.
func writeOnce(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
