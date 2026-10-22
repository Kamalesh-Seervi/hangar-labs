package retry

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

var errTransient = errdefs.New(errdefs.KindUnavailable, "api server busy")

func TestDoRetriesTransientUntilSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		err := Do(t.Context(), Policy{Initial: time.Second, MaxAttempts: 5}, func(context.Context) error {
			calls++
			if calls < 3 {
				return errTransient
			}
			return nil
		})
		if err != nil || calls != 3 {
			t.Fatalf("err = %v, calls = %d", err, calls)
		}
	})
}

func TestDoStopsOnPermanentAndNonRetryable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := errors.New("bad manifest")
		calls := 0
		err := Do(t.Context(), Policy{}, func(context.Context) error {
			calls++
			return Permanent(errdefs.Wrap(errdefs.KindUnavailable, base))
		})
		if !errors.Is(err, base) || calls != 1 {
			t.Fatalf("permanent: err = %v, calls = %d", err, calls)
		}

		calls = 0
		err = Do(t.Context(), Policy{}, func(context.Context) error {
			calls++
			return errdefs.New(errdefs.KindInvalidArgument, "nope")
		})
		if !errdefs.Is(err, errdefs.KindInvalidArgument) || calls != 1 {
			t.Fatalf("non-retryable: err = %v, calls = %d", err, calls)
		}
	})
}

func TestDoHonorsMaxAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		err := Do(t.Context(), Policy{Initial: time.Second, MaxAttempts: 4}, func(context.Context) error {
			calls++
			return errTransient
		})
		if calls != 4 || !errors.Is(err, errTransient) {
			t.Fatalf("calls = %d, err = %v", calls, err)
		}
	})
}

func TestDoHonorsMaxElapsed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := Do(t.Context(), Policy{Initial: time.Second, Max: time.Second, MaxElapsed: 5 * time.Second}, func(context.Context) error {
			return errTransient
		})
		if !errors.Is(err, errTransient) {
			t.Fatalf("err = %v", err)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("exceeded MaxElapsed: %v", elapsed)
		}
	})
}

func TestDoStopsWhenContextCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		go func() {
			time.Sleep(1500 * time.Millisecond)
			cancel()
		}()
		err := Do(ctx, Policy{Initial: time.Second, Max: time.Second}, func(context.Context) error {
			calls++
			return errTransient
		})
		if !errdefs.IsCanceled(err) {
			t.Fatalf("err = %v (kind %v), want canceled", err, errdefs.KindOf(err))
		}
		if calls < 1 {
			t.Fatal("fn never called")
		}
	})
}

func TestDelayIsBoundedByCeiling(t *testing.T) {
	t.Parallel()
	p := Policy{Initial: 100 * time.Millisecond, Max: time.Second, Multiplier: 2}.withDefaults()
	for attempt := 1; attempt <= 20; attempt++ {
		ceiling := min(100*time.Millisecond<<min(attempt-1, 30), time.Second)
		for range 100 {
			if d := p.delay(attempt); d < 0 || d > ceiling {
				t.Fatalf("attempt %d: delay %v outside [0, %v]", attempt, d, ceiling)
			}
		}
	}
}
