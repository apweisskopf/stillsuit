package mcptoken

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDir(t *testing.T) {
	if got := Dir("/home/u"); got != "/home/u/.local/state/stillsuit/mcp" {
		t.Errorf("Dir = %s", got)
	}
	s := NewStore("/home/u", nil)
	if s.Path("a") != "/home/u/.local/state/stillsuit/mcp/a.json" || s.LockPath("a") != "/home/u/.local/state/stillsuit/mcp/a.lock" {
		t.Errorf("paths %s %s", s.Path("a"), s.LockPath("a"))
	}
}

func TestSaveRead(t *testing.T) {
	e := newEnv(t)
	want := e.login()
	got := e.read()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Read = %+v, want %+v", got, want)
	}
	for path, mode := range map[string]os.FileMode{
		e.store.Dir:                0o700,
		e.store.Path(testName):     0o600,
		e.store.LockPath(testName): 0o600,
	} {
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v, want %04o", path, fi.Mode().Perm(), err, mode)
		}
	}
	// No temp file stays.
	entries, _ := os.ReadDir(e.store.Dir)
	if len(entries) != 2 {
		t.Errorf("dir holds %v", entries)
	}
	if e.warn.String() != "" {
		t.Errorf("warnings %q", e.warn.String())
	}
}

func TestFileFormat(t *testing.T) {
	e := newEnv(t)
	tok := Token{
		ServerURL:     testURL,
		Resource:      testResource,
		Issuer:        "https://auth.example.com",
		TokenEndpoint: "https://auth.example.com/token",
		ClientID:      "cid",
		AuthMethod:    AuthNone,
		AccessToken:   "at",
		LoginAt:       time.Date(2026, 11, 18, 13, 0, 0, 0, time.FixedZone("x", 3600)),
	}
	e.save(tok)
	b, err := os.ReadFile(e.store.Path(testName))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"version":                    1.0,
		"server_url":                 testURL,
		"resource":                   testResource,
		"issuer":                     "https://auth.example.com",
		"token_endpoint":             "https://auth.example.com/token",
		"client_id":                  "cid",
		"client_secret":              "",
		"token_endpoint_auth_method": "none",
		"access_token":               "at",
		"refresh_token":              "",
		"expires_at":                 "",
		"scope":                      "",
		"login_at":                   "2026-11-18T12:00:00Z",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("file = %v", got)
	}
}

