package control

import (
	"fmt"
	"io/fs"
	"os"
)

// PermError is a session dir or socket that the command refuses to use:
// another owner, a more open mode or the wrong file type.
type PermError struct {
	Path   string
	Reason string
}

func (e *PermError) Error() string {
	return fmt.Sprintf("refusing to use %s: %s", e.Path, e.Reason)
}

// checkPerms checks that path is of type typ (fs.ModeDir or
// fs.ModeSocket), belongs to uid and has no mode bit outside max. It does
// not follow a symlink.
func checkPerms(path string, typ, max fs.FileMode, uid int) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode().Type() != typ {
		return &PermError{Path: path, Reason: fmt.Sprintf("it is not a %s", typeName(typ))}
	}
	owner, ok := ownerUID(info)
	if !ok {
		return &PermError{Path: path, Reason: "its owner cannot be read"}
	}
	if owner != uid {
		return &PermError{Path: path, Reason: fmt.Sprintf("it belongs to uid %d, not to uid %d", owner, uid)}
	}
	if perm := info.Mode().Perm(); perm&^max != 0 {
		return &PermError{Path: path, Reason: fmt.Sprintf("its mode is %04o, want %04o", perm, max)}
	}
	return nil
}

func typeName(typ fs.FileMode) string {
	switch typ {
	case fs.ModeDir:
		return "directory"
	case fs.ModeSocket:
		return "socket"
	}
	return "regular file"
}

// checkDir checks the session dir: a dir of this user, mode 0700 at most.
func checkDir(dir string, uid int) error {
	return checkPerms(dir, fs.ModeDir, 0o700, uid)
}

// checkSocket checks the socket: a socket of this user, mode 0600 at most.
func checkSocket(path string, uid int) error {
	return checkPerms(path, fs.ModeSocket, 0o600, uid)
}
