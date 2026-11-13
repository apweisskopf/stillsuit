// Package image builds the container image from the embedded
// Containerfile.
package image

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"embed"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"stillsuit/internal/proxyenv"
)

//go:embed files
var files embed.FS

// repo is the repository name of the image tag. Integration tests change it
// so their images never replace the image of a real run.
var repo = "stillsuit"

// refreshBuildArg is the build arg that gets a new value on every build. The
// Containerfile declares it in front of the layers that must not be cached.
const refreshBuildArg = "STILLSUIT_REFRESH"

// testRefresh, if set, is the refresh value of every build. Integration
// tests set it. A real run never does.
var testRefresh string

// Options is the input to Ensure.
type Options struct {
	// CACertPEM is the public CA certificate to bake in.
	CACertPEM []byte
	// ProxyCAPEM is the optional upstream proxy CA. The build and the
	// image trust it too.
	ProxyCAPEM []byte
	// Rebuild forces a rebuild, for --rebuild-image. It keeps the layer cache.
	Rebuild bool
	// RebuildAll forces a rebuild of every layer, for --rebuild-all. It
	// wins over Rebuild.
	RebuildAll bool
	// Out gets the build output.
	Out io.Writer
}

// proxyVars are passed to the build as build args when set on the host.
// The values travel in the environment of the podman process, so they do
// not show in the process list.
var proxyVars = []string{
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
	"http_proxy", "https_proxy", "no_proxy",
}

// LoadProxyCA reads the upstream proxy CA file and checks that it holds at
// least one PEM certificate.
func LoadProxyCA(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("image: read proxy_ca_file: %w", err)
	}
	for rest := data; ; {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			return nil, fmt.Errorf("image: no certificate in proxy_ca_file %s", path)
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(b.Bytes); err != nil {
			return nil, fmt.Errorf("image: bad certificate in proxy_ca_file %s: %w", path, err)
		}
		return data, nil
	}
}

// Tag returns the image tag for the embedded files and the CA certificates.
// proxyCAPEM may be empty.
func Tag(caCertPEM, proxyCAPEM []byte) (string, error) {
	return tag(files, caCertPEM, proxyCAPEM)
}

func tag(fsys fs.FS, caCertPEM, proxyCAPEM []byte) (string, error) {
	h := sha256.New()
	var names []string
	err := fs.WalkDir(fsys, "files", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, p)
		}
		return err
	})
	if err != nil {
		return "", err
	}
	sort.Strings(names)
	for _, n := range names {
		data, err := fs.ReadFile(fsys, n)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", n, len(data))
		h.Write(data)
	}
	fmt.Fprintf(h, "ca\x00%d\x00", len(caCertPEM))
	h.Write(caCertPEM)
	// Without a proxy CA nothing is added, so the tag is the same as
	// before the option existed.
	if len(proxyCAPEM) > 0 {
		fmt.Fprintf(h, "proxyca\x00%d\x00", len(proxyCAPEM))
		h.Write(proxyCAPEM)
	}
	return repo + ":" + hex.EncodeToString(h.Sum(nil))[:12], nil
}

// Result is what EnsureImage reports.
type Result struct {
	// Tag is the image tag.
	Tag string
	// ID is the full image ID of Tag, read at the image check. The
	// session and the mise install step run the image by this ID. It
	// changes on every build, also when the tag stays.
	ID string
	// Built is true when the call built the image.
	Built bool
	// ReplacedID is the id the tag had before a build. It is empty when the
	// tag did not exist or nothing was built.
	ReplacedID string
}

// Ensure builds the image if it is missing and returns its tag. The tag is
// a hash of the Containerfile, the embedded files and the CA certificates.
func Ensure(ctx context.Context, opts Options) (string, error) {
	r, err := EnsureImage(ctx, opts)
	return r.Tag, err
}

