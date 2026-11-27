package engine

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/Yachiiiiyo/moejs/bytecode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCaptureAllocStackHostPlaceholderNoPanicAndNoMutation covers P0 Finding 1:
// unmaterialized host placeholders (map and slice) as receivers of anonymous or
// named functions must not nil-deref panic or materialize when capturing an
// AllocLimitError stack, BigInt receivers must not lazily install BigInt during
// alloc stack capture, and huge dict receivers must stop within interruptStride.
func TestCaptureAllocStackHostPlaceholderNoPanicAndNoMutation(t *testing.T) {
	t.Run("unmaterialized map and slice receivers", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			data    any
			fnName  *String
		}{
			{"anon_map", map[string]any{"k": strings.Repeat("x", 4096)}, AtomEmpty},
			{"named_map", map[string]any{"boom": strings.Repeat("x", 4096)}, FromGoString("boom")},
			{"anon_slice", []any{strings.Repeat("x", 4096), 2, 3}, AtomEmpty},
			{"named_slice", []any{strings.Repeat("x", 4096), 2, 3}, FromGoString("boom")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
				hv, err := r.FromGo(tc.data)
				require.NoError(t, err)
				hostObj := hv.AsObject()
				require.True(t, hostObj.flags&flagHasLazy != 0)
				require.True(t, hostObj.flags&flagDict != 0)
				require.Nil(t, hostObj.dictPtr())

				fn := r.NewNativeFunction(tc.fnName, 0, func(r *Realm, _ Value, _ []Value) (Value, error) {
					return Undefined(), nil
				})
				// Format stack directly with the unmaterialized host placeholder as receiver.
				frames := []StackFrame{{Fn: fn, Recv: hostObj, Flags: frameMethod}}
				s := formatStack(r, frames)
				assert.Contains(t, s, "    at ")
				// Host placeholder MUST remain unmaterialized (no mutation!).
				assert.True(t, hostObj.flags&flagHasLazy != 0, "formatting stack must not materialize host placeholder")
				assert.Equal(t, hostSentinelKey, hostObj.shape.key)
			})
		}
	})

	t.Run("BigInt receiver does not install lateBigInt during alloc overrun", func(t *testing.T) {
		r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
		require.Nil(t, r.BigIntPrototype)
		require.NotZero(t, r.coldGlobals&(1<<lateBigInt))

		// Simulate active alloc overrun before calling stackReceiver on a BigInt.
		r.lazyState().allocOverrun = &AllocLimitError{Limit: 100, Used: 50, Requested: 100}
		bi, ok := NewBigIntFromDecimal("42")
		require.True(t, ok)
		proto, flags := r.stackReceiver(BigIntValue(bi))
		assert.Nil(t, proto)
		assert.NotZero(t, flags&framePrimitive)
		assert.Nil(t, r.BigIntPrototype, "BigIntPrototype must not be lazily installed during alloc overrun")
		assert.NotZero(t, r.coldGlobals&(1<<lateBigInt), "lateBigInt bit must stay pending")

		// Constructor name still resolves cleanly to "BigInt" even with nil proto.
		fn := r.NewNativeFunction(FromGoString("f"), 0, func(*Realm, Value, []Value) (Value, error) { return Undefined(), nil })
		out := formatStack(r, []StackFrame{{Fn: fn, Recv: proto, Flags: flags}})
		assert.Contains(t, out, "BigInt.f")
	})

	t.Run("huge dict receiver scan is bounded during alloc overrun", func(t *testing.T) {
		r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
		huge := r.NewObject()
		// Force dictionary mode with 10,000 properties.
		for i := range 10000 {
			huge.DefineOwnDataFast(r, r.KeyFromGoString(fmt.Sprintf("p%05d", i)), IntValue(i), attrDefault)
		}
		require.True(t, huge.flags&flagDict != 0)
		fn := r.NewNativeFunction(AtomEmpty, 0, func(*Realm, Value, []Value) (Value, error) { return Undefined(), nil })
		// Put fn at the very end so scanning all 10,000 entries would find it unless capped.
		huge.DefineOwnDataFast(r, r.KeyFromGoString("target"), ObjectValue(fn), attrDefault)

		r.lazyState().allocOverrun = &AllocLimitError{Limit: 100, Used: 50, Requested: 100}
		steps := 0
		got := r.inferMethodName(huge, fn, &steps)
		assert.Equal(t, "", got, "alloc overrun scan must give up at interruptStride")
		assert.LessOrEqual(t, steps, interruptStride)
	})
}

