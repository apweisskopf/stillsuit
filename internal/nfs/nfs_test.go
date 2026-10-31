package nfs

import (
	"runtime"
	"testing"
)

func TestIs(t *testing.T) {
	if _, err := Is(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	_, err := Is("/does/not/exist")
	if runtime.GOOS == "linux" && err == nil {
		t.Error("no error for a missing path")
	}
}
