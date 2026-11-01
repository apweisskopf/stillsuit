package gitlab

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"stillsuit/internal/session"
)

// record is the token record of one session. It holds the token id, never
// the token. A pending record has no id yet.
type record struct {
	Session   string `json:"session"`
	Host      string `json:"host"`
	Name      string `json:"name"`
	ExpiresAt string `json:"expires_at"`
	ID        int64  `json:"id,omitempty"`
}

// dateLayout is the format of expires_at.
const dateLayout = "2006-01-02"

// RecordsDir returns the dir of the token records. It is outside the
// session dir, so a record can outlive a session whose revoke failed.
func RecordsDir(homeDir string) string {
	return filepath.Join(session.StateDir(homeDir), "gitlab-tokens")
}

func recordPath(homeDir, id string) string {
	return filepath.Join(RecordsDir(homeDir), id+".json")
}

// tokenName is the token name of a session.
func tokenName(sessionID string) string {
	return "stillsuit-" + sessionID
}

// expired reports whether the token has ended: today in UTC is on or
// after its expiry date.
func (r record) expired(now time.Time) bool {
	return now.UTC().Format(dateLayout) >= r.ExpiresAt
}

// idText is the id for log lines, "none" for a pending record.
func (r record) idText() string {
	if r.ID == 0 {
		return "none"
	}
	return fmt.Sprint(r.ID)
}

// writeRecord writes the record of r.Session, mode 0600, in a dir with
// mode 0700. It writes a temp file in the same dir and renames it, so a
// reader never sees half a record.
func writeRecord(homeDir string, r record) error {
	dir := RecordsDir(homeDir)
	if err := session.EnsurePrivateDir(dir); err != nil {
		return err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	// The temp name does not end in .json, so the cleanup skips it.
	f, err := os.CreateTemp(dir, "."+r.Session+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Chmod(0o600)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, recordPath(homeDir, r.Session))
	}
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("write token record: %w", err)
	}
	return nil
}

// readRecord reads and checks one record file. id is the session id from
// the file name.
func readRecord(path, id string) (record, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return record{}, err
	}
	var r record
	if err := json.Unmarshal(b, &r); err != nil {
		return record{}, fmt.Errorf("parse: %w", err)
	}
	switch {
	case r.Session != id:
		return record{}, fmt.Errorf("session %q does not match the file name", clean(r.Session))
	case r.Host == "":
		return record{}, errors.New("no host")
	case r.Name != tokenName(id):
		return record{}, fmt.Errorf("name %q is not %s", clean(r.Name), tokenName(id))
	case r.ID < 0:
		return record{}, errors.New("negative id")
	}
	if _, err := time.Parse(dateLayout, r.ExpiresAt); err != nil {
		return record{}, fmt.Errorf("bad expires_at %q", clean(r.ExpiresAt))
	}
	return r, nil
}

// removeRecord deletes the record of a session. A record that is already
// gone, for example deleted by a parallel start, counts as deleted.
func removeRecord(homeDir, id string) error {
	if err := os.Remove(recordPath(homeDir, id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// staleTempAge is the age from which a temp file of a record write counts
// as left over from a crashed write.
const staleTempAge = time.Minute

// removeStaleTemps deletes the temp files of record writes, .<id>.tmp-*,
// that are older than staleTempAge. A younger one may belong to a write in
// progress.
func removeStaleTemps(homeDir string, now time.Time) error {
	dir := RecordsDir(homeDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(name, ".") || !strings.Contains(name, ".tmp-") {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if now.Sub(info.ModTime()) <= staleTempAge {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// recordIDs returns the session ids of all record files.
func recordIDs(homeDir string) ([]string, error) {
	entries, err := os.ReadDir(RecordsDir(homeDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(name, ".json"))
	}
	return ids, nil
}