// TestMeasureLiveCyclicHostAndDAG covers P0 Finding 2a: cyclic Go containers
// must not infinite-loop/OOM, and diamond DAGs must not exponentially over-count.
func TestMeasureLiveCyclicHostAndDAG(t *testing.T) {
	t.Run("cyclic map and slice terminate cleanly", func(t *testing.T) {
		r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
		base := r.MeasureLive()

		cyclicMap := map[string]any{"payload": strings.Repeat("m", 16384)}
		cyclicMap["self"] = cyclicMap
		mv, err := r.FromGo(cyclicMap)
		require.NoError(t, err)
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("cm"), mv))

		cyclicSlice := make([]any, 2)
		cyclicSlice[0] = cyclicSlice
		cyclicSlice[1] = strings.Repeat("s", 16384)
		sv, err := r.FromGo(cyclicSlice)
		require.NoError(t, err)
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("cs"), sv))

		live := r.MeasureLive()
		assert.Greater(t, live-base, int64(32768))
		assert.Less(t, live-base, int64(256<<10))
		// Placeholders stayed unmaterialized.
		assert.True(t, mv.AsObject().flags&flagHasLazy != 0)
		assert.True(t, sv.AsObject().flags&flagHasLazy != 0)
	})

	t.Run("exponential diamond DAG is deduplicated", func(t *testing.T) {
		r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
		base := r.MeasureLive()

		var node any = map[string]any{"leaf": strings.Repeat("d", 8192)}
		for range 22 { // 2^22 = 4M paths if not deduplicated
			node = []any{node, node}
		}
		v, err := r.FromGo(node)
		require.NoError(t, err)
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("dag"), v))

		live := r.MeasureLive()
		assert.Greater(t, live-base, int64(8192))
		assert.Less(t, live-base, int64(128<<10), "DAG must not over-count shared nodes exponentially")
	})
}

