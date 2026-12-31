//go:build !unix

package sdktest

import "os/exec"

// apart does nothing where there are no sessions of POSIX, nor its shell.
func apart(*exec.Cmd) {}
