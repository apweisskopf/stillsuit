package rules

// MatchPattern reports whether s matches the whole of pattern. "*"
// matches any run of bytes, also an empty one, and "?" matches one byte.
// Everything else matches only itself, byte by byte, so case matters.
// This is how OpenSSH matches host certificate principals and
// known_hosts patterns.
func MatchPattern(pattern, s string) bool {
	p, i := 0, 0
	// star is the position after the last "*" in pattern, and next the
	// position in s to try for it next.
	star, next := -1, 0
	for i < len(s) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, next = p+1, i
			p++
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == s[i]):
			p++
			i++
		case star >= 0:
			next++
			p, i = star, next
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}

// LowerASCII lowers the ASCII letters of s and keeps all other bytes, like
// OpenSSH does.
func LowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
