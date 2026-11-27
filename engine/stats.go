package engine

import "unsafe"

// Stats is a snapshot of a realm's resource usage and lifetime counters.
type Stats struct {
	// AllocatedBytes is the estimated bytes charged to the current or most
	// recent outermost call.
	AllocatedBytes int64
	// LiveBytes is the result of the most recent MeasureLive call (0 if
	// MeasureLive has never been called).
	LiveBytes int64
	// AllocLimitHits is the cumulative number of allocation budget overruns
	// recorded for this realm.
	AllocLimitHits int64
	// StepsUsed is the execution steps charged to the current or most recent
	// outermost call.
	StepsUsed int64
	// StepLimitHits is the cumulative number of execution step budget overruns
	// recorded for this realm.
	StepLimitHits int64
	// Interrupts is the cumulative number of Interrupt calls made on this realm.
	Interrupts int64
	// ICEntries is the number of inline cache slots allocated for this realm.
	ICEntries int
	// PendingJobs is the number of queued microtasks/promise jobs waiting to run.
	PendingJobs int
	// RegisterStackBytes is the current interpreter register stack capacity in
	// bytes (cap(stack) * sizeof(Value)).
	RegisterStackBytes int64
}

// Stats returns a point-in-time telemetry snapshot for r.
func (r *Realm) Stats() Stats {
	s := Stats{
		AllocatedBytes:     r.allocUsed,
		ICEntries:          len(r.ic),
		RegisterStackBytes: int64(cap(r.interp.stack)) * int64(unsafe.Sizeof(Value{})),
	}
	if p := r.interruptValue.Load(); p != nil {
		s.Interrupts = p.count
	}
	if lz := r.lazy; lz != nil {
		s.LiveBytes = lz.lastLive
		s.AllocLimitHits = lz.allocLimitHits
		s.StepsUsed = lz.stepUsed
		s.StepLimitHits = lz.stepLimitHits
		if j := lz.jobs; j != nil {
			s.PendingJobs = len(j.queue) - j.head
		}
	}
	return s
}
