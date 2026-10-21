package errdefs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
)

func TestKindMappings(t *testing.T) {
	t.Parallel()
	tests := []struct {
		err       error
		kind      Kind
		exit      int
		status    int
		transient bool
	}{
		{nil, KindUnknown, ExitOK, http.StatusOK, false},
		{errors.New("plain"), KindUnknown, ExitError, http.StatusInternalServerError, false},
		{New(KindInvalidArgument, "bad flag"), KindInvalidArgument, ExitUsage, http.StatusBadRequest, false},
		{New(KindNotFound, "nope"), KindNotFound, ExitError, http.StatusNotFound, false},
		{New(KindAlreadyExists, "dup"), KindAlreadyExists, ExitError, http.StatusConflict, false},
		{New(KindFailedPrecondition, "docker down"), KindFailedPrecondition, ExitPrecondition, http.StatusPreconditionFailed, false},
		{New(KindPermissionDenied, "read-only"), KindPermissionDenied, ExitError, http.StatusForbidden, false},
		{New(KindUnauthenticated, "login"), KindUnauthenticated, ExitError, http.StatusUnauthorized, false},
		{New(KindUnavailable, "503"), KindUnavailable, ExitError, http.StatusServiceUnavailable, true},
		{New(KindNotImplemented, "soon"), KindNotImplemented, ExitError, http.StatusNotImplemented, false},
		{ErrChangesDetected, KindChangesDetected, ExitChanges, http.StatusInternalServerError, false},
		{context.Canceled, KindCanceled, ExitInterrupted, 499, false},
		{context.DeadlineExceeded, KindDeadlineExceeded, ExitError, http.StatusGatewayTimeout, true},
		{fmt.Errorf("installing argocd: %w", New(KindConflict, "busy")), KindConflict, ExitError, http.StatusConflict, false},
	}
	for _, tt := range tests {
		name := "nil"
		if tt.err != nil {
			name = tt.err.Error()
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := KindOf(tt.err); got != tt.kind {
				t.Errorf("KindOf = %v, want %v", got, tt.kind)
			}
			if got := ExitCode(tt.err); got != tt.exit {
				t.Errorf("ExitCode = %d, want %d", got, tt.exit)
			}
			if got := HTTPStatus(tt.err); got != tt.status {
				t.Errorf("HTTPStatus = %d, want %d", got, tt.status)
			}
			if got := IsTransient(tt.err); got != tt.transient {
				t.Errorf("IsTransient = %v, want %v", got, tt.transient)
			}
		})
	}
}

func TestCancellationWinsOverExplicitKind(t *testing.T) {
	t.Parallel()
	err := Wrap(KindUnavailable, fmt.Errorf("dial cluster: %w", context.Canceled))
	if !IsCanceled(err) {
		t.Fatalf("KindOf = %v, want canceled", KindOf(err))
	}
	if IsTransient(err) {
		t.Fatal("a canceled operation must never be retried")
	}
}

func TestWrapAndHintsAreNilSafe(t *testing.T) {
	t.Parallel()
	if Wrap(KindNotFound, nil) != nil {
		t.Fatal("Wrap(nil) must be nil")
	}
	if WithHint(nil, "x") != nil {
		t.Fatal("WithHint(nil) must be nil")
	}
	base := errors.New("boom")
	if !errors.Is(WithHint(base, ""), base) {
		t.Fatal("empty hint must keep the error")
	}
}

func TestHintsCollectedOutermostFirstWithoutDuplicates(t *testing.T) {
	t.Parallel()
	inner := WithHint(New(KindFailedPrecondition, "docker is not running"), "start colima: colima start")
	mid := WithHint(fmt.Errorf("creating cluster: %w", inner), "run `hangar doctor`")
	joined := errors.Join(mid, WithHint(errors.New("other"), "run `hangar doctor`"))
	got := Hints(joined)
	want := []string{"run `hangar doctor`", "start colima: colima start"}
	if !slices.Equal(got, want) {
		t.Fatalf("Hints = %q, want %q", got, want)
	}
	if !Is(joined, KindFailedPrecondition) {
		t.Fatalf("KindOf(joined) = %v", KindOf(joined))
	}
	if ExitCode(joined) != ExitPrecondition {
		t.Fatalf("ExitCode(joined) = %d", ExitCode(joined))
	}
}

func TestNewfWrapsCause(t *testing.T) {
	t.Parallel()
	cause := errors.New("connection refused")
	err := Newf(KindUnavailable, "prometheus unreachable: %w", cause)
	if !errors.Is(err, cause) {
		t.Fatal("Newf must preserve %w cause")
	}
	if err.Error() != "prometheus unreachable: connection refused" {
		t.Fatalf("Error() = %q", err.Error())
	}
}

func TestKindString(t *testing.T) {
	t.Parallel()
	if KindNotFound.String() != "not found" {
		t.Fatal(KindNotFound.String())
	}
	if Kind(200).String() != "kind(200)" {
		t.Fatal(Kind(200).String())
	}
}

func TestQuiet(t *testing.T) {
	t.Parallel()
	if Quiet(nil) != nil {
		t.Fatal("Quiet(nil) must be nil")
	}
	err := fmt.Errorf("doctor: %w", Quiet(New(KindFailedPrecondition, "2 checks failed")))
	if !IsQuiet(err) || ExitCode(err) != ExitPrecondition {
		t.Fatalf("IsQuiet = %v, ExitCode = %d", IsQuiet(err), ExitCode(err))
	}
	if IsQuiet(errors.New("loud")) {
		t.Fatal("plain errors are not quiet")
	}
}
