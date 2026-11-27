package engine

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/Yachiiiiyo/moejs/bytecode"
	"github.com/stretchr/testify/require"
)

func TestStepsZeroOverheadNoLazyAlloc(t *testing.T) {
	for _, shared := range []bool{false, true} {
		r := NewRealmWith(RealmOptions{SharedIntrinsics: shared})
		require.Nil(t, r.lazy, "fresh realm with MaxSteps=0 must not allocate lazy state")
		require.Equal(t, int64(0), r.MaxSteps())
		require.Equal(t, int64(0), r.StepsUsed())

		r.SetStepBudget(0)
		require.Nil(t, r.lazy, "SetStepBudget(0) must not allocate lazy state")
		r.SetStepBudget(-42)
		require.Nil(t, r.lazy, "SetStepBudget(<0) must not allocate lazy state")

		require.NoError(t, r.ChargeSteps(1000))
		require.Nil(t, r.lazy, "ChargeSteps with unlimited budget must not allocate lazy state")
		require.NoError(t, interruptEvery(r, interruptStride-1))
		require.Nil(t, r.lazy)

		st := r.Stats()
		require.Equal(t, int64(0), st.StepsUsed)
		require.Equal(t, int64(0), st.StepLimitHits)
	}
}

func TestStepsChargeAndBoundary(t *testing.T) {
	r := NewRealmWith(RealmOptions{MaxSteps: 100})
	require.Equal(t, int64(100), r.MaxSteps())
	require.Equal(t, int64(0), r.StepsUsed())

	// Non-positive charges are no-ops.
	require.NoError(t, r.ChargeSteps(0))
	require.NoError(t, r.ChargeSteps(-10))
	require.Equal(t, int64(0), r.StepsUsed())

	// Exact boundary succeeds.
	require.NoError(t, r.ChargeSteps(60))
	require.Equal(t, int64(60), r.StepsUsed())
	require.NoError(t, r.ChargeSteps(40))
	require.Equal(t, int64(100), r.StepsUsed())
	require.False(t, r.Interrupted())

	// Next step triggers StepLimitError.
	err := r.ChargeSteps(1)
	require.ErrorIs(t, err, ErrStepLimit)
	var ie *InterruptedError
	require.ErrorAs(t, err, &ie)
	var lim *StepLimitError
	require.ErrorAs(t, err, &lim)
	require.Equal(t, int64(100), lim.Limit)
	require.Equal(t, int64(101), lim.Used)
	require.True(t, strings.HasPrefix(lim.Error(), ErrStepLimit.Error()))
	require.Equal(t, int64(101), r.StepsUsed())
	require.Equal(t, int64(101), r.Stats().StepsUsed)
	require.Equal(t, int64(1), r.Stats().StepLimitHits)

	// Further charges do not overwrite the first overrun or bump hits.
	err2 := r.ChargeSteps(50)
	require.ErrorIs(t, err2, ErrStepLimit)
	var lim2 *StepLimitError
	require.ErrorAs(t, err2, &lim2)
	require.Equal(t, int64(101), lim2.Used)
	require.Equal(t, int64(1), r.Stats().StepLimitHits)

	// ClearInterrupt does not cancel the recorded overrun.
	r.ClearInterrupt()
	require.False(t, r.Interrupted())
	err3 := r.ChargeSteps(1)
	require.ErrorIs(t, err3, ErrStepLimit)
	require.True(t, r.Interrupted())

	// FinishOutermost reports the overrun and clears the interrupt cleanly.
	err = r.FinishOutermost(nil)
	require.ErrorIs(t, err, ErrStepLimit)
	require.False(t, r.Interrupted())
	require.Nil(t, r.FinishOutermost(nil))

	// Disabling the budget zeroes counters cleanly.
	r.SetStepBudget(0)
	require.Equal(t, int64(0), r.MaxSteps())
	require.Equal(t, int64(0), r.StepsUsed())
	require.NoError(t, r.ChargeSteps(1000))
	require.Equal(t, int64(0), r.StepsUsed())
}

