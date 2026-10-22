// Package retry runs operations with exponential backoff and full jitter.
package retry

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// Policy configures Do. Zero values select sensible defaults.
type Policy struct {
	// Initial is the base delay before the first retry (default 200ms).
	Initial time.Duration
	// Max caps a single delay (default 10s).
	Max time.Duration
	// Multiplier grows the delay ceiling per attempt (default 2).
	Multiplier float64
	// MaxAttempts bounds the total number of calls; 0 means unlimited.
	MaxAttempts int
	// MaxElapsed bounds the total time spent; 0 means unlimited.
	MaxElapsed time.Duration
	// Retryable decides whether an error may be retried (default errdefs.IsTransient).
	Retryable func(error) bool
}

// Default is suitable for calls to local services and the Kubernetes API.
var Default = Policy{Initial: 200 * time.Millisecond, Max: 10 * time.Second, Multiplier: 2, MaxAttempts: 8}

type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent marks err as non-retryable regardless of its kind.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

// Do calls fn until it succeeds, returns a non-retryable error, the policy is
// exhausted, or ctx is done. The returned error wraps the last failure.
func Do(ctx context.Context, p Policy, fn func(context.Context) error) error {
	p = p.withDefaults()
	start := time.Now()
	for attempt := 1; ; attempt++ {
		err := fn(ctx)
		if err == nil {
			return nil
		}
		var perm *permanentError
		if errors.As(err, &perm) {
			return perm.err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return errors.Join(err, ctxErr)
		}
		if !p.Retryable(err) {
			return err
		}
		if p.MaxAttempts > 0 && attempt >= p.MaxAttempts {
			return fmt.Errorf("giving up after %d attempts: %w", attempt, err)
		}
		delay := p.delay(attempt)
		if p.MaxElapsed > 0 && time.Since(start)+delay > p.MaxElapsed {
			return fmt.Errorf("giving up after %d attempts (%s): %w", attempt, p.MaxElapsed, err)
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return errors.Join(err, ctx.Err())
		case <-t.C:
		}
	}
}

func (p Policy) withDefaults() Policy {
	if p.Initial <= 0 {
		p.Initial = 200 * time.Millisecond
	}
	if p.Max <= 0 {
		p.Max = 10 * time.Second
	}
	if p.Multiplier < 1 {
		p.Multiplier = 2
	}
	if p.Retryable == nil {
		p.Retryable = errdefs.IsTransient
	}
	return p
}

// delay returns a full-jitter delay: uniform in [0, min(Max, Initial*Multiplier^(attempt-1))].
func (p Policy) delay(attempt int) time.Duration {
	ceiling := float64(p.Initial)
	for i := 1; i < attempt && ceiling < float64(p.Max); i++ {
		ceiling *= p.Multiplier
	}
	ceiling = min(ceiling, float64(p.Max))
	return time.Duration(rand.Int64N(int64(ceiling) + 1)) //nolint:gosec // jitter does not need a CSPRNG
}
