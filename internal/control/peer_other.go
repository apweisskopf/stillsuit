//go:build !linux && !darwin

package control

import (
	"errors"
	"net"
)

// peerUID has no kernel check here, so every peer is denied.
func peerUID(c *net.UnixConn) (int, error) {
	return 0, errors.New("no peer uid check on this system")
}
