package larkauth

import (
	"context"
	"errors"
	"time"
)

const (
	// refreshTokenTimeout bounds an in-flight single-use refresh call once detached from parent cancellation.
	refreshTokenTimeout = 30 * time.Second
	// persistTokenTimeout bounds all attempts to persist a rotated token pair after parent cancellation is detached.
	persistTokenTimeout   = 15 * time.Second
	persistAttemptTimeout = 5 * time.Second
	persistTokenAttempts  = 3
)

var persistTokenBackoff = []time.Duration{100 * time.Millisecond, 300 * time.Millisecond}

// RefreshToken guards a single-use OAuth refresh call against mid-flight cancellation: if ctx is already
// canceled before the request starts, it returns ctx.Err() without burning the refresh token; once started,
// it detaches from parent cancellation with a bounded timeout so shutdown cannot discard a newly rotated pair.
func RefreshToken[T any](ctx context.Context, refresh func(context.Context) (T, error)) (T, error) {
	if err := ctx.Err(); err != nil {
		var zero T
		return zero, err
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTokenTimeout)
	defer cancel()
	return refresh(rctx)
}

// PersistToken persists a rotated token pair using context.WithoutCancel(ctx) with a bounded total budget,
// per-attempt timeout, and short backoff retries so shutdown cancellation or a brief database blip does not
// strand a newly rotated refresh token in memory. stopErr, when non-nil, halts retries when errors.Is matches.
func PersistToken[T any](ctx context.Context, save func(context.Context) (T, error), stopErr error) error {
	saveCtx, cancelAll := context.WithTimeout(context.WithoutCancel(ctx), persistTokenTimeout)
	defer cancelAll()
	var lastErr error
	for attempt := range persistTokenAttempts {
		if attempt > 0 {
			wait := persistTokenBackoff[min(attempt-1, len(persistTokenBackoff)-1)]
			if err := sleepCtx(saveCtx, wait); err != nil {
				return lastErr
			}
		}
		attemptCtx, cancelAttempt := context.WithTimeout(saveCtx, persistAttemptTimeout)
		_, err := save(attemptCtx)
		cancelAttempt()
		if err == nil || (stopErr != nil && errors.Is(err, stopErr)) {
			return err
		}
		lastErr = err
	}
	return lastErr
}

// SealTokenPair seals an access and refresh token pair using seal, stopping on the first error.
func SealTokenPair(access, refresh string, seal func(string) (string, error)) (string, string, error) {
	sealedAccess, err := seal(access)
	if err != nil {
		return "", "", err
	}
	sealedRefresh, err := seal(refresh)
	if err != nil {
		return "", "", err
	}
	return sealedAccess, sealedRefresh, nil
}
