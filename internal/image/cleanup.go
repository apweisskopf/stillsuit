package image

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// CleanupOptions is the input to Cleanup.
type CleanupOptions struct {
	// Tag is the tag just built. It is never removed.
	Tag string
	// ReplacedID is the id the tag had before the build, see Result.
	ReplacedID string
	// Stderr gets one line per removed image and one per warning. Nil
	// discards them.
	Stderr io.Writer
	// Logf gets the same lines without the "stillsuit: " prefix. Nil
	// discards them.
	Logf func(format string, args ...any)
}

// Cleanup removes the old images after a build: the other tags of the image
// repo and the image the tag had before a rebuild. It uses `podman rmi`
// without --force, so an image that a container uses stays. Other failures
// are warnings. It never fails.
func Cleanup(ctx context.Context, o CleanupOptions) {
	say := func(warn bool, format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		if warn {
			msg = "warning: " + msg
		}
		if o.Stderr != nil {
			fmt.Fprintf(o.Stderr, "stillsuit: %s\n", msg)
		}
		if o.Logf != nil {
			o.Logf("%s", msg)
		}
	}
	out, err := exec.CommandContext(ctx, "podman", "images", "--format", "{{.Repository}}\t{{.Tag}}\t{{.ID}}").Output()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		say(true, "image: cannot list the old images: %v", err)
		return
	}
	var old []string
	var newID string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			continue
		}
		// podman shows a local image as localhost/<name>.
		if strings.TrimPrefix(f[0], "localhost/") != repo || f[1] == "<none>" {
			continue
		}
		ref := repo + ":" + f[1]
		if ref == o.Tag {
			newID = f[2]
			continue
		}
		old = append(old, ref)
	}
	for _, ref := range old {
		if ctx.Err() != nil {
			return
		}
		remove(ctx, ref, ref, say)
	}
	// The listing shows short ids, inspect shows the full one.
	if ctx.Err() == nil && o.ReplacedID != "" && newID != "" && !sameID(o.ReplacedID, newID) {
		remove(ctx, o.ReplacedID, shortID(o.ReplacedID), say)
	}
}

func remove(ctx context.Context, arg, name string, say func(bool, string, ...any)) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "podman", "rmi", arg)
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		say(false, "removed old image %s", name)
		return
	}
	// Ctrl-C kills podman. That is not a failure to report.
	if ctx.Err() != nil {
		return
	}
	msg := strings.TrimSpace(stderr.String())
	// An image in use stays. A missing image is already gone, for example
	// a replaced id that shared an old tag.
	for _, quiet := range []string{"image is in use", "image used by", "no such image", "image not known"} {
		if strings.Contains(msg, quiet) {
			return
		}
	}
	say(true, "image: cannot remove %s: %v%s", name, err, outputSuffix(msg))
}

func sameID(a, b string) bool {
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
