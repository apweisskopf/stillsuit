package rules

import "testing"

func TestMatchPattern(t *testing.T) {
	for _, tc := range []struct {
		pattern, s string
		want       bool
	}{
		{"", "", true},
		{"", "a", false},
		{"a", "", false},
		{"*", "", true},
		{"*", "anything", true},
		{"*", "[h.example.com]:2222", true},
		{"**", "x", true},
		{"a**", "a", true},
		{"?", "", false},
		{"?", "a", true},
		{"??", "a", false},
		{"??", "ab", true},
		{"a.example.com", "a.example.com", true},
		{"a.example.com", "A.example.com", false},
		{"h.example.com", "h.example.co", false},
		{"h.example.com", "xh.example.com", false},
		{"*.example.com", "a.example.com", true},
		{"*.example.com", "a.b.example.com", true},
		{"*.example.com", ".example.com", true},
		{"*.example.com", "example.com", false},
		{"*.example.com", "[h.example.com]:2222", false},
		{"[*.example.com]:2222", "[h.example.com]:2222", true},
		{"[*.example.com]:2222", "[h.example.com]:22", false},
		{"[*.example.com]:*", "[h.example.com]:2222", true},
		{"[x]", "[x]", true},
		{"h?.example.com", "h1.example.com", true},
		{"h?.example.com", "h.example.com", false},
		{"h?.example.com", "h12.example.com", false},
		{"build?", "build1", true},
		{"build?", "build", false},
		{"a*b*c", "abc", true},
		{"a*b*c", "axxbyyc", true},
		{"a*b*c", "axxbyy", false},
		{"a*b*c", "axxbyycd", false},
		{"a*b*c", "acb", false},
		{"a*c", "abcbc", true},
		{"*a*a*a*b", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", false},
		{"10.0.0.*", "10.0.0.1", true},
		{"10.0.0.?", "10.0.0.12", false},
	} {
		if got := MatchPattern(tc.pattern, tc.s); got != tc.want {
			t.Errorf("MatchPattern(%q, %q) = %v", tc.pattern, tc.s, got)
		}
	}
}
