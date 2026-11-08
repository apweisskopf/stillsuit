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
	return DirItem{Path: currentrepo.EscapePath(currentrepo.Tilde(path, home)), Mode: dirMode, Role: role}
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
