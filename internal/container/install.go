package container

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"

	"stillsuit/internal/session"
)

// MiseDir is the mise data dir in the image. The mise volume of a project
// dir is mounted there.
const MiseDir = "/opt/mise"

// MiseConfigDir is where the generated global mise config is mounted, read
// only, in the install step and in the session. The mount is outside HOME,
// so ~/.config stays an ordinary dir of the developer.
const MiseConfigDir = "/etc/stillsuit/mise"

// InstallSpec describes one run of the mise install step. It runs
// `mise install` into the mise volume before the session starts. It gets
// no session secret, no added dir and no file of the session dir.
type InstallSpec struct {
	// Image is the full image ID from image.EnsureImage. The session runs
	// the same ID.
	Image string
	// Workdir is the resolved project dir. It is mounted read-only at the
	// same path.
	Workdir string
	// HomeDir is the host home path. It becomes HOME in the container, an
	// empty volume as in the session.
	HomeDir string
	// Volume is the mise volume of the project dir. It is mounted
	// read-write at MiseDir.
	Volume string
	// GlobalDir is the host dir with the generated global mise config and
	// the lockfile copy, session mise-install/. It is mounted read-only at
	// MiseConfigDir, and MISE_CONFIG_DIR points to it. Empty without
	// global tools, then neither is set.
	GlobalDir string
	// NoProjectConfig says that the project dir has no mise config. It
	// only picks the lock hint, so a zero value gives the project hint.
	NoProjectConfig bool
	// UID and GID run the container process. RunInstall fills them from
	// the host user if both are 0.
	UID, GID int
	// Platform sets the Linux specific args. RunInstall fills it from the
	// host if it is the zero value.
	Platform Platform
	// Name is the container name. internal/app sets it and registers the
	// container for removal before the run.
	Name string
	// SessionID goes into the LabelSession label, so the sweep removes a
	// container left by a crashed start.
	SessionID string
	// Output gets the stdout and the stderr of the container.
	Output io.Writer
}

// volumeName is what podman accepts as a volume name. It also keeps ':'
// and ',' out of the -v value.
var volumeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func checkVolumeName(name string) error {
	if !volumeName.MatchString(name) {
		return fmt.Errorf("container: bad volume name %q", name)
	}
	return nil
}

// BuildInstallArgs builds the `podman run` args of the mise install step.
// It is pure. hostEnv is the host environment in os.Environ form. Only
// HOME, the mise trust, ceiling, locked and config dir vars and the
// upstream proxy vars reach the container.
func BuildInstallArgs(spec InstallSpec, hostEnv []string) (Built, error) {
	if spec.Image == "" {
		return Built{}, errors.New("container: image is empty")
	}
	if spec.Name == "" {
		return Built{}, errors.New("container: name is empty")
	}
	for _, p := range []string{spec.Workdir, spec.HomeDir} {
		if err := CheckPath(p); err != nil {
			return Built{}, err
		}
	}
	if err := checkVolumeName(spec.Volume); err != nil {
		return Built{}, err
	}

	// The same trust and ceiling rules as the start install in the
	// session. The ceiling keeps mise from loading, and so trusting, a
	// config above the project dir.
	env := map[string]string{
		"HOME":                      spec.HomeDir,
		"MISE_TRUSTED_CONFIG_PATHS": spec.Workdir,
		"MISE_CEILING_PATHS":        filepath.Dir(spec.Workdir),
		// mise installs from mise.lock and never writes it. The project
		// dir is read-only here, and a lockfile write would fail.
		"MISE_LOCKED": "1",
	}
	addProxyEnv(env, hostMap(hostEnv))
	var globalMount string
	if spec.GlobalDir != "" {
		var err error
		globalMount, err = mountArg(session.Mount{Host: spec.GlobalDir, Container: MiseConfigDir, ReadOnly: true})
		if err != nil {
			return Built{}, err
		}
		// mise loads config.toml there as its global config. It trusts it
		// without MISE_TRUSTED_CONFIG_PATHS, and the ceiling does not
		// block it.
		env["MISE_CONFIG_DIR"] = MiseConfigDir
	}

	// The run settings of the session, without -i and -t.
	args := []string{"run", "--rm", "--init", "--userns=keep-id",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--http-proxy=false",
		"--name", spec.Name}
	if spec.SessionID != "" {
		args = append(args, "--label", LabelSession+"="+spec.SessionID)
	}
	if spec.UID != 0 || spec.GID != 0 {
		args = append(args, "--user", fmt.Sprintf("%d:%d", spec.UID, spec.GID))
	}
	args = append(args, NetworkArgs(spec.Platform)...)
	args = append(args, "--workdir", spec.Workdir)
	// No nocopy on the volume. On its first mount podman gives the empty
	// volume the owner and mode of the image dir, which is 0777. So the
	// run user can write it.
	args = append(args,
		"--mount", "type=volume,destination="+spec.HomeDir+",U=true",
		"-v", spec.Workdir+":"+spec.Workdir+":ro",
		"-v", spec.Volume+":"+MiseDir)
	if globalMount != "" {
		args = append(args, "-v", globalMount)
	}
	args = append(args, envArgs(env)...)
	args = append(args, spec.Image, "mise", "install")
	return Built{Args: args, Env: env}, nil
}

