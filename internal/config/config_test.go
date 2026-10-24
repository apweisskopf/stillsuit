package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func loadString(t *testing.T, body string) (Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(body), 0o600)
	return Load(p)
}

func TestLoadRejects(t *testing.T) {
	for name, body := range map[string]string{
		"unknown field":  `{"aws_profile":["a"]}`,
		"empty profile":  `{"aws_profiles":["a",""]}`,
		"dup profile":    `{"aws_profiles":["a","a"]}`,
		"relative proxy": `{"proxy_ca_file":"ca.pem"}`,
	} {
		_, err := loadString(t, body)
		if err == nil || !strings.Contains(err.Error(), "config.json") {
			t.Errorf("%s: err = %v, want error naming the file", name, err)
		}
	}
}

func TestLoadExpandsHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	c, err := loadString(t, `{"proxy_ca_file":"~/certs/ca.pem"}`)
	if err != nil || c.ProxyCAFile != filepath.Join(home, "certs", "ca.pem") {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestLoadMissing(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "nope.json"))
	if err != nil || len(c.AWSProfiles) != 0 {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{"aws_profiles":["a","b"]}`), 0o600)
	c, err := Load(p)
	if err != nil || !reflect.DeepEqual(c.AWSProfiles, []string{"a", "b"}) {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestLoadProxyCAFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{"proxy_ca_file":"/x/ca.pem"}`), 0o600)
	c, err := Load(p)
	if err != nil || c.ProxyCAFile != "/x/ca.pem" {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestLoadInvalid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{`), 0o600)
	if _, err := Load(p); err == nil {
		t.Fatal("want error")
	}
}
