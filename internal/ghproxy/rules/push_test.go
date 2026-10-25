package rules

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
)

var (
	zeroOID = strings.Repeat("0", 40)
	oidA    = strings.Repeat("a", 40)
	oidB    = strings.Repeat("b", 40)
	oid256  = strings.Repeat("c", 64)
	zero256 = strings.Repeat("0", 64)
)

// caps is shaped like the capabilities git sends on push.
const caps = "\x00 report-status-v2 side-band-64k quiet object-format=sha1 agent=git/2.47.0"

// pkt encodes one pkt-line.
func pkt(s string) string {
	return fmt.Sprintf("%04x%s", len(s)+4, s)
}

// cmds builds a command part: the commands as pkt-lines, caps on the
// first, then a flush packet.
func cmds(lines ...string) string {
	var b strings.Builder
	for i, l := range lines {
		if i == 0 {
			l += caps
		}
		b.WriteString(pkt(l + "\n"))
	}
	b.WriteString("0000")
	return b.String()
}

func cmd(old, new, ref string) string {
	return old + " " + new + " " + ref
}

// pushReq is a POST git-receive-pack with its parsed commands.
func pushReq(body string) Request {
	_, p := ReadPush(strings.NewReader(body))
	return Request{Method: "POST", Host: gh, Path: "/o/r.git/git-receive-pack", Push: p}
}

func TestPushFlow(t *testing.T) {
	req := r("POST", gh, "/o/r.git/git-receive-pack", "")
	d := Decide(req, cfgWrite)
	if d.Allow || d.Pending != NeedPush || d.Rule != "git-receive-pack" || d.Repo != "o/r" || d.Cfg != 1 || d.Reason != "" {
		t.Fatalf("first call: %+v", d)
	}
	// Without write the body is never asked for.
	if d := Decide(req, cfgRead); d.Pending != Done || d.Allow {
		t.Errorf("read: %+v", d)
	}
	// info/refs needs write too.
	if d := Decide(r("GET", gh, "/o/r/info/refs", rp), cfgWrite); !d.Allow || d.Rule != "git-receive-pack" {
		t.Errorf("info/refs: %+v", d)
	}
	runDecide(t, []decideCase{
		{"push query", cfgWrite, r("POST", gh, "/o/r.git/git-receive-pack", "x=1"), false, "git-receive-pack", Done},
		{"push get", cfgWrite, r("GET", gh, "/o/r.git/git-receive-pack", ""), false, "git-receive-pack", Done},
		{"push put", cfgWrite, r("PUT", gh, "/o/r.git/git-receive-pack", ""), false, "git-receive-pack", Done},
		{"push encoding", cfgWrite, Request{Method: "POST", Host: gh, Path: "/o/r.git/git-receive-pack", ContentEncoding: []string{"gzip"}}, false, "git-receive-pack", Done},
	})
}