// TestMeasureLiveWeakMapHostAndRetainedRoots covers P0 Finding 2b & 2c:
// WeakMap on unmaterialized host placeholder, retained hostSrc on materialized
// host map, import.meta, dynState, non-shared root shape transitions, and
// dynamicImport/asyncFromSyncStep reactions.
func TestMeasureLiveWeakMapHostAndRetainedRoots(t *testing.T) {
	t.Run("WeakMap on unmaterialized host placeholder", func(t *testing.T) {
		r := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxLiveBytes: 128 << 10})
		hostVal, err := r.FromGo(map[string]any{"a": 1})
		require.NoError(t, err)
		hostObj := hostVal.AsObject()
		require.True(t, hostObj.flags&flagHasLazy != 0)

		wmObj, wm := r.newWeakCollection(r.ObjectPrototype, ClassWeakMap)
		bigBuf, err := r.NewArrayBuffer(make([]byte, 512<<10))
		require.NoError(t, err)
		wm.set(hostVal, ObjectValue(bigBuf))

		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("wm"), ObjectValue(wmObj)))
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("hk"), hostVal))

		err = r.CheckLiveLimit()
		require.ErrorIs(t, err, ErrLiveLimit)
		assert.True(t, hostObj.flags&flagHasLazy != 0, "MeasureLive must not materialize host placeholder")
	})

	t.Run("materialized host map retains original Go map even after deleting JS keys", func(t *testing.T) {
		r := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxLiveBytes: 128 << 10})
		hostVal, err := r.FromGo(map[string]any{"big": strings.Repeat("q", 256<<10)})
		require.NoError(t, err)
		hostObj := hostVal.AsObject()
		// Materialize and delete the JS property; Go map still stays in o.internal.
		hostObj.materializeHost()
		require.True(t, hostObj.Delete(r, r.KeyFromGoString("big")))
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("hm"), hostVal))

		err = r.CheckLiveLimit()
		require.ErrorIs(t, err, ErrLiveLimit)
	})

	t.Run("import.meta strong root is measured", func(t *testing.T) {
		r := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxLiveBytes: 128 << 10})
		root := &funcMeta{}
		metaVal, err := r.importMeta(root)
		require.NoError(t, err)
		bigBuf, err := r.NewArrayBuffer(make([]byte, 256<<10))
		require.NoError(t, err)
		require.NoError(t, metaVal.AsObject().SetProp(r, r.KeyFromGoString("leak"), ObjectValue(bigBuf)))

		err = r.CheckLiveLimit()
		require.ErrorIs(t, err, ErrLiveLimit)
	})

	t.Run("dynState evals and held closures are measured", func(t *testing.T) {
		r := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxLiveBytes: 128 << 10})
		bigBuf, err := r.NewArrayBuffer(make([]byte, 256<<10))
		require.NoError(t, err)

		env := NewEnv(nil, 1)
		env.slots[0] = ObjectValue(bigBuf)
		fd := &FunctionData{env: env}
		d := &dynRoot{
			code: &bytecode.Function{},
			fds:  []*FunctionData{fd},
		}
		ds := r.dynState()
		ds.held = append(ds.held, d)
		ds.evals = map[evalKey]*dynRoot{{src: strings.Repeat("a", 64<<10)}: d}

		err = r.CheckLiveLimit()
		require.ErrorIs(t, err, ErrLiveLimit)
	})

	t.Run("non-shared shape strong child transitions and root shapes are measured", func(t *testing.T) {
		r := NewRealmWith(RealmOptions{SharedIntrinsics: false})
		base := r.MeasureLive()
		// Add a huge property key on a fresh plain object, then drop the object:
		// plainRoot's strong transition table still strongly retains the child shape & key!
		o := r.NewObject()
		bigKey := r.KeyFromGoString(strings.Repeat("k", 128<<10))
		o.DefineOwnDataFast(r, bigKey, IntValue(1), attrDefault)
		_ = o // unreachable from Global, but retained by plainRoot.transSmall/transMap

		after := r.MeasureLive()
		assert.Greater(t, after-base, int64(128<<10))
	})

	t.Run("dynamicImport and asyncFromSyncStep reactions are measured", func(t *testing.T) {
		r := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxLiveBytes: 128 << 10})
		bigBuf, err := r.NewArrayBuffer(make([]byte, 256<<10))
		require.NoError(t, err)

		// dynamicImport reaction carrying a large specifier string.
		di := &dynamicImport{
			promise:   r.newPromise(),
			specifier: FromGoString(strings.Repeat("u", 256<<10)),
		}
		di.re.reactor = di
		r.enqueue(job{reaction: &di.re})
		require.ErrorIs(t, r.CheckLiveLimit(), ErrLiveLimit)
		r.DropJobs(nil)

		// asyncFromSyncStep reaction carrying an iterator holding bigBuf.
		iterObj := r.NewObject()
		require.NoError(t, iterObj.SetProp(r, r.KeyFromGoString("buf"), ObjectValue(bigBuf)))
		step := &asyncFromSyncStep{
			sync:    &asyncFromSyncIter{it: ObjectValue(iterObj)},
			promise: r.newPromise(),
		}
		r.enqueue(job{reaction: &promiseReaction{reactor: step}})
		require.ErrorIs(t, r.CheckLiveLimit(), ErrLiveLimit)
		r.DropJobs(nil)
	})
}

// TestCheckLiveLimitInterruptedNoFalseNegative covers P2 Finding 9:
// an interrupted MeasureLive must not overwrite Stats.LiveBytes, and
// CheckLiveLimit must never return a false-negative nil on a truncated walk.
func TestCheckLiveLimitInterruptedNoFalseNegative(t *testing.T) {
	r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
	// Build a 12,000-node list ending in a 512 KiB ArrayBuffer.
	head := r.NewObject()
	cur := head
	nextKey := r.KeyFromGoString("next")
	for range 12000 {
		n := r.NewObject()
		cur.DefineOwnDataFast(r, nextKey, ObjectValue(n), attrDefault)
		cur = n
	}
	bigBuf, err := r.NewArrayBuffer(make([]byte, 512<<10))
	require.NoError(t, err)
	cur.DefineOwnDataFast(r, r.KeyFromGoString("tail"), ObjectValue(bigBuf), attrDefault)
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("chain"), ObjectValue(head)))

	full := r.MeasureLive()
	require.Greater(t, full, int64(512<<10))
	require.Equal(t, full, r.Stats().LiveBytes)

	// Measure with interrupt armed: returns truncated partial sum, but Stats.LiveBytes keeps full.
	r.Interrupt("stop-live")
	partial := r.MeasureLive()
	assert.Less(t, partial, full/2)
	assert.Equal(t, full, r.Stats().LiveBytes, "truncated walk must not overwrite Stats.LiveBytes")

	// Set MaxLiveBytes between partial and full: CheckLiveLimit MUST NOT return nil!
	r.SetMaxLiveBytes(partial + 64<<10)
	err = r.CheckLiveLimit()
	var ie *InterruptedError
	require.ErrorAs(t, err, &ie)
	assert.Equal(t, "stop-live", ie.Value)
	assert.Equal(t, full, r.Stats().LiveBytes)

	// Once cleared, CheckLiveLimit completes and returns ErrLiveLimit.
	r.ClearInterrupt()
	err = r.CheckLiveLimit()
	require.ErrorIs(t, err, ErrLiveLimit)
}

