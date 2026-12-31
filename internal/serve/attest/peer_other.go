//go:build !linux

package attest

import (
	"errors"
	"net"
)

// Supported says whether this system can tell who is at the other end of a
// socket.
const Supported = false

func peer(net.Conn) (int, error) {
	return 0, errors.New("the identity of runs is for Linux")
}
