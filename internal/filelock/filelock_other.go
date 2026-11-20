//go:build !unix

package filelock

import (
	"context"
	"os"
)

// Lock does nothing here, as there are no file locks. The caller goes on
// without the lock, as on a file system without working locks.
func Lock(ctx context.Context, path string, o Options) (*os.File, error) {
	return nil, nil
}
