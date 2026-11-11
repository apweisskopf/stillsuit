package app

import "testing"

// On macOS the record reads the machine and makes the runner. There is no
// runner before it.
func TestRealDirPlatformDarwin(t *testing.T) {
	p := realDirPlatform()
	if p.runner != nil || p.machine == nil || !p.builtIn() {
		t.Errorf("runner %v machine set %v built in %v", p.runner, p.machine != nil, p.builtIn())
	}
}