// RunInstall runs the mise install step and waits for it to end. It
// returns 0 and no error on success. Otherwise it returns the exit code
// for stillsuit and an error:
//   - podman exit 125, 126 or 127 gives that code and the podman error
//   - a mise exit code above 128 means a signal and passes through
//   - any other mise exit code gives ExitMise, and the output gets the
//     hint line that fits, see LockHint
func RunInstall(ctx context.Context, spec InstallSpec) (int, error) {
	if spec.UID == 0 && spec.GID == 0 {
		spec.UID, spec.GID = os.Getuid(), os.Getgid()
	}
	if spec.Platform == (Platform{}) {
		spec.Platform = HostPlatform(ctx)
	}
	built, err := BuildInstallArgs(spec, os.Environ())
	if err != nil {
		return 0, err
	}
	cmd := exec.Command("podman", built.Args...)
	cmd.Env = os.Environ()
	for k, v := range built.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	// No stdin. Both outputs go to one writer, the stderr of stillsuit.
	cmd.Stdout, cmd.Stderr = spec.Output, spec.Output
	code, err := installExit(runPodman(ctx, cmd, spec.Name))
	if err != nil && code == ExitMise && spec.Output != nil {
		fmt.Fprintln(spec.Output, LockHint(!spec.NoProjectConfig, spec.GlobalDir != ""))
	}
	return code, err
}

// MiseLockHint is the line RunInstall writes to the output after a failed
// mise with a project config only. The install step runs mise with
// MISE_LOCKED, so a missing or incomplete mise.lock is a likely cause.
const MiseLockHint = "stillsuit: hint: the project needs a complete mise.lock for the container platform, run `mise lock` on the host"

// osHint is added to the hints for global tools. A global tool that does
// not install in the container fails the install step in every project.
const osHint = ". A tool that is only for the host needs the `os` option in its entry"

// LockHint returns the hint line that names the lock command that fits:
// `mise lock` with a project config only, `mise lock -g` with global tools
// only, both with both. Without either it is MiseLockHint.
func LockHint(project, global bool) string {
	switch {
	case project && global:
		return "stillsuit: hint: the project and the global tools need a complete mise.lock for the container platform, run `mise lock` and `mise lock -g` on the host" + osHint
	case global:
		return "stillsuit: hint: the global tools need a complete mise.lock for the container platform, run `mise lock -g` on the host" + osHint
	}
	return MiseLockHint
}

// installExit maps the result of runPodman for the install step.
func installExit(code int, err error) (int, error) {
	if err != nil || code == 0 {
		return code, err
	}
	err = fmt.Errorf("container: the mise install step failed with exit %d, see its output above. No session was started", code)
	if code > 128 {
		return code, err
	}
	return ExitMise, err
}
