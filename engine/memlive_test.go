package engine

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMeasureLiveBasicsAndSharedSkip(t *testing.T) {
	sr := NewRealmWith(RealmOptions{SharedIntrinsics: true})
	baseShared := sr.MeasureLive()
	assert.Greater(t, baseShared, int64(0))
	assert.Less(t, baseShared, int64(64<<10), "shared intrinsics must be skipped")
	assert.Equal(t, baseShared, sr.Stats().LiveBytes)

	mr := NewRealm()
	baseMutable := mr.MeasureLive()
	assert.Greater(t, baseMutable, baseShared, "mutable realm owns its intrinsics")

	// Adding a 1 MiB ArrayBuffer to global grows live bytes by ~1 MiB.
	buf, err := sr.NewArrayBuffer(make([]byte, 1<<20))
	require.NoError(t, err)
	require.NoError(t, sr.Global.SetProp(sr, sr.KeyFromGoString("buf"), ObjectValue(buf)))
	afterBuf := sr.MeasureLive()
	assert.GreaterOrEqual(t, afterBuf-baseShared, int64(1<<20))

	// Referencing the same ArrayBuffer twice must not double-count it.
	require.NoError(t, sr.Global.SetProp(sr, sr.KeyFromGoString("buf2"), ObjectValue(buf)))
	afterAlias := sr.MeasureLive()
	assert.Less(t, afterAlias-afterBuf, int64(4096), "shared buffer must be deduplicated")

	// Dropping both references brings live bytes back near baseline.
	require.NoError(t, sr.Global.SetProp(sr, sr.KeyFromGoString("buf"), Undefined()))
	require.NoError(t, sr.Global.SetProp(sr, sr.KeyFromGoString("buf2"), Undefined()))
	afterDrop := sr.MeasureLive()
	assert.Less(t, afterDrop-baseShared, int64(8192))
}

func TestMeasureLiveDataTypesAndRopes(t *testing.T) {
	r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
	base := r.MeasureLive()

	// Rope string must be measured without flattening it.
	left := FromGoString(strings.Repeat("a", 4096))
	right := FromGoString(strings.Repeat("b", 4096))
	rope, err := r.Concat(left, right)
	require.NoError(t, err)
	require.Equal(t, strRope, rope.kind)
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("rope"), StringValue(rope)))

	// Map with entries.
	m, mc := r.newCollectionObject(r.ObjectPrototype, ClassMap)
	for i := range 200 {
		mc.set(IntValue(i), StringValue(FromGoString(strings.Repeat("x", 128))))
	}
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("m"), ObjectValue(m)))

	// BigInt.
	bi, ok := NewBigIntFromDecimal(strings.Repeat("9", 1000))
	require.True(t, ok)
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("bi"), BigIntValue(bi)))

	// Dictionary-mode object with sparse elements.
	dictObj := r.NewObject()
	for i := range 80 {
		dictObj.DefineOwnDataFast(r, r.KeyFromGoString("k"+strings.Repeat("0", 3)+string(rune('a'+i%26))+string(rune('A'+i/26))), IntValue(i), attrDefault)
	}
	require.True(t, dictObj.flags&flagDict != 0)
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("dict"), ObjectValue(dictObj)))

	// Unmaterialized host placeholder must be measured without materializing it.
	hostVal, err := r.FromGo(map[string]any{
		"payload": strings.Repeat("z", 65536),
	})
	require.NoError(t, err)
	hostObj := hostVal.AsObject()
	require.True(t, hostObj.flags&flagHasLazy != 0)
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("host"), hostVal))

	live := r.MeasureLive()
	// Rope was NOT flattened and host placeholder was NOT materialized!
	assert.Equal(t, strRope, rope.kind, "MeasureLive must not flatten ropes")
	assert.True(t, hostObj.flags&flagHasLazy != 0, "MeasureLive must not materialize host placeholders")
	assert.Greater(t, live-base, int64(8192+200*128+65536))
}

