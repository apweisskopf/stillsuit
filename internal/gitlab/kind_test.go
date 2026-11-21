package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
)

func listOf(t *testing.T, k control.Kind) ListItems {
	t.Helper()
	raw, err := k.List()
	if err != nil {
		t.Fatal(err)
	}
	var l ListItems
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestKindList(t *testing.T) {
	gl := &config.GitLab{Host: testHost, Rules: []config.GitLabRule{rule("team/**", "write"), rule("x/y", "read")}}
	k := NewKind(gl, nil)
	want := ListItems{Section: true, Rules: []ListRule{
		{Match: "team/**", Permissions: "write", Source: "config"},
		{Match: "x/y", Permissions: "read", Source: "config"},
	}}
	if got := listOf(t, k); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if n, ok := k.Count(); n != 2 || !ok {
		t.Errorf("count %d %v", n, ok)
	}
}

func TestKindListNoSection(t *testing.T) {
	k := NewKind(nil, nil)
	if got := listOf(t, k); got.Section || len(got.Rules) != 0 {
		t.Errorf("got %+v", got)
	}
	if n, ok := k.Count(); n != 0 || ok {
		t.Errorf("count %d %v", n, ok)
	}
}

func TestKindSectionWithoutRules(t *testing.T) {
	k := NewKind(&config.GitLab{Host: testHost, Rules: []config.GitLabRule{}}, nil)
	if got := listOf(t, k); !got.Section || len(got.Rules) != 0 {
		t.Errorf("got %+v", got)
	}
	if n, ok := k.Count(); n != 0 || !ok {
		t.Errorf("count %d %v", n, ok)
	}
}

// Without a gitlab section a change fails with exit code 1 and a fail
// line.
func TestKindNoSection(t *testing.T) {
	var log bytes.Buffer
	k := NewKind(nil, &log)
	for _, op := range []string{"add", "remove"} {
		var err error
		if op == "add" {
			_, err = k.Add(context.Background(), json.RawMessage(`{"match":"a/b","permissions":"read"}`))
		} else {
			_, err = k.Remove(context.Background(), json.RawMessage(`{"matches":["a/b"]}`))
		}
		var ce *control.Error
		if !errors.As(err, &ce) || ce.Code != control.CodeFailed || !strings.Contains(ce.Message, "no gitlab section") {
			t.Errorf("%s: %v", op, err)
		}
		if !strings.Contains(log.String(), "control: fail "+op+" gitlab reason=no-gitlab-section\n") {
			t.Errorf("%s: log %q", op, log.String())
		}
	}
}

// The payloads of add and remove keep their JSON shape. The command side
// and the session side share these types.
func TestChangePayloadsJSON(t *testing.T) {
	b, err := json.Marshal(AddArgs{Match: "team/app", Permissions: "read", Last: true})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"match":"team/app","permissions":"read","last":true}` {
		t.Errorf("AddArgs %s", b)
	}
	b, _ = json.Marshal(RemoveArgs{Matches: []string{"a/b", "c/d"}})
	if string(b) != `{"matches":["a/b","c/d"]}` {
		t.Errorf("RemoveArgs %s", b)
	}
	b, _ = json.Marshal(AddResult{Number: 1, Rule: ListRule{Match: "a/b", Permissions: "write", Source: SourceAdded}, Read: 2, Write: 3})
	if string(b) != `{"number":1,"rule":{"match":"a/b","permissions":"write","source":"added"},"read":2,"write":3}` {
		t.Errorf("AddResult %s", b)
	}
	b, _ = json.Marshal(RemoveResult{Removed: []ListRule{}, NoProject: true})
	if string(b) != `{"removed":[],"read":0,"write":0,"no_project":true}` {
		t.Errorf("RemoveResult %s", b)
	}
}
