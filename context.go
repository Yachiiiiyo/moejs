package moejs

import (
	"context"
	"sync/atomic"
)

// RunContext runs fn on rt and interrupts rt with context.Cause(ctx) if ctx
// ends before fn returns.
//
// If rt already has a pending interrupt or ctx is already done, fn is not
// called and an *InterruptedError is returned. When ctx.Done() == nil (such as
// context.Background), RunContext invokes fn directly with no callback or
// channel overhead.
//
// Otherwise RunContext registers a context.AfterFunc that interrupts rt, joins
// any already-started callback before RunContext returns (including when fn
// panics), and clears RunContext's own interrupt so neither a late callback
// nor a cancellation racing with fn's return can leave a pending interrupt on
// a pooled runtime. Any unrelated later Interrupt is preserved.
//
// If fn returns a non-nil error, RunContext returns it unchanged. If fn
// returns nil after ctx ended, RunContext returns an *InterruptedError
// carrying context.Cause(ctx).
func (rt *Runtime) RunContext(ctx context.Context, fn func(*Runtime) error) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := rt.realm.CheckInterrupt(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return &InterruptedError{Value: context.Cause(ctx)}
	}
	if ctx.Done() == nil {
		return fn(rt)
	}
	done := make(chan struct{})
	var seq atomic.Int64
	stop := context.AfterFunc(ctx, func() {
		seq.Store(rt.realm.InterruptStamped(context.Cause(ctx)))
		close(done)
	})
	defer func() {
		if !stop() {
			<-done
			rt.realm.ClearInterruptSeq(seq.Load())
		}
		if err == nil {
			if cause := context.Cause(ctx); cause != nil {
				err = &InterruptedError{Value: cause}
			}
		}
	}()
	return fn(rt)
}