func TestPushCommands(t *testing.T) {
	tests := []struct {
		name string
		body string
		// rule is "" for allow.
		rule string
		why  string
	}{
		{"probe", "0000", "", ""},
		{"create branch", cmds(cmd(zeroOID, oidA, "refs/heads/x")), "", ""},
		{"update branch", cmds(cmd(oidA, oidB, "refs/heads/main")), "", ""},
		{"no newline", pkt(cmd(oidA, oidB, "refs/heads/main")+caps) + "0000", "", ""},
		{"no caps", pkt(cmd(oidA, oidB, "refs/heads/main")) + "0000", "", ""},
		{"two branches", cmds(cmd(oidA, oidB, "refs/heads/a"), cmd(zeroOID, oidB, "refs/heads/b/c")), "", ""},
		{"create tag", cmds(cmd(zeroOID, oidA, "refs/tags/v1")), "", ""},
		{"sha256", cmds(cmd(zero256, oid256, "refs/heads/x")), "", ""},
		{"shallow", pkt("shallow "+oidA) + cmds(cmd(oidA, oidB, "refs/heads/x")), "", ""},
		{"utf-8 branch", cmds(cmd(oidA, oidB, "refs/heads/caf\xc3\xa9")), "", ""},

		{"delete branch", cmds(cmd(oidA, zeroOID, "refs/heads/x")), "never", "is never allowed: deletes refs/heads/x"},
		{"delete second", cmds(cmd(oidA, oidB, "refs/heads/a"), cmd(oidA, zeroOID, "refs/heads/x")), "never", "is never allowed: deletes refs/heads/x"},
		{"delete tag", cmds(cmd(oidA, zeroOID, "refs/tags/v1")), "never", "is never allowed: deletes refs/tags/v1"},
		{"delete sha256", cmds(cmd(oid256, zero256, "refs/heads/x")), "never", "is never allowed: deletes refs/heads/x"},
		{"move tag", cmds(cmd(oidA, oidB, "refs/tags/v1")), "never", "is never allowed: moves tag refs/tags/v1"},

		{"notes ref", cmds(cmd(zeroOID, oidA, "refs/notes/x")), "git-receive-pack", "outside refs/heads/ and refs/tags/"},
		{"pull ref", cmds(cmd(zeroOID, oidA, "refs/pull/1/head")), "git-receive-pack", "outside"},
		{"upper heads", cmds(cmd(zeroOID, oidA, "refs/Heads/x")), "git-receive-pack", "outside"},
		{"HEAD", cmds(cmd(oidA, oidB, "HEAD")), "git-receive-pack", "outside"},
		{"delete outside", cmds(cmd(oidA, zeroOID, "refs/notes/x")), "git-receive-pack", "outside"},
		{"empty branch name", cmds(cmd(zeroOID, oidA, "refs/heads/")), "git-receive-pack", "bad ref name"},
		{"dotdot ref", cmds(cmd(zeroOID, oidA, "refs/heads/a..b")), "git-receive-pack", "bad ref name"},
		{"dot component", cmds(cmd(zeroOID, oidA, "refs/heads/a/.b")), "git-receive-pack", "bad ref name"},
		{"lock component", cmds(cmd(zeroOID, oidA, "refs/heads/a.lock/b")), "git-receive-pack", "bad ref name"},
		{"double slash ref", cmds(cmd(zeroOID, oidA, "refs/heads/a//b")), "git-receive-pack", "bad ref name"},
		{"tilde ref", cmds(cmd(zeroOID, oidA, "refs/heads/a~1")), "git-receive-pack", "bad ref name"},
		{"reflog ref", cmds(cmd(zeroOID, oidA, "refs/heads/a@{1}")), "git-receive-pack", "bad ref name"},
		{"control ref", cmds(cmd(zeroOID, oidA, "refs/heads/a\x01")), "git-receive-pack", "bad ref name"},

		{"push-cert", pkt("push-cert"+caps+"\n") + pkt("certificate version 0.1\n") + pkt("push-cert-end\n") + "0000", "git-receive-pack", "push certificates are not allowed"},
		{"shallow after command", cmds(cmd(oidA, oidB, "refs/heads/x"), "shallow "+oidA), "git-receive-pack", "unexpected shallow line"},
		{"shallow only", pkt("shallow "+oidA) + "0000", "git-receive-pack", "shallow lines without commands"},
		{"shallow bad id", pkt("shallow x") + cmds(cmd(oidA, oidB, "refs/heads/x")), "git-receive-pack", "unexpected shallow line"},
		{"unknown line", cmds("hello world"), "git-receive-pack", "unexpected pkt-line"},
		{"extra field", cmds(cmd(oidA, oidB, "refs/heads/x y")), "git-receive-pack", "unexpected pkt-line"},
		{"upper oid", cmds(cmd(strings.ToUpper(oidA), oidB, "refs/heads/x")), "git-receive-pack", "unexpected pkt-line"},
		{"short oid", cmds(cmd("abc", oidB, "refs/heads/x")), "git-receive-pack", "unexpected pkt-line"},
		{"mixed oid length", cmds(cmd(zeroOID, oid256, "refs/heads/x")), "git-receive-pack", "unexpected pkt-line"},
		{"nul in second", cmds(cmd(oidA, oidB, "refs/heads/a"), cmd(oidA, oidB, "refs/heads/b")+"\x00x"), "git-receive-pack", "unexpected pkt-line"},
		{"bad caps", pkt(cmd(oidA, oidB, "refs/heads/a")+"\x00x\x01") + "0000", "git-receive-pack", "bad capabilities"},
		{"delim packet", cmds(cmd(oidA, oidB, "refs/heads/a"))[:len(cmds(cmd(oidA, oidB, "refs/heads/a")))-4] + "0001", "git-receive-pack", "unexpected special pkt-line"},
		{"empty packet", "0004", "git-receive-pack", "unexpected special pkt-line"},
		{"short length", "0003", "git-receive-pack", "unexpected special pkt-line"},
		{"upper hex length", "00A0" + strings.Repeat("x", 156), "git-receive-pack", "bad pkt-line length"},
		{"bad length", "zzzz", "git-receive-pack", "bad pkt-line length"},
		{"no flush", pkt(cmd(oidA, oidB, "refs/heads/a") + caps), "git-receive-pack", "could not read the push commands"},
		{"truncated", "00ff" + cmd(oidA, oidB, "refs/heads/a"), "git-receive-pack", "could not read the push commands"},
		{"empty body", "", "git-receive-pack", "could not read the push commands"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(pushReq(tt.body), cfgWrite)
			if tt.rule == "" {
				if !d.Allow || d.Rule != "git-receive-pack" || d.Repo != "o/r" || d.Cfg != 1 {
					t.Fatalf("got %+v", d)
				}
				return
			}
			if d.Allow || d.Pending != Done || d.Rule != tt.rule || d.Repo != "o/r" || d.Cfg != 1 {
				t.Fatalf("got %+v", d)
			}
			if !strings.Contains(d.Reason, tt.why) {
				t.Errorf("reason %q lacks %q", d.Reason, tt.why)
			}
			if tt.rule != "never" && !strings.HasPrefix(d.Reason, "stillsuit: denied by GitHub proxy: no rule allows POST /o/r.git/git-receive-pack: ") {
				t.Errorf("reason %q", d.Reason)
			}
		})
	}
}

