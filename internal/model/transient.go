package model

import "errors"

// TransientError marks a failure that should clear without a change to the
// work itself, such as an AI provider outage, an exhausted quota, or a rejected
// API key. The job queue retries these for days instead of dead-lettering them.
type TransientError struct {
	Err error
}

func (e *TransientError) Error() string { return e.Err.Error() }

func (e *TransientError) Unwrap() error { return e.Err }

// IsTransient reports whether err or any error it wraps is a TransientError.
func IsTransient(err error) bool {
	var transient *TransientError
	return errors.As(err, &transient)
}
