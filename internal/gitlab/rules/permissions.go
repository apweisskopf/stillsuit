package rules

// Permission set names.
const (
	Read  = "read"
	Write = "write"
)

// readPermissions is the token permission list of the read set, in the
// order of the spec table.
var readPermissions = []string{
	"download_code",
	"read_project",
	"read_repository",
	"read_merge_request",
	"read_pipeline",
	"read_job",
	"read_branch",
	"read_commit",
	"read_repository_tag",
	"read_label",
	"read_member",
}

// tokenPermissions maps a permission set to the fine-grained token
// permission names of GitLab. GitLab answers an unknown name with 500, so
// the names are fixed here and never come from the config. The write set
// holds the full read list, because a project sits in one entry only.
var tokenPermissions = map[string][]string{
	Read: readPermissions,
	Write: append(append([]string(nil), readPermissions...),
		"push_code",
		"create_merge_request",
		"update_merge_request",
	),
}

// userPermissions are the token permissions at the user boundary. Every
// token gets them. A name at the wrong boundary mints but grants nothing,
// so they never go into a project entry.
var userPermissions = []string{"read_user"}

// TokenPermissions returns the token permission names of a permission set.
// The bool is false for an unknown set. The slice is a copy.
func TokenPermissions(set string) ([]string, bool) {
	p, ok := tokenPermissions[set]
	if !ok {
		return nil, false
	}
	return append([]string(nil), p...), true
}

// UserPermissions returns the token permission names at the user
// boundary. The slice is a copy.
func UserPermissions() []string {
	return append([]string(nil), userPermissions...)
}