// TestReadPushStopsAtFlush checks that ReadPush leaves the push options
// and the pack in the reader and returns exactly the bytes it read.
func TestReadPushStopsAtFlush(t *testing.T) {
	head := cmds(cmd(oidA, oidB, "refs/heads/x"))
	rest := pkt("push-option=ci.skip\n") + "0000" + "PACK\x00\x00\x00\x02"
	rd := strings.NewReader(head + rest)
	raw, p := ReadPush(rd)
	if p.Problem != "" || len(p.Commands) != 1 {
		t.Fatalf("got %+v", p)
	}
	if string(raw) != head {
		t.Errorf("raw = %q, want %q", raw, head)
	}
	left, _ := io.ReadAll(rd)
	if string(left) != rest {
		t.Errorf("left = %q, want %q", left, rest)
	}
	want := PushCommand{Old: oidA, New: oidB, Ref: "refs/heads/x"}
	if p.Commands[0] != want {
		t.Errorf("command = %+v", p.Commands[0])
	}
}

// countReader counts the bytes read from it.
type countReader struct {
	r io.Reader
	n int
}

func (c *countReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += n
	return n, err
}

func TestReadPushCap(t *testing.T) {
	var b strings.Builder
	for i := 0; b.Len() < 2*MaxPushCommands; i++ {
		l := cmd(zeroOID, oidA, fmt.Sprintf("refs/heads/b%d", i))
		if i == 0 {
			l += caps
		}
		b.WriteString(pkt(l + "\n"))
	}
	b.WriteString("0000")
	cr := &countReader{r: strings.NewReader(b.String())}
	raw, p := ReadPush(cr)
	if p.Problem != "the command part is larger than 64 KiB" || p.Commands != nil {
		t.Fatalf("got %+v", p)
	}
	if cr.n > MaxPushCommands || len(raw) > MaxPushCommands {
		t.Errorf("read %d bytes, raw %d, cap %d", cr.n, len(raw), MaxPushCommands)
	}

	// A command part right at the cap passes.
	target := MaxPushCommands - 4
	body := pkt(cmd(zeroOID, oidA, "refs/heads/x") + caps + "\n")
	base := len(pkt(cmd(zeroOID, oidA, "refs/heads/")))
	for i := 0; target-len(body) > 2000; i++ {
		body += pkt(cmd(zeroOID, oidA, fmt.Sprintf("refs/heads/%04d-", i)+strings.Repeat("y", 900)))
	}
	body += pkt(cmd(zeroOID, oidA, "refs/heads/"+strings.Repeat("z", target-len(body)-base)))
	body += "0000"
	if len(body) != MaxPushCommands {
		t.Fatalf("test body is %d bytes", len(body))
	}
	if _, p := ReadPush(strings.NewReader(body)); p.Problem != "" {
		t.Errorf("at the cap: %q", p.Problem)
	}
	if _, p := ReadPush(bytes.NewReader([]byte(body[:len(body)-4] + pkt("x") + "0000"))); p.Problem == "" {
		t.Errorf("over the cap passed")
	}
}

// TestDecidePushDefensive checks that Decide checks the commands again,
// in case a caller builds Push by hand.
func TestDecidePushDefensive(t *testing.T) {
	for _, c := range []PushCommand{
		{Old: "x", New: oidA, Ref: "refs/heads/x"},
		{Old: oidA, New: oidB, Ref: "refs/heads/a b"},
		{Old: oidA, New: oidB, Ref: ""},
	} {
		req := Request{Method: "POST", Host: gh, Path: "/o/r/git-receive-pack", Push: &Push{Commands: []PushCommand{c}}}
		if d := Decide(req, cfgWrite); d.Allow {
			t.Errorf("%+v allowed", c)
		}
	}
}
