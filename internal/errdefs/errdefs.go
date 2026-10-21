// Package errdefs defines hangar's error taxonomy.
//
// Errors that cross package boundaries should carry a Kind so that the CLI can
// choose an exit code, the HTTP layer a status code, and retry logic can tell
// transient failures from permanent ones. Hints attach actionable advice for
// humans (for example "run `hangar doctor`").
package errdefs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// Kind classifies an error.
type Kind uint8

// Error kinds. Keep in sync with kindNames, ExitCode and HTTPStatus.
const (
	KindUnknown Kind = iota
	KindInvalidArgument
	KindNotFound
	KindAlreadyExists
	KindConflict
	KindFailedPrecondition
	KindPermissionDenied
	KindUnauthenticated
	KindUnavailable
	KindDeadlineExceeded
	KindCanceled
	KindNotImplemented
	KindChangesDetected
	KindInternal
)

var kindNames = [...]string{
	KindUnknown:            "unknown",
	KindInvalidArgument:    "invalid argument",
	KindNotFound:           "not found",
	KindAlreadyExists:      "already exists",
	KindConflict:           "conflict",
	KindFailedPrecondition: "failed precondition",
	KindPermissionDenied:   "permission denied",
	KindUnauthenticated:    "unauthenticated",
	KindUnavailable:        "unavailable",
	KindDeadlineExceeded:   "deadline exceeded",
	KindCanceled:           "canceled",
	KindNotImplemented:     "not implemented",
	KindChangesDetected:    "changes detected",
	KindInternal:           "internal",
}

func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return fmt.Sprintf("kind(%d)", uint8(k))
}

// Process exit codes used by the CLI.
const (
	ExitOK           = 0
	ExitError        = 1
	ExitUsage        = 2
	ExitPrecondition = 3
	ExitChanges      = 4
	ExitInterrupted  = 130
)

// ErrChangesDetected signals that a plan or drift check found differences.
// It is not a failure but maps to exit code 4 (like terraform -detailed-exitcode).
var ErrChangesDetected = New(KindChangesDetected, "changes detected")

type kindError struct {
	kind Kind
	err  error
}

func (e *kindError) Error() string { return e.err.Error() }
func (e *kindError) Unwrap() error { return e.err }

type hintError struct {
	hint string
	err  error
}

func (e *hintError) Error() string { return e.err.Error() }
func (e *hintError) Unwrap() error { return e.err }

type quietError struct{ err error }

func (e *quietError) Error() string { return e.err.Error() }
func (e *quietError) Unwrap() error { return e.err }

// Quiet marks err as already reported to the user, so the CLI only sets the
// exit code without printing it again. It returns nil when err is nil.
func Quiet(err error) error {
	if err == nil {
		return nil
	}
	return &quietError{err: err}
}

// IsQuiet reports whether err was marked with Quiet.
func IsQuiet(err error) bool {
	var q *quietError
	return errors.As(err, &q)
}

// New returns an error of the given kind.
func New(kind Kind, msg string) error {
	return &kindError{kind: kind, err: errors.New(msg)}
}

// Newf returns a formatted error of the given kind. %w verbs are honored.
func Newf(kind Kind, format string, args ...any) error {
	return &kindError{kind: kind, err: fmt.Errorf(format, args...)}
}

// Wrap classifies err with kind. It returns nil when err is nil.
func Wrap(kind Kind, err error) error {
	if err == nil {
		return nil
	}
	return &kindError{kind: kind, err: err}
}

// WithHint attaches human-facing advice to err. It returns nil when err is nil.
func WithHint(err error, hint string) error {
	if err == nil || hint == "" {
		return err
	}
	return &hintError{hint: hint, err: err}
}

// KindOf reports the kind of err. Cancellation always wins, so an operation
// interrupted by the user is never reported (or retried) as something else.
func KindOf(err error) Kind {
	if err == nil {
		return KindUnknown
	}
	if errors.Is(err, context.Canceled) {
		return KindCanceled
	}
	var ke *kindError
	if errors.As(err, &ke) {
		return ke.kind
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return KindDeadlineExceeded
	}
	return KindUnknown
}

// Is reports whether err is of the given kind.
func Is(err error, kind Kind) bool { return err != nil && KindOf(err) == kind }

// IsNotFound reports whether err is a KindNotFound error.
func IsNotFound(err error) bool { return Is(err, KindNotFound) }

// IsConflict reports whether err is a KindConflict error.
func IsConflict(err error) bool { return Is(err, KindConflict) }

// IsCanceled reports whether err is a cancellation.
func IsCanceled(err error) bool { return Is(err, KindCanceled) }

// IsTransient reports whether retrying the operation may succeed.
func IsTransient(err error) bool {
	switch KindOf(err) {
	case KindUnavailable, KindDeadlineExceeded:
		return true
	default:
		return false
	}
}

// Hints returns all hints attached anywhere in err's chain, outermost first,
// without duplicates.
func Hints(err error) []string {
	var hints []string
	seen := map[string]bool{}
	walk(err, func(e error) {
		if h, ok := e.(*hintError); ok && !seen[h.hint] { //nolint:errorlint // walk visits every wrapped error itself
			seen[h.hint] = true
			hints = append(hints, h.hint)
		}
	})
	return hints
}

// walk visits err and every error it wraps, depth first.
func walk(err error, visit func(error)) {
	if err == nil {
		return
	}
	visit(err)
	switch u := err.(type) { //nolint:errorlint // unwrapping one level at a time on purpose
	case interface{ Unwrap() error }:
		walk(u.Unwrap(), visit)
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			walk(e, visit)
		}
	}
}

// ExitCode maps err to a CLI exit code.
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	switch KindOf(err) {
	case KindInvalidArgument:
		return ExitUsage
	case KindFailedPrecondition:
		return ExitPrecondition
	case KindChangesDetected:
		return ExitChanges
	case KindCanceled:
		return ExitInterrupted
	default:
		return ExitError
	}
}

// HTTPStatus maps err to an HTTP status code.
func HTTPStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	switch KindOf(err) {
	case KindInvalidArgument:
		return http.StatusBadRequest
	case KindNotFound:
		return http.StatusNotFound
	case KindAlreadyExists, KindConflict:
		return http.StatusConflict
	case KindFailedPrecondition:
		return http.StatusPreconditionFailed
	case KindPermissionDenied:
		return http.StatusForbidden
	case KindUnauthenticated:
		return http.StatusUnauthorized
	case KindUnavailable:
		return http.StatusServiceUnavailable
	case KindDeadlineExceeded:
		return http.StatusGatewayTimeout
	case KindCanceled:
		return 499 // client closed request (nginx convention)
	case KindNotImplemented:
		return http.StatusNotImplemented
	default:
		return http.StatusInternalServerError
	}
}
