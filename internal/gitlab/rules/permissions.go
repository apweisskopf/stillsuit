package rules

// Permission set names.
const (
	Read  = "read"
	Write = "write"
)

// tokenPermissions maps a permission set to the fine-grained token
// permission names of GitLab. GitLab answers an unknown name with 500, so
// the names are fixed here and never come from the config.
var tokenPermissions = map[string][]string{
	Read:  {"download_code"},
	Write: {"download_code", "push_code"},
}

// TokenPermissions returns the token permission names of a permission set.
// The bool is false for an unknown set. The slice is a copy.
func TokenPermissions(set string) ([]string, bool) {
	p, ok := tokenPermissions[set]
	if !ok {
		return nil, false
	}
	return append([]string(nil), p...), true
}
