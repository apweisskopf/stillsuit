package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"stillsuit/internal/container"
	"stillsuit/internal/miseglobal"
	"stillsuit/internal/misevol"
	"stillsuit/internal/session"
)

// miseVolume is what start step 10 hands to the later steps.
type miseVolume struct {
	// name is the volume the session mounts at container.MiseDir. Empty
	// without a mise config and without global tools.
	name string
	// globalDir is the session dir mise/ that the session mounts at
	// container.MiseConfigDir. Empty without global tools.
	globalDir string
	// project says that the project dir has a mise config.
	project bool
	// release releases the volume lock. It runs once and is nil without a
	// lock.
	release func()
}

// releaseLock releases the volume lock if there is one.
func (m miseVolume) releaseLock() {
	if m.release != nil {
		m.release()
	}
}

// prepareMise is start step 10. The install step gets network,
// as the session does. It reads the host global mise tools first,
// prints and logs the warning for a host file it cannot use, and writes the
// generated files into the session dir. With a mise config in the project
// dir or with global tools it takes the volume lock, creates the volume if
// it is missing, checks if a container uses it, checks the stamp, wipes the
// volume if needed, runs the install step and writes the stamp. The lock
// stays held. The cleanup releases it after a failed start, and step 18
// releases it once the container runs.
//
// On an error it returns the exit code of the start, never 0. A cancelled
// ctx is for the caller to check.
func prepareMise(ctx context.Context, st steps, o Options, s *session.Session, store *misevol.Store, imageID string, files miseglobal.Files, network container.Network, cl *cleanup) (miseVolume, int, error) {
	// A host file with a warning counts as no global tools.
	global, warning, err := miseglobal.Read(files)
	if err != nil {
		return miseVolume{}, 1, err
	}
	if warning != "" {
		fmt.Fprintf(o.Stderr, "stillsuit: warning: %s\n", warning)
		s.Logf("warning: %s", warning)
	}
	hasGlobal := len(global.Tools) > 0
	project := container.HasMiseConfig(s.ProjectPath)
	if !project && !hasGlobal {
		if o.RebuildMise {
			fmt.Fprintln(o.Stderr, "stillsuit: --rebuild-mise: the project dir has no mise config, there is nothing to refill")
			s.Logf("mise: --rebuild-mise without a mise config")
		}
		return miseVolume{}, 0, nil
	}
	var globalDir, installDir string
	if hasGlobal {
		if err := miseglobal.Write(s.Dir, global); err != nil {
			return miseVolume{}, 1, err
		}
		globalDir = filepath.Join(s.Dir, miseglobal.SessionDir)
		installDir = filepath.Join(s.Dir, miseglobal.InstallDir)
		// Names only, never values.
		names := make([]string, 0, len(global.Tools))
		for n := range global.Tools {
			names = append(names, strconv.Quote(n))
		}
		sort.Strings(names)
		s.Logf("mise global tools: file=%s tools=%s", strconv.Quote(global.File), strings.Join(names, ","))
	}
	name := store.VolumeName(s.ProjectPath)
	lock, err := store.Lock(ctx, name, o.Stderr)
	if err != nil {
		return miseVolume{}, 1, err
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			if err := lock.Release(); err != nil {
				s.Logf("mise volume %s: release lock: %v", name, err)
				return
			}
			s.Logf("mise volume %s: lock released", name)
		})
	}
	cl.add("release mise volume lock", func() error { release(); return nil })
	mv := miseVolume{name: name, globalDir: globalDir, project: project, release: release}
	s.Logf("mise volume %s: lock taken", name)

	created, err := store.EnsureVolume(ctx, name, s.ProjectPath)
	if err != nil {
		return mv, 1, err
	}
	if created {
		s.Logf("mise volume %s: created", name)
	}

	users, err := store.InUse(ctx, name)
	if err != nil {
		return mv, 1, err
	}
	if len(users) > 0 {
		used := strings.Join(users, ", ")
		s.Logf("mise volume %s: in use by %s", name, used)
		if o.RebuildMise {
			return mv, 1, fmt.Errorf("--rebuild-mise: container %s uses the mise volume %s, end that session or remove the container first", used, name)
		}
		w := fmt.Sprintf("container %s uses the mise volume %s. The volume is not refilled, the session starts on it as it is", used, name)
		fmt.Fprintf(o.Stderr, "stillsuit: warning: %s\n", w)
		s.Logf("warning: %s", w)
		return mv, 0, nil
	}
	s.Logf("mise volume %s: not in use", name)

	stamp, err := store.ReadStamp(name)
	if err != nil {
		return mv, 1, err
	}
	reason := ""
	switch {
	case stamp == "":
		s.Logf("mise stamp: missing")
		reason = "it has no stamp"
	case stamp != imageID:
		s.Logf("mise stamp: image %s, this start runs %s", stamp, imageID)
		reason = "the image changed"
	default:
		s.Logf("mise stamp: current")
	}
	if o.RebuildMise {
		reason = "--rebuild-mise is given"
	}
	// A volume created just now is as empty as a wiped one.
	if created && o.RebuildMise {
		fmt.Fprintln(o.Stderr, "stillsuit: --rebuild-mise: the mise volume is new and filled for the first time")
		s.Logf("mise volume %s: created, no wipe, %s", name, reason)
	}
	if reason != "" && !created {
		fmt.Fprintf(o.Stderr, "stillsuit: the mise volume is filled again: %s\n", reason)
		if err := store.Wipe(ctx, name, s.ProjectPath); err != nil {
			return mv, 1, err
		}
		s.Logf("mise volume %s: wiped, %s", name, reason)
	}
	if err := store.DeleteStamp(name); err != nil {
		return mv, 1, err
	}

	installName := st.newName()
	// Registered before the run, like the session container.
	cl.add("remove mise install container", func() error { return st.removeContainer(installName) })
	s.Logf("mise install step start name=%s volume=%s", installName, name)
	code, err := st.runInstall(ctx, container.InstallSpec{
		Image:     imageID,
		Workdir:   s.ProjectPath,
		HomeDir:   o.Home,
		Volume:    name,
		Name:      installName,
		SessionID: filepath.Base(s.Dir),
		Network:   network,
		Output:    o.Stderr,

		GlobalDir:       installDir,
		NoProjectConfig: !project,
	})
	s.Logf("mise install step exit code=%d err=%v", code, err)
	if err == nil && code != 0 {
		err = fmt.Errorf("the mise install step failed with exit %d", code)
	}
	if err != nil {
		if code == 0 {
			code = 1
		}
		return mv, code, err
	}
	if err := store.WriteStamp(name, imageID); err != nil {
		return mv, 1, err
	}
	s.Logf("mise stamp written image=%s", imageID)
	return mv, 0, nil
}

