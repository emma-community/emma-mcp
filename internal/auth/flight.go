package auth

import "context"

// flight is one run of a function that concurrent callers share: the
// first caller starts it, the others wait for its result. It runs to its
// end even when every caller gave up waiting (its context is detached), so
// a refresh the issuer already answered is not lost.
type flight[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// startFlight runs fn in the background with ctx's values but not its
// cancellation.
func startFlight[T any](ctx context.Context, fn func(context.Context) (T, error)) *flight[T] {
	f := &flight[T]{done: make(chan struct{})}
	ctx = context.WithoutCancel(ctx)
	go func() {
		defer close(f.done)
		f.val, f.err = fn(ctx)
	}()
	return f
}

// wait returns the flight's result, or ctx's error when ctx ends first.
func (f *flight[T]) wait(ctx context.Context) (T, error) {
	select {
	case <-f.done:
		return f.val, f.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}
