package rules

import (
	"strings"
	"testing"
)

// jsonCT is the Content-Type gh sends for GraphQL.
var jsonCT = []string{"application/json; charset=utf-8"}

func TestSanitizeTruncates(t *testing.T) {
	got := sanitize(strings.Repeat("a", 199) + "\x00" + strings.Repeat("b", 50))
	if want := strings.Repeat("a", 199) + "?"; got != want {
		t.Errorf("sanitize = %q, want %q", got, want)
	}
}
