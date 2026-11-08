package currentrepo

import "strings"

// Cut lengths for output. The raw value is cut first, then escaped.
const (
	maxNameOut = 64
	maxURLOut  = 256
)

// EscapeName makes a remote name safe for output and logs. The agent can
// write .git/config, so the name is untrusted. The name is cut to 64 bytes
// first. A name with only letters, digits, ".", "_" and "-" stays as it is.
// Any other name is put in double quotes, with '"', '\', spaces and bytes
// outside printable ASCII as \xNN. A cut name gets "..." right after it,
// after the closing quote.
func EscapeName(name string) string {
	cut := len(name) > maxNameOut
	if cut {
		name = name[:maxNameOut]
	}
	plain := name != ""
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '.' || ch == '_' || ch == '-') {
			plain = false
			break
		}
	}
	s := name
	if !plain {
		s = `"` + escapeBytes(name) + `"`
	}
	if cut {
		s += "..."
	}
	return s
}

// EscapeURL makes a remote URL safe for output and logs. The URL is cut to
// 256 bytes first. Then '"', '\', spaces and bytes outside printable ASCII
// are written as \xNN. A cut URL gets "..." right after it. EscapeURL does
// not remove a user or password, the caller strips those first.
func EscapeURL(u string) string {
	cut := len(u) > maxURLOut
	if cut {
		u = u[:maxURLOut]
	}
	s := escapeBytes(u)
	if cut {
		s += "..."
	}
	return s
}

// escapeBytes writes '"', '\', spaces and bytes outside printable ASCII as
// \xNN with lowercase hex.
func escapeBytes(s string) string {
	const hex = "0123456789abcdef"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '"' || ch == '\\' || ch <= ' ' || ch > '~' {
			b.WriteString(`\x`)
			b.WriteByte(hex[ch>>4])
			b.WriteByte(hex[ch&0xf])
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// EscapePath makes a dir path safe for output. It escapes like EscapeURL
// but never cuts, so the whole path stays visible.
func EscapePath(p string) string { return escapeBytes(p) }