// lockPoll is how often step 18 asks podman whether the container runs.
var lockPoll = 100 * time.Millisecond

// releaseWhenRunning is the lock part of start step 18. It releases the
// mise volume lock once podman reports the container as running. It ends
// without a release when runDone is closed first. The caller then
// releases the lock itself. This check does not depend on the dir record,
// which does not run everywhere.
func releaseWhenRunning(ctx context.Context, running func(context.Context, string) (bool, error), name string, mv miseVolume, runDone <-chan struct{}) {
	for {
		ok, err := running(ctx, name)
		if err == nil && ok {
			mv.releaseLock()
			return
		}
		select {
		case <-runDone:
			return
		case <-ctx.Done():
			return
		case <-time.After(lockPoll):
		}
	}
}

// pruneAfterBuild removes the mise volumes with a stale stamp after an
// image build. A failure is a warning and never ends the start.
func pruneAfterBuild(ctx context.Context, st steps, o Options, s *session.Session, store *misevol.Store) {
	err := st.pruneMise(ctx, store, misevol.PruneOptions{Stderr: o.Stderr, Logf: s.Logf})
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return
	}
	w := fmt.Sprintf("prune mise volumes: %v", err)
	// Each failed removal got its own warning already.
	var notRemoved *misevol.NotRemovedError
	if errors.As(err, &notRemoved) {
		s.Logf("warning: %s", w)
		return
	}
	fmt.Fprintf(o.Stderr, "stillsuit: warning: %s\n", w)
	s.Logf("warning: %s", w)
}
