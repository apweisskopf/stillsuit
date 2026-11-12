package misevol

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// PruneOptions is the input to Prune.
type PruneOptions struct {
	// Command is set by the prune command. It also removes a volume whose
	// project dir is gone, and it prints a line for a volume in use.
	Command bool
	// Stderr gets one line per removed volume and one per warning. Nil
	// discards them.
	Stderr io.Writer
	// Logf gets the same lines without the "stillsuit: " prefix, and a
	// line for each skipped volume. Nil discards them.
	Logf func(format string, args ...any)
}

// Prune removes each mise volume with a stale stamp, and with
// o.Command also each one whose project dir is gone. Per volume:
//
//   - a held lock skips it, Prune never waits
//   - a stale stamp is checked again against a new image list
//   - a volume to remove that a container uses stays
//   - podman volume rm runs without --force
//   - after the removal the stamp file goes, then the lock file while held
//
// A stamp file with no volume is deleted too. Prune returns an error when
// podman cannot list the volumes or images, or when a removal fails for
// another reason than use. Each failed removal also gets a warning. The
// error for failed removals is a *NotRemovedError.
func (s *Store) Prune(ctx context.Context, o PruneOptions) error {
	p := pruner{s: s, o: o}
	vols, err := s.Podman.Volumes(ctx, s.LabelKey)
	if err != nil {
		return fmt.Errorf("list mise volumes: %w", err)
	}
	live, err := s.liveIDs(ctx)
	if err != nil {
		return fmt.Errorf("list images: %w", err)
	}
	listed := map[string]bool{}
	for _, v := range vols {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !s.validName(v.Name) {
			p.log("mise volume %s: not a mise volume name, skipped", showPath(v.Name))
			continue
		}
		listed[v.Name] = true
		p.volume(ctx, v.Name, v.Labels[s.LabelKey], live)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	p.orphans(ctx, listed)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if p.failed > 0 {
		return &NotRemovedError{Count: p.failed}
	}
	return nil
}

// NotRemovedError is the Prune error when removals failed. Each failed
// removal already got its own warning.
type NotRemovedError struct {
	// Count is the number of volumes and files that stay.
	Count int
}

func (e *NotRemovedError) Error() string {
	return fmt.Sprintf("prune: %d mise volumes or files could not be removed", e.Count)
}

type pruner struct {
	s      *Store
	o      PruneOptions
	failed int
}

func (p *pruner) log(format string, args ...any) {
	if p.o.Logf != nil {
		p.o.Logf(format, args...)
	}
}

// say prints the line on stderr and logs it.
func (p *pruner) say(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if p.o.Stderr != nil {
		fmt.Fprintf(p.o.Stderr, "stillsuit: %s\n", msg)
	}
	p.log("%s", msg)
}

func (p *pruner) warn(format string, args ...any) {
	p.failed++
	p.say("warning: "+format, args...)
}

// volume prunes one listed volume.
func (p *pruner) volume(ctx context.Context, name, project string, live map[string]bool) {
	what := name + " of " + showPath(project)
	l, err := p.s.TryLock(name)
	if err != nil {
		p.warn("cannot prune mise volume %s: %v", what, err)
		return
	}
	if l == nil {
		p.log("mise volume %s: lock held, skipped", what)
		return
	}
	defer l.Release()

	stamp, err := p.s.ReadStamp(name)
	if err != nil {
		p.warn("cannot prune mise volume %s: %v", what, err)
		return
	}
	remove := p.o.Command && projectGone(project)
	if !remove && isStale(stamp, live) {
		// A start may have built an image and written its stamp after
		// the image list. The stamp cannot change while the lock is held,
		// so a new list settles it.
		live, err = p.s.liveIDs(ctx)
		if err != nil {
			if ctx.Err() == nil {
				p.warn("cannot prune mise volume %s: list images: %v", what, err)
			}
			return
		}
		remove = isStale(stamp, live)
	}
	if !remove {
		return
	}
	users, err := p.s.InUse(ctx, name)
	if err != nil {
		if ctx.Err() == nil {
			p.warn("cannot prune mise volume %s: %v", what, err)
		}
		return
	}
	if len(users) > 0 {
		p.inUse(what)
		return
	}
	err = p.s.Podman.VolumeRemove(ctx, name)
	switch {
	case errors.Is(err, ErrVolumeInUse):
		p.inUse(what)
		return
	case errors.Is(err, ErrNoSuchVolume):
		// Removed by hand in the meantime. Its files go all the same.
		p.log("mise volume %s: already gone", what)
	case err != nil:
		if ctx.Err() == nil {
			p.warn("cannot remove mise volume %s: %v", what, err)
		}
		return
	default:
		p.say("removed mise volume %s", what)
	}
	p.deleteFiles(name, l)
}

func (p *pruner) inUse(what string) {
	if p.o.Command {
		p.say("mise volume %s is in use, kept", what)
		return
	}
	p.log("mise volume %s is in use, kept", what)
}

// deleteFiles deletes the stamp file, then the lock file while l holds it.
// A start that waits for the lock then finds the file gone and locks a new
// one.
func (p *pruner) deleteFiles(name string, l *Lock) {
	if err := p.s.DeleteStamp(name); err != nil {
		p.warn("%v", err)
		return
	}
	if err := removeFile(l.Path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		p.warn("delete mise volume lock: %v", err)
	}
}

// orphans deletes the stamp files that have no volume, and their lock
// files.
func (p *pruner) orphans(ctx context.Context, listed map[string]bool) {
	entries, err := os.ReadDir(p.s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		p.warn("cannot read %s: %v", p.s.Dir, err)
		return
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".stamp")
		if !ok || !p.s.validName(name) || listed[name] {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		p.orphan(ctx, name)
	}
}

func (p *pruner) orphan(ctx context.Context, name string) {
	l, err := p.s.TryLock(name)
	if err != nil {
		p.warn("cannot delete the stamp of mise volume %s: %v", name, err)
		return
	}
	if l == nil {
		p.log("mise volume %s: lock held, stamp kept", name)
		return
	}
	defer l.Release()
	// A start may have created the volume since the listing. Or it has
	// no label. Either way its stamp stays.
	ok, err := p.s.Podman.VolumeExists(ctx, name)
	if err != nil {
		if ctx.Err() == nil {
			p.warn("cannot delete the stamp of mise volume %s: %v", name, err)
		}
		return
	}
	if ok {
		return
	}
	p.log("deleted the stamp of mise volume %s, which does not exist", name)
	p.deleteFiles(name, l)
}

// projectGone reports whether the project dir does not exist. Only an
// absolute path counts. A stat error other than "not found" keeps the
// volume.
func projectGone(project string) bool {
	if !filepath.IsAbs(project) {
		return false
	}
	_, err := os.Lstat(project)
	return errors.Is(err, os.ErrNotExist)
}
