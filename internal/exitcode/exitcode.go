// Package exitcode holds the exit statuses of spec §11 and the error that
// carries one out of a command.
package exitcode

import (
	"errors"
	"fmt"
)

// The exit statuses of sidera.
const (
	// OK is success; with --detailed-exitcode, success without changes.
	OK = 0
	// Failed is a failure beyond the tolerated max_fail, or a command that failed.
	Failed = 1
	// Changed is success with changes, with --detailed-exitcode only.
	Changed = 2
	// Usage is a usage, configuration, lockfile, plugin or schema error, before anything ran.
	Usage = 3
	// Aborted is a run stopped by its deadline, its step budget or an interrupt.
	Aborted = 4
)

// Error makes a command exit with Code; Err, if any, is printed first.
type Error struct {
	Code int
	Err  error
}

// Error is the text of the error inside, or the status when there is none.
func (e *Error) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("exit status %d", e.Code)
	}
	return e.Err.Error()
}

func (e *Error) Unwrap() error { return e.Err }

// With wraps err so that the command exits with code.
func With(code int, err error) error { return &Error{Code: code, Err: err} }

// Of is the exit status for the error a command returned: its code if it
// carries one, Failed otherwise.
func Of(err error) int {
	if err == nil {
		return OK
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return Failed
}

// Message is what to print for err: nothing for an Error without a cause.
func Message(err error) string {
	var e *Error
	if errors.As(err, &e) && e.Err == nil {
		return ""
	}
	return err.Error()
}