func TestStepsOverflowSaturation(t *testing.T) {
	r := NewRealm()
	r.SetStepBudget(math.MaxInt64 - 1)
	require.NoError(t, r.ChargeSteps(math.MaxInt64-1))
	err := r.ChargeSteps(100)
	require.ErrorIs(t, err, ErrStepLimit)
	var lim *StepLimitError
	require.ErrorAs(t, err, &lim)
	require.Equal(t, int64(math.MaxInt64-1), lim.Limit)
	require.Equal(t, int64(math.MaxInt64), lim.Used)
	err = r.FinishOutermost(nil)
	require.ErrorIs(t, err, ErrStepLimit)
	require.False(t, r.Interrupted())
}

func TestStepsPrecedence(t *testing.T) {
	// 1. External interrupt first -> preserved, no step overrun recorded.
	r := NewRealm()
	r.SetStepBudget(10)
	r.Interrupt("external")
	err := r.ChargeSteps(100)
	var ie *InterruptedError
	require.ErrorAs(t, err, &ie)
	require.Equal(t, "external", ie.Value)
	require.NotErrorIs(t, err, ErrStepLimit)
	require.Equal(t, int64(0), r.Stats().StepLimitHits)
	outErr := r.FinishOutermost(err)
	require.ErrorAs(t, outErr, &ie)
	require.Equal(t, "external", ie.Value)
	r.ClearInterrupt()

	// 2. Step overrun first, then external interrupt -> step overrun wins at outermost,
	// while the later host interrupt is preserved via ClearInterruptSeq.
	r.SetStepBudget(10)
	err = r.ChargeSteps(20)
	require.ErrorIs(t, err, ErrStepLimit)
	r.Interrupt("late-external")
	outErr = r.FinishOutermost(r.CheckInterrupt())
	require.ErrorIs(t, outErr, ErrStepLimit)
	require.True(t, r.Interrupted())
	require.ErrorAs(t, r.CheckInterrupt(), &ie)
	require.Equal(t, "late-external", ie.Value)
	r.ClearInterrupt()
	require.Equal(t, int64(1), r.Stats().StepLimitHits)

	// 3. Alloc overrun first, then step charge -> alloc overrun preserved.
	r = NewRealm()
	r.SetAllocBudget(100)
	r.SetStepBudget(10)
	err = r.ChargeAlloc(500)
	require.ErrorIs(t, err, ErrAllocLimit)
	err = r.ChargeSteps(50)
	require.ErrorIs(t, err, ErrAllocLimit)
	require.NotErrorIs(t, err, ErrStepLimit)
	require.Equal(t, int64(1), r.Stats().AllocLimitHits)
	require.Equal(t, int64(0), r.Stats().StepLimitHits)
	outErr = r.FinishOutermost(nil)
	require.ErrorIs(t, outErr, ErrAllocLimit)
	require.False(t, r.Interrupted())

	// 4. Step overrun first, then alloc charge -> step overrun preserved.
	r = NewRealm()
	r.SetAllocBudget(100)
	r.SetStepBudget(10)
	err = r.ChargeSteps(50)
	require.ErrorIs(t, err, ErrStepLimit)
	err = r.ChargeAlloc(500)
	require.ErrorIs(t, err, ErrStepLimit)
	require.NotErrorIs(t, err, ErrAllocLimit)
	require.Equal(t, int64(1), r.Stats().StepLimitHits)
	require.Equal(t, int64(0), r.Stats().AllocLimitHits)
	outErr = r.FinishOutermost(nil)
	require.ErrorIs(t, outErr, ErrStepLimit)
	require.False(t, r.Interrupted())
}