// EnsureImage is Ensure with a report of the build. It removes no image,
// see Cleanup.
func EnsureImage(ctx context.Context, opts Options) (Result, error) {
	if len(opts.CACertPEM) == 0 {
		return Result{}, errors.New("image: CA certificate is empty")
	}
	tag, err := Tag(opts.CACertPEM, opts.ProxyCAPEM)
	if err != nil {
		return Result{}, err
	}
	if !opts.Rebuild && !opts.RebuildAll {
		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, "podman", "image", "exists", tag)
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			id, err := imageID(ctx, tag)
			if err != nil {
				return Result{}, err
			}
			return Result{Tag: tag, ID: id}, nil
		}
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 1 {
			return Result{}, fmt.Errorf("image: podman image exists: %w%s", err, outputSuffix(stderr.String()))
		}
	}
	// A missing tag or any error here means there is nothing to replace.
	var replaced string
	if out, err := exec.CommandContext(ctx, "podman", "image", "inspect", "--format", "{{.Id}}", tag).Output(); err == nil {
		replaced = strings.TrimSpace(string(out))
	}
	if err := build(ctx, tag, opts); err != nil {
		return Result{}, err
	}
	id, err := imageID(ctx, tag)
	if err != nil {
		return Result{}, err
	}
	return Result{Tag: tag, ID: id, Built: true, ReplacedID: replaced}, nil
}

// fullID is a full podman image ID, 64 hex digits.
var fullID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// imageID returns the full image ID of tag.
func imageID(ctx context.Context, tag string) (string, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "podman", "image", "inspect", "--format", "{{.Id}}", tag)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("image: read the image ID of %s: %w%s", tag, err, outputSuffix(stderr.String()))
	}
	id := strings.TrimSpace(string(out))
	if !fullID.MatchString(id) {
		return "", fmt.Errorf("image: podman image inspect gave %q as the image ID of %s", id, tag)
	}
	return id, nil
}

func build(ctx context.Context, tag string, opts Options) error {
	dir, err := os.MkdirTemp("", "stillsuit-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	err = fs.WalkDir(files, "files", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := files.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, filepath.Base(p)), data, 0o644)
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), opts.CACertPEM, 0o644); err != nil {
		return err
	}
	// Always written, empty without a proxy CA, so the COPY never fails.
	if err := os.WriteFile(filepath.Join(dir, "proxy-ca.crt"), opts.ProxyCAPEM, 0o644); err != nil {
		return err
	}
	args, env := buildArgs(dir, tag, opts.Rebuild, opts.RebuildAll, os.Environ())
	cmd := exec.CommandContext(ctx, "podman", args...)
	cmd.Env = env
	// The tail of the output goes into the error, so it is not lost when
	// Out is nil or the terminal scrolled.
	tail := &tailWriter{max: 2048}
	var w io.Writer = tail
	if opts.Out != nil {
		w = io.MultiWriter(opts.Out, tail)
	}
	cmd.Stdout = w
	cmd.Stderr = w
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("image: podman build: %w%s", err, outputSuffix(tail.String()))
	}
	return nil
}

// buildArgs returns the `podman build` args and the environment for the
// process. Every build gets a new refresh build arg, so the layers that
// install gh, Claude Code and mise run again. The value is not part of the
// tag. Integration tests use a fixed value, see testRefresh. A proxy var
// is passed as `--build-arg KEY` and the value is only in the environment.
// A loopback proxy host is rewritten, because the build runs in a
// container where the host is not 127.0.0.1.
func buildArgs(dir, tag string, rebuild, rebuildAll bool, hostEnv []string) (args, env []string) {
	args = []string{"build", "-t", tag, "-f", filepath.Join(dir, "Containerfile")}
	refresh := testRefresh
	if refresh == "" {
		refresh = refreshValue()
	}
	args = append(args, "--build-arg", refreshBuildArg+"="+refresh)
	switch {
	case rebuildAll:
		// --pull=newer also refreshes the base image.
		args = append(args, "--no-cache", "--pull=newer")
	case rebuild:
		args = append(args, "--pull=newer")
	}
	env = hostEnv
	host := map[string]string{}
	for _, kv := range hostEnv {
		if k, v, ok := strings.Cut(kv, "="); ok {
			host[k] = v
		}
	}
	for _, k := range proxyVars {
		v := host[k]
		if v == "" {
			continue
		}
		if k != "NO_PROXY" && k != "no_proxy" {
			v = proxyenv.RewriteProxyURL(v)
		}
		args = append(args, "--build-arg", k)
		env = append(env, k+"="+v)
	}
	return append(args, dir), env
}

// outputSuffix formats command output for the end of an error message.
func outputSuffix(out string) string {
	out = strings.TrimSpace(out)
	if out == "" {
		return ""
	}
	return ":\n" + out
}

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	max int
	buf []byte
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	if len(w.buf) > w.max {
		w.buf = w.buf[len(w.buf)-w.max:]
	}
	return len(p), nil
}

func (w *tailWriter) String() string { return string(w.buf) }

// refreshValue returns a new value for the refresh build arg.
func refreshValue() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// Not expected. The time is still new on every build.
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}
