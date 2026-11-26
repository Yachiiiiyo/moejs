package engine

// interruptPayload boxes the value passed to Interrupt alongside the
// cumulative interrupt count so both are published atomically with zero
// fields added to Realm and zero races against realmLazy.
type interruptPayload struct {
	v     any
	count int64
}

// Interrupt requests that the running program stop. It is safe to call from
// any goroutine; the interpreter observes the flag at loop back-edges and
// function entry, natives through CheckInterrupt. A later Interrupt
// replaces the payload.
func (r *Realm) Interrupt(v any) {
	next := &interruptPayload{v: v}
	for {
		old := r.interruptValue.Load()
		if old != nil {
			next.count = old.count + 1
		} else {
			next.count = 1
		}
		if r.interruptValue.CompareAndSwap(old, next) {
			break
		}
	}
	r.interruptFlag.Store(1)
}

// ClearInterrupt resets the interrupt flag and payload. It does not cancel
// an allocation budget overrun of the running call: the next charge
// interrupts again, and the outermost return reports the overrun.
func (r *Realm) ClearInterrupt() {
	r.interruptFlag.Store(0)
	var cleared *interruptPayload
	for {
		old := r.interruptValue.Load()
		if old == nil || old.v == nil {
			return
		}
		if cleared == nil {
			cleared = &interruptPayload{}
		}
		cleared.count = old.count
		if r.interruptValue.CompareAndSwap(old, cleared) {
			return
		}
	}
}

// Interrupted reports whether an interrupt is pending (one atomic load).
func (r *Realm) Interrupted() bool { return r.interruptFlag.Load() != 0 }

// CheckInterrupt returns an *InterruptedError when an interrupt is pending.
// It builds the error itself rather than calling interruptError, which
// would cost the per-step checks of natives (interruptEvery,
// btMachine.tick) their inlining.
func (r *Realm) CheckInterrupt() error {
	if r.interruptFlag.Load() == 0 {
		return nil
	}
	var v any
	if p := r.interruptValue.Load(); p != nil {
		v = p.v
	}
	return &InterruptedError{Value: v}
}

// interruptError returns the *InterruptedError of an interrupt its caller
// saw pending. It does not load the flag again: a ClearInterrupt racing
// with the caller must not turn the interrupt it saw into a nil error, and
// so into an undefined result.
//
//go:noinline
func (r *Realm) interruptError() error {
	var v any
	if p := r.interruptValue.Load(); p != nil {
		v = p.v
	}
	return &InterruptedError{Value: v}
}
