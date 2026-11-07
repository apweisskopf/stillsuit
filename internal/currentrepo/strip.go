package currentrepo

import "strings"

// StripURL removes the user part and a password from a remote URL. Every URL
// that stillsuit stores in the pins file, prints or logs goes through it
// first, then through EscapeURL for output. It works on any host and scheme:
//
//	https://me:secret@github.com/me/app.git -> https://github.com/me/app.git
//	ssh://git@host:22/g/p                   -> ssh://host:22/g/p
//	git@github.com:up/app.git               -> github.com:up/app.git
//
// The user part ends at the last "@" of the authority, as in ParseURL. So
// ParseURL gives the same result for the stripped URL as for the raw one. A
// local path stays as it is.
func StripURL(u string) string {
	if i := strings.Index(u, "://"); i > 0 && validScheme(u[:i]) {
		rest := u[i+len("://"):]
		end := strings.IndexAny(rest, "/?#")
		if end < 0 {
			end = len(rest)
		}
		if at := strings.LastIndexByte(rest[:end], '@'); at >= 0 {
			return u[:i+len("://")] + rest[at+1:]
		}
		return u
	}
	// scp-like: a ":" with no "/" before it. Anything else is a local path,
	// as git sees it.
	before, _, ok := strings.Cut(u, ":")
	if !ok || strings.Contains(before, "/") {
		return u
	}
	if at := strings.LastIndexByte(before, '@'); at >= 0 {
		return u[at+1:]
	}
	return u
}

// validScheme accepts the scheme bytes git accepts: letters, digits, "+",
// "-" and ".".
func validScheme(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}
