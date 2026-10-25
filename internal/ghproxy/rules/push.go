package rules

import (
	"bytes"
	"io"
	"strings"
)

// MaxPushCommands caps the command part of a push body, pkt-line
// headers and the flush packet included.
const MaxPushCommands = 64 << 10

// PushCommand is one ref update of a push.
type PushCommand struct {
	Old, New, Ref string
}

// Push is the command part of a push body.
type Push struct {
	Commands []PushCommand
	// Problem says why the command part is not acceptable. It is empty
	// when the commands parsed.
	Problem string
}

// ReadPush reads the pkt-lines at the start of a git-receive-pack body,
// up to and including the first flush packet. It never reads past that
// flush packet, so the caller can forward the bytes it returns followed
// by the rest of r, the pack, as it is. Push options come after the
// flush packet and are not read.
//
// A read error or a malformed command part is reported in Push.Problem.
// Decide denies such a push.
func ReadPush(r io.Reader) ([]byte, *Push) {
	var raw []byte
	p := &Push{}
	fail := func(why string) ([]byte, *Push) {
		p.Commands = nil
		p.Problem = why
		return raw, p
	}
	shallow := false
	for {
		if len(raw)+4 > MaxPushCommands {
			return fail("the command part is larger than 64 KiB")
		}
		var hdr [4]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return fail("could not read the push commands")
		}
		raw = append(raw, hdr[:]...)
		n, ok := pktLen(hdr)
		if !ok {
			return fail("bad pkt-line length")
		}
		if n == 0 {
			break // flush packet
		}
		// 0001 to 0003 are special packets of protocol v2, 0004 is empty.
		if n <= 4 {
			return fail("unexpected special pkt-line")
		}
		if len(raw)+n-4 > MaxPushCommands {
			return fail("the command part is larger than 64 KiB")
		}
		buf := make([]byte, n-4)
		if _, err := io.ReadFull(r, buf); err != nil {
			return fail("could not read the push commands")
		}
		raw = append(raw, buf...)
		line := bytes.TrimSuffix(buf, []byte("\n"))

		switch {
		case bytes.HasPrefix(line, []byte("push-cert")):
			return fail("push certificates are not allowed")
		case bytes.HasPrefix(line, []byte("shallow ")):
			if len(p.Commands) > 0 || !isOID(string(line[len("shallow "):])) {
				return fail("unexpected shallow line")
			}
			shallow = true
			continue
		}
		cmd := string(line)
		if len(p.Commands) == 0 {
			// The first command carries the capabilities after a NUL.
			c, caps, _ := strings.Cut(cmd, "\x00")
			if !printable(caps) {
				return fail("bad capabilities")
			}
			cmd = c
		}
		c, ok := parseCommand(cmd)
		if !ok {
			return fail("unexpected pkt-line")
		}
		p.Commands = append(p.Commands, c)
	}
	if shallow && len(p.Commands) == 0 {
		return fail("shallow lines without commands")
	}
	return raw, p
}

// pktLen parses the 4 lowercase hex digits of a pkt-line header.
func pktLen(h [4]byte) (int, bool) {
	n := 0
	for _, c := range h {
		switch {
		case c >= '0' && c <= '9':
			n = n*16 + int(c-'0')
		case c >= 'a' && c <= 'f':
			n = n*16 + int(c-'a') + 10
		default:
			return 0, false
		}
	}
	return n, true
}

// parseCommand parses "<old> <new> <ref>".
func parseCommand(s string) (PushCommand, bool) {
	parts := strings.Split(s, " ")
	if len(parts) != 3 {
		return PushCommand{}, false
	}
	c := PushCommand{Old: parts[0], New: parts[1], Ref: parts[2]}
	if !validCommand(c) {
		return PushCommand{}, false
	}
	return c, true
}

// validCommand checks the shape of a command: two object ids of the
// same length and a non-empty ref with no NUL.
func validCommand(c PushCommand) bool {
	return isOID(c.Old) && isOID(c.New) && len(c.Old) == len(c.New) &&
		c.Ref != "" && !strings.ContainsAny(c.Ref, "\x00 ")
}

// isOID reports whether s is a lowercase SHA-1 or SHA-256 hex id.
func isOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func isZeroOID(s string) bool {
	return strings.Trim(s, "0") == ""
}

// printable reports whether s is printable ASCII, spaces included.
func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// validRefName applies the git ref name rules to the part after
// refs/heads/ or refs/tags/.
func validRefName(name string) bool {
	if name == "" || strings.Contains(name, "..") || strings.Contains(name, "@{") ||
		strings.HasSuffix(name, ".") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c == 0x7f || strings.IndexByte(" ~^:?*[\\", c) >= 0 {
			return false
		}
	}
	for _, comp := range strings.Split(name, "/") {
		if comp == "" || strings.HasPrefix(comp, ".") || strings.HasSuffix(comp, ".lock") {
			return false
		}
	}
	return true
}

// checkPush runs step 7, the body checks of a push. It returns nil when
// the push passes.
func checkPush(p *Push, t target) *Decision {
	deny := func(d Decision) *Decision { return &d }
	if p.Problem != "" {
		return deny(denyNoRule(t.rule, t.what, sanitize(p.Problem)))
	}
	for _, c := range p.Commands {
		ref := sanitize(c.Ref)
		if !validCommand(c) {
			return deny(denyNoRule(t.rule, t.what, "bad command"))
		}
		var name string
		switch {
		case strings.HasPrefix(c.Ref, "refs/heads/"):
			name = strings.TrimPrefix(c.Ref, "refs/heads/")
		case strings.HasPrefix(c.Ref, "refs/tags/"):
			name = strings.TrimPrefix(c.Ref, "refs/tags/")
		default:
			return deny(denyNoRule(t.rule, t.what, "ref "+ref+" is outside refs/heads/ and refs/tags/"))
		}
		if !validRefName(name) {
			return deny(denyNoRule(t.rule, t.what, "bad ref name "+ref))
		}
		if isZeroOID(c.New) {
			return deny(denyNever(t.what, "deletes "+ref))
		}
		if strings.HasPrefix(c.Ref, "refs/tags/") && !isZeroOID(c.Old) {
			return deny(denyNever(t.what, "moves tag "+ref))
		}
	}
	return nil
}
