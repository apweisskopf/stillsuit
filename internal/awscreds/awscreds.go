// Package awscreds writes AWS role credentials for the container.
package awscreds

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"stillsuit/internal/session"
)

// awsCmd is the aws binary. Tests point it at a fake script.
var awsCmd = "aws"

// stderr gets the progress lines for the developer. Tests replace it.
var stderr io.Writer = os.Stderr

// processCreds is the output of `export-credentials --format process`.
type processCreds struct {
	Version         int
	AccessKeyID     string `json:"AccessKeyId"`
	SecretAccessKey string
	SessionToken    string
	Expiration      string
}

// Profile is one exported profile, the input to Render.
// It is also the add payload of the control channel.
type Profile struct {
	Name            string `json:"name"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	SessionToken    string `json:"session_token"`
	// Expiration is the RFC 3339 expiry from the export.
	Expiration string `json:"expiration"`
	// Region is the host region of the profile, or "".
	Region string `json:"region"`
}

// Write exports credentials for each profile into the session aws/ dir and
// returns the read-only mount for ~/.aws. It always writes both files and
// returns the mount, also with no profiles. The files are then empty, so a
// later change can reach the container. The Live it returns holds the
// profiles for later changes through the control channel.
func Write(ctx context.Context, s *session.Session, profiles []string) (session.Contribution, *Live, error) {
	x := Exporter{
		Aws:    awsCmd,
		Login:  true,
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: stderr,
		Logf:   s.Logf,
	}
	var exported []Profile
	seen := map[string]bool{}
	for _, name := range profiles {
		if err := CheckName(name); err != nil {
			return session.Contribution{}, nil, err
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		p, err := x.Export(ctx, name)
		if err != nil {
			return session.Contribution{}, nil, err
		}
		exported = append(exported, p)
	}

	dir, err := s.Subdir("aws")
	if err != nil {
		return session.Contribution{}, nil, err
	}
	if err := WriteFiles(dir, exported); err != nil {
		return session.Contribution{}, nil, err
	}
	return session.Contribution{Mounts: []session.Mount{{
		Host:      dir,
		Container: filepath.Join(s.HomeDir, ".aws"),
		ReadOnly:  true,
	}}}, NewLive(dir, exported, s.Log), nil
}

// Exporter runs the export of a profile on the host. The session start
// and the add aws command both use it.
type Exporter struct {
	// Aws is the aws binary.
	Aws string
	// Login allows aws sso login when the SSO session has expired. The
	// login needs a terminal.
	Login bool
	// Stdin, Stdout and Stderr are the terminal of the login. Stderr also
	// gets the progress lines.
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Logf writes to the session log. Nil writes nothing.
	Logf func(format string, args ...any)
}

func (x Exporter) logf(format string, args ...any) {
	if x.Logf != nil {
		x.Logf(format, args...)
	}
}

// Export exports one profile and reads its host region. It prints the
// expiry line on Stderr. The profile passes Check.
func (x Exporter) Export(ctx context.Context, name string) (Profile, error) {
	if err := CheckName(name); err != nil {
		return Profile{}, err
	}
	pc, err := x.export(ctx, name)
	if err != nil {
		return Profile{}, err
	}
	p := Profile{
		Name:            name,
		AccessKeyID:     pc.AccessKeyID,
		SecretAccessKey: pc.SecretAccessKey,
		SessionToken:    pc.SessionToken,
		Expiration:      pc.Expiration,
		Region:          region(ctx, x.Aws, name),
	}
	if err := Check(p); err != nil {
		// Check never shows a value.
		return Profile{}, err
	}
	x.logf("aws: profile %s exported, expires %s", name, pc.Expiration)
	fmt.Fprintf(x.Stderr, "stillsuit: aws profile %s valid until %s\n", name, localExpiry(pc.Expiration))
	return p, nil
}

// WriteFiles renders the profiles and writes credentials and config in
// dir, each in place.
func WriteFiles(dir string, profiles []Profile) error {
	creds, conf := Render(profiles)
	if err := writeInPlace(filepath.Join(dir, "credentials"), creds); err != nil {
		return err
	}
	return writeInPlace(filepath.Join(dir, "config"), conf)
}

// Default returns the name of the default profile, or "" for none. A
// profile named default always is the default. Otherwise exactly one
// profile is the default, and two or more mean no default, so the agent
// must pick one and cannot act on an account by mistake.
func Default(profiles []Profile) string {
	names := map[string]bool{}
	for _, p := range profiles {
		names[p.Name] = true
	}
	if names["default"] {
		return "default"
	}
	if len(names) == 1 {
		return profiles[0].Name
	}
	return ""
}

// Render returns the credentials and config files for the profiles, in
// the given order. A duplicate name is written once, the first one wins.
// The default profile, see Default, also gets a [default] section with
// its credentials and region, first in both files. A profile named
// default is that section already. No profiles give two empty files.
// Render does not check the values. The caller must.
func Render(profiles []Profile) (creds, conf []byte) {
	var cb, fb bytes.Buffer
	section := func(header string, p Profile) {
		fmt.Fprintf(&cb, "[%s]\naws_access_key_id = %s\naws_secret_access_key = %s\naws_session_token = %s\n\n",
			header, p.AccessKeyID, p.SecretAccessKey, p.SessionToken)
		if header == "default" {
			fb.WriteString("[default]\n")
		} else {
			fmt.Fprintf(&fb, "[profile %s]\n", header)
		}
		if p.Region != "" {
			fmt.Fprintf(&fb, "region = %s\n", p.Region)
		}
		fb.WriteString("\n")
	}
	var unique []Profile
	seen := map[string]bool{}
	for _, p := range profiles {
		if !seen[p.Name] {
			seen[p.Name] = true
			unique = append(unique, p)
		}
	}
	def := Default(unique)
	if def != "" && def != "default" {
		section("default", unique[0])
	}
	for _, p := range unique {
		section(p.Name, p)
	}
	return cb.Bytes(), fb.Bytes()
}

// localExpiry formats an RFC 3339 expiry in local time, or returns it as is.
func localExpiry(exp string) string {
	t, err := time.Parse(time.RFC3339, exp)
	if err != nil {
		return exp
	}
	return t.Local().Format("2006-01-02 15:04")
}

// CheckName refuses names that would break the ini files or look like a
// flag to the aws CLI: empty, a leading "-", edge spaces, "[" or "]" and
// any control character or line break.
func CheckName(name string) error {
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "[]") ||
		strings.TrimSpace(name) != name || strings.ContainsFunc(name, badRune) {
		return fmt.Errorf("awscreds: invalid profile name %q", name)
	}
	return nil
}

// writeInPlace never uses a temp file and rename. Single-file mounts break
// on rename, and directory mounts see a short gap.
func writeInPlace(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// export gets credentials for one profile. On an expired SSO session it runs
// `aws sso login` and retries once, when x.Login allows it.
func (x Exporter) export(ctx context.Context, name string) (*processCreds, error) {
	out, errText, err := runExport(ctx, x.Aws, name)
	if err != nil && ctx.Err() == nil && ssoExpired(errText, name) {
		if !x.Login {
			return nil, fmt.Errorf("awscreds: the SSO session for profile %s has expired. Run aws sso login --profile %s, or run this command in a terminal (export said: %s)",
				name, name, strings.TrimSpace(errText))
		}
		x.logf("aws: SSO session for profile %s is not valid, running aws sso login", name)
		fmt.Fprintf(x.Stderr, "stillsuit: SSO session for profile %s expired, running aws sso login\n", name)
		login := exec.CommandContext(ctx, x.Aws, "sso", "login", "--profile", name)
		// The login opens a browser and may print a code, so it needs the terminal.
		login.Stdin, login.Stdout, login.Stderr = x.Stdin, x.Stdout, x.Stderr
		if lerr := login.Run(); lerr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("awscreds: aws sso login for profile %s: %w (export said: %s)",
				name, lerr, strings.TrimSpace(errText))
		}
		out, errText, err = runExport(ctx, x.Aws, name)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("awscreds: export credentials for profile %s: %w: %s",
			name, err, strings.TrimSpace(errText))
	}
	var pc processCreds
	if err := json.Unmarshal(out, &pc); err != nil {
		// Do not include out, it holds secrets.
		return nil, fmt.Errorf("awscreds: profile %s: cannot parse export-credentials output", name)
	}
	if pc.AccessKeyID == "" || pc.SecretAccessKey == "" {
		return nil, fmt.Errorf("awscreds: profile %s: export-credentials returned no keys", name)
	}
	// Static IAM keys and credential_process output without an expiry are
	// long-lived. They must not enter the container.
	if pc.SessionToken == "" || pc.Expiration == "" {
		return nil, fmt.Errorf("awscreds: profile %s has no session token or expiration. Only profiles with temporary credentials, such as SSO or assume role, are supported", name)
	}
	return &pc, nil
}

func runExport(ctx context.Context, aws, name string) ([]byte, string, error) {
	cmd := exec.CommandContext(ctx, aws, "configure", "export-credentials",
		"--profile", name, "--format", "process")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.String(), err
}

// ssoExpired reports whether stderr from export-credentials means the SSO
// login is missing or expired. AWS CLI v2 messages seen in practice:
//
//   - "Error when retrieving token from sso: Token has expired and refresh failed"
//   - "The SSO session associated with this profile has expired or is not valid. To refresh this SSO session run aws sso login ..."
//   - "Error loading SSO Token: Token for <url> does not exist"
//   - "The SSO access token has either expired or is otherwise invalid."
//
// The wording is not a stable interface. Only fixed SSO phrases match.
// The profile name is removed first, because the CLI often echoes it and a
// name like sso-admin must not match. Other errors, such as an unknown
// profile, must not trigger a login.
func ssoExpired(stderr, profile string) bool {
	l := strings.ToLower(stderr)
	if profile != "" {
		l = strings.ReplaceAll(l, strings.ToLower(profile), "")
	}
	for _, p := range []string{"aws sso login", "sso session", "sso token", "sso access token", "token from sso"} {
		if strings.Contains(l, p) {
			return true
		}
	}
	return false
}

// region returns the host region for the profile, or "" if unset.
// `aws configure get` exits 1 with empty output when the key is not set.
func region(ctx context.Context, aws, name string) string {
	out, _ := exec.CommandContext(ctx, aws, "configure", "get", "region",
		"--profile", name).Output()
	return strings.TrimSpace(string(out))
}
