package dbos

import (
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// userTimeout ends a connection whose data nobody has acknowledged for the
// time. Keepalives do not cover that case: they are for idle connections, and
// Linux sends data again and again for a quarter of an hour.
func userTimeout(c syscall.RawConn, after time.Duration) error {
	var err error
	if e := c.Control(func(fd uintptr) {
		err = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(after.Milliseconds())) //nolint:gosec // a file descriptor
	}); e != nil {
		return e
	}
	return err
}
