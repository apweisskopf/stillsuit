// Package egress runs the egress filter of a session: g0efilter in a holder
// container. The session container joins the network namespace of the
// holder. Nothing outside this package knows g0efilter: its image, run args,
// env, policy format, reload and health check are all here.
package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// image is the g0efilter image, pinned by digest. A bump is a reviewed
// change.
//
// renovate: g0efilter v0.11.5
const image = "docker.io/g0lab/g0efilter@sha256:922d82a7a149a328a08433b3890c1fa1cd03c1620d33e2cd740bc29d693c7656"

// RoleLabel marks every holder container. Stop and sweep find it by this
// label.
const RoleLabel = "stillsuit.role=egress-filter"

const (
	policyFile  = "policy.yaml"
	policyMount = "/app/policy"
	logMount    = "/app/log"
	// readyPoll is the wait between two health checks.
	readyPoll = 50 * time.Millisecond
)

// Entry is one target on the list. Host is a name or an IPv4 address. Port 0
// opens every port and protocol of the host. Any other port opens TCP on
// that port only.
type Entry struct {
	Host string
	Port uint16
}

// Holder is the holder container of one session.
type Holder struct {
	// Name is the container name. The session container joins it.
	Name string
	// SessionLabel is the session label as key=value.
	SessionLabel string
	// NetworkArgs are the podman network args of the platform. Empty on
	// macOS.
	NetworkArgs []string
	// Resolver is where g0efilter sends the DNS queries it allows.
	Resolver netip.AddrPort
	// PolicyDir holds the policy file. It is mounted read-only.
	PolicyDir string
	// LogDir gets the logs of g0efilter, the decision log included.
	LogDir string
}

// Start writes the policy and runs the holder. It pulls the image if it is
// missing. It does not wait for the holder to be ready, see Ready.
func (h Holder) Start(ctx context.Context, entries []Entry) error {
	if err := h.writePolicy(entries); err != nil {
		return err
	}
	return podman(ctx, h.runArgs()...)
}

func (h Holder) runArgs() []string {
	args := []string{"run", "-d", "--pull=missing", "--name", h.Name,
		"--label", RoleLabel, "--label", h.SessionLabel,
		// The image user. The developer owns the files it writes.
		"--userns=keep-id:uid=65532,gid=65532",
		"--cap-drop=ALL", "--cap-add=NET_ADMIN",
		"--security-opt", "no-new-privileges", "--read-only", "--http-proxy=false"}
	args = append(args, h.NetworkArgs...)
	// The dir, not the file, so g0efilter sees a replaced file.
	args = append(args, "-v", h.PolicyDir+":"+policyMount+":ro", "-v", h.LogDir+":"+logMount)
	env := []string{
		"FILTER_MODE=dns-strict",
		"ENFORCE_FLOOR=block",
		"POLICY_PATH=" + policyMount + "/" + policyFile,
		"DNS_UPSTREAMS=" + h.Resolver.String(),
		"LOG_FILE=" + logMount + "/g0efilter.log",
		"DECISION_LOG_FILE=" + logMount + "/decisions.jsonl",
		// Alerts, decision export and Kubernetes events send traffic past
		// the filter. These are all such switches of g0efilter 0.11.5,
		// checked against its source.
		"NOTIFICATION_URLS=",
		"OTEL_EXPORTER_OTLP_ENDPOINT=",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=",
		"KUBE_EVENTS=",
	}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	return append(args, image)
}

// Ready runs the health check of g0efilter in the holder until it passes or
// the deadline is reached.
func (h Holder) Ready(ctx context.Context, deadline time.Time) error {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for {
		err := podman(ctx, "exec", h.Name, "/app/g0efilter", "healthcheck")
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("egress filter %s not ready: %w", h.Name, err)
		case <-time.After(readyPoll):
		}
	}
}

// Apply writes the policy and tells the holder to reload it. It does not
// wait for the reload.
func (h Holder) Apply(ctx context.Context, entries []Entry) error {
	if err := h.writePolicy(entries); err != nil {
		return err
	}
	return podman(ctx, "kill", "--signal", "HUP", h.Name)
}

// policy is the policy file of g0efilter. JSON is valid YAML, and the JSON
// encoder quotes every value.
type policy struct {
	AllowList struct {
		IPs     []string `json:"ips"`
		Domains []string `json:"domains"`
	} `json:"allowlist"`
}

func policyContent(entries []Entry) []byte {
	var p policy
	for _, e := range entries {
		v := e.Host
		if e.Port != 0 {
			v = "tcp/" + e.Host + ":" + strconv.Itoa(int(e.Port))
		}
		if _, err := netip.ParseAddr(e.Host); err == nil {
			p.AllowList.IPs = append(p.AllowList.IPs, v)
		} else {
			p.AllowList.Domains = append(p.AllowList.Domains, v)
		}
	}
	out, _ := json.MarshalIndent(p, "", "  ")
	return append(out, '\n')
}

// writePolicy replaces the policy file through a temp file and a rename, so
// g0efilter never reads a half written file.
func (h Holder) writePolicy(entries []Entry) error {
	f, err := os.CreateTemp(h.PolicyDir, ".policy-*")
	if err != nil {
		return fmt.Errorf("egress policy: %w", err)
	}
	defer os.Remove(f.Name())
	_, err = f.Write(policyContent(entries))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(h.PolicyDir, policyFile))
	}
	if err != nil {
		return fmt.Errorf("egress policy: %w", err)
	}
	return nil
}

// podman runs podman. The error holds its stderr.
func podman(ctx context.Context, args ...string) error {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "podman", args...)
	cmd.Stderr = &stderr
	// A child that keeps stderr open must not hold Run past the deadline.
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("podman %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
