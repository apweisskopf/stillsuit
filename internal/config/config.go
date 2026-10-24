// Package config reads the optional config file. A missing file means
// defaults.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Config holds user defaults. The file is JSON.
type Config struct {
	// AWSProfiles are used when no --aws-profile flag is given.
	AWSProfiles []string `json:"aws_profiles"`
	// ProxyCAFile is a PEM file with extra CA certificates for the GitHub
	// proxy's upstream TLS. Set it if an HTTP proxy on the way inspects TLS.
	ProxyCAFile string `json:"proxy_ca_file"`
}

// Dir returns ~/.config/stillsuit. The CA and the Claude token live here too.
func Dir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "stillsuit"), nil
}

// Path returns the config file path inside dir.
func Path(dir string) string {
	return filepath.Join(dir, "config.json")
}

// Load reads the config file. A missing file returns the defaults. Unknown
// fields, empty or duplicate profiles and a relative proxy_ca_file are
// errors. Errors name the file. A leading ~ in proxy_ca_file is expanded.
func Load(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	if err := c.normalize(); err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	return c, nil
}

func (c *Config) normalize() error {
	seen := map[string]bool{}
	for _, p := range c.AWSProfiles {
		if p == "" {
			return errors.New("aws_profiles has an empty name")
		}
		if seen[p] {
			return fmt.Errorf("aws_profiles lists %q twice", p)
		}
		seen[p] = true
	}
	if c.ProxyCAFile == "" {
		return nil
	}
	if c.ProxyCAFile == "~" || strings.HasPrefix(c.ProxyCAFile, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("proxy_ca_file: %w", err)
		}
		c.ProxyCAFile = filepath.Join(home, c.ProxyCAFile[1:])
	}
	if !filepath.IsAbs(c.ProxyCAFile) {
		return fmt.Errorf("proxy_ca_file %q must be an absolute path", c.ProxyCAFile)
	}
	return nil
}