func writeRaw(t *testing.T, s Store, body string) {
	t.Helper()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(testName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func goodFile() map[string]any {
	return map[string]any{
		"version":                    1,
		"server_url":                 testURL,
		"token_endpoint":             "https://auth.example.com/token",
		"client_id":                  "cid",
		"access_token":               "secret-access-value",
		"refresh_token":              "secret-refresh-value",
		"client_secret":              "secret-client-value",
		"token_endpoint_auth_method": "client_secret_basic",
		"expires_at":                 "2026-11-18T13:00:00Z",
		"login_at":                   "2026-11-18T12:00:00Z",
	}
}

func fileWith(t *testing.T, change func(m map[string]any)) string {
	t.Helper()
	m := goodFile()
	change(m)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A missing expires_at, or an empty one, means no lifetime.
func TestReadNoExpiry(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"missing": func(m map[string]any) { delete(m, "expires_at") },
		"empty":   func(m map[string]any) { m["expires_at"] = "" },
	} {
		e := newEnv(t)
		writeRaw(t, e.store, fileWith(t, change))
		got, err := e.store.Read(testName, testURL)
		if err != nil || !got.ExpiresAt.IsZero() || got.AccessToken != "secret-access-value" {
			t.Errorf("%s: Read = %+v, %v", name, got, err)
		}
	}
}

func TestReadMissing(t *testing.T) {
	e := newEnv(t)
	_, err := e.store.Read(testName, testURL)
	if !errors.Is(err, ErrNoLogin) {
		t.Fatalf("Read = %v", err)
	}
	if err.Error() != "mcp server atlassian: no login, run `stillsuit login mcp atlassian`" {
		t.Errorf("err = %v", err)
	}
	if e.warn.String() != "" {
		t.Errorf("warning %q", e.warn.String())
	}
}

func TestReadOtherURL(t *testing.T) {
	e := newEnv(t)
	writeRaw(t, e.store, fileWith(t, func(map[string]any) {}))
	_, err := e.store.Read(testName, "https://mcp.example.com/other")
	if !errors.Is(err, ErrNoLogin) {
		t.Fatalf("Read = %v", err)
	}
	want := "mcp server atlassian: the login in ~/.local/state/stillsuit/mcp/atlassian.json is for another url, run `stillsuit login mcp atlassian` again"
	if err.Error() != want {
		t.Errorf("err = %v", err)
	}
}

// A file that cannot be used counts as no login, with a warning that
// names the file. Neither names a value of the file.
func TestReadBadFile(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		msg  string
	}{
		"not json":        {`{"access_token":"secret-access-value"`, "it is not valid JSON"},
		"garbage":         {"secret-access-value", "it is not valid JSON"},
		"empty":           {"", "it is not valid JSON"},
		"array":           {`["secret-access-value"]`, "it is not a JSON object"},
		"null":            {`null`, "it has no version"},
		"no version":      {fileWith(t, func(m map[string]any) { delete(m, "version") }), "it has no version"},
		"version 2":       {fileWith(t, func(m map[string]any) { m["version"] = 2 }), "it has version 2, want 1"},
		"version 0":       {fileWith(t, func(m map[string]any) { m["version"] = 0 }), "it has version 0, want 1"},
		"version string":  {fileWith(t, func(m map[string]any) { m["version"] = "1" }), "version has the wrong type"},
		"token number":    {fileWith(t, func(m map[string]any) { m["access_token"] = 5 }), "access_token has the wrong type"},
		"no access token": {fileWith(t, func(m map[string]any) { delete(m, "access_token") }), "it has no access_token"},
		"no client id":    {fileWith(t, func(m map[string]any) { m["client_id"] = "" }), "it has no client_id"},
		"no server url":   {fileWith(t, func(m map[string]any) { delete(m, "server_url") }), "it has no server_url"},
		"no endpoint":     {fileWith(t, func(m map[string]any) { delete(m, "token_endpoint") }), "it has no token_endpoint"},
		"http endpoint":   {fileWith(t, func(m map[string]any) { m["token_endpoint"] = "http://auth.example.com/token" }), "its token_endpoint is not an https URL"},
		"no login_at":     {fileWith(t, func(m map[string]any) { delete(m, "login_at") }), "it has no login_at"},
		"bad login_at":    {fileWith(t, func(m map[string]any) { m["login_at"] = "secret-access-value" }), "its login_at is not an RFC 3339 time"},
		"bad expires_at":  {fileWith(t, func(m map[string]any) { m["expires_at"] = "secret-refresh-value" }), "its expires_at is not an RFC 3339 time"},
		"no auth method":  {fileWith(t, func(m map[string]any) { delete(m, "token_endpoint_auth_method") }), "it has no token_endpoint_auth_method"},
		"unknown method":  {fileWith(t, func(m map[string]any) { m["token_endpoint_auth_method"] = "private_key_jwt" }), "its token_endpoint_auth_method is not one of client_secret_basic, client_secret_post and none"},
		"basic no secret": {fileWith(t, func(m map[string]any) { m["client_secret"] = "" }), "its token_endpoint_auth_method is client_secret_basic, but it has no client_secret"},
		"post no secret": {fileWith(t, func(m map[string]any) {
			m["token_endpoint_auth_method"] = "client_secret_post"
			delete(m, "client_secret")
		}), "its token_endpoint_auth_method is client_secret_post, but it has no client_secret"},
		"none with secret": {fileWith(t, func(m map[string]any) { m["token_endpoint_auth_method"] = "none" }), "its token_endpoint_auth_method is none, but it has a client_secret"},
	} {
		e := newEnv(t)
		writeRaw(t, e.store, tc.body)
		_, err := e.store.Read(testName, testURL)
		if !errors.Is(err, ErrNoLogin) {
			t.Errorf("%s: Read = %v", name, err)
			continue
		}
		want := "mcp server atlassian: the token file ~/.local/state/stillsuit/mcp/atlassian.json cannot be used: " + tc.msg + ". To log in again, run `stillsuit login mcp atlassian`"
		if err.Error() != want {
			t.Errorf("%s: err = %v", name, err)
		}
		if e.warn.String() != "warning: "+want+"\n" {
			t.Errorf("%s: warning %q", name, e.warn.String())
		}
		for _, x := range []string{"secret-access-value", "secret-refresh-value", "secret-client-value"} {
			if strings.Contains(err.Error(), x) {
				t.Errorf("%s: err holds %s", name, x)
			}
		}
	}
}

func TestReadUnreadable(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(e.store.Path(testName), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := e.store.Read(testName, testURL)
	if !errors.Is(err, ErrNoLogin) || !strings.Contains(err.Error(), "cannot be used") || !strings.Contains(e.warn.String(), "atlassian.json cannot be used") {
		t.Errorf("Read = %v, warning %q", err, e.warn.String())
	}
}

// Loose modes are fixed on read, with a warning.
func TestReadFixesModes(t *testing.T) {
	e := newEnv(t)
	e.login()
	if err := os.Chmod(e.store.Path(testName), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(e.store.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	e.read()
	want := "warning: ~/.local/state/stillsuit/mcp/atlassian.json had mode 0644, changed to 0600\n" +
		"warning: ~/.local/state/stillsuit/mcp had mode 0755, changed to 0700\n"
	if e.warn.String() != want {
		t.Errorf("warnings %q", e.warn.String())
	}
	for path, mode := range map[string]os.FileMode{e.store.Dir: 0o700, e.store.Path(testName): 0o600} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", path, fi.Mode().Perm(), err)
		}
	}
	// Tight modes give no warning.
	e.warn = &syncBuffer{}
	e.store.Warn = e.warn
	e.read()
	if e.warn.String() != "" {
		t.Errorf("warnings %q", e.warn.String())
	}
}

// A write replaces the file through a rename, so an open reader keeps the
// old content and the new file has mode 0600.
func TestWriteRename(t *testing.T) {
	e := newEnv(t)
	first := e.login()
	old, err := os.Open(e.store.Path(testName))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	second := first
	second.AccessToken = "other"
	e.save(second)
	var f fileJSON
	if err := json.NewDecoder(old).Decode(&f); err != nil || f.AccessToken != first.AccessToken {
		t.Errorf("old reader got %v, %v", f.AccessToken, err)
	}
	if got := e.read(); got.AccessToken != "other" {
		t.Errorf("new content %v", got.AccessToken)
	}
	if fi, err := os.Stat(e.store.Path(testName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v %v", fi.Mode().Perm(), err)
	}
}

func TestWriteFails(t *testing.T) {
	e := newEnv(t)
	e.login()
	if err := os.Chmod(e.store.Dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(e.store.Dir, 0o700) })
	if os.Getuid() == 0 {
		t.Skip("root ignores the dir mode")
	}
	err := e.store.write(testName, e.read())
	if err == nil || !strings.HasPrefix(err.Error(), "mcp token file: ") {
		t.Errorf("write = %v", err)
	}
	e.checkNoLeak(errText(err))
	entries, _ := os.ReadDir(e.store.Dir)
	for _, x := range entries {
		if strings.HasSuffix(x.Name(), ".tmp") {
			t.Errorf("temp file %s stays", x.Name())
		}
	}
}