func TestMeasureLiveWeakMapEphemeron(t *testing.T) {
	r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
	wmObj, wm := r.newWeakCollection(r.ObjectPrototype, ClassWeakMap)
	k1 := r.NewObject()
	k2 := r.NewObject()
	wm2Obj, wm2 := r.newWeakCollection(r.ObjectPrototype, ClassWeakMap)

	bigBuf, err := r.NewArrayBuffer(make([]byte, 512<<10))
	require.NoError(t, err)
	// Chain: wm[k1] = k2, wm2[k2] = bigBuf.
	wm.set(ObjectValue(k1), ObjectValue(k2))
	wm2.set(ObjectValue(k2), ObjectValue(bigBuf))

	// Case 1: Only WeakMaps reachable, k1 NOT reachable -> bigBuf NOT counted.
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("wm"), ObjectValue(wmObj)))
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("wm2"), ObjectValue(wm2Obj)))
	onlyMaps := r.MeasureLive()
	assert.Less(t, onlyMaps, int64(128<<10), "unreachable key must not retain WeakMap value")

	// Case 2: Only k1 reachable, WeakMaps NOT reachable -> bigBuf NOT counted.
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("wm"), Undefined()))
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("wm2"), Undefined()))
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("k1"), ObjectValue(k1)))
	onlyKey := r.MeasureLive()
	assert.Less(t, onlyKey, int64(128<<10), "unreachable WeakMap must not retain value")

	// Case 3: Both WeakMaps AND k1 reachable -> transitive ephemeron reaches bigBuf!
	// Deliberately place k1 before wm and wm2 so pendingWeak flushing is exercised.
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("wm"), ObjectValue(wmObj)))
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("wm2"), ObjectValue(wm2Obj)))
	both := r.MeasureLive()
	assert.GreaterOrEqual(t, both, int64(512<<10), "both WeakMap and key reachable must count value")
}

func TestMeasureLiveIterativeDeepGraphAndInterrupt(t *testing.T) {
	r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
	// Build a 30,000-node linked list of JS objects (would blow Go stack if recursive).
	head := r.NewObject()
	cur := head
	nextKey := r.KeyFromGoString("next")
	for range 30000 {
		n := r.NewObject()
		cur.DefineOwnDataFast(r, nextKey, ObjectValue(n), attrDefault)
		cur = n
	}
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("list"), ObjectValue(head)))

	full := r.MeasureLive()
	assert.Greater(t, full, int64(30000*allocObjectBase))

	// With interrupt set before walking, MeasureLive stops at the first checkpoint (4096 nodes)
	// and must NOT overwrite Stats().LiveBytes with the truncated partial sum.
	r.Interrupt("stop")
	partial := r.MeasureLive()
	r.ClearInterrupt()
	assert.Less(t, partial, full/2, "interrupted MeasureLive must stop early")
	assert.Equal(t, full, r.Stats().LiveBytes, "interrupted MeasureLive must not overwrite Stats.LiveBytes")
}

func TestCheckLiveLimit(t *testing.T) {
	r := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxLiveBytes: 64 << 10})
	require.NoError(t, r.CheckLiveLimit())

	buf, err := r.NewArrayBuffer(make([]byte, 128<<10))
	require.NoError(t, err)
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("leak"), ObjectValue(buf)))

	err = r.CheckLiveLimit()
	require.ErrorIs(t, err, ErrLiveLimit)
	var le *LiveLimitError
	require.ErrorAs(t, err, &le)
	assert.Equal(t, int64(64<<10), le.Limit)
	assert.Greater(t, le.Live, le.Limit)
	assert.Equal(t, le.Live, r.Stats().LiveBytes)
	assert.False(t, r.Interrupted(), "CheckLiveLimit must not interrupt the realm")

	// Unlimited when <= 0.
	r.SetMaxLiveBytes(0)
	require.NoError(t, r.CheckLiveLimit())
}

