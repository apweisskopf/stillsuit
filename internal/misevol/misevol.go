// Package misevol keeps the mise volume of a project dir: its name and
// label, the stamp file on the host, the host lock and prune. It runs no
// container. internal/app owns the order of the steps at start.
package misevol

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"stillsuit/internal/session"
)

// Config names the volumes, their label, the image repo of the stale rule
// and the dir of the lock and stamp files. Tests use TestConfig, so they
// never touch a real volume or a real stamp.
type Config struct {
	// NamePrefix starts each volume name. 12 hex chars follow.
	NamePrefix string
	// LabelKey is the volume label that holds the resolved project dir.
	LabelKey string
	// ImageRepo is the image repo of the stale rule. A stamp is fresh
	// while an image with a tag in this repo has its id.
	ImageRepo string
	// Dir holds the lock and stamp files. It is mode 0700.
	Dir string
}

// DefaultConfig is the config of a real run.
func DefaultConfig(homeDir string) Config {
	return Config{
		NamePrefix: "stillsuit-mise-",
		LabelKey:   "stillsuit.mise.project",
		ImageRepo:  "stillsuit",
		Dir:        filepath.Join(session.StateDir(homeDir), "mise"),
	}
}

// TestConfig is the config for tests, with dir as the lock and stamp dir.
// It matches the stillsuit-test: images of the integration tests.
func TestConfig(dir string) Config {
	return Config{
		NamePrefix: "stillsuit-test-mise-",
		LabelKey:   "stillsuit-test.mise.project",
		ImageRepo:  "stillsuit-test",
		Dir:        dir,
	}
}

// Store works on the mise volumes of one Config.
type Store struct {
	Config
	Podman Podman
}

// New returns a Store. A nil p means the real podman.
func New(c Config, p Podman) *Store {
	if p == nil {
		p = ExecPodman{}
	}
	return &Store{Config: c, Podman: p}
}

// hexLen is the number of hex chars after the name prefix.
const hexLen = 12

// VolumeName returns the volume name of a project dir. projectDir must be
// the resolved project dir, the path that MISE_TRUSTED_CONFIG_PATHS gets.
func (s *Store) VolumeName(projectDir string) string {
	sum := sha256.Sum256([]byte(projectDir))
	return s.NamePrefix + hex.EncodeToString(sum[:])[:hexLen]
}

// validName reports whether name is the prefix and 12 lowercase hex
// chars. Only such names become file names in Dir.
func (s *Store) validName(name string) bool {
	rest, ok := strings.CutPrefix(name, s.NamePrefix)
	if !ok || len(rest) != hexLen {
		return false
	}
	for _, c := range rest {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// file returns the path of the volume's file with ext in Dir.
func (s *Store) file(name, ext string) (string, error) {
	if !s.validName(name) {
		return "", fmt.Errorf("mise volume: bad name %q", name)
	}
	return filepath.Join(s.Dir, name+ext), nil
}

// LockPath returns the lock file of the volume.
func (s *Store) LockPath(name string) (string, error) { return s.file(name, ".lock") }

// StampPath returns the stamp file of the volume.
func (s *Store) StampPath(name string) (string, error) { return s.file(name, ".stamp") }

// ReadStamp returns the image id in the stamp of the volume. It returns ""
// and no error when there is no stamp.
func (s *Store) ReadStamp(name string) (string, error) {
	path, err := s.StampPath(name)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read mise stamp: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// WriteStamp writes imageID as the stamp of the volume. It writes a temp
// file and renames it, so a reader never sees half a stamp.
func (s *Store) WriteStamp(name, imageID string) error {
	path, err := s.StampPath(name)
	if err != nil {
		return err
	}
	imageID = normID(imageID)
	if imageID == "" || strings.ContainsAny(imageID, " \t\r\n") {
		return fmt.Errorf("mise stamp: bad image id %q", imageID)
	}
	if err := session.EnsurePrivateDir(s.Dir); err != nil {
		return fmt.Errorf("write mise stamp: %w", err)
	}
	f, err := os.CreateTemp(s.Dir, ".stamp-")
	if err != nil {
		return fmt.Errorf("write mise stamp: %w", err)
	}
	_, werr := f.WriteString(imageID + "\n")
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("write mise stamp: %w", err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("write mise stamp: %w", err)
	}
	return nil
}

// DeleteStamp deletes the stamp of the volume. No stamp is no error.
func (s *Store) DeleteStamp(name string) error {
	path, err := s.StampPath(name)
	if err != nil {
		return err
	}
	if err := removeFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete mise stamp: %w", err)
	}
	return nil
}

// removeFile is os.Remove. Tests replace it to see the order of deletes.
var removeFile = os.Remove

// liveIDs returns the ids of the images with a tag in ImageRepo.
func (s *Store) liveIDs(ctx context.Context) (map[string]bool, error) {
	ids, err := s.Podman.ImageIDs(ctx, s.ImageRepo)
	if err != nil {
		return nil, err
	}
	live := make(map[string]bool, len(ids))
	for _, id := range ids {
		live[normID(id)] = true
	}
	return live, nil
}

// isStale is the stale rule: no live image has the stamp id. A missing
// stamp is stale.
func isStale(stamp string, live map[string]bool) bool {
	return stamp == "" || !live[normID(stamp)]
}

// Stale reports whether the stamp of the volume is stale: no existing
// image with a tag in ImageRepo has its id. A missing stamp is stale.
func (s *Store) Stale(ctx context.Context, name string) (bool, error) {
	stamp, err := s.ReadStamp(name)
	if err != nil {
		return false, err
	}
	live, err := s.liveIDs(ctx)
	if err != nil {
		return false, err
	}
	return isStale(stamp, live), nil
}

// EnsureVolume creates the volume with its label when it does not exist.
// It reports whether it created the volume. The error names the volume and
// holds the podman stderr.
func (s *Store) EnsureVolume(ctx context.Context, name, projectDir string) (bool, error) {
	ok, err := s.Podman.VolumeExists(ctx, name)
	if err != nil {
		return false, fmt.Errorf("check mise volume %s: %w", name, err)
	}
	if ok {
		return false, nil
	}
	return true, s.create(ctx, name, projectDir)
}

func (s *Store) create(ctx context.Context, name, projectDir string) error {
	if err := s.Podman.VolumeCreate(ctx, name, s.LabelKey, projectDir); err != nil {
		return fmt.Errorf("create mise volume %s: %w", name, err)
	}
	return nil
}

// InUse returns the names of the containers that use the volume.
func (s *Store) InUse(ctx context.Context, name string) ([]string, error) {
	names, err := s.Podman.ContainersUsing(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("check if mise volume %s is in use: %w", name, err)
	}
	return names, nil
}

// Wipe removes the volume without --force and creates it again with its
// label. A volume that is already gone is created. The caller holds the
// lock and has checked that no container uses the volume.
func (s *Store) Wipe(ctx context.Context, name, projectDir string) error {
	if err := s.Podman.VolumeRemove(ctx, name); err != nil && !errors.Is(err, ErrNoSuchVolume) {
		return fmt.Errorf("remove mise volume %s: %w", name, err)
	}
	return s.create(ctx, name, projectDir)
}

// showPath returns path for a message. A path with a space at an end, or
// a character that is not printable, is quoted.
func showPath(path string) string {
	if path == "" || strings.TrimSpace(path) != path {
		return strconv.Quote(path)
	}
	for _, r := range path {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return strconv.Quote(path)
		}
	}
	return path
}
