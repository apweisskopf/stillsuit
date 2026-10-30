package sshagent

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// Agent message types for the list request.
const (
	msgRequestIdentities = 11
	msgIdentitiesAnswer  = 12
)

// hostAgentTimeout is how long CheckHostAgent waits for the host agent.
// Tests shorten it.
var hostAgentTimeout = 5 * time.Second

// CheckHostAgent asks the host agent at socket for its keys and returns
// how many it holds. It is for the preflight. An empty socket, or no
// answer within 5 seconds, is an error. No keys is not an error, the
// caller warns.
func CheckHostAgent(socket string) (int, error) {
	if socket == "" {
		return 0, errors.New("SSH hosts are set but SSH_AUTH_SOCK is unset or empty, start an ssh-agent on the host")
	}
	c, err := net.DialTimeout("unix", socket, hostAgentTimeout)
	if err != nil {
		return 0, fmt.Errorf("ssh-agent at %s does not answer: %v", socket, err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(hostAgentTimeout)); err != nil {
		return 0, fmt.Errorf("ssh-agent at %s: %v", socket, err)
	}
	n, err := countKeys(c)
	if err != nil {
		return 0, fmt.Errorf("ssh-agent at %s does not answer: %v", socket, err)
	}
	return n, nil
}

// countKeys sends a list request and reads the number of keys from the
// answer. The keys themselves are not parsed.
func countKeys(rw io.ReadWriter) (int, error) {
	if err := writeMsg(rw, []byte{msgRequestIdentities}); err != nil {
		return 0, err
	}
	reply, err := readMsg(rw)
	if err != nil {
		return 0, err
	}
	if len(reply) < 5 || reply[0] != msgIdentitiesAnswer {
		return 0, errors.New("unexpected reply to a list request")
	}
	return int(binary.BigEndian.Uint32(reply[1:5])), nil
}