func TestStepsInterruptEveryAndRegExp(t *testing.T) {
	r := NewRealm()
	r.SetStepBudget(2)
	for i := int64(0); i < interruptStride-1; i++ {
		require.NoError(t, interruptEvery(r, i))
	}
	require.Equal(t, int64(0), r.StepsUsed())
	require.NoError(t, interruptEvery(r, interruptStride-1))
	require.Equal(t, int64(1), r.StepsUsed())
	require.NoError(t, interruptEvery(r, 2*interruptStride-1))
	require.Equal(t, int64(2), r.StepsUsed())
	err := interruptEvery(r, 3*interruptStride-1)
	require.ErrorIs(t, err, ErrStepLimit)
	require.ErrorIs(t, r.FinishOutermost(err), ErrStepLimit)
	require.False(t, r.Interrupted())

	// RegExp backtracking VM obeys MaxSteps.
	r.SetStepBudget(5)
	rxBT, err := r.NewRegExp(FromGoString(`(a+)+\1c`), FromGoString(""))
	require.NoError(t, err)
	subjBT := FromGoString(strings.Repeat("a", 40) + "b")
	_, err = r.Call(ObjectValue(rxBT.GetOwnValueMust(r, "test")), ObjectValue(rxBT), []Value{StringValue(subjBT)})
	require.ErrorIs(t, err, ErrStepLimit)
	require.False(t, r.Interrupted())

	// RegExp native NFA matcher obeys MaxSteps on long scans.
	r.SetStepBudget(5)
	rxNat, err := r.NewRegExp(FromGoString(`[ab]+[cd]`), FromGoString(""))
	require.NoError(t, err)
	subjNat := FromGoString(strings.Repeat("a", 100000))
	_, err = r.Call(ObjectValue(rxNat.GetOwnValueMust(r, "test")), ObjectValue(rxNat), []Value{StringValue(subjNat)})
	require.ErrorIs(t, err, ErrStepLimit)
	require.False(t, r.Interrupted())
}

// GetOwnValueMust reads property name off o's prototype chain for test helpers.
func (o *Object) GetOwnValueMust(r *Realm, name string) *Object {
	v, err := o.Get(r, r.KeyFromGoString(name), ObjectValue(o))
	if err != nil {
		panic(err)
	}
	return v.AsObject()
}

func TestStepsThrownValue(t *testing.T) {
	r := NewRealm()
	require.True(t, r.ThrownValue(nil).IsUndefined())

	exc := &Exception{Value: IntValue(99)}
	require.Equal(t, IntValue(99), r.ThrownValue(exc))

	wrappedExc := fmt.Errorf("outer: %w", &Exception{Value: StringValue(FromGoString("oops"))})
	v := r.ThrownValue(wrappedExc)
	require.True(t, v.IsString())
	require.Equal(t, "oops", v.AsString().GoString())

	goErr := errors.New("storage failure")
	ev := r.ThrownValue(goErr)
	require.True(t, ev.IsObject())
	require.Equal(t, ClassError, ev.AsObject().Class())
	reThrown := &Exception{Value: ev}
	require.Equal(t, "Error", reThrown.Name())
	require.Equal(t, "storage failure", reThrown.Message())
	require.ErrorIs(t, reThrown, goErr)
}

func TestStepsAllBackwardJumps(t *testing.T) {
	cases := []struct {
		name string
		load bytecode.Op
		jmp  bytecode.Op
	}{
		{"Jmp", bytecode.LoadTrue, bytecode.Jmp},
		{"JmpT", bytecode.LoadTrue, bytecode.JmpT},
		{"JmpF", bytecode.LoadFalse, bytecode.JmpF},
		{"JmpNullish", bytecode.LoadNull, bytecode.JmpNullish},
		{"JmpNotNullish", bytecode.LoadTrue, bytecode.JmpNotNullish},
		{"JmpNotUndef", bytecode.LoadNull, bytecode.JmpNotUndef},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRealmWith(RealmOptions{MaxSteps: 10})
			back := int16(-1)
			fn := &bytecode.Function{
				Kind:    bytecode.KindScript,
				NumRegs: 1,
				Code: []uint32{
					uint32(tc.load),                            // pc 0: R[0] = const
					uint32(tc.jmp) | (uint32(uint16(back)) << 16), // pc 1: jump back to pc 1
					uint32(bytecode.RetUndef),
				},
			}
			_, err := r.RunScript(fn)
			require.ErrorIs(t, err, ErrStepLimit)
			var lim *StepLimitError
			require.ErrorAs(t, err, &lim)
			require.Equal(t, int64(10), lim.Limit)
			require.Equal(t, int64(11), lim.Used)
			require.False(t, r.Interrupted())
		})
	}
}