func TestStatsInterruptsConcurrencyAndCounters(t *testing.T) {
	r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
	s0 := r.Stats()
	assert.Zero(t, s0.AllocatedBytes)
	assert.Zero(t, s0.LiveBytes)
	assert.Zero(t, s0.AllocLimitHits)
	assert.Zero(t, s0.Interrupts)
	assert.Zero(t, s0.PendingJobs)

	// Concurrent Interrupt + ClearInterrupt must be race-free and exact.
	const goroutines = 4
	const perG = 50
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for range goroutines {
		go func() {
			defer wg.Done()
			for range perG {
				r.Interrupt(errors.New("ping"))
				r.ClearInterrupt()
			}
		}()
	}
	wg.Wait()
	r.ClearInterrupt()
	assert.Equal(t, int64(goroutines*perG), r.Stats().Interrupts)

	// PendingJobs reflects queued microtasks.
	r.enqueue(job{fn: r.NewNativeFunction(AtomEmpty, 0, func(*Realm, Value, []Value) (Value, error) { return Undefined(), nil })})
	assert.Equal(t, 1, r.Stats().PendingJobs)
	r.DropJobs(nil)
	assert.Equal(t, 0, r.Stats().PendingJobs)

	// AllocLimitHits increments once per overrun (not on repeated charges during same overrun).
	r.SetAllocBudget(100)
	require.ErrorIs(t, r.charge(200), ErrAllocLimit)
	require.ErrorIs(t, r.charge(200), ErrAllocLimit)
	assert.Equal(t, int64(1), r.Stats().AllocLimitHits)
	_ = r.FinishOutermost(nil)
	r.SetAllocBudget(100)
	require.ErrorIs(t, r.charge(200), ErrAllocLimit)
	assert.Equal(t, int64(2), r.Stats().AllocLimitHits)
	_ = r.FinishOutermost(nil)
}

func TestMaxCallDepthOption(t *testing.T) {
	// Custom lower depth.
	r := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxCallDepth: 20})
	depth := 0
	var fn *Object
	fn = r.NewNativeFunction(AtomEmpty, 0, func(r *Realm, this Value, args []Value) (Value, error) {
		depth++
		return r.Call(ObjectValue(fn), Undefined(), nil)
	})
	_, err := r.Call(ObjectValue(fn), Undefined(), nil)
	assert.EqualError(t, err, "RangeError: Maximum call stack size exceeded")
	assert.Equal(t, 20, depth)
	assert.Equal(t, 0, r.CallDepth())

	// Custom higher depth (> default 512).
	r2 := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxCallDepth: 700})
	depth2 := 0
	var fn2 *Object
	fn2 = r2.NewNativeFunction(AtomEmpty, 0, func(r *Realm, this Value, args []Value) (Value, error) {
		depth2++
		if depth2 == 650 {
			return IntValue(depth2), nil
		}
		return r.Call(ObjectValue(fn2), Undefined(), nil)
	})
	v, err := r2.Call(ObjectValue(fn2), Undefined(), nil)
	require.NoError(t, err)
	assert.Equal(t, IntValue(650), v)

	// Proxy chain respects custom MaxCallDepth.
	r3 := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxCallDepth: 12})
	p := r3.NewObject()
	handler := r3.NewObject()
	for range 20 {
		p = r3.newProxy(p, handler)
	}
	_, err = p.Get(r3, r3.KeyFromGoString("x"), ObjectValue(p))
	assert.EqualError(t, err, "RangeError: Maximum call stack size exceeded")
}

func TestResultMaxNodesEngine(t *testing.T) {
	r := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxResultNodes: 50})

	// Sparse huge array must be rejected before allocating Go slice.
	hugeArr := r.NewArray()
	hugeArr.internal.(*ArrayData).length = 10_000_000
	_, err := r.ToGoStrict(ObjectValue(hugeArr))
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.False(t, r.Interrupted())

	// Host placeholder with 100 entries exceeds MaxResultNodes=50.
	m := make(map[string]any, 100)
	for i := range 100 {
		m[strings.Repeat("k", 1)+string(rune('a'+i%26))+string(rune('A'+i/26))] = i
	}
	hv, err := r.FromGo(m)
	require.NoError(t, err)
	_, err = r.ToGoStrict(hv)
	require.ErrorIs(t, err, ErrResultTooLarge)
	_, _, err = r.AppendJSON(nil, hv)
	require.ErrorIs(t, err, ErrResultTooLarge)
	var dst map[string]any
	ok, err := r.Unmarshal(hv, &dst)
	assert.False(t, ok)
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.Nil(t, dst)
	ok = r.ToGoInto(hv, &dst)
	assert.False(t, ok)
	assert.True(t, r.ResultTooLarge())
	assert.Nil(t, dst)
}
