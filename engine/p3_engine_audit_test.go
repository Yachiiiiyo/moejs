package engine

import (
	"errors"
	"sync"
	"testing"
	"unsafe"

	"github.com/Yachiiiiyo/moejs/bytecode"
	"github.com/Yachiiiiyo/moejs/compiler"
	"github.com/Yachiiiiyo/moejs/syntax"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestP3StructSizeInvariants locks all 9 hot struct sizes across Subsystem 1 & 2 fixes.
func TestP3StructSizeInvariants(t *testing.T) {
	assert.Equal(t, uintptr(48), unsafe.Sizeof(Object{}))
	assert.Equal(t, uintptr(48), unsafe.Sizeof(String{}))
	assert.Equal(t, uintptr(320), unsafe.Sizeof(Realm{}))
	assert.Equal(t, uintptr(120), unsafe.Sizeof(Shape{}))
	assert.Equal(t, uintptr(16), unsafe.Sizeof(Value{}))
	assert.Equal(t, uintptr(192), unsafe.Sizeof(funcObject{}))
	assert.Equal(t, uintptr(176), unsafe.Sizeof(nativeFuncObject{}))
	assert.Equal(t, uintptr(208), unsafe.Sizeof(boundFuncObject{}))
	assert.Equal(t, uintptr(80), unsafe.Sizeof(promiseObject{}))
}

func compileTestScript(t *testing.T, src string) *bytecode.Function {
	t.Helper()
	prog, err := syntax.ParseScript("test.js", src, syntax.Options{})
	require.NoError(t, err)
	fn, err := compiler.CompileScript(prog)
	require.NoError(t, err)
	return fn
}

func compileTestModule(t *testing.T, name, src string) *bytecode.Function {
	t.Helper()
	prog, err := syntax.ParseModule(name, src, syntax.Options{})
	require.NoError(t, err)
	fn, err := compiler.CompileModule(prog)
	require.NoError(t, err)
	return fn
}

// TestP3P0_1_AsyncGenDrainStepLimit covers P0-1 in engine/async_gen.go:
// agDrainQueue must charge steps per queued request and enforce MaxSteps.
func TestP3P0_1_AsyncGenDrainStepLimit(t *testing.T) {
	r := NewRealmWith(RealmOptions{MaxSteps: 10})
	// Queue 25 requests onto a completed async generator and drain under MaxSteps: 10.
	ag := &asyncGenerator{}
	ag.g.state = genDrainingQueue
	for range 25 {
		ag.queue = append(ag.queue, asyncGenRequest{
			mode:    Undefined(),
			promise: r.newPromise(),
		})
	}
	err := r.agDrainQueue(ag)
	require.ErrorIs(t, err, ErrStepLimit)
	err = r.FinishOutermost(err)
	require.ErrorIs(t, err, ErrStepLimit)
	require.False(t, r.Interrupted())
	require.Empty(t, ag.queue, "aborted async generator queue must be cleared")
}

// TestP3P0_2_IsForeignBoundNativeDataAndCycles covers P0-2:
// Realm.IsForeign checks fd.realm for FuncBound & FuncNativeData, recursively checks
// bound thisValue and args, and handles deep/cyclic bound structures safely.
func TestP3P0_2_IsForeignBoundNativeDataAndCycles(t *testing.T) {
	r1 := NewRealm()
	r2 := NewRealm()

	// Create foreign bytecode fn, bound functions, and native-data functions in r2.
	mod, err := auditAModule(t, `
		export function f(o) { return o ? o.x : 1; }
		export function* g() { yield 1; }
		export const gen = g();
		export const callBound = Function.prototype.call.bind(f);
		export const reflectBound = Reflect.apply.bind(null, f, null, [{ x: 7 }]);
		export const genNextBound = gen.next.bind(gen);
		const wr = Promise.withResolvers();
		export const resolveFn = wr.resolve;
		export const rejectFn = wr.reject;
		export const mathBound = Math.max.bind(null, { valueOf() { return f(); } });
	`)
	require.NoError(t, err)
	for _, name := range []string{"callBound", "reflectBound", "genNextBound", "resolveFn", "rejectFn", "mathBound"} {
		v, ok := mod.env.GetBindingValue(name)
		require.True(t, ok, name)
		assert.True(t, r1.IsForeign(v), "%s from another realm must be foreign", name)
		assert.False(t, mod.r.IsForeign(v), "%s in its own realm must not be foreign", name)
	}

	// Bound function constructed in r1 wrapping foreign thisValue, foreign arg, or foreign target.
	foreignFn, _ := mod.env.GetBindingValue("f")
	foreignGen, _ := mod.env.GetBindingValue("gen")
	mathMax, err := r1.Global.GetProp(r1, r1.KeyFromGoString("Math"))
	require.NoError(t, err)
	maxFn, err := mathMax.AsObject().GetProp(r1, r1.KeyFromGoString("max"))
	require.NoError(t, err)

	bThis, err := r1.NewBoundFunction(maxFn.AsObject(), foreignFn, nil)
	require.NoError(t, err)
	assert.True(t, r1.IsForeign(ObjectValue(bThis)), "bound thisValue holding foreign fn")

	bThisGen, err := r1.NewBoundFunction(maxFn.AsObject(), foreignGen, nil)
	require.NoError(t, err)
	assert.True(t, r1.IsForeign(ObjectValue(bThisGen)), "bound thisValue holding foreign gen")

	bArg, err := r1.NewBoundFunction(maxFn.AsObject(), Null(), []Value{IntValue(1), foreignFn})
	require.NoError(t, err)
	assert.True(t, r1.IsForeign(ObjectValue(bArg)), "bound arg holding foreign fn")

	bTarget, err := r1.NewBoundFunction(foreignFn.AsObject(), Null(), nil)
	require.NoError(t, err)
	assert.True(t, r1.IsForeign(ObjectValue(bTarget)), "bound target holding foreign fn")

	// FuncNativeData created in r2 is foreign to r1.
	nd := r2.NewNativeDataFunction(AtomEmpty, 0, func(*Realm, *FunctionData, Value, []Value) (Value, error) {
		return Undefined(), nil
	}, "payload")
	assert.True(t, r1.IsForeign(ObjectValue(nd)))
	assert.False(t, r2.IsForeign(ObjectValue(nd)))

	// Deep and cyclic bound chains must terminate cleanly without stack overflow.
	cur := maxFn.AsObject()
	for range 40 {
		cur, err = r1.NewBoundFunction(cur, ObjectValue(cur), []Value{ObjectValue(cur)})
		require.NoError(t, err)
	}
	assert.False(t, r1.IsForeign(ObjectValue(cur)))

	// Manual cycle in boundFunc.target / thisValue / args.
	cyc, err := r1.NewBoundFunction(maxFn.AsObject(), Undefined(), nil)
	require.NoError(t, err)
	cycFD := cyc.funcData()
	cycFD.thisValue = ObjectValue(cyc)
	cycFD.bound().target = cyc
	cycFD.bound().args = []Value{ObjectValue(cyc)}
	assert.False(t, r1.IsForeign(ObjectValue(cyc)))

	// Cycle with a foreign node reachable from args still detects foreign.
	cyc2, err := r1.NewBoundFunction(maxFn.AsObject(), Undefined(), nil)
	require.NoError(t, err)
	cyc2FD := cyc2.funcData()
	cyc2FD.bound().target = cyc2
	cyc2FD.bound().args = []Value{ObjectValue(cyc2), foreignFn}
	assert.True(t, r1.IsForeign(ObjectValue(cyc2)))
}

// TestP3P1_1_GetLenAndAccessorICSlim covers P1-1:
// GetLen fast path handles ClassArray with extraHasExt (*objExt) and ClassString
// before IC lookup, and setNamedSlow/setNamedSloppy skip accessorIC on length
// for ClassArray and ClassString.
func TestP3P1_1_GetLenAndAccessorICSlim(t *testing.T) {
	src := `
	const results = [];

	// 1. Subclass of Array with sparse element (forces extraHasExt) vs prototype data length.
	class Sub extends Array {}
	Object.defineProperty(Sub.prototype, "length", { value: 999, configurable: true });
	const fake = Object.create(Sub.prototype);
	const real = new Sub(1, 2, 3);
	real[5000] = 4;
	function getLen(x) { return x.length; }
	// Warm GetLen IC on fake (ordinary object with Sub.prototype).
	results.push(getLen(fake), getLen(fake), getLen(real));

	// 2. WeakMap-keyed array (forces extraHasExt) with prototype length data & getter.
	const wm = new WeakMap();
	const protoData = { length: 777 };
	const a1 = [10, 20, 30];
	wm.set(a1, "meta");
	Object.setPrototypeOf(a1, protoData);
	const o1 = Object.create(protoData);
	function getLen2(x) { return x.length; }
	results.push(getLen2(o1), getLen2(o1), getLen2(a1));

	let getterHits = 0;
	const protoGetter = { get length() { getterHits++; return 888; } };
	const a2 = [1, 2];
	wm.set(a2, "meta2");
	Object.setPrototypeOf(a2, protoGetter);
	const o2 = Object.create(protoGetter);
	function getLen3(x) { return x.length; }
	results.push(getLen3(o2), getLen3(o2), getLen3(a2), getterHits);

	// 3. Array used as prototype (forces extraHasExt).
	const a3 = [1, 2, 3, 4];
	const child = Object.create(a3);
	Object.setPrototypeOf(a3, protoData);
	results.push(getLen2(a3), child.length);

	// 4. ClassString wrapper with prototype length data & getter.
	const protoStr = { get length() { getterHits++; return 555; } };
	const sObj = new String("hello");
	Object.setPrototypeOf(sObj, protoStr);
	const o3 = Object.create(protoStr);
	function getLen4(x) { return x.length; }
	results.push(getLen4(o3), getLen4(o3), getLen4(sObj), getterHits);

	// 5. setNamedSlow / setNamedSloppy must NOT invoke prototype length setter via accessorIC
	// on ClassArray (with extraHasExt) or ClassString.
	let setterHits = 0;
	const protoSetter = {
		get length() { return 123; },
		set length(v) { setterHits++; },
	};
	const plainS = Object.create(protoSetter);
	const arrS = [1, 2, 3, 4, 5];
	wm.set(arrS, "s");
	Object.setPrototypeOf(arrS, protoSetter);
	const strS = new String("abcd");
	Object.setPrototypeOf(strS, protoSetter);

	function setLenStrict(x, v) { "use strict"; x.length = v; }
	function setLenSloppy(x, v) { x.length = v; }

	// Warm accessorIC on plainS.
	setLenStrict(plainS, 1);
	setLenStrict(plainS, 2);
	setLenSloppy(plainS, 3);
	setLenSloppy(plainS, 4);
	const hitsBefore = setterHits;

	// Setting array length truncates the array and does NOT call protoSetter.
	setLenStrict(arrS, 2);
	setLenSloppy(arrS, 1);
	results.push(arrS.length, setterHits - hitsBefore);

	// Setting String wrapper length in strict throws TypeError, in sloppy is ignored;
	// neither may call protoSetter.
	let strStrictThrew = false;
	try { setLenStrict(strS, 1); } catch (e) { strStrictThrew = e instanceof TypeError; }
	setLenSloppy(strS, 1);
	results.push(strStrictThrew, strS.length, setterHits - hitsBefore);

	results.join(",");
	`
	r := NewRealm()
	v, err := r.RunScript(compileTestScript(t, src))
	require.NoError(t, err)
	assert.Equal(t, "999,999,5001,777,777,3,888,888,2,2,4,4,555,555,5,4,1,0,true,4,0", v.AsString().GoString())
}

// TestP3P1_2_ConcurrentClearInterruptRaceOverrun covers P1-2:
// concurrent ClearInterrupt racing with ChargeSteps / ChargeAlloc after overrun
// must NEVER return nil.
func TestP3P1_2_ConcurrentClearInterruptRaceOverrun(t *testing.T) {
	t.Run("ChargeSteps", func(t *testing.T) {
		r := NewRealm()
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					r.ClearInterrupt()
				}
			}
		}()
		for range 5000 {
			r.SetStepBudget(1)
			_ = r.ChargeSteps(1)
			err := r.ChargeSteps(1)
			if !errors.Is(err, ErrStepLimit) {
				close(stop)
				wg.Wait()
				t.Fatalf("ChargeSteps returned %v after exceeding budget under concurrent ClearInterrupt", err)
			}
			_ = r.FinishOutermost(err)
		}
		close(stop)
		wg.Wait()
	})

	t.Run("ChargeAlloc", func(t *testing.T) {
		r := NewRealm()
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					r.ClearInterrupt()
				}
			}
		}()
		for range 5000 {
			r.SetAllocBudget(10)
			err := r.ChargeAlloc(1000)
			if !errors.Is(err, ErrAllocLimit) {
				close(stop)
				wg.Wait()
				t.Fatalf("ChargeAlloc returned %v after exceeding budget under concurrent ClearInterrupt", err)
			}
			_ = r.FinishOutermost(err)
		}
		close(stop)
		wg.Wait()
	})
}

