package app

import (
	"context"
	"encoding/json"

	"stillsuit/internal/control"
	"stillsuit/internal/currentrepo"
)

// Roles of a dir in the list.
const (
	// DirProject is the project dir.
	DirProject = "project"
	// DirAdded is a dir from --add-dir.
	DirAdded = "added"
)

// dirMode is the mode of every dir. All dirs are mounted read-write.
const dirMode = "rw"

// DirItem is one line of the dir list.
type DirItem struct {
	// Path is the dir with the home dir written as ~, already escaped.
	Path string `json:"path"`
	Mode string `json:"mode"`
	// Role is DirProject or DirAdded.
	Role string `json:"role"`
	// Abs is the resolved path as it is on the host, not escaped. The
	// remove menu sends it back, so a path with odd characters still matches.
	Abs string `json:"abs"`
}

// DirAddArgs is the payload of add dir. Paths are resolved, absolute paths.
type DirAddArgs struct {
	Paths []string `json:"paths"`
}

// DirRemoveArgs is the payload of remove dir. Paths are absolute. A path
// that no longer exists on the host is as written.
type DirRemoveArgs struct {
	Paths []string `json:"paths"`
}

// Outcomes of one dir of add dir.
const (
	// DirOutcomeMounted is a dir that got a mount.
	DirOutcomeMounted = "mounted"
	// DirOutcomeSame is a dir equal to the project dir or an added dir.
	DirOutcomeSame = "same"
	// DirOutcomeCovered is a dir inside the project dir or a dir with a
	// mount of its own. DirAddItem.By names that dir.
	DirOutcomeCovered = "covered"
)

// DirAddItem is the answer for one path of add dir.
type DirAddItem struct {
	// Path is the dir with the home dir written as ~, already escaped.
	Path string `json:"path"`
	// Abs is the resolved path for the claude hint, not escaped.
	Abs     string `json:"abs"`
	Outcome string `json:"outcome"`
	// By is the outer dir of DirOutcomeCovered, written like Path.
	By string `json:"by,omitempty"`
	// Hint says whether the command prints the claude hint. It is false for
	// the project dir.
	Hint bool `json:"hint"`
}

// DirAddResult is the result of add dir, one item per path in the given
// order.
type DirAddResult struct {
	Dirs []DirAddItem `json:"dirs"`
}

// DirRemoveItem is the answer for one path of remove dir.
type DirRemoveItem struct {
	// Path is the dir with the home dir written as ~, already escaped.
	Path string `json:"path"`
	// Gone says that the mount was gone already and the dir only lost its
	// line.
	Gone bool `json:"gone,omitempty"`
	// Dropped are the dirs from --add-dir with no mount of their own that
	// lost their line with this dir, written like Path.
	Dropped []string `json:"dropped,omitempty"`
}

// DirRemoveResult is the result of remove dir, one item per path in the
// order removed.
type DirRemoveResult struct {
	Dirs []DirRemoveItem `json:"dirs"`
}

// dirKind is the session side of the dir kind. It only lists, the dirs are
// fixed at start.
type dirKind struct {
	items []DirItem
}

// newDirKind returns the dir kind for the project dir and the planned added
// dirs. The project dir comes first. An added dir that equals the project
// dir has no line, planAddedDirs marks it with no claude arg. A dir inside
// the project dir or inside another added dir has a line.
func newDirKind(project, home string, added []AddedDir) *dirKind {
	k := &dirKind{items: []DirItem{dirItem(project, home, DirProject)}}
	for _, d := range added {
		if d.ClaudeArg {
			k.items = append(k.items, dirItem(d.Path, home, DirAdded))
		}
	}
	return k
}

func dirItem(path, home, role string) DirItem {
	return DirItem{Path: currentrepo.EscapePath(currentrepo.Tilde(path, home)), Mode: dirMode, Role: role, Abs: path}
}

func (k *dirKind) Add(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, control.UsageError("dirs cannot be changed in a running session yet")
}

func (k *dirKind) Remove(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, control.UsageError("dirs cannot be changed in a running session yet")
}

func (k *dirKind) List() (json.RawMessage, error) { return json.Marshal(k.items) }

// Count is the number of added dirs. The project dir does not count.
func (k *dirKind) Count() (int, bool) {
	n := len(k.items) - 1
	return n, n > 0
}
