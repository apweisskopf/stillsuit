package dirmount

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func TestValidate(t *testing.T) {
	ok := []Request{
		{Op: OpRecord, Pid: 7},
		{Op: OpRecord, Pid: 7, Items: []Item{{Path: "/a/b"}}},
		{Op: OpAttach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a"}, {Path: "/b c"}}},
		{Op: OpDetach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a", MountID: 3}}},
		{Op: OpAttach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a", ReadOnly: true, Project: &Project{Path: "/a/p/q", MountID: 4}}}},
	}
	for _, r := range ok {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	bad := map[string]Request{
		"unknown op":      {Op: "mount", Pid: 7},
		"no op":           {Pid: 7},
		"no pid":          {Op: OpRecord},
		"negative pid":    {Op: OpRecord, Pid: -1},
		"negative time":   {Op: OpRecord, Pid: 7, TimeoutMS: -1},
		"huge time":       {Op: OpRecord, Pid: 7, TimeoutMS: 3600001},
		"overflow time":   {Op: OpRecord, Pid: 7, TimeoutMS: 1 << 62},
		"attach no ns":    {Op: OpAttach, Pid: 7, Items: []Item{{Path: "/a"}}},
		"detach no ns":    {Op: OpDetach, Pid: 7, Items: []Item{{Path: "/a", MountID: 3}}},
		"attach no items": {Op: OpAttach, Pid: 7, MntNS: 9},
		"detach no items": {Op: OpDetach, Pid: 7, MntNS: 9},
		"detach no id":    {Op: OpDetach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a"}}},
		"attach with id":  {Op: OpAttach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a", MountID: 3}}},
		"record with id":  {Op: OpRecord, Pid: 7, Items: []Item{{Path: "/a", MountID: 3}}},
		"detach ro":       {Op: OpDetach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a", MountID: 3, ReadOnly: true}}},
		"record ro":       {Op: OpRecord, Pid: 7, Items: []Item{{Path: "/a", ReadOnly: true}}},
		"detach project":  {Op: OpDetach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a", MountID: 3, Project: &Project{Path: "/a/p", MountID: 4}}}},
		"project equal":   {Op: OpAttach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a", ReadOnly: true, Project: &Project{Path: "/a", MountID: 4}}}},
		"project outside": {Op: OpAttach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a", ReadOnly: true, Project: &Project{Path: "/ab", MountID: 4}}}},
		"project parent":  {Op: OpAttach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a/b", ReadOnly: true, Project: &Project{Path: "/a", MountID: 4}}}},
		"project dotdot":  {Op: OpAttach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a", ReadOnly: true, Project: &Project{Path: "/a/../b", MountID: 4}}}},
		"project no id":   {Op: OpAttach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a", ReadOnly: true, Project: &Project{Path: "/a/p"}}}},
		"project rw":      {Op: OpAttach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a", Project: &Project{Path: "/a/p", MountID: 4}}}},
		"relative":        {Op: OpRecord, Pid: 7, Items: []Item{{Path: "a/b"}}},
		"empty":           {Op: OpRecord, Pid: 7, Items: []Item{{Path: ""}}},
		"root":            {Op: OpRecord, Pid: 7, Items: []Item{{Path: "/"}}},
		"dotdot":          {Op: OpRecord, Pid: 7, Items: []Item{{Path: "/a/../b"}}},
		"dot":             {Op: OpRecord, Pid: 7, Items: []Item{{Path: "/a/./b"}}},
		"trailing slash":  {Op: OpRecord, Pid: 7, Items: []Item{{Path: "/a/"}}},
		"double slash":    {Op: OpRecord, Pid: 7, Items: []Item{{Path: "/a//b"}}},
		"nul":             {Op: OpRecord, Pid: 7, Items: []Item{{Path: "/a\x00b"}}},
	}
	for name, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestJSONNames(t *testing.T) {
	req := Request{Op: OpDetach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a", MountID: 3}}, TimeoutMS: 10000}
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"op":"detach","pid":7,"mnt_ns":9,"items":[{"path":"/a","mount_id":3}],"timeout_ms":10000}`
	if string(b) != want {
		t.Errorf("request = %s, want %s", b, want)
	}
	req = Request{Op: OpAttach, Pid: 7, MntNS: 9, Items: []Item{
		{Path: "/a", ReadOnly: true, Project: &Project{Path: "/a/p", MountID: 4}},
		{Path: "/b"},
	}}
	b, err = json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	want = `{"op":"attach","pid":7,"mnt_ns":9,"items":[{"path":"/a","read_only":true,"project":{"path":"/a/p","mount_id":4}},{"path":"/b"}]}`
	if string(b) != want {
		t.Errorf("request = %s, want %s", b, want)
	}
	back, err := decodeRequest(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if it := back.Items[0]; !it.ReadOnly || it.Project == nil || *it.Project != (Project{Path: "/a/p", MountID: 4}) || back.Items[1].ReadOnly || back.Items[1].Project != nil {
		t.Errorf("round trip = %+v", back)
	}
	b, err = json.Marshal(Result{Items: []ItemResult{{Path: "/a", State: StateMounted, MountID: 5, ProjectMountID: 6}}})
	if err != nil {
		t.Fatal(err)
	}
	want = `{"items":[{"path":"/a","state":"mounted","mount_id":5,"project_mount_id":6}]}`
	if string(b) != want {
		t.Errorf("result = %s, want %s", b, want)
	}
	res := Result{MntNS: 9, Items: []ItemResult{{Path: "/a", State: StateFailed, Err: "x"}}, Err: "y", MissingCall: "statmount"}
	b, err = json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	want = `{"mnt_ns":9,"items":[{"path":"/a","state":"failed","error":"x"}],"error":"y","missing_call":"statmount"}`
	if string(b) != want {
		t.Errorf("result = %s, want %s", b, want)
	}
	var backRes Result
	if err := json.Unmarshal(b, &backRes); err != nil {
		t.Fatal(err)
	}
	if backRes.Items[0].State != StateFailed || backRes.MissingCall != "statmount" {
		t.Errorf("round trip = %+v", backRes)
	}
}

func TestFailed(t *testing.T) {
	cases := []struct {
		res  Result
		want bool
	}{
		{Result{}, false},
		{Result{Items: []ItemResult{{State: StateRecorded}, {State: StateMounted}, {State: StateRemoved}, {State: StateGone}}}, false},
		{Result{Err: "x"}, true},
		{Result{Items: []ItemResult{{State: StateUndone}, {State: StateFailed}, {State: StateSkipped}}}, true},
		// An undo that failed leaves the dir mounted with an error.
		{Result{Items: []ItemResult{{State: StateMounted, Err: "undo: x"}}}, true},
	}
	for i, c := range cases {
		if got := c.res.Failed(); got != c.want {
			t.Errorf("%d: Failed = %v, want %v", i, got, c.want)
		}
	}
}

func TestHelperMainBadRequest(t *testing.T) {
	cases := map[string]string{
		"not json":      "nope",
		"unknown field": `{"op":"record","pid":7,"items":[],"extra":1}`,
		"invalid":       `{"op":"attach","pid":7,"items":[{"path":"/a"}]}`,
		"too large":     `{"op":"record","pid":7,"items":[{"path":"/` + strings.Repeat("a", maxMessage) + `"}]}`,
	}
	for name, in := range cases {
		var out bytes.Buffer
		code := HelperMain(strings.NewReader(in), &out)
		if code != 1 {
			t.Errorf("%s: exit %d, want 1", name, code)
		}
		var res Result
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("%s: output %q: %v", name, out.String(), err)
		}
		if !strings.HasPrefix(res.Err, "bad request: ") {
			t.Errorf("%s: error %q", name, res.Err)
		}
	}
}

// TestHelperDeadline checks that the deadline runs while the helper still
// waits for its request.
func TestHelperDeadline(t *testing.T) {
	r, w := io.Pipe()
	expired := make(chan struct{})
	done := make(chan int)
	go func() {
		done <- helperMain(r, io.Discard, 50*time.Millisecond, func() { close(expired) })
	}()
	select {
	case <-expired:
	case <-time.After(5 * time.Second):
		t.Fatal("the deadline did not run")
	}
	w.Close()
	if code := <-done; code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
}

func TestDecodeResult(t *testing.T) {
	req := Request{Op: OpAttach, Pid: 7, MntNS: 9, Items: []Item{{Path: "/a"}, {Path: "/b"}}}
	good := `{"mnt_ns":9,"items":[{"path":"/a","state":"mounted","mount_id":5},{"path":"/b","state":"mounted","mount_id":6}]}`
	res, err := decodeResult(req, []byte(good))
	if err != nil || res.Items[1].MountID != 6 {
		t.Fatalf("good: %+v %v", res, err)
	}
	// A run-level error needs no items.
	if _, err := decodeResult(req, []byte(`{"items":null,"error":"x"}`)); err != nil {
		t.Errorf("run error: %v", err)
	}
	bad := map[string]string{
		"not json":   "nope",
		"too few":    `{"items":[{"path":"/a","state":"mounted"}]}`,
		"wrong path": `{"items":[{"path":"/a","state":"mounted"},{"path":"/c","state":"mounted"}]}`,
	}
	for name, out := range bad {
		if _, err := decodeResult(req, []byte(out)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