// TestP3P1_3_SetBudgetAndDropJobsClearStampedOverrun covers P1-3:
// SetStepBudget/SetAllocBudget and DropJobs clear an unconsumed overrun's stamped
// interrupt without wiping a newer host interrupt.
func TestP3P1_3_SetBudgetAndDropJobsClearStampedOverrun(t *testing.T) {
	// 1. SetStepBudget discarding unconsumed overrun clears its stamped interrupt.
	r := NewRealm()
	r.SetStepBudget(5)
	require.ErrorIs(t, r.ChargeSteps(10), ErrStepLimit)
	require.True(t, r.Interrupted())
	r.SetStepBudget(100)
	assert.False(t, r.Interrupted(), "SetStepBudget must clear unconsumed step overrun interrupt")

	// 2. Newer host interrupt after step overrun is preserved when SetStepBudget discards overrun.
	r.SetStepBudget(5)
	require.ErrorIs(t, r.ChargeSteps(10), ErrStepLimit)
	r.Interrupt("host-cancel")
	r.SetStepBudget(100)
	var ie *InterruptedError
	require.ErrorAs(t, r.CheckInterrupt(), &ie)
	assert.Equal(t, "host-cancel", ie.Value)
	r.ClearInterrupt()

	// 3. SetAllocBudget discarding unconsumed overrun clears its stamped interrupt.
	r.SetAllocBudget(10)
	require.ErrorIs(t, r.ChargeAlloc(100), ErrAllocLimit)
	require.True(t, r.Interrupted())
	r.SetAllocBudget(1000)
	assert.False(t, r.Interrupted(), "SetAllocBudget must clear unconsumed alloc overrun interrupt")

	// 4. Newer host interrupt after alloc overrun is preserved by SetAllocBudget.
	r.SetAllocBudget(10)
	require.ErrorIs(t, r.ChargeAlloc(100), ErrAllocLimit)
	r.Interrupt("host-cancel-2")
	r.SetAllocBudget(1000)
	require.ErrorAs(t, r.CheckInterrupt(), &ie)
	assert.Equal(t, "host-cancel-2", ie.Value)
	r.ClearInterrupt()

	// 5. DropJobs at callDepth==0 clears overrun even when r.lazy.jobs == nil,
	// while preserving a newer host interrupt.
	r2 := NewRealm()
	r2.SetStepBudget(5)
	require.ErrorIs(t, r2.ChargeSteps(10), ErrStepLimit)
	require.Nil(t, r2.lazy.jobs)
	r2.DropJobs(errors.New("panic"))
	assert.False(t, r2.Interrupted())
	assert.False(t, r2.hasOverrun())

	r2.SetStepBudget(5)
	require.ErrorIs(t, r2.ChargeSteps(10), ErrStepLimit)
	r2.Interrupt("host-during-panic")
	r2.DropJobs(errors.New("panic"))
	require.ErrorAs(t, r2.CheckInterrupt(), &ie)
	assert.Equal(t, "host-during-panic", ie.Value)
}

