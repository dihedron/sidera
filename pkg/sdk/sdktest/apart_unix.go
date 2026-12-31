//go:build unix

package sdktest

import (
	"os/exec"
	"syscall"
)

// apart gives a command a session of its own, as sshd does: a script that ends
// its own group of processes must not end the test.
func apart(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