// TestInterruptClearConcurrencyNoNilPayload covers P1 Finding 3:
// concurrent Interrupt(nonNil) and ClearInterrupt must never produce a torn
// {flag==1, Value==nil} state, and InterruptStamped/ClearInterruptSeq must
// only clear matching sequence numbers.
func TestInterruptClearConcurrencyNoNilPayload(t *testing.T) {
	r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
	const writers = 4
	const readers = 4
	const iters = 2000

	done := make(chan struct{})
	var rwg sync.WaitGroup
	for range readers {
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			for {
				select {
				case <-done:
					return
				default:
					if err := r.CheckInterrupt(); err != nil {
						var ie *InterruptedError
						if !errors.As(err, &ie) || ie.Value == nil {
							t.Errorf("observed torn interrupt with nil payload: %#v", err)
							return
						}
					}
				}
			}
		}()
	}

	var wwg sync.WaitGroup
	for g := range writers {
		wwg.Add(1)
		go func(id int) {
			defer wwg.Done()
			payload := fmt.Sprintf("stop-%d", id)
			for range iters {
				seq := r.InterruptStamped(payload)
				if id%2 == 0 {
					r.ClearInterrupt()
				} else {
					r.ClearInterruptSeq(seq)
				}
			}
		}(g)
	}
	wwg.Wait()
	close(done)
	rwg.Wait()

	// Final quiescent check: if interrupted, payload must be non-nil.
	if err := r.CheckInterrupt(); err != nil {
		var ie *InterruptedError
		require.ErrorAs(t, err, &ie)
		require.NotNil(t, ie.Value)
	}
	r.ClearInterrupt()
	assert.Equal(t, int64(writers*iters), r.Stats().Interrupts)

	// Unit check of InterruptStamped / ClearInterruptSeq.
	s1 := r.InterruptStamped("first")
	s2 := r.InterruptStamped("second")
	assert.Greater(t, s2, s1)
	r.ClearInterruptSeq(s1) // stale seq: must NOT clear "second"
	var ie *InterruptedError
	require.ErrorAs(t, r.CheckInterrupt(), &ie)
	assert.Equal(t, "second", ie.Value)
	r.ClearInterruptSeq(s2) // matching seq: MUST clear
	assert.NoError(t, r.CheckInterrupt())
}