// TestP3P1_6_EngineBulkRegExpAndToGoInterrupt covers P1-6 engine-specific paths:
// non-strict Realm.ToGo aborts on *InterruptedError, RegExp btBudget / natMachine.budget
// persist across /g matches, firstByte ticks, scanRun < runChunk charges under MaxSteps,
// and RE2 fallback charges steps.
func TestP3P1_6_EngineBulkRegExpAndToGoInterrupt(t *testing.T) {
	t.Run("non-strict ToGo aborts on InterruptedError", func(t *testing.T) {
		r := NewRealm()
		v, err := r.RunScript(compileTestScript(t, `
			const o = {
				get a() { stopNow(); return 1; },
				get b() { globalThis.ranB = true; return 2; },
			};
			o;
		`))
		require.NoError(t, err)
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("stopNow"), ObjectValue(r.NewNativeFunction(AtomEmpty, 0, func(r *Realm, _ Value, _ []Value) (Value, error) {
			r.Interrupt("abort-togo")
			return Undefined(), r.CheckInterrupt()
		}))))
		_ = r.ToGo(v)
		assert.True(t, r.Interrupted())
		ranB, _ := r.Global.GetProp(r, r.KeyFromGoString("ranB"))
		assert.True(t, ranB.IsUndefined(), "non-strict ToGo must abort on *InterruptedError instead of swallowing it")
		r.ClearInterrupt()

		// Proxy trap interrupt in non-strict ToGo.
		pv, err := r.RunScript(compileTestScript(t, `
			let traps = 0;
			const p = new Proxy({ a: 1, b: 2 }, {
				get(t, k) {
					traps++;
					stopNow();
					return t[k];
				}
			});
			globalThis.getTraps = () => traps;
			p;
		`))
		require.NoError(t, err)
		_ = r.ToGo(pv)
		assert.True(t, r.Interrupted())
		r.ClearInterrupt()
		trapsFn, _ := r.Global.GetProp(r, r.KeyFromGoString("getTraps"))
		tv, err := r.Call(trapsFn, Undefined(), nil)
		require.NoError(t, err)
		assert.Equal(t, float64(1), tv.AsNumber(), "proxyToGo must abort after first interrupted trap")
	})

	t.Run("RegExp /g btProg, natProg, firstByte, scanRun, and RE2 obey MaxSteps", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{"btProg /g persistent budget", `"ab".repeat(20000).match(/(a)\1|ab/g)`},
			{"natProg /g persistent budget", `"ab".repeat(20000).match(/a./g)`},
			{"natProg firstByte skip", `("x".repeat(50000) + "z").match(/z[0-9]/g)`},
			{"scanRun under runChunk", `/^[a-z]+$/.test("a".repeat(40000))`},
			{"RE2 fallback unicode property", `("a".repeat(30000)).match(/\p{Letter}+/gu)`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := NewRealmWith(RealmOptions{MaxSteps: 5})
				_, err := r.RunScript(compileTestScript(t, tc.src))
				require.ErrorIs(t, err, ErrStepLimit)
				assert.False(t, r.Interrupted())
			})
		}
	})

	t.Run("Unmarshal outermost step overrun cleans interrupt", func(t *testing.T) {
		r := NewRealm()
		v, err := r.RunScript(compileTestScript(t, `new Array(50000).fill(1)`))
		require.NoError(t, err)
		r.SetStepBudget(3)
		var out []int
		ok, err := r.Unmarshal(v, &out)
		assert.False(t, ok)
		require.ErrorIs(t, err, ErrStepLimit)
		assert.False(t, r.Interrupted())
	})
}

