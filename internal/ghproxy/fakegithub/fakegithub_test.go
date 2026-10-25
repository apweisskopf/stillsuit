package fakegithub

import (
	"encoding/json"
	"testing"
)

func gqlBody(query string) []byte {
	b, _ := json.Marshal(map[string]any{"query": query, "variables": map[string]any{"id": "R_1"}})
	return b
}

func TestIsMutation(t *testing.T) {
	lookup := "query($id: ID!) { node(id: $id) { __typename ... on Repository { nameWithOwner } } }"
	for _, c := range []struct {
		name     string
		body     []byte
		mutation bool
		lookup   bool
	}{
		{"query", gqlBody("query { viewer { login } }"), false, false},
		{"lookup", gqlBody(lookup), false, true},
		{"mutation", gqlBody("mutation { addStar(input: {}) { clientMutationId } }"), true, false},
		{"after a comment", gqlBody("# hi\nmutation { addStar(input: {}) { clientMutationId } }"), true, false},
		{"after a query", gqlBody("query A { viewer { login } } mutation B { addStar(input: {}) { clientMutationId } }"), true, false},
		{"lookup with a mutation", gqlBody(lookup + " mutation { addStar(input: {}) { clientMutationId } }"), true, false},
		{"upper case", gqlBody("MUTATION { x }"), true, false},
		{"not JSON", []byte("mutation { x }"), true, false},
		{"no query", []byte(`{"variables":{}}`), true, false},
	} {
		if got := isMutation(c.body); got != c.mutation {
			t.Errorf("%s: isMutation = %v, want %v", c.name, got, c.mutation)
		}
		if got := isLookup(c.body); got != c.lookup {
			t.Errorf("%s: isLookup = %v, want %v", c.name, got, c.lookup)
		}
	}
}
