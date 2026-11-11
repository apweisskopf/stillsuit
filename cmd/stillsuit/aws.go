package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"stillsuit/internal/awscreds"
	"stillsuit/internal/control"
)

func init() { kindCmds[control.KindAWS] = awsCmd{} }

// awsNow is the clock of list aws. Tests replace it.
var awsNow = time.Now

// awsCmd is the command side of the aws kind. The export runs here, on the
// host, in the env and the terminal of the command. The session only gets
// the result.
type awsCmd struct{}

// AddArgs checks the names, exports every profile and returns the
// credentials for the session. One failed export sends nothing.
func (awsCmd) AddArgs(e *kindEnv, values []string, _ bool) (any, error) {
	names, err := awsNames(values)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 && !e.Interactive() {
		return nil, usagef("add aws needs a profile: stillsuit add aws PROFILE...")
	}
	bin, ok := lookPath("aws", e.Getenv("PATH"))
	if !ok {
		return nil, failf("aws is not on the PATH")
	}
	if len(names) == 0 {
		name, err := chooseAWSProfile(e, bin)
		if err != nil {
			return nil, err
		}
		if names, err = awsNames([]string{name}); err != nil {
			return nil, err
		}
	}
	x := awscreds.Exporter{
		Aws:   bin,
		Login: e.Interactive(),
		Stdin: e.Stdin(),
		// Only list and ps print on stdout.
		Stdout: e.Stderr(),
		Stderr: e.Stderr(),
	}
	var req awscreds.AddRequest
	for _, n := range names {
		p, err := x.Export(e.Ctx, n)
		if err != nil {
			if e.Ctx.Err() != nil {
				return nil, e.Ctx.Err()
			}
			return nil, failf("%v", err)
		}
		req.Profiles = append(req.Profiles, p)
	}
	return req, nil
}

// chooseAWSProfile shows a menu of the host profiles. Those the session
// has are marked (refresh).
func chooseAWSProfile(e *kindEnv, bin string) (string, error) {
	cmd := exec.CommandContext(e.Ctx, bin, "configure", "list-profiles")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if e.Ctx.Err() != nil {
			return "", e.Ctx.Err()
		}
		return "", failf("aws configure list-profiles: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	raw, err := e.Items(control.KindAWS)
	if err != nil {
		return "", err
	}
	have := map[string]bool{}
	if len(raw) > 0 {
		var items []awscreds.Item
		if err := json.Unmarshal(raw, &items); err != nil {
			return "", fmt.Errorf("bad list of aws from the session: %v", err)
		}
		for _, it := range items {
			have[it.Name] = true
		}
	}
	var names, labels []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		n := strings.TrimSpace(line)
		if n == "" {
			continue
		}
		label := n
		if have[n] {
			label += " (refresh)"
		}
		names = append(names, n)
		labels = append(labels, label)
	}
	i, err := e.Choose("profile", "Add which AWS profile?", labels)
	if err != nil {
		return "", err
	}
	return names[i], nil
}

// RemoveArgs checks the names. The session says which it lacks.
func (awsCmd) RemoveArgs(_ *kindEnv, values []string) (any, error) {
	names, err := awsNames(values)
	if err != nil {
		return nil, err
	}
	return awscreds.RemoveRequest{Names: names}, nil
}

func (awsCmd) RemoveChoices(items json.RawMessage) ([]removeChoice, error) {
	var it []awscreds.Item
	if err := json.Unmarshal(items, &it); err != nil {
		return nil, err
	}
	var out []removeChoice
	for _, p := range it {
		out = append(out, removeChoice{Label: p.Name, Values: []string{p.Name}})
	}
	return out, nil
}

// FormatList shows the name, the expiry, the region and default. The
// items hold no secret.
func (awsCmd) FormatList(items json.RawMessage) ([]string, error) {
	var it []awscreds.Item
	if err := json.Unmarshal(items, &it); err != nil {
		return nil, err
	}
	now := awsNow()
	var rows [][]string
	for _, p := range it {
		region := p.Region
		if region == "" {
			region = "-"
		}
		row := []string{p.Name, awsExpiry(p.Expiration, now), region}
		if p.Default {
			row = append(row, "default")
		}
		rows = append(rows, row)
	}
	return columns(rows), nil
}

// awsExpiry returns "expires 18:12", with the date when it is not today,
// or "expired 18:12" when it has passed.
func awsExpiry(exp string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, exp)
	if err != nil {
		return "expires ?"
	}
	t = t.In(now.Location())
	layout := "15:04"
	if y, m, d := t.Date(); y != now.Year() || m != now.Month() || d != now.Day() {
		layout = "2006-01-02 15:04"
	}
	word := "expires"
	if !t.After(now) {
		word = "expired"
	}
	return word + " " + t.Format(layout)
}

func (awsCmd) Done(w io.Writer, op string, result json.RawMessage) error {
	var r awscreds.ChangeResult
	if err := json.Unmarshal(result, &r); err != nil {
		return err
	}
	refreshed := map[string]bool{}
	for _, n := range r.Refreshed {
		refreshed[n] = true
	}
	for _, n := range r.Names {
		verb := "Added"
		switch {
		case op == control.OpRemove:
			verb = "Removed"
		case refreshed[n]:
			verb = "Refreshed"
		}
		fmt.Fprintf(w, "%s aws %s\n", verb, n)
	}
	switch {
	case r.Default != "":
		fmt.Fprintf(w, "aws default profile: %s\n", r.Default)
	case r.Count > 0:
		fmt.Fprintln(w, "aws default profile: none, the agent must pick one with --profile")
	}
	return nil
}

// awsNames checks profile names by the rules of --aws-profile. A
// duplicate counts once.
func awsNames(values []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, v := range values {
		if err := awscreds.CheckName(v); err != nil {
			return nil, usagef("bad AWS profile name %q", v)
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out, nil
}

// lookPath finds an executable file in the dirs of path. Relative dirs are
// skipped, like exec.LookPath does since Go 1.19.
func lookPath(name, path string) (string, bool) {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, name)
		fi, err := os.Stat(p)
		if err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return p, true
		}
	}
	return "", false
}