// TestKeepShapeDeleteLocalizesAndChargesBudget covers P1 Finding 4:
// KeepShape interior deletes must localize (never incrementing sharedShapeCount)
// and charge MaxAllocBytes across removeSlot, replaceAttrs, mapAttrs, and rebase.
func TestKeepShapeDeleteLocalizesAndChargesBudget(t *testing.T) {
	r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
	for i := range 120 {
		k := r.KeyFromGoString(fmt.Sprintf("k_%03d", i))
		require.NoError(t, r.Global.SetProp(r, k, IntValue(i)))
	}
	require.False(t, r.Global.IsDictionaryMode())

	sharedTransMu.Lock()
	beforeShared := sharedShapeCount
	sharedTransMu.Unlock()

	// Delete 50 interior keys and re-add them: must NEVER publish to sharedShapeCount.
	for i := range 50 {
		k := r.KeyFromGoString(fmt.Sprintf("k_%03d", i))
		require.True(t, r.Global.Delete(r, k))
		require.False(t, r.Global.shape.shared, "post-delete shape must be realm-local")
		require.NoError(t, r.Global.SetProp(r, k, IntValue(i+1000)))
	}

	sharedTransMu.Lock()
	afterShared := sharedShapeCount
	sharedTransMu.Unlock()
	assert.Equal(t, beforeShared, afterShared, "KeepShape interior delete must not pollute process-wide sharedShapeCount")
	assert.False(t, r.Global.IsDictionaryMode())

	// With MaxAllocBytes active, repeated interior delete must charge and trip ErrAllocLimit.
	r.SetAllocBudget(64 << 10)
	for i := range 100 {
		k := r.KeyFromGoString(fmt.Sprintf("k_%03d", i))
		r.Global.Delete(r, k)
		if r.Interrupted() {
			break
		}
		_ = r.Global.SetProp(r, k, IntValue(i))
	}
	require.ErrorIs(t, r.CheckInterrupt(), ErrAllocLimit)
	r.SetAllocBudget(0)
	r.ClearInterrupt()

	// replaceAttrs / mapAttrs / rebase on a large KeepShape object also charge budget.
	o := r.NewObject()
	o.KeepShape()
	for i := range 100 {
		o.DefineOwnDataFast(r, r.KeyFromGoString(fmt.Sprintf("f%03d", i)), IntValue(i), attrDefault)
	}
	r.SetAllocBudget(1024)
	o.replaceNamed(r, r.KeyFromGoString("f000"), propCell{value: IntValue(1), attrs: attrWritable})
	require.ErrorIs(t, r.CheckInterrupt(), ErrAllocLimit)
	r.SetAllocBudget(0)
	r.ClearInterrupt()

	r.SetAllocBudget(1024)
	o.Freeze(r)
	require.ErrorIs(t, r.CheckInterrupt(), ErrAllocLimit)
	r.SetAllocBudget(0)
	r.ClearInterrupt()

	o2 := r.NewObject()
	o2.KeepShape()
	for i := range 100 {
		o2.DefineOwnDataFast(r, r.KeyFromGoString(fmt.Sprintf("m%03d", i)), IntValue(i), attrDefault)
	}
	r.SetAllocBudget(1024)
	assert.False(t, o2.SetPrototypeOf(r, nil))
	assert.Equal(t, r.ObjectPrototype, o2.proto, "failed rebase must keep proto consistent with shape")
	require.ErrorIs(t, r.CheckInterrupt(), ErrAllocLimit)
}

// TestChargeAllocAndHostLazyBilling covers P1 Finding 6 (ChargeAlloc & hostlazy.go):
// ChargeAlloc enforces budget, and hostlazy ASCII strings + containers charge MaxAllocBytes.
func TestChargeAllocAndHostLazyBilling(t *testing.T) {
	r := NewRealmWith(RealmOptions{SharedIntrinsics: true})
	r.SetAllocBudget(1024)
	require.NoError(t, r.ChargeAlloc(512))
	assert.Equal(t, int64(512), r.AllocatedBytes())
	require.ErrorIs(t, r.ChargeAlloc(1024), ErrAllocLimit)
	r.SetAllocBudget(0)
	r.ClearInterrupt()

	// Host lazy containers & ASCII strings charge budget on FromGo and materialization.
	r.SetAllocBudget(16 << 10)
	bigStr := strings.Repeat("a", 32<<10)
	hv, err := r.FromGo(map[string]any{"s": bigStr})
	require.NoError(t, err)
	assert.Greater(t, r.AllocatedBytes(), int64(0), "hostRoot must charge placeholder cost")

	// Materializing reads the 32 KiB ASCII string and trips the 16 KiB budget.
	hv.AsObject().materializeHost()
	require.ErrorIs(t, r.CheckInterrupt(), ErrAllocLimit)
	r.SetAllocBudget(0)
	r.ClearInterrupt()

	// Repeated FromGo of host containers without materializing still hits MaxAllocBytes.
	r.SetAllocBudget(8 << 10)
	m := make(map[string]any, 64)
	for i := range 64 {
		m[fmt.Sprintf("k%02d", i)] = i
	}
	for range 32 {
		_, _ = r.FromGo(m)
		if r.Interrupted() {
			break
		}
	}
	require.ErrorIs(t, r.CheckInterrupt(), ErrAllocLimit)
	r.SetAllocBudget(0)
	r.ClearInterrupt()
}

