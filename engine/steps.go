package engine

import (
	"errors"
	"fmt"
	"math"
)

// ErrStepLimit is the sentinel for an execution step budget overrun. The
// *InterruptedError a call returns unwraps to a *StepLimitError, which
// matches this sentinel, so errors.Is(err, ErrStepLimit) reports it.
var ErrStepLimit = errors.New("moejs: step limit exceeded")

// StepLimitError is the Value of the *InterruptedError returned when a call
// exceeds its execution step budget. Limit is the configured step budget,
// Used is the step count that exceeded Limit, and Stack holds the formatted
// JS stack trace captured at the first overrun when JS frames were active
// ("" otherwise).
type StepLimitError struct {
	Limit int64
	Used  int64
	Stack string
}

// Error reports the overrun. The text starts with ErrStepLimit's text.
func (e *StepLimitError) Error() string {
	return fmt.Sprintf("moejs: step limit exceeded (used %d > limit %d)", e.Used, e.Limit)
}

// Is reports whether target is ErrStepLimit.
func (e *StepLimitError) Is(target error) bool { return target == ErrStepLimit }

// SetStepBudget installs n as the execution step budget and zeroes the step
// counter and any recorded step overrun. A value <= 0 disables the budget.
// When n <= 0 and no lazy state exists yet, SetStepBudget allocates nothing.
func (r *Realm) SetStepBudget(n int64) {
	if n <= 0 {
		if r.lazy != nil {
			r.lazy.stepMax = 0
			r.lazy.stepUsed = 0
			r.lazy.stepOverrun = nil
		}
		return
	}
	lz := r.lazyState()
	lz.stepMax = n
	lz.stepUsed = 0
	lz.stepOverrun = nil
}

// MaxSteps returns the realm's active execution step budget (0 if unlimited).
func (r *Realm) MaxSteps() int64 {
	if r.lazy == nil {
		return 0
	}
	return r.lazy.stepMax
}

// StepsUsed returns the execution steps charged to the current or most recent
// outermost entry.
func (r *Realm) StepsUsed() int64 {
	if r.lazy == nil {
		return 0
	}
	return r.lazy.stepUsed
}

// ChargeSteps accounts n execution steps against the current call's step
// budget. It returns nil when no step budget is active or n <= 0, and an
// *InterruptedError wrapping *StepLimitError when the charge exceeds the
// budget (or an earlier interrupt/overrun if one already fired).
func (r *Realm) ChargeSteps(n int64) error { return r.chargeStep(n) }

// chargeStep accounts n execution steps against the current call's step budget.
// When no step budget is active (r.lazy == nil || r.lazy.stepMax <= 0), it
// returns nil immediately without allocating.
func (r *Realm) chargeStep(n int64) error {
	lz := r.lazy
	if lz == nil || lz.stepMax <= 0 || n <= 0 {
		return nil
	}
	return r.chargeStepSlow(n)
}

// chargeStepSlow records the first step budget overrun of the outermost entry
// in realmLazy.stepOverrun and interrupts. An earlier host interrupt or
// allocation budget overrun takes precedence and is preserved. The overrun
// stays until the outermost return: later charges fail without charging and
// re-interrupt if a host ClearInterrupt ran meanwhile.
//
//go:noinline
func (r *Realm) chargeStepSlow(n int64) error {
	return r.chargeStepAt(n, nil)
}

// chargeStepFrame charges one step on entry to bytecode function fn. If the
// overrun happens at an outermost JS frame (nframes == 0, such as a microtask
// callback), fn is recorded in StepLimitError.Stack before publishing the
// interrupt.
//
//go:noinline
func (r *Realm) chargeStepFrame(fn *Object) error {
	return r.chargeStepAt(1, fn)
}

func (r *Realm) chargeStepAt(n int64, entryFn *Object) error {
	lz := r.lazy
	if lz.stepOverrun != nil {
		if r.interruptFlag.Load() == 0 {
			r.Interrupt(lz.stepOverrun)
		}
		return r.CheckInterrupt()
	}
	if lz.allocOverrun != nil {
		if r.interruptFlag.Load() == 0 {
			r.Interrupt(lz.allocOverrun)
		}
		return r.CheckInterrupt()
	}
	if r.interruptFlag.Load() != 0 {
		return r.CheckInterrupt()
	}
	used := lz.stepUsed
	sum := used + n
	if sum < used {
		sum = math.MaxInt64
	}
	lz.stepUsed = sum
	if sum <= lz.stepMax {
		return nil
	}
	lim := &StepLimitError{Limit: lz.stepMax, Used: sum}
	lz.stepOverrun = lim
	lz.stepLimitHits++
	if r.interp.nframes > 0 {
		lim.Stack = r.captureAllocStack()
	} else if entryFn != nil {
		lim.Stack = r.captureEntryStack(entryFn)
	}
	r.Interrupt(lim)
	return r.CheckInterrupt()
}

// captureEntryStack formats a single entry frame when a step limit overrun
// fires before enterFrame pushes onto r.interp.frames.
//
//go:noinline
func (r *Realm) captureEntryStack(fn *Object) string {
	if r.stackFormat == nil || fn == nil {
		return ""
	}
	savedMax := r.allocMax
	r.allocMax = 0
	var savedStep int64
	if r.lazy != nil {
		savedStep = r.lazy.stepMax
		r.lazy.stepMax = 0
	}
	defer func() {
		r.allocMax = savedMax
		if r.lazy != nil {
			r.lazy.stepMax = savedStep
		}
	}()
	frames := [1]StackFrame{{Fn: fn}}
	return r.stackFormat(r, frames[:])
}

// stepBackEdge checks for a pending interrupt and, when a step budget is
// active, charges one step for a backward branch. Kept out of line so
// (*Realm).run stays below the Go compiler's big-function IR node limit.
//
//go:noinline
func (r *Realm) stepBackEdge() error {
	if err := r.CheckInterrupt(); err != nil {
		return err
	}
	if lz := r.lazy; lz != nil && lz.stepMax > 0 {
		return r.chargeStepSlow(1)
	}
	return nil
}

// hasOverrun reports whether the current outermost entry recorded an
// allocation or step budget overrun.
func (r *Realm) hasOverrun() bool {
	l := r.lazy
	return l != nil && (l.allocOverrun != nil || l.stepOverrun != nil)
}

// ThrownValue returns the JavaScript value represented by err:
//   - Undefined() if err == nil;
//   - exc.Value if err is or wraps an *Exception;
//   - otherwise a new JS Error object whose message is err.Error() and which
//     keeps err for Exception.Unwrap (matching how a NativeFunc returning a Go
//     error converts it into a JS Error).
func (r *Realm) ThrownValue(err error) Value {
	if err == nil {
		return Undefined()
	}
	var exc *Exception
	if errors.As(err, &exc) && exc != nil {
		return exc.Value
	}
	return r.hostErrorValue(err)
}
