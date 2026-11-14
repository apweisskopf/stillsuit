package awscreds

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// regionRE is the shape of a region name, such as eu-central-2 or
// us-gov-west-1. The host config is not trusted, so a value that does not
// match is ignored. This keeps a line break or a section header out of the
// session config.
var regionRE = regexp.MustCompile(`\A[a-z]{2}(-[a-z]+)+-[0-9]+\z`)

// region returns the host region for the profile, or "" if none resolves.
// The first valid value of these wins:
//
//  1. the region of the profile
//  2. the region its source_profile resolves to, by these same steps
//  3. the sso_region of its sso-session section, then its sso_region, then
//     its granted_sso_region
//
// The host env never counts, it holds the region of whatever profile the
// shell used last. The [default] section is no fallback for another
// profile.
func region(name string) string {
	conf := readConfig(configPath())
	if conf == nil {
		return ""
	}
	return resolveRegion(conf, name, map[string]bool{})
}

// configPath is the host config file, found as the aws CLI does.
func configPath() string {
	home, err := os.UserHomeDir()
	if p := os.Getenv("AWS_CONFIG_FILE"); p != "" {
		if !strings.HasPrefix(p, "~/") {
			return p
		}
		if err != nil {
			return ""
		}
		return filepath.Join(home, p[2:])
	}
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".aws", "config")
}

func validRegion(r string) bool { return regionRE.MatchString(r) }

// resolveRegion resolves one profile and, through source_profile, its
// parents. The seen map is shared, so a cycle ends the chain.
func resolveRegion(conf ini, name string, seen map[string]bool) string {
	if name == "" || seen[name] {
		return ""
	}
	seen[name] = true
	prof := conf.profile(name)
	if r := prof["region"]; validRegion(r) {
		return r
	}
	if r := resolveRegion(conf, prof["source_profile"], seen); r != "" {
		return r
	}
	if sess := prof["sso_session"]; sess != "" {
		if r := conf["sso-session "+sess]["sso_region"]; validRegion(r) {
			return r
		}
	}
	for _, key := range []string{"sso_region", "granted_sso_region"} {
		if r := prof[key]; validRegion(r) {
			return r
		}
	}
	return ""
}

// ini maps a section header to its keys. Keys are lower case. A profile
// section is "profile name", or "default".
type ini map[string]map[string]string

func (c ini) profile(name string) map[string]string {
	if name == "default" {
		return c["default"]
	}
	return c["profile "+name]
}

func readConfig(path string) ini {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return parseConfig(string(data))
}

// parseConfig reads the subset of the aws config format that region needs.
// A key and its value are split at the first "=" or ":".
// Indented lines are continuations or nested values and are skipped.
func parseConfig(text string) ini {
	conf := ini{}
	var cur map[string]string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				cur = nil
				continue
			}
			header := strings.Join(strings.Fields(line[1:end]), " ")
			if header == "profile default" {
				header = "default"
			}
			if conf[header] == nil {
				conf[header] = map[string]string{}
			}
			cur = conf[header]
			continue
		}
		i := strings.IndexAny(line, "=:")
		if i < 0 || cur == nil {
			continue
		}
		cur[strings.ToLower(strings.TrimSpace(line[:i]))] = strings.TrimSpace(line[i+1:])
	}
	return conf
}