// TestP3P1_7_BackwardJumpsHandlersAndNegativeIndex covers P1-7:
// backward jumps on ForInNext/IterNext/IterClose/AsyncIterResult/AsyncIterClose/JmpWith
// and backward exception handlers enforce MaxSteps and Interrupt; negative IterNext/ForInNext
// indices do not panic OOB.
func TestP3P1_7_BackwardJumpsHandlersAndNegativeIndex(t *testing.T) {
	jumpCases := []struct {
		name string
		fn   func() *bytecode.Function
	}{
		{
			name: "ForInNext",
			fn: func() *bytecode.Function {
				return &bytecode.Function{
					Kind:    bytecode.KindScript,
					NumRegs: 4,
					Code: []uint32{
						bytecode.EncodeABC(bytecode.LoadUndef, 2, 0, 0),
						bytecode.EncodeAsBx(bytecode.ForInNext, 0, -1),
						uint32(bytecode.RetUndef),
					},
				}
			},
		},
		{
			name: "IterNext",
			fn: func() *bytecode.Function {
				return &bytecode.Function{
					Kind:    bytecode.KindScript,
					NumRegs: 4,
					Code: []uint32{
						bytecode.EncodeABx(bytecode.NewArray, 0, 0),
						bytecode.EncodeABC(bytecode.IterInit, 0, 0, 0),
						bytecode.EncodeAsBx(bytecode.IterNext, 0, -1),
						uint32(bytecode.RetUndef),
					},
				}
			},
		},
		{
			name: "IterClose",
			fn: func() *bytecode.Function {
				return &bytecode.Function{
					Kind:    bytecode.KindScript,
					NumRegs: 3,
					Code: []uint32{
						bytecode.EncodeABC(bytecode.LoadUndef, 0, 0, 0),
						bytecode.EncodeABC(bytecode.LoadUndef, 1, 0, 0),
						bytecode.EncodeAsBx(bytecode.IterClose, 0, -1),
						uint32(bytecode.RetUndef),
					},
				}
			},
		},
		{
			name: "AsyncIterResult",
			fn: func() *bytecode.Function {
				return &bytecode.Function{
					Kind:    bytecode.KindScript,
					NumRegs: 4,
					ICCount: 1,
					Consts: []bytecode.Const{
						{Kind: bytecode.ConstString, Str: "done", Key: true, IsASCII: true},
						{Kind: bytecode.ConstString, Str: "value", Key: true, IsASCII: true},
					},
					Code: []uint32{
						bytecode.EncodeABx(bytecode.NewObject, 2, 1),
						bytecode.EncodeABC(bytecode.LoadTrue, 3, 0, 0),
						bytecode.EncodeABC(bytecode.DefineField, 2, 3, 0), 0,
						bytecode.EncodeAsBx(bytecode.AsyncIterResult, 0, -1),
						uint32(bytecode.RetUndef),
					},
				}
			},
		},
		{
			name: "AsyncIterClose",
			fn: func() *bytecode.Function {
				return &bytecode.Function{
					Kind:    bytecode.KindScript,
					NumRegs: 3,
					Code: []uint32{
						bytecode.EncodeABC(bytecode.LoadUndef, 0, 0, 0),
						bytecode.EncodeABC(bytecode.LoadUndef, 1, 0, 0),
						bytecode.EncodeAsBx(bytecode.AsyncIterClose, 0, -1),
						uint32(bytecode.RetUndef),
					},
				}
			},
		},
		{
			name: "JmpWith",
			fn: func() *bytecode.Function {
				return &bytecode.Function{
					Kind:    bytecode.KindScript,
					NumRegs: 3,
					ICCount: 1,
					Consts:  []bytecode.Const{{Kind: bytecode.ConstString, Str: "a", Key: true, IsASCII: true}},
					Code: []uint32{
						bytecode.EncodeABx(bytecode.NewObject, 0, 1),
						bytecode.EncodeAsBx(bytecode.LoadInt, 1, 1),
						bytecode.EncodeABC(bytecode.DefineField, 0, 1, 0), 0,
						bytecode.EncodeAsBx(bytecode.JmpWith, 0, -1), 0,
						uint32(bytecode.RetUndef),
					},
				}
			},
		},
		{
			name: "BackwardHandler",
			fn: func() *bytecode.Function {
				return &bytecode.Function{
					Kind:    bytecode.KindScript,
					NumRegs: 2,
					Code: []uint32{
						bytecode.EncodeAsBx(bytecode.LoadInt, 0, 1),
						bytecode.EncodeABC(bytecode.Throw, 0, 0, 0),
						uint32(bytecode.RetUndef),
					},
					Handlers: []bytecode.Handler{
						{Start: 0, End: 2, Handler: 0, Reg: 1},
					},
				}
			},
		},
	}

	for _, tc := range jumpCases {
		t.Run(tc.name+"/MaxSteps", func(t *testing.T) {
			r := NewRealmWith(RealmOptions{MaxSteps: 10})
			_, err := r.RunScript(tc.fn())
			require.ErrorIs(t, err, ErrStepLimit)
			assert.False(t, r.Interrupted())
		})
		t.Run(tc.name+"/Interrupt", func(t *testing.T) {
			r := NewRealm()
			r.Interrupt("stop-back")
			_, err := r.RunScript(tc.fn())
			var ie *InterruptedError
			require.ErrorAs(t, err, &ie)
			assert.Equal(t, "stop-back", ie.Value)
		})
	}

	t.Run("negative index in IterNext and ForInNext does not panic", func(t *testing.T) {
		r := NewRealm()
		// IterNext with R[0] = [7], R[1] = -1.
		iterNeg := &bytecode.Function{
			Kind:    bytecode.KindScript,
			NumRegs: 4,
			Code: []uint32{
				bytecode.EncodeABx(bytecode.NewArray, 0, 0),
				bytecode.EncodeAsBx(bytecode.LoadInt, 3, 7),
				bytecode.EncodeABC(bytecode.ArrayPush, 0, 3, 0),
				bytecode.EncodeAsBx(bytecode.LoadInt, 1, -1),
				bytecode.EncodeAsBx(bytecode.IterNext, 0, 0),
				uint32(bytecode.RetUndef),
			},
		}
		_, err := r.RunScript(iterNeg)
		require.NoError(t, err)

		// ForInNext with R[0] = ["a"], R[1] = -1, R[2] = {a: 1}.
		forInNeg := &bytecode.Function{
			Kind:    bytecode.KindScript,
			NumRegs: 5,
			ICCount: 1,
			Consts:  []bytecode.Const{{Kind: bytecode.ConstString, Str: "a", Key: true, IsASCII: true}},
			Code: []uint32{
				bytecode.EncodeABx(bytecode.NewObject, 2, 1),
				bytecode.EncodeAsBx(bytecode.LoadInt, 4, 1),
				bytecode.EncodeABC(bytecode.DefineField, 2, 4, 0), 0,
				bytecode.EncodeABC(bytecode.ForInInit, 0, 2, 0),
				bytecode.EncodeAsBx(bytecode.LoadInt, 1, -1),
				bytecode.EncodeAsBx(bytecode.ForInNext, 0, 0),
				uint32(bytecode.RetUndef),
			},
		}
		_, err = r.RunScript(forInNeg)
		require.NoError(t, err)
	})
}

