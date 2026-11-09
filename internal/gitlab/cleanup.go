package gitlab

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"stillsuit/internal/session"
)

// orphaned is session.Orphaned: the dead-session rule of the sweep. It is
// false for every session on a system without file locks. Tests replace
// it.
var orphaned = session.Orphaned

// cleanup goes through the token records of other sessions, before the
// mint:
//
//   - an expired record is deleted without a call, whatever the session
//     state and the host
//   - a record for another host is skipped, there is no host token for it.
//     The record host must equal the configured host as loaded, context
//     root included, so a revoke never goes to another base URL than its
//     mint
//   - a record of a live session is skipped
//   - a record of a dead session is revoked, and deleted on success
//   - a temp file of a record write older than 1 minute is deleted
//
// Errors never stop the start. Each failure gets one warning line and the
// record stays. A token without a record is never touched.
func cleanup(ctx context.Context, cfg Config, c *client) {
	if err := removeStaleTemps(cfg.Home, cfg.now()); err != nil {
		warn(cfg, fmt.Sprintf("gitlab: cleanup: temp files: %v", err))
	}
	stems, err := recordStems(cfg.Home)
	if err != nil {
		warn(cfg, fmt.Sprintf("gitlab: cleanup: %v", err))
		return
	}
	for _, stem := range stems {
		// The session of the record is the session of every record with
		// the same session id, so a live session keeps all its records.
		id, _ := splitStem(stem)
		if id == cfg.SessionID {
			continue
		}
		r, err := readRecord(recordPath(cfg.Home, stem), stem)
		if errors.Is(err, fs.ErrNotExist) {
			// Deleted by a parallel start.
			continue
		}
		if err != nil {
			warn(cfg, fmt.Sprintf("gitlab: cleanup: token record %s.json kept, cannot read it: %v", clean(stem), err))
			continue
		}
		if r.expired(cfg.now()) {
			if err := removeRecord(cfg.Home, stem); err != nil {
				warn(cfg, fmt.Sprintf("gitlab: cleanup name=%s id=%s expired, delete record failed: %v", r.Name, r.idText(), err))
				continue
			}
			fmt.Fprintf(cfg.Log, "gitlab: cleanup name=%s id=%s expired %s, record deleted\n", r.Name, r.idText(), r.ExpiresAt)
			continue
		}
		if r.Host != cfg.GitLab.Loaded() || !orphaned(cfg.Home, id) {
			continue
		}
		ids, err := revokeRecord(ctx, c, r)
		if err == nil && len(ids) > 0 {
			err = removeRecord(cfg.Home, stem)
		}
		if err := logRevoke(cfg.Log, "cleanup", r, ids, err); err != nil {
			fmt.Fprintf(cfg.Stderr, "stillsuit: warning: %s\n", err)
		}
	}
}
