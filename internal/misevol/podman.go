package misevol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Volume is a mise volume as podman lists it.
type Volume struct {
	Name   string
	Labels map[string]string
}

// Podman is the podman calls of this package. ExecPodman runs the real
// podman. Tests use a fake.
type Podman interface {
	// VolumeExists reports whether the volume exists.
	VolumeExists(ctx context.Context, name string) (bool, error)
	// VolumeCreate creates the volume with one label.
	VolumeCreate(ctx context.Context, name, labelKey, labelValue string) error
	// VolumeRemove removes the volume without --force. It returns
	// ErrVolumeInUse when a container uses it and ErrNoSuchVolume when it
	// does not exist.
	VolumeRemove(ctx context.Context, name string) error
	// Volumes lists the volumes that carry the label key.
	Volumes(ctx context.Context, labelKey string) ([]Volume, error)
	// ContainersUsing returns the names of the containers that use the
	// volume, also those that do not run.
	ContainersUsing(ctx context.Context, volume string) ([]string, error)
	// ImageIDs returns the full ids of the images with a tag in repo.
	ImageIDs(ctx context.Context, repo string) ([]string, error)
}

var (
	// ErrVolumeInUse means podman refused to remove a volume that a
	// container uses.
	ErrVolumeInUse = errors.New("volume is in use")
	// ErrNoSuchVolume means the volume does not exist.
	ErrNoSuchVolume = errors.New("no such volume")
)

// ExecPodman runs the podman on PATH.
type ExecPodman struct{}

// run runs podman and returns its stdout. The error holds the podman
// stderr.
func (ExecPodman) run(ctx context.Context, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "podman", args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, &podmanError{args: args, err: err, stderr: strings.TrimSpace(stderr.String())}
	}
	return stdout.Bytes(), nil
}

type podmanError struct {
	args   []string
	err    error
	stderr string
}

func (e *podmanError) Error() string {
	msg := fmt.Sprintf("podman %s: %v", strings.Join(e.args, " "), e.err)
	if e.stderr != "" {
		msg += ":\n" + e.stderr
	}
	return msg
}

func (e *podmanError) Unwrap() error { return e.err }

func (p ExecPodman) VolumeExists(ctx context.Context, name string) (bool, error) {
	_, err := p.run(ctx, "volume", "exists", name)
	if err == nil {
		return true, nil
	}
	// Exit 1 means the volume does not exist. Anything else is an error.
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func (p ExecPodman) VolumeCreate(ctx context.Context, name, labelKey, labelValue string) error {
	_, err := p.run(ctx, "volume", "create", "--label", labelKey+"="+labelValue, name)
	return err
}

func (p ExecPodman) VolumeRemove(ctx context.Context, name string) error {
	_, err := p.run(ctx, "volume", "rm", name)
	var pe *podmanError
	if errors.As(err, &pe) {
		switch {
		case strings.Contains(pe.stderr, "volume is being used"):
			return fmt.Errorf("%w: %v", ErrVolumeInUse, err)
		case strings.Contains(pe.stderr, "no such volume"):
			return fmt.Errorf("%w: %v", ErrNoSuchVolume, err)
		}
	}
	return err
}

func (p ExecPodman) Volumes(ctx context.Context, labelKey string) ([]Volume, error) {
	out, err := p.run(ctx, "volume", "ls", "--filter", "label="+labelKey, "--format", "json")
	if err != nil {
		return nil, err
	}
	var vols []Volume
	if err := json.Unmarshal(out, &vols); err != nil {
		return nil, fmt.Errorf("podman volume ls: %w", err)
	}
	return vols, nil
}

func (p ExecPodman) ContainersUsing(ctx context.Context, volume string) ([]string, error) {
	out, err := p.run(ctx, "ps", "-a", "--filter", "volume="+volume, "--format", "{{.Names}}")
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

func (p ExecPodman) ImageIDs(ctx context.Context, repo string) ([]string, error) {
	out, err := p.run(ctx, "images", "--no-trunc", "--format", "{{.Repository}}\t{{.Tag}}\t{{.ID}}")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			continue
		}
		// podman shows a local image as localhost/<name>.
		if strings.TrimPrefix(f[0], "localhost/") != repo || f[1] == "<none>" {
			continue
		}
		ids = append(ids, normID(f[2]))
	}
	return ids, nil
}

// normID drops the sha256: prefix that the listing shows and inspect does
// not.
func normID(id string) string {
	return strings.TrimPrefix(strings.TrimSpace(id), "sha256:")
}