// TestUnmarshalAndToGoIntoNoFalseResultTooLarge covers P1 Finding 6 (unmarshal.go):
// resetting d.nodes between Pass 1 and Pass 2 prevents false-positive
// ErrResultTooLarge on nested any targets and ToGoInto reordered host placeholders.
func TestUnmarshalAndToGoIntoNoFalseResultTooLarge(t *testing.T) {
	t.Run("Unmarshal nested struct with any field past depth 1", func(t *testing.T) {
		type inner struct {
			Data any `json:"data"`
		}
		type outer struct {
			Child inner `json:"child"`
		}
		// Total nodes: outer(1) + child(1) + hostMap(1) + 5 entries = 8 nodes.
		// Previously Pass 1 counted 8 and Pass 2 re-counted hostMap (6) -> 14 > 10!
		r := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxResultNodes: 10})
		hostMap, err := r.FromGo(map[string]any{"a": 1, "b": 2, "c": 3, "d": 4, "e": 5})
		require.NoError(t, err)
		childObj := r.NewObject()
		childObj.DefineOwnDataFast(r, r.KeyFromGoString("data"), hostMap, attrDefault)
		rootObj := r.NewObject()
		rootObj.DefineOwnDataFast(r, r.KeyFromGoString("child"), ObjectValue(childObj), attrDefault)

		var dst outer
		ok, err := r.Unmarshal(ObjectValue(rootObj), &dst)
		require.NoError(t, err)
		require.True(t, ok, "Unmarshal must complete without false ErrResultTooLarge")
		m, ok := dst.Child.Data.(map[string]any)
		require.True(t, ok)
		assert.Len(t, m, 5)
		assert.Equal(t, float64(5), m["e"])

		// Tightening MaxResultNodes below true total (8) still rejects cleanly.
		rTight := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxResultNodes: 7})
		hostMap2, err := rTight.FromGo(map[string]any{"a": 1, "b": 2, "c": 3, "d": 4, "e": 5})
		require.NoError(t, err)
		c2 := rTight.NewObject()
		c2.DefineOwnDataFast(rTight, rTight.KeyFromGoString("data"), hostMap2, attrDefault)
		o2 := rTight.NewObject()
		o2.DefineOwnDataFast(rTight, rTight.KeyFromGoString("child"), ObjectValue(c2), attrDefault)
		var dst2 outer
		ok, err = rTight.Unmarshal(ObjectValue(o2), &dst2)
		assert.False(t, ok)
		require.ErrorIs(t, err, ErrResultTooLarge)
		assert.Nil(t, dst2.Child.Data)
	})

	t.Run("ToGoInto object with reverse-ordered host placeholders {z: hostA, a: hostB}", func(t *testing.T) {
		// Total nodes: root(1) + hostA(1+4) + hostB(1+4) = 11 nodes.
		// Previously Pass 1 cached [hostA, hostB] in shape order and counted 11;
		// Pass 2 visited sorted keys (a then z), missed hostA in d.hosts, and
		// re-counted hostA (+5 = 16 > 12), falsely failing with ResultTooLarge!
		r := NewRealmWith(RealmOptions{SharedIntrinsics: true, MaxResultNodes: 12})
		hostA, err := r.FromGo(map[string]any{"x1": 1, "x2": 2, "x3": 3, "x4": 4})
		require.NoError(t, err)
		hostB, err := r.FromGo(map[string]any{"y1": 10, "y2": 20, "y3": 30, "y4": 40})
		require.NoError(t, err)
		root := r.NewObject()
		root.DefineOwnDataFast(r, r.KeyFromGoString("z"), hostA, attrDefault)
		root.DefineOwnDataFast(r, r.KeyFromGoString("a"), hostB, attrDefault)

		var dst map[string]any
		ok := r.ToGoInto(ObjectValue(root), &dst)
		require.True(t, ok, "ToGoInto must complete without false ResultTooLarge")
		assert.False(t, r.ResultTooLarge())
		assert.Equal(t, float64(4), dst["z"].(map[string]any)["x4"])
		assert.Equal(t, float64(40), dst["a"].(map[string]any)["y4"])
	})
}

// TestStructSizeInvariantsAudit guards that none of the audit fixes grew any
// hot engine struct past its size class.
func TestStructSizeInvariantsAudit(t *testing.T) {
	assert.Equal(t, uintptr(320), unsafe.Sizeof(Realm{}))
	assert.Equal(t, uintptr(120), unsafe.Sizeof(Shape{}))
	assert.Equal(t, uintptr(48), unsafe.Sizeof(Object{}))
	assert.Equal(t, uintptr(48), unsafe.Sizeof(String{}))
	assert.Equal(t, uintptr(16), unsafe.Sizeof(Value{}))
}
