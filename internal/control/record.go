package control

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"

	"stillsuit/internal/session"
)

// Record is session.json. It holds no secret. The counts are not in it,
// they change during the session and come over the socket.
type Record struct {
	// ID is the session id, the name of the session dir.
	ID string `json:"id"`
	// Project is the project dir, resolved.
	Project string `json:"project"`
	// AddedDirs are the added dirs, resolved.
	AddedDirs []string `json:"added_dirs"`
	// Started is the start time.
	Started time.Time `json:"started"`
	// Version is the stillsuit version of the session.
	Version string `json:"version"`
}

// WriteRecord writes session.json into the session dir, mode 0600. It is
// written once. A record that is already there is an error.
func WriteRecord(dir string, r Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, RecordName), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// The umask can only take bits away. Chmod makes the mode exact.
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

// ReadRecord reads session.json of a session dir. Fields it does not know
// are ignored, so the version of another stillsuit can still be read.
func ReadRecord(dir string) (Record, error) {
	b, err := os.ReadFile(filepath.Join(dir, RecordName))
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, err
	}
	return r, nil
}

// Info is one session found by Sessions.
type Info struct {
	// Dir is the session dir.
	Dir    string
	Record Record
	// Running is the lock probe of the sweep, see session.Running.
	Running bool
}

// Sessions returns the sessions under the home dir that have a record,
// newest first. Running tells live sessions from dead ones. A dir without
// session.json, or with one that cannot be read, is left out: it is from a
// stillsuit without a control channel, or the session is just being
// created. Sessions never deletes anything.
func Sessions(homeDir string) ([]Info, error) {
	base := session.SessionsDir(homeDir)
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Info
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(base, e.Name())
		r, err := ReadRecord(dir)
		if err != nil {
			continue
		}
		// The dir name is the id. A record cannot claim another one.
		r.ID = e.Name()
		out = append(out, Info{Dir: dir, Record: r, Running: session.Running(dir)})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Record.Started.After(out[j].Record.Started)
	})
	return out, nil
}
