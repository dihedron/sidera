package std

import "time"

// Hurry shortens the pauses of detached commands, for the tests.
func Hurry() { waitFor, startFor, pause = 2*time.Second, 2*time.Second, 50*time.Millisecond }