// TestP3P2_HostArrayAssignTypedNilExceptionAndModuleGraphCodes covers P2 fixes:
// Object.assign(materializedHostArray, nonEnumSrc) preserves HostValue(),
// typed-nil (*Exception)(nil) in ThrownValue/Error() does not panic,
// ModuleGraph.Codes() returns all module templates, and enterModuleFrame charges steps.
func TestP3P2_HostArrayAssignTypedNilExceptionAndModuleGraphCodes(t *testing.T) {
	t.Run("Object.assign on materialized host array preserves HostValue", func(t *testing.T) {
		r := NewRealm()
		hv, err := r.FromGo([]any{1, 2, 3})
		require.NoError(t, err)
		arr := hv.AsObject()
		arr.materializeHost()
		_, ok := arr.HostValue()
		require.True(t, ok, "materialized untouched host array must report HostValue() == true")

		// Source object with only a non-enumerable shape property.
		srcObj := r.NewObject()
		srcObj.DefineOwnDataFast(r, r.KeyFromGoString("hidden"), IntValue(99), 0)
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("arr"), hv))
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("src"), ObjectValue(srcObj)))

		_, err = r.RunScript(compileTestScript(t, `Object.assign(arr, src)`))
		require.NoError(t, err)
		_, ok = arr.HostValue()
		assert.True(t, ok, "Object.assign with non-enumerable source must preserve HostValue() on host array")
	})

	t.Run("typed-nil (*Exception)(nil) does not panic", func(t *testing.T) {
		r := NewRealm()
		var typedNil *Exception
		assert.Equal(t, "<nil>", typedNil.Error())
		assert.Equal(t, "", typedNil.Name())
		assert.Equal(t, "", typedNil.Message())
		assert.Nil(t, typedNil.Unwrap())
		var err error = typedNil
		assert.True(t, r.ThrownValue(err).IsUndefined())
	})

	t.Run("ModuleGraph.Codes and enterModuleFrame step charging", func(t *testing.T) {
		mA := compileTestModule(t, "a.js", `import { b } from "./b.js"; export const a = b + 1;`)
		mB := compileTestModule(t, "b.js", `import { c } from "./c.js"; export const b = c + 1;`)
		mC := compileTestModule(t, "c.js", `export const c = 40;`)
		mods := map[string]*bytecode.Function{"./b.js": mB, "./c.js": mC}
		g, err := LinkModules(mA, LinkOptions{
			Resolve: func(ref *bytecode.Function, req int) (*bytecode.Function, error) {
				spec := ref.Module.Links.Requests[req].Specifier
				if m, ok := mods[spec]; ok {
					return m, nil
				}
				return nil, errors.New("not found: " + spec)
			},
		})
		require.NoError(t, err)

		codes := g.Codes()
		require.Len(t, codes, 3)
		assert.Contains(t, codes, mA)
		assert.Contains(t, codes, mB)
		assert.Contains(t, codes, mC)

		// enterModuleFrame must charge 1 step per module frame (3 modules > MaxSteps: 1).
		r := NewRealmWith(RealmOptions{MaxSteps: 1})
		_, _, err = r.EvaluateGraph(g)
		require.ErrorIs(t, err, ErrStepLimit)
		assert.False(t, r.Interrupted())
	})
}
