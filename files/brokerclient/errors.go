package brokerclient

import (
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Kind is what a broker failure means to the API. The routes that use the
// client (IMM-2426, IMM-2427) translate a Kind to their own status with
// errors.Is against the sentinels below, never by reading Status.
type Kind struct{ name string }

func (k *Kind) Error() string { return k.name }

// The kinds. The broker's status table maps to them in kindOf.
var (
	// ErrBadRequest is a 400: the path, flag or project id is malformed. For
	// the API this is a bug or a path it should have rejected first.
	ErrBadRequest = &Kind{"files broker: bad request"}
	// ErrUnauthorized is a 401: the API's token is wrong. A deployment
	// fault, not the caller's.
	ErrUnauthorized = &Kind{"files broker: token refused"}
	// ErrForbidden is a 403 on a write: the entry exists but an agent
	// changed its mode.
	ErrForbidden = &Kind{"files broker: permission denied"}
	// ErrNotFound is a 404: no such project folder, file or parent. Reads
	// also answer it for a permission failure or an escape.
	ErrNotFound = &Kind{"files broker: not found"}
	// ErrTimeout is a 408: the upload stalled or took too long.
	ErrTimeout = &Kind{"files broker: upload timed out"}
	// ErrConflict is a 409: the target exists, hash mismatch, a directory
	// where a file is wanted, a non-empty directory without recursive.
	ErrConflict = &Kind{"files broker: conflict"}
	// ErrTooLarge is a 413: the upload is over broker.MaxFileBytes. The
	// client also returns it, without sending, for a known size over it.
	ErrTooLarge = &Kind{"files broker: file too large"}
	// ErrRangeNotSatisfiable is a 416 on a Range read.
	ErrRangeNotSatisfiable = &Kind{"files broker: range not satisfiable"}
	// ErrUnprocessable is a 422: not a directory for list, or not a regular
	// file for content (a FIFO, socket or device).
	ErrUnprocessable = &Kind{"files broker: unprocessable"}
	// ErrBusy is a 503: the broker is at its in-flight limit. Idempotent
	// reads were already retried before this is returned.
	ErrBusy = &Kind{"files broker: busy"}
	// ErrInternal is a 500 or any other status the table does not know.
	ErrInternal = &Kind{"files broker: internal error"}
	// ErrUnavailable is no usable answer at all: connection refused, a
	// timeout of the client's own, a reset. The broker may or may not have
	// acted.
	ErrUnavailable = &Kind{"files broker: unreachable"}
)

// Error is a failure answered by the broker, or a transport failure when
// Status is 0.
type Error struct {
	Kind *Kind
	// Status is the HTTP status, 0 for a transport failure.
	Status int
	// Message is the broker's own text; safe to log, not to show a user.
	Message string
	// RetryAfter is the broker's Retry-After, zero when absent.
	RetryAfter time.Duration
	Err        error
}

func (e *Error) Error() string {
	switch {
	case e.Status == 0 && e.Err != nil:
		return fmt.Sprintf("%s: %v", e.Kind, e.Err)
	case e.Message != "":
		return fmt.Sprintf("%s (%d): %s", e.Kind, e.Status, e.Message)
	}
	return fmt.Sprintf("%s (%d)", e.Kind, e.Status)
}

// Is makes errors.Is(err, ErrNotFound) work.
func (e *Error) Is(target error) bool { return target == e.Kind }

func (e *Error) Unwrap() error { return e.Err }

// IsKind reports whether err is a broker failure of kind k.
func IsKind(err error, k *Kind) bool { return errors.Is(err, k) }

func kindOf(status int) *Kind {
	switch status {
	case http.StatusBadRequest:
		return ErrBadRequest
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusForbidden:
		return ErrForbidden
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusRequestTimeout:
		return ErrTimeout
	case http.StatusConflict:
		return ErrConflict
	case http.StatusRequestEntityTooLarge:
		return ErrTooLarge
	case http.StatusRequestedRangeNotSatisfiable:
		return ErrRangeNotSatisfiable
	case http.StatusUnprocessableEntity:
		return ErrUnprocessable
	case http.StatusServiceUnavailable:
		return ErrBusy
	}
	return ErrInternal
}
