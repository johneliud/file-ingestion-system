package app

import (
	"context"
	"errors"
	"os"
	"os/signal"
)

// SignalContext cancels its context on the first of the given signals; default handling resumes immediately, so a second signal terminates the process.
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

func IsExpectedCancellation(err error) bool {
	return errors.Is(err, context.Canceled)
}
