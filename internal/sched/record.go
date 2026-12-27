package sched

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// OpError is a failed operation.
type OpError struct {
	Kind, Host, Op, Message string
}

func (e *OpError) Error() string { return e.Message }

// maxRecord bounds what a step may add to a store.
const maxRecord = 1 << 20

// Codec turns the result of a call into bytes and back.
type Codec interface {
	Encode(v any) ([]byte, error)
	Decode(b []byte) (any, error)
}

// outcome is the recorded end of a step: its value or its error, with all of
// the error that a course or a failure policy can tell apart.
type outcome struct {
	Value   []byte    `json:"value,omitempty"`
	Error   string    `json:"error,omitempty"`
	Failed  bool      `json:"failed,omitempty"`
	Stopped bool      `json:"stopped,omitempty"` // ErrStopped
	Op      *OpError  `json:"op,omitempty"`
	Timeout *deadline `json:"timeout,omitempty"`
}

type deadline struct {
	Task, Host, Op string
	After          time.Duration
}

// encodeOutcome writes what an operation gave, for the database of runs: its
// value, or its error with what the course can ask about it (the kind, the
// deadline, whether the run stopped it). A value larger than maxRecord fails
// the operation.
func encodeOutcome(c Codec, v any, err error) ([]byte, error) {
	var o outcome
	if err != nil {
		var te *TimeoutError
		if errors.As(err, &te) {
			o.Timeout = &deadline{Task: te.TaskID, Host: te.Host, Op: te.Op, After: te.After}
			err = te.Err
		}
		o.Failed, o.Error, o.Stopped = true, err.Error(), errors.Is(err, ErrStopped)
		errors.As(err, &o.Op)
	} else if c != nil {
		b, err := c.Encode(v)
		if err != nil {
			return nil, err
		}
		if len(b) > maxRecord {
			return nil, &OpError{Kind: "too_large", Message: fmt.Sprintf("the result has %d bytes, and a run that can be resumed keeps %d at most: bring large data back with file.fetch", len(b), maxRecord)}
		}
		o.Value = b
	}
	return json.Marshal(o)
}

// decodeOutcome reads what encodeOutcome wrote. stepErr is the error that the
// operation had, which errors.Is and errors.As take as the first one; err
// says that the record cannot be read.
func decodeOutcome(c Codec, b []byte) (v any, stepErr, err error) {
	var o outcome
	if err := json.Unmarshal(b, &o); err != nil {
		return nil, nil, fmt.Errorf("recorded outcome: %w", err)
	}
	if !o.Failed {
		if c == nil {
			return nil, nil, nil
		}
		v, err := c.Decode(o.Value)
		if err != nil {
			return nil, nil, fmt.Errorf("recorded result: %w", err)
		}
		return v, nil, nil
	}
	re := &recordedError{msg: o.Error}
	if o.Stopped {
		re.is = append(re.is, ErrStopped)
	}
	if o.Op != nil {
		re.is = append(re.is, o.Op)
	}
	if d := o.Timeout; d != nil {
		return nil, &TimeoutError{TaskID: d.Task, Host: d.Host, Op: d.Op, After: d.After, Err: re}, nil
	}
	return nil, re, nil
}

// recordedError is an error of an earlier part of the run.
type recordedError struct {
	msg string
	is  []error
}

func (e *recordedError) Error() string   { return e.msg }
func (e *recordedError) Unwrap() []error { return e.is }
