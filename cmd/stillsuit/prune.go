package main

import (
	"context"

	"stillsuit/internal/misevol"
)

// runPrune removes the mise volumes that are no longer needed, see
// docs/spec/control.md. It reads no config and builds no image.
func (e *cmdEnv) runPrune(ctx context.Context) error {
	s := e.Mise
	if s == nil {
		s = misevol.New(misevol.DefaultConfig(e.Home), nil)
	}
	err := s.Prune(ctx, misevol.PruneOptions{Command: true, Stderr: e.Stderr})
	// A podman call that Ctrl-C ended fails with its own error.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return failf("%v", err)
	}
	return nil
}
