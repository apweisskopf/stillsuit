package app

import (
	"context"

	"stillsuit/internal/dirmount"
)

// setDirRunner sets the machine read. On macOS the helper runs in the
// podman machine, from a Linux build embedded in the binary. The record
// step reads the machine once and makes the runner for it. Without an
// embedded helper there is no runner, so the record is skipped.
func setDirRunner(p *dirPlatform) {
	if dirmount.HasHelper() {
		p.machine = machineRunner
	}
}

// machineRunner reads the machine of the active connection and returns its
// shares and the runner for it.
func machineRunner(ctx context.Context) ([]string, dirmount.Runner, error) {
	name, shares, err := activeMachine(ctx)
	if err != nil {
		return nil, nil, err
	}
	return shares, dirmount.NewMachine(name, shares), nil
}
