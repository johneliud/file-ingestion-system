package app

import (
	"context"
	"errors"
	"os"
	"os/signal"
)

// SignalContext returns a context that is canceled when the first of the given
// signals is received. Default signal handling is restored immediately after
// that first signal, so a subsequent signal terminates the process immediately.
//
// The returned cancel function releases the signal registration and cancels the
// context. It is safe to call more than once.
func SignalContext(parent context.Context, signals ...os.Signal) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	received := make(chan os.Signal, 1)
	signal.Notify(received, signals...)

	go func() {
		select {
		case <-received:
			signal.Stop(received)
			cancel()
		case <-ctx.Done():
			signal.Stop(received)
		}
	}()

	return ctx, func() {
		signal.Stop(received)
		cancel()
	}
}

// IsExpectedCancellation reports whether err was caused by context cancellation.
func IsExpectedCancellation(err error) bool {
	return errors.Is(err, context.Canceled)
}
