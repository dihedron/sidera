//go:build !linux

package dbos

import (
	"syscall"
	"time"
)

// userTimeout does nothing: only Linux has the option. Elsewhere the system
// decides how long data is sent again.
func userTimeout(syscall.RawConn, time.Duration) error { return nil }
