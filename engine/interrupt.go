package engine

import (
	"sync"
	"unsafe"
)

// interruptLocks is a process-wide striped mutex table serializing Interrupt
// and ClearInterrupt per Realm without adding any bytes to the Realm struct.
var interruptLocks [64]sync.Mutex

func (r *Realm) interruptLock() *sync.Mutex {
	return &interruptLocks[(uintptr(unsafe.Pointer(r))>>6)&63]
}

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
	_ = r.InterruptStamped(v)
}

// InterruptStamped is Interrupt returning the monotonic sequence number of
// this interrupt (usable with ClearInterruptSeq to clear only this interrupt).
func (r *Realm) InterruptStamped(v any) int64 {
	mu := r.interruptLock()
	mu.Lock()
	var seq int64 = 1
	if old := r.interruptValue.Load(); old != nil {
		seq = old.count + 1
	}
	r.interruptValue.Store(&interruptPayload{v: v, count: seq})
	r.interruptFlag.Store(1)
	mu.Unlock()
	return seq
}

// ClearInterrupt resets the interrupt flag and payload. It does not cancel
// an allocation budget overrun of the running call: the next charge
// interrupts again, and the outermost return reports the overrun.
func (r *Realm) ClearInterrupt() {
	mu := r.interruptLock()
	mu.Lock()
	r.interruptFlag.Store(0)
	if old := r.interruptValue.Load(); old != nil && old.v != nil {
		r.interruptValue.Store(&interruptPayload{count: old.count})
	}
	mu.Unlock()
}

// ClearInterruptSeq clears a pending interrupt only if the current interrupt
// sequence number matches seq (as returned by InterruptStamped). A later
// Interrupt with a newer sequence number is left undisturbed.
func (r *Realm) ClearInterruptSeq(seq int64) {
	if seq <= 0 {
		return
	}
	mu := r.interruptLock()
	mu.Lock()
	if old := r.interruptValue.Load(); old != nil && old.count == seq {
		r.interruptFlag.Store(0)
		if old.v != nil {
			r.interruptValue.Store(&interruptPayload{count: old.count})
		}
	}
	mu.Unlock()
}

// Interrupted reports whether an interrupt is pending (one atomic load).
func (r *Realm) Interrupted() bool { return r.interruptFlag.Load() != 0 }

// CheckInterrupt returns an *InterruptedError when an interrupt is pending.
// The common un-interrupted path is a single lock-free atomic load so
// per-step checks in natives stay inlined.
func (r *Realm) CheckInterrupt() error {
	if r.interruptFlag.Load() == 0 {
		return nil
	}
	return r.checkInterruptSlow()
}

// checkInterruptSlow reads the flag and payload under the realm's striped lock
// so a concurrent ClearInterrupt cannot cause a torn {flag==1, Value==nil}.
//
//go:noinline
func (r *Realm) checkInterruptSlow() error {
	mu := r.interruptLock()
	mu.Lock()
	if r.interruptFlag.Load() == 0 {
		mu.Unlock()
		return nil
	}
	var v any
	if p := r.interruptValue.Load(); p != nil {
		v = p.v
	}
	mu.Unlock()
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
