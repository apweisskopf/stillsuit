package sshagent

import (
	"bytes"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/session"
	"stillsuit/internal/sshagent/rules"
)

// Paths in the container. ssh finds ~/.ssh through the passwd entry,
// which podman writes and which can differ from HOME. So nothing goes to
// ~/.ssh. The config goes to the system ssh_config.d, which the Debian
// /etc/ssh/ssh_config includes, and known_hosts to a fixed path.
const (
	// ContainerDir is the mount point of the session ssh/ dir.
	ContainerDir = "/etc/stillsuit/ssh"
	// ContainerKnownHosts is the known_hosts file in ContainerDir.
	ContainerKnownHosts = ContainerDir + "/known_hosts"
	// ContainerConfig is the mount point of the session ssh/config file.
	ContainerConfig = "/etc/ssh/ssh_config.d/stillsuit.conf"
)

// sshConfig makes ssh in the container accept only the hosts in
// known_hosts, without a prompt, and leave the read-only file alone.
const sshConfig = `Host *
    StrictHostKeyChecking yes
    UserKnownHostsFile ` + ContainerKnownHosts + `
    GlobalKnownHostsFile /dev/null
    UpdateHostKeys no
    HashKnownHosts no
`

// WriteDir writes the session ssh/ dir and returns its read-only mounts:
// the dir at ContainerDir and its config at ContainerConfig. known_hosts
// has one unhashed line per allowed name form and key, with only that
// name, and one @cert-authority line per allowed name form and CA key in
// the same way. Then comes one "@revoked *" line per revoked key. Nothing
// else from the host file is copied. The files are mode 0600 in a dir
// with mode 0700.
func WriteDir(s *session.Session, hosts []HostKeys, revoked []ssh.PublicKey) (session.Contribution, error) {
	var kh bytes.Buffer
	seen := map[string]bool{}
	add := func(prefix string, k ssh.PublicKey) {
		// MarshalAuthorizedKey gives "type base64\n".
		line := prefix + " " + string(ssh.MarshalAuthorizedKey(k))
		if !seen[line] {
			seen[line] = true
			kh.WriteString(line)
		}
	}
	for _, hk := range hosts {
		name := rules.LowerASCII(KnownHostsName(hk.Host))
		for _, k := range hk.Keys {
			add(name, k)
		}
		for _, k := range hk.CAKeys {
			add("@cert-authority "+name, k)
		}
	}
	for _, k := range revoked {
		add("@revoked *", k)
	}

	dir, err := s.Subdir("ssh")
	if err != nil {
		return session.Contribution{}, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return session.Contribution{}, err
	}
	if err := writeFile(filepath.Join(dir, "known_hosts"), kh.Bytes()); err != nil {
		return session.Contribution{}, err
	}
	if err := writeFile(filepath.Join(dir, "config"), []byte(sshConfig)); err != nil {
		return session.Contribution{}, err
	}
	return session.Contribution{Mounts: []session.Mount{
		{Host: dir, Container: ContainerDir, ReadOnly: true},
		{Host: filepath.Join(dir, "config"), Container: ContainerConfig, ReadOnly: true},
	}}, nil
}

func writeFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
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
