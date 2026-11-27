package moejs_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Yachiiiiyo/moejs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCallFunctionKindsAndThisArg(t *testing.T) {
	mod, err := moejs.Compile("callfn.js", `
export const obj = {
  base: 10,
  add(x, y) { return this.base + x + y; },
  arrow: (x) => x * 2,
};

export function makeAdder(delta) {
  let calls = 0;
  return function(x) {
    calls++;
    return delta + x + calls;
  };
}

export const boundAdd = obj.add.bind({ base: 100 }, 5);

export const proxied = new Proxy(function(x) { return this.tag + ":" + x; }, {
  apply(target, thisArg, argList) {
    return "proxy(" + Reflect.apply(target, thisArg, argList) + ")";
  },
});

const rev = Proxy.revocable(function() { return 1; }, {});
rev.revoke();
export const revokedProxy = rev.proxy;

export const plainObj = { a: 1 };
export const nonCallableProxy = new Proxy({}, {});
export const numVal = 123;
`)
	require.NoError(t, err)
	rt := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt.Load(mod))

	// Method with explicit thisArg.
	obj, ok := rt.Export("obj")
	require.True(t, ok)
	addFn, err := rt.Get(obj, "add")
	require.NoError(t, err)
	res, err := rt.CallFunction(addFn, obj, moejs.Int(3), moejs.Int(4))
	require.NoError(t, err)
	assert.Equal(t, float64(17), res.AsNumber())

	// Custom thisArg overrides obj.
	otherThis, err := rt.FromGo(map[string]any{"base": 50})
	require.NoError(t, err)
	res, err = rt.CallFunction(addFn, otherThis, moejs.Int(2), moejs.Int(3))
	require.NoError(t, err)
	assert.Equal(t, float64(55), res.AsNumber())

	// Arrow function ignores thisArg.
	arrowFn, err := rt.Get(obj, "arrow")
	require.NoError(t, err)
	res, err = rt.CallFunction(arrowFn, otherThis, moejs.Int(21))
	require.NoError(t, err)
	assert.Equal(t, float64(42), res.AsNumber())

	// Closure preserving captured mutable state.
	makeAdder := mustHook(t, mod, "makeAdder")
	closure, err := rt.Call(makeAdder, moejs.Int(10))
	require.NoError(t, err)
	res, err = rt.CallFunction(closure, moejs.Undefined(), moejs.Int(1))
	require.NoError(t, err)
	assert.Equal(t, float64(12), res.AsNumber())
	res, err = rt.CallFunction(closure, moejs.Undefined(), moejs.Int(1))
	require.NoError(t, err)
	assert.Equal(t, float64(13), res.AsNumber())

	// Bound function keeps bound this and prepended args.
	boundFn, ok := rt.Export("boundAdd")
	require.True(t, ok)
	res, err = rt.CallFunction(boundFn, otherThis, moejs.Int(7))
	require.NoError(t, err)
	assert.Equal(t, float64(112), res.AsNumber())

	// Callable Proxy receives thisArg and args.
	proxiedFn, ok := rt.Export("proxied")
	require.True(t, ok)
	tagThis, err := rt.FromGo(map[string]any{"tag": "ctx"})
	require.NoError(t, err)
	res, err = rt.CallFunction(proxiedFn, tagThis, moejs.String("ok"))
	require.NoError(t, err)
	assert.Equal(t, "proxy(ctx:ok)", res.String())

	// Revoked callable Proxy throws TypeError.
	revokedFn, ok := rt.Export("revokedProxy")
	require.True(t, ok)
	_, err = rt.CallFunction(revokedFn, moejs.Undefined())
	var exc *moejs.Exception
	require.ErrorAs(t, err, &exc)
	assert.Equal(t, "TypeError", exc.Name())

	// Native host function via CallFunction.
	nativeFn := rt.Function("mul", 2, func(_ *moejs.Realm, this moejs.Value, args []moejs.Value) (moejs.Value, error) {
		return moejs.Number(this.AsNumber() * moejs.Arg(args, 0).AsNumber()), nil
	})
	res, err = rt.CallFunction(nativeFn, moejs.Int(6), moejs.Int(7))
	require.NoError(t, err)
	assert.Equal(t, float64(42), res.AsNumber())

	// Non-callable values return ErrNotCallable.
	plainObj, _ := rt.Export("plainObj")
	nonCallableProxy, _ := rt.Export("nonCallableProxy")
	numVal, _ := rt.Export("numVal")
	for _, nc := range []moejs.Value{
		moejs.Undefined(),
		moejs.Null(),
		moejs.Bool(true),
		moejs.Int(5),
		moejs.String("fn"),
		plainObj,
		nonCallableProxy,
		numVal,
	} {
		v, err := rt.CallFunction(nc, moejs.Undefined())
		assert.ErrorIs(t, err, moejs.ErrNotCallable)
		assert.True(t, v.IsUndefined())
	}
}

func TestCallFunctionStatefulStreamFilter(t *testing.T) {
	mod, err := moejs.Compile("filter.js", `
export function createFilter(prefix) {
  const seen = [];
  return {
    prefix,
    async: false,
    onEvent(ev) {
      seen.push(this.prefix + ":" + ev.data);
      return seen.length;
    },
    onFlush() {
      const out = seen.join("|");
      seen.length = 0;
      return out;
    },
  };
}
`)
	require.NoError(t, err)
	rt := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt.Load(mod))

	createFilter := mustHook(t, mod, "createFilter")
	filter, err := rt.Call(createFilter, moejs.String("s1"))
	require.NoError(t, err)

	onEvent, err := rt.Get(filter, "onEvent")
	require.NoError(t, err)
	onFlush, err := rt.Get(filter, "onFlush")
	require.NoError(t, err)

	for i, text := range []string{"alpha", "beta", "gamma"} {
		ev, err := rt.FromGo(map[string]any{"data": text})
		require.NoError(t, err)
		n, err := rt.CallFunction(onEvent, filter, ev)
		require.NoError(t, err)
		assert.Equal(t, float64(i+1), n.AsNumber())
	}

	flushed, err := rt.CallFunction(onFlush, filter)
	require.NoError(t, err)
	assert.Equal(t, "s1:alpha|s1:beta|s1:gamma", flushed.String())

	// Second flush returns empty string since state was cleared.
	flushed2, err := rt.CallFunction(onFlush, filter)
	require.NoError(t, err)
	assert.Equal(t, "", flushed2.String())
}

func TestCallFunctionForeignRejected(t *testing.T) {
	mod, err := moejs.Compile("foreign.js", `
export function f(x) { return x; }
export const bound = f.bind(null);
export const proxy = new Proxy(f, {});
export function* gen() { yield 1; }
export const genInstance = gen();
`)
	require.NoError(t, err)

	rt1 := moejs.NewRuntime(moejs.Options{})
	rt2 := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt1.Load(mod))
	require.NoError(t, rt2.Load(mod))

	ownFn, _ := rt1.Export("f")
	foreignFn, _ := rt2.Export("f")
	foreignBound, _ := rt2.Export("bound")
	foreignProxy, _ := rt2.Export("proxy")
	foreignGen, _ := rt2.Export("genInstance")

	// Foreign fn
	for _, fn := range []moejs.Value{foreignFn, foreignBound, foreignProxy} {
		v, err := rt1.CallFunction(fn, moejs.Undefined())
		assert.ErrorIs(t, err, moejs.ErrForeign)
		assert.True(t, v.IsUndefined())
	}

	// Foreign thisArg
	for _, thisArg := range []moejs.Value{foreignFn, foreignBound, foreignProxy, foreignGen} {
		v, err := rt1.CallFunction(ownFn, thisArg)
		assert.ErrorIs(t, err, moejs.ErrForeign)
		assert.True(t, v.IsUndefined())
	}

	// Foreign argument
	for _, arg := range []moejs.Value{foreignFn, foreignBound, foreignProxy, foreignGen} {
		v, err := rt1.CallFunction(ownFn, moejs.Undefined(), moejs.Int(1), arg)
		assert.ErrorIs(t, err, moejs.ErrForeign)
		assert.True(t, v.IsUndefined())
	}
}

func TestCallFunctionExceptionInterruptPanicAndJobs(t *testing.T) {
	mod, err := moejs.Compile("err.js", `
export let ranJob = false;
export function fail() { throw new RangeError("bad input"); }
export function queueThenReturn() {
  queueMicrotask(() => { ranJob = true; });
  return 7;
}
export function noop() { return 1; }
`)
	require.NoError(t, err)
	rt := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt.Load(mod))

	// Exception propagation + stack trace.
	failFn, _ := rt.Export("fail")
	_, err = rt.CallFunction(failFn, moejs.Undefined())
	var exc *moejs.Exception
	require.ErrorAs(t, err, &exc)
	assert.Equal(t, "RangeError", exc.Name())
	assert.Equal(t, "bad input", exc.Message())
	assert.Contains(t, rt.StackTrace(exc), "at fail (err.js:")

	// Microtasks drain before CallFunction returns.
	qFn, _ := rt.Export("queueThenReturn")
	v, err := rt.CallFunction(qFn, moejs.Undefined())
	require.NoError(t, err)
	assert.Equal(t, float64(7), v.AsNumber())
	ranJob, _ := rt.Export("ranJob")
	assert.Equal(t, true, ranJob.AsBool())

	// Pending interrupt stops even a NativeFunc and drops jobs.
	nativeFn := rt.Function("nativeOk", 0, func(*moejs.Realm, moejs.Value, []moejs.Value) (moejs.Value, error) {
		return moejs.Int(99), nil
	})
	rt.Interrupt("cancelled")
	_, err = rt.CallFunction(nativeFn, moejs.Undefined())
	var ie *moejs.InterruptedError
	require.ErrorAs(t, err, &ie)
	assert.Equal(t, "cancelled", ie.Value)
	rt.ClearInterrupt()

	// Go panic in NativeFunc is recovered as *InternalError.
	panicFn := rt.Function("boom", 0, func(*moejs.Realm, moejs.Value, []moejs.Value) (moejs.Value, error) {
		panic("host bug")
	})
	_, err = rt.CallFunction(panicFn, moejs.Undefined(), moejs.Int(1), moejs.Int(2))
	var internalErr *moejs.InternalError
	require.ErrorAs(t, err, &internalErr)
	assert.Equal(t, "host bug", internalErr.Value)
}

func TestCallFunctionNestedPreservesBudgets(t *testing.T) {
	// Nested CallFunction preserves outer MaxSteps.
	rt := moejs.NewRuntime(moejs.Options{MaxSteps: 50})
	mod, err := moejs.Compile("nested_steps.js", `
export function smallWork() {
  let s = 0;
  for (let i = 0; i < 10; i++) s += i;
  return s;
}
export function driver(cb) {
  let total = 0;
  for (let i = 0; i < 20; i++) {
    total += invoke(cb);
  }
  return total;
}
`)
	require.NoError(t, err)
	require.NoError(t, rt.SetGlobal("invoke", moejs.NativeFunc(func(_ *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
		return rt.CallFunction(moejs.Arg(args, 0), moejs.Undefined())
	})))
	require.NoError(t, rt.Load(mod))

	smallWork, _ := rt.Export("smallWork")
	driver, _ := rt.Export("driver")
	_, err = rt.CallFunction(driver, moejs.Undefined(), smallWork)
	require.ErrorIs(t, err, moejs.ErrStepLimit)
	require.False(t, rt.Realm().Interrupted())

	// Nested CallFunction also preserves outer MaxAllocBytes.
	rtAlloc := moejs.NewRuntime(moejs.Options{MaxAllocBytes: 2 << 20})
	modAlloc, err := moejs.Compile("nested_alloc.js", `
export function allocOne() { return "x".repeat(512 * 1024); }
export function driver(cb) {
  const keep = [];
  for (let i = 0; i < 20; i++) keep.push(invoke(cb));
  return keep.length;
}
`)
	require.NoError(t, err)
	require.NoError(t, rtAlloc.SetGlobal("invoke", moejs.NativeFunc(func(_ *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
		return rtAlloc.CallFunction(moejs.Arg(args, 0), moejs.Undefined())
	})))
	require.NoError(t, rtAlloc.Load(modAlloc))

	allocOne, _ := rtAlloc.Export("allocOne")
	driverAlloc, _ := rtAlloc.Export("driver")
	_, err = rtAlloc.CallFunction(driverAlloc, moejs.Undefined(), allocOne)
	require.ErrorIs(t, err, moejs.ErrAllocLimit)
	require.False(t, rtAlloc.Realm().Interrupted())
}

func TestRuntimeThrownValue(t *testing.T) {
	rt := moejs.NewRuntime(moejs.Options{})

	// nil -> undefined
	assert.True(t, rt.ThrownValue(nil).IsUndefined())

	// *Exception -> original thrown value (primitive, Error, object)
	s, err := moejs.CompileScript("throw.js", `throw { code: 42, msg: "nope" };`)
	require.NoError(t, err)
	_, err = rt.RunScript(s)
	require.Error(t, err)
	tv := rt.ThrownValue(err)
	goVal, err2 := rt.ToGo(tv)
	require.NoError(t, err2)
	assert.Equal(t, map[string]any{"code": int64(42), "msg": "nope"}, goVal)

	// Wrapped *Exception still unwraps to exc.Value.
	wrapped := fmt.Errorf("context: %w", err)
	tv2 := rt.ThrownValue(wrapped)
	goVal2, err2 := rt.ToGo(tv2)
	require.NoError(t, err2)
	assert.Equal(t, map[string]any{"code": int64(42), "msg": "nope"}, goVal2)

	// Plain Go error -> JS Error instance whose message == err.Error() and unwraps to goErr.
	sentinel := errors.New("backend unavailable")
	errVal := rt.ThrownValue(sentinel)
	require.True(t, errVal.IsObject())

	// Inspect the Error inside JS and verify instanceof Error & message.
	checkMod, err := moejs.Compile("check_err.js", `
export function inspect(e) {
  return { isError: e instanceof Error, name: e.name, message: e.message };
}
export function rethrow(e) { throw e; }
`)
	require.NoError(t, err)
	require.NoError(t, rt.Load(checkMod))
	infoVal, err := rt.Call(mustHook(t, checkMod, "inspect"), errVal)
	require.NoError(t, err)
	info, err := rt.ToGo(infoVal)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"isError": true,
		"name":    "Error",
		"message": "backend unavailable",
	}, info)

	// Re-throwing errVal in JS preserves Go error unwrapping via Exception.Unwrap.
	_, err = rt.Call(mustHook(t, checkMod, "rethrow"), errVal)
	assert.ErrorIs(t, err, sentinel)
}

func TestMaxStepsBombsAndUncatchable(t *testing.T) {
	const limit = 200
	cases := []struct {
		name string
		src  string
		mod  bool
	}{
		{"while true", `while (true) {}`, false},
		{"for loop", `for (let i = 0; ; i++) {}`, false},
		{"do while true", `let x = 0; do { x++; } while (true);`, false},
		{"do while cond JmpT", `let x = 0; do { x++; } while (x < 10000);`, false},
		{"do while JmpF", `let x = 0; do { x++; } while (!(x >= 10000));`, false},
		{"recursion", `function spin(n) { return spin(n + 1); } spin(0);`, false},
		{"native Array.from", `Array.from({ length: 1e9 });`, false},
		{"native Array.fill", `new Array(1e8).fill(0);`, false},
		{"regexp backtrack", `/(a+)+\1c/.test("a".repeat(40) + "b");`, false},
		{"regexp nat scan", `/[ab]+[cd]/.test("a".repeat(500000));`, false},
		{"microtask loop", `globalThis.caught = false; globalThis.fin = false; function loop() { queueMicrotask(loop); } try { loop(); } catch (e) { globalThis.caught = true; } finally { globalThis.fin = true; }`, false},
		{"module loop", `export let caught = false; export let fin = false; try { while (true) {} } catch (e) { caught = true; } finally { fin = true; }`, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := moejs.NewRuntime(moejs.Options{
				MaxSteps:     limit,
				MaxCallDepth: 2000, // ensure recursion hits step limit before stack overflow
			})
			var err error
			if tc.mod {
				m, cerr := moejs.Compile("step_mod.js", tc.src)
				require.NoError(t, cerr)
				err = rt.Load(m)
			} else {
				src := tc.src
				if tc.name != "microtask loop" {
					src = "var caught = false, fin = false;\ntry {\n" + tc.src + "\n} catch (e) { caught = true; } finally { fin = true; }\n"
				}
				s, cerr := moejs.CompileScript("step_bomb.js", src)
				require.NoError(t, cerr)
				_, err = rt.RunScript(s)
			}

			require.ErrorIs(t, err, moejs.ErrStepLimit)
			var ie *moejs.InterruptedError
			require.ErrorAs(t, err, &ie)
			var lim *moejs.StepLimitError
			require.ErrorAs(t, err, &lim)
			assert.Equal(t, int64(limit), lim.Limit)
			assert.Greater(t, lim.Used, lim.Limit)
			assert.True(t, strings.HasPrefix(lim.Error(), moejs.ErrStepLimit.Error()))
			assert.NotEmpty(t, lim.Stack, "StepLimitError.Stack must capture JS frames")

			// Interrupt must NOT leak to subsequent calls.
			assert.False(t, rt.Realm().Interrupted())

			// Neither catch nor finally ran (except for microtask loop where try exited before microtask ran).
			if tc.name != "microtask loop" {
				if tc.mod {
					c, ok := rt.Export("caught")
					require.True(t, ok)
					assert.Equal(t, false, c.AsBool())
					f, ok := rt.Export("fin")
					require.True(t, ok)
					assert.Equal(t, false, f.AsBool())
				} else {
					check, cerr := moejs.CompileScript("check.js", "[caught, fin]")
					require.NoError(t, cerr)
					v, rerr := rt.RunScript(check)
					require.NoError(t, rerr)
					got, gerr := rt.ToGo(v)
					require.NoError(t, gerr)
					assert.Equal(t, []any{false, false}, got)
				}
			}

			// Runtime remains reusable after step limit overrun.
			okScript, cerr := moejs.CompileScript("ok.js", "1 + 2")
			require.NoError(t, cerr)
			v, rerr := rt.RunScript(okScript)
			require.NoError(t, rerr)
			assert.Equal(t, float64(3), v.AsNumber())
		})
	}
}

func TestMaxStepsResetsAndSetMaxStepsAndStats(t *testing.T) {
	rt := moejs.NewRuntime(moejs.Options{MaxSteps: 500})
	assert.Equal(t, int64(500), rt.MaxSteps())
	assert.Equal(t, int64(0), rt.StepsUsed())

	require.NoError(t, rt.SetGlobal("host", map[string]any{
		"shrink": moejs.NativeFunc(func(*moejs.Realm, moejs.Value, []moejs.Value) (moejs.Value, error) {
			rt.SetMaxSteps(20)
			return moejs.Undefined(), nil
		}),
	}))

	mod, err := moejs.Compile("steps_reset.js", `
export function run(n) {
  let s = 0;
  for (let i = 0; i < n; i++) s += i;
  return s;
}
export function shrinkMidCall() {
  let s = 0;
  for (let i = 0; i < 10; i++) s += i;
  host.shrink();
  for (let i = 0; i < 100; i++) s += i;
  return s;
}
`)
	require.NoError(t, err)
	require.NoError(t, rt.Load(mod))

	runHook := mustHook(t, mod, "run")
	_, err = rt.Call(runHook, moejs.Int(50))
	require.NoError(t, err)
	used1 := rt.StepsUsed()
	assert.GreaterOrEqual(t, used1, int64(50))
	assert.Less(t, used1, int64(500))
	assert.Equal(t, used1, rt.Stats().StepsUsed)
	assert.Equal(t, int64(0), rt.Stats().StepLimitHits)

	// Next outermost call resets StepsUsed from 0.
	_, err = rt.Call(runHook, moejs.Int(10))
	require.NoError(t, err)
	used2 := rt.StepsUsed()
	assert.GreaterOrEqual(t, used2, int64(10))
	assert.Less(t, used2, used1)

	// SetMaxSteps mid-call does NOT affect the running call; applies on next call.
	shrinkHook := mustHook(t, mod, "shrinkMidCall")
	_, err = rt.Call(shrinkHook)
	require.NoError(t, err)
	assert.Equal(t, int64(20), rt.MaxSteps())

	// Next call uses the new limit of 20 and hits ErrStepLimit.
	_, err = rt.Call(runHook, moejs.Int(100))
	require.ErrorIs(t, err, moejs.ErrStepLimit)
	assert.Equal(t, int64(1), rt.Stats().StepLimitHits)

	// Second overrun increments StepLimitHits cumulatively.
	_, err = rt.Call(runHook, moejs.Int(100))
	require.ErrorIs(t, err, moejs.ErrStepLimit)
	assert.Equal(t, int64(2), rt.Stats().StepLimitHits)

	// Setting MaxSteps back to 0 disables the budget.
	rt.SetMaxSteps(0)
	assert.Equal(t, int64(0), rt.MaxSteps())
	v, err := rt.Call(runHook, moejs.Int(2000))
	require.NoError(t, err)
	assert.Equal(t, float64(2000*1999/2), v.AsNumber())
	assert.Equal(t, int64(0), rt.StepsUsed())
	assert.Equal(t, int64(2), rt.Stats().StepLimitHits)
}

func TestMaxStepsPrecedenceClearInterruptAndRace(t *testing.T) {
	// 1. External interrupt pending before call takes precedence over step limit.
	rt := moejs.NewRuntime(moejs.Options{MaxSteps: 50})
	rt.Interrupt("timeout")
	loopScript, err := moejs.CompileScript("loop.js", `while (true) {}`)
	require.NoError(t, err)
	_, err = rt.RunScript(loopScript)
	var ie *moejs.InterruptedError
	require.ErrorAs(t, err, &ie)
	assert.Equal(t, "timeout", ie.Value)
	assert.NotErrorIs(t, err, moejs.ErrStepLimit)

	// 2. Step overrun takes precedence over later external interrupt, while
	// preserving the later host interrupt via ClearInterruptSeq so it is not lost.
	rt = moejs.NewRuntime(moejs.Options{MaxSteps: 50})
	require.NoError(t, rt.SetGlobal("late", moejs.NativeFunc(func(r *moejs.Realm, _ moejs.Value, _ []moejs.Value) (moejs.Value, error) {
		_, _ = rt.RunScript(loopScript)
		r.Interrupt("timeout")
		return moejs.Undefined(), r.CheckInterrupt()
	})))
	callLate, err := moejs.CompileScript("late.js", `late()`)
	require.NoError(t, err)
	_, err = rt.RunScript(callLate)
	require.ErrorIs(t, err, moejs.ErrStepLimit)
	require.True(t, rt.Realm().Interrupted(), "later host interrupt must not be clobbered by takeOverrun")
	require.ErrorAs(t, rt.Realm().CheckInterrupt(), &ie)
	assert.Equal(t, "timeout", ie.Value)
	rt.ClearInterrupt()

	// 3. MaxAllocBytes fires before MaxSteps -> ErrAllocLimit wins.
	rt = moejs.NewRuntime(moejs.Options{MaxAllocBytes: 64 << 10, MaxSteps: 100000})
	allocBomb, err := moejs.CompileScript("alloc.js", `new ArrayBuffer(1 << 24)`)
	require.NoError(t, err)
	_, err = rt.RunScript(allocBomb)
	require.ErrorIs(t, err, moejs.ErrAllocLimit)
	assert.Equal(t, int64(1), rt.Stats().AllocLimitHits)
	assert.Equal(t, int64(0), rt.Stats().StepLimitHits)

	// 4. MaxSteps fires before MaxAllocBytes -> ErrStepLimit wins.
	rt = moejs.NewRuntime(moejs.Options{MaxAllocBytes: 64 << 20, MaxSteps: 50})
	_, err = rt.RunScript(loopScript)
	require.ErrorIs(t, err, moejs.ErrStepLimit)
	assert.Equal(t, int64(0), rt.Stats().AllocLimitHits)
	assert.Equal(t, int64(1), rt.Stats().StepLimitHits)

	// 5. ClearInterrupt inside a native cannot cancel an active step overrun.
	rt = moejs.NewRuntime(moejs.Options{MaxSteps: 20})
	require.NoError(t, rt.SetGlobal("clearInt", moejs.NativeFunc(func(r *moejs.Realm, _ moejs.Value, _ []moejs.Value) (moejs.Value, error) {
		r.ClearInterrupt()
		return moejs.Undefined(), nil
	})))
	clearLoop, err := moejs.CompileScript("clear_loop.js", `for (let i = 0; i < 1000; i++) clearInt();`)
	require.NoError(t, err)
	_, err = rt.RunScript(clearLoop)
	require.ErrorIs(t, err, moejs.ErrStepLimit)
	assert.False(t, rt.Realm().Interrupted())

	// 6. Concurrent external Interrupt racing with MaxSteps loop is race-free.
	rt = moejs.NewRuntime(moejs.Options{MaxSteps: 50000})
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				rt.Interrupt(errors.New("stop"))
				time.Sleep(time.Millisecond)
			}
		}
	}()
	_, err = rt.RunScript(loopScript)
	close(stop)
	require.ErrorAs(t, err, &ie)
}


func TestP3P0_1_NativeBoundMicrotaskLoopMaxSteps(t *testing.T) {
	rt := moejs.NewRuntime(moejs.Options{MaxSteps: 10})
	s, err := moejs.CompileScript("microtask_bound_loop.js", `
		const p = {};
		const r = Promise.resolve(p);
		p.then = r.then.bind(r);
		Promise.resolve(p);
	`)
	require.NoError(t, err)
	_, err = rt.RunScript(s)
	require.ErrorIs(t, err, moejs.ErrStepLimit)
	assert.False(t, rt.Realm().Interrupted())
}

func TestP3P0_2_CallFunctionForeignBoundAndNativeData(t *testing.T) {
	mod, err := moejs.Compile("foreign_p3.js", `
export function f(o) { return o ? o.x + o.y : 42; }
export function* g() { yield 1; yield 2; }
export const gen = g();
export const callBound = Function.prototype.call.bind(f);
export const reflectBound = Reflect.apply.bind(null, f, null, [{ x: 1, y: 2 }]);
export const genNextBound = gen.next.bind(gen);
const wr = Promise.withResolvers();
wr.promise.then(f);
export const resolveFn = wr.resolve;
export const rejectFn = wr.reject;
export const mathBound = Math.max.bind(null, { valueOf() { return f({ x: 3, y: 4 }); } });
export function warm() { return f({ x: 1, y: 2 }) + f({ x: 3, y: 4 }); }
`)
	require.NoError(t, err)
	rt1 := moejs.NewRuntime(moejs.Options{})
	rt2 := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt1.Load(mod))
	require.NoError(t, rt2.Load(mod))

	// Warm ICs in rt2 so executing rt2 bytecode in rt1 would otherwise OOB panic.
	_, err = rt2.Call(mustHook(t, mod, "warm"))
	require.NoError(t, err)

	ownFn, _ := rt1.Export("f")
	for _, name := range []string{"callBound", "reflectBound", "genNextBound", "resolveFn", "rejectFn", "mathBound"} {
		foreign, ok := rt2.Export(name)
		require.True(t, ok, name)

		v, err := rt1.CallFunction(foreign, moejs.Undefined())
		assert.ErrorIs(t, err, moejs.ErrForeign, "fn=%s", name)
		assert.True(t, v.IsUndefined())

		v, err = rt1.CallFunction(ownFn, foreign)
		assert.ErrorIs(t, err, moejs.ErrForeign, "thisArg=%s", name)
		assert.True(t, v.IsUndefined())

		v, err = rt1.CallFunction(ownFn, moejs.Undefined(), foreign)
		assert.ErrorIs(t, err, moejs.ErrForeign, "arg=%s", name)
		assert.True(t, v.IsUndefined())
	}
}

func TestP3P0_3_ArraySortToSortedConcatAndDenseFastPathsMaxSteps(t *testing.T) {
	t.Run("concat + toSorted(Number) hits MaxSteps", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{MaxSteps: 5})
		var b strings.Builder
		b.WriteString("let a = [3, 1, 2, 0];\n")
		for range 16 {
			b.WriteString("a = a.concat(a);\n")
		}
		b.WriteString("a.toSorted(Number);\n")
		s, err := moejs.CompileScript("tosorted_dos.js", b.String())
		require.NoError(t, err)
		_, err = rt.RunScript(s)
		require.ErrorIs(t, err, moejs.ErrStepLimit)
		assert.False(t, rt.Realm().Interrupted())
	})

	t.Run("sort(Number) on large dense array hits MaxSteps", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{})
		setup, err := moejs.CompileScript("setup.js", `
			var big = new Array(65536);
			for (let i = 0; i < big.length; i++) big[i] = 65536 - i;
		`)
		require.NoError(t, err)
		_, err = rt.RunScript(setup)
		require.NoError(t, err)

		rt.SetMaxSteps(10)
		sortS, err := moejs.CompileScript("sort_num.js", `big.sort(Number)`)
		require.NoError(t, err)
		_, err = rt.RunScript(sortS)
		require.ErrorIs(t, err, moejs.ErrStepLimit)
		assert.False(t, rt.Realm().Interrupted())

		// Also verify RunContext cancels toSorted(Number) promptly mid-sort.
		rt.SetMaxSteps(0)
		toSortedS, err := moejs.CompileScript("tosorted_ctx.js", `
			let huge = big.concat(big).concat(big).concat(big);
			huge = huge.concat(huge);
			huge.toSorted(Number);
		`)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		defer cancel()
		err = rt.RunContext(ctx, func(rt *moejs.Runtime) error {
			_, err := rt.RunScript(toSortedS)
			return err
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("dense array fast paths obey MaxSteps", func(t *testing.T) {
		cases := []struct {
			name string
			expr string
		}{
			{"concat", `a.concat(a)`},
			{"toSorted", `a.toSorted(Number)`},
			{"toReversed", `a.toReversed()`},
			{"toSpliced", `a.toSpliced(0, 0, 9)`},
			{"with", `a.with(0, 9)`},
			{"reverse", `a.reverse()`},
			{"fill", `a.fill(7)`},
			{"slice", `a.slice(0)`},
			{"splice", `a.splice(0, 1)`},
			{"shift", `a.shift()`},
			{"unshift", `a.unshift(1)`},
			{"copyWithin", `a.copyWithin(1, 0)`},
			{"join", `a.join(",")`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rt := moejs.NewRuntime(moejs.Options{})
				setup, err := moejs.CompileScript("arr_setup.js", `var a = new Array(50000); for (let i = 0; i < 50000; i++) a[i] = i;`)
				require.NoError(t, err)
				_, err = rt.RunScript(setup)
				require.NoError(t, err)

				rt.SetMaxSteps(5)
				s, err := moejs.CompileScript("arr_op.js", tc.expr)
				require.NoError(t, err)
				_, err = rt.RunScript(s)
				require.ErrorIs(t, err, moejs.ErrStepLimit)
				assert.False(t, rt.Realm().Interrupted())
			})
		}
	})
}

func TestP3P1_3_PanicAfterOverrunAndHostAllocOutsideCallNoWedge(t *testing.T) {
	t.Run("Go panic after step overrun does not wedge runtime", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{MaxSteps: 10})
		loopS, err := moejs.CompileScript("loop.js", `while (true) {}`)
		require.NoError(t, err)
		require.NoError(t, rt.SetGlobal("boom", moejs.NativeFunc(func(*moejs.Realm, moejs.Value, []moejs.Value) (moejs.Value, error) {
			_, _ = rt.RunScript(loopS)
			panic("after-step-overrun")
		})))
		callBoom, err := moejs.CompileScript("call_boom.js", `boom()`)
		require.NoError(t, err)
		res, err := rt.RunScript(callBoom)
		var internalErr *moejs.InternalError
		require.ErrorAs(t, err, &internalErr)
		assert.Equal(t, "after-step-overrun", internalErr.Value)
		assert.True(t, res.IsUndefined())
		assert.False(t, rt.Realm().Interrupted())

		okS, err := moejs.CompileScript("ok.js", `1 + 2`)
		require.NoError(t, err)
		res, err = rt.RunScript(okS)
		require.NoError(t, err)
		assert.Equal(t, float64(3), res.AsNumber())
	})

	t.Run("Go panic after alloc overrun does not wedge runtime", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{MaxAllocBytes: 64 << 10})
		allocS, err := moejs.CompileScript("alloc.js", `new ArrayBuffer(1 << 20)`)
		require.NoError(t, err)
		require.NoError(t, rt.SetGlobal("boomAlloc", moejs.NativeFunc(func(*moejs.Realm, moejs.Value, []moejs.Value) (moejs.Value, error) {
			_, _ = rt.RunScript(allocS)
			panic("after-alloc-overrun")
		})))
		callBoom, err := moejs.CompileScript("call_boom_alloc.js", `boomAlloc()`)
		require.NoError(t, err)
		_, err = rt.RunScript(callBoom)
		var internalErr *moejs.InternalError
		require.ErrorAs(t, err, &internalErr)
		assert.False(t, rt.Realm().Interrupted())

		okS, err := moejs.CompileScript("ok.js", `2 + 3`)
		require.NoError(t, err)
		res, err := rt.RunScript(okS)
		require.NoError(t, err)
		assert.Equal(t, float64(5), res.AsNumber())
	})

	t.Run("NewPromise and Function at CallDepth==0 do not wedge runtime", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{MaxAllocBytes: 1800})
		oneS, err := moejs.CompileScript("one.js", `1`)
		require.NoError(t, err)
		_, err = rt.RunScript(oneS)
		require.NoError(t, err)

		// Call NewPromise and Function multiple times outside any Call.
		for range 10 {
			_, _, _ = rt.NewPromise()
			_ = rt.Function("f", 1, func(*moejs.Realm, moejs.Value, []moejs.Value) (moejs.Value, error) {
				return moejs.Undefined(), nil
			})
		}
		assert.False(t, rt.Realm().Interrupted())

		// Next RunScript still succeeds cleanly.
		v, err := rt.RunScript(oneS)
		require.NoError(t, err)
		assert.Equal(t, float64(1), v.AsNumber())
	})
}

func TestP3P1_4_NewPromiseSettlersBudgetsAndInterrupt(t *testing.T) {
	mod, err := moejs.Compile("promise_settler.js", `
export function attachSpin(p, n) {
  return p.then(() => {
    let s = 0;
    for (let i = 0; i < n; i++) s += i;
    return s;
  });
}
export function burn(n) {
  let s = 0;
  for (let i = 0; i < n; i++) s += i;
  return s;
}
`)
	require.NoError(t, err)

	// 1. SetMaxSteps updated after Call(attach) applies on resolve() outside Call.
	rt := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt.Load(mod))
	p, resolve, _ := rt.NewPromise()
	_, err = rt.Call(mustHook(t, mod, "attachSpin"), p, moejs.Int(1000))
	require.NoError(t, err)
	rt.SetMaxSteps(20)
	err = resolve(moejs.Int(1))
	require.ErrorIs(t, err, moejs.ErrStepLimit)
	assert.False(t, rt.Realm().Interrupted())

	// 2. Prior Call using 45 of 50 steps does NOT starve resolve()'s 10-step reaction.
	rt2 := moejs.NewRuntime(moejs.Options{MaxSteps: 50})
	require.NoError(t, rt2.Load(mod))
	p2, resolve2, _ := rt2.NewPromise()
	_, err = rt2.Call(mustHook(t, mod, "attachSpin"), p2, moejs.Int(10))
	require.NoError(t, err)
	_, err = rt2.Call(mustHook(t, mod, "burn"), moejs.Int(45))
	require.NoError(t, err)
	require.NoError(t, resolve2(moejs.Int(1)))

	// 3. Pending Interrupt stops resolve() / reject() and leaves promise pending.
	rt3 := moejs.NewRuntime(moejs.Options{})
	p3, resolve3, reject3 := rt3.NewPromise()
	rt3.Interrupt("stop-settle")
	err = resolve3(moejs.Int(99))
	var ie *moejs.InterruptedError
	require.ErrorAs(t, err, &ie)
	assert.Equal(t, "stop-settle", ie.Value)
	state, _, ok := moejs.PromiseResult(p3)
	require.True(t, ok)
	assert.Equal(t, moejs.PromisePending, state)

	err = reject3(moejs.Int(99))
	require.ErrorAs(t, err, &ie)
	state, _, ok = moejs.PromiseResult(p3)
	require.True(t, ok)
	assert.Equal(t, moejs.PromisePending, state)
}

func TestP3P1_5_PromiseRejectionTrackerPreservesBudgetsMidDrain(t *testing.T) {
	rt := moejs.NewRuntime(moejs.Options{MaxSteps: 50})
	var seenDepth int
	rt.SetPromiseRejectionTracker(func(p moejs.Value, op moejs.PromiseRejectionOperation) {
		if op == moejs.PromiseRejectionReject {
			seenDepth = rt.Realm().CallDepth()
			// Re-entrant host call during drain must NOT reset MaxSteps!
			_, _ = rt.Get(p, "tag")
		}
	})
	s, err := moejs.CompileScript("rej_tracker.js", `
		let n = 0;
		function step() {
			n++;
			Promise.reject(n);
			if (n < 500) Promise.resolve().then(step);
		}
		Promise.resolve().then(step);
	`)
	require.NoError(t, err)
	_, err = rt.RunScript(s)
	require.ErrorIs(t, err, moejs.ErrStepLimit)
	assert.Greater(t, seenDepth, 0, "rejection tracker must run at CallDepth() > 0 during endJob")
	assert.False(t, rt.Realm().Interrupted())
}

func TestP3P1_6_NativeBuiltinsAndHostAPIsMaxSteps(t *testing.T) {
	t.Run("JS native bulk builtins obey MaxSteps", func(t *testing.T) {
		setupSrc := `
			var bigStr = "a".repeat(60000);
			var encStr = "%41".repeat(30000);
			var bigObj = {};
			for (let i = 0; i < 30000; i++) bigObj["k" + i] = i;
			var bigJSON = JSON.stringify(bigObj);
			var bigBuf = new Uint8Array(200000);
			var bigB64 = "AAAA".repeat(40000);
			var bigHex = "ab".repeat(60000);
			var bigProxy = new Proxy(bigObj, {});
			var te = new TextEncoder();
			var td = new TextDecoder();
		`
		cases := []struct {
			name string
			expr string
		}{
			{"String.replaceAll", `bigStr.replaceAll("a", "b")`},
			{"String.split empty", `bigStr.split("")`},
			{"String.repeat", `"ab".repeat(200000)`},
			{"encodeURI", `encodeURI(bigStr)`},
			{"encodeURIComponent", `encodeURIComponent(bigStr)`},
			{"decodeURI", `decodeURI(encStr)`},
			{"decodeURIComponent", `decodeURIComponent(encStr)`},
			{"Object.keys", `Object.keys(bigObj)`},
			{"Object.values", `Object.values(bigObj)`},
			{"Object.entries", `Object.entries(bigObj)`},
			{"Object.assign", `Object.assign({}, bigObj)`},
			{"Object.assign proxy", `Object.assign({}, bigProxy)`},
			{"JSON.parse", `JSON.parse(bigJSON)`},
			{"JSON.stringify", `JSON.stringify(bigObj)`},
			{"ArrayBuffer.slice", `bigBuf.buffer.slice(0)`},
			{"TypedArray.set", `new Uint8Array(200000).set(bigBuf)`},
			{"TypedArray.copyWithin", `bigBuf.copyWithin(1, 0)`},
			{"TypedArray.fill", `bigBuf.fill(7)`},
			{"Uint8Array.toBase64", `bigBuf.toBase64()`},
			{"Uint8Array.toHex", `bigBuf.toHex()`},
			{"Uint8Array.fromBase64", `Uint8Array.fromBase64(bigB64)`},
			{"Uint8Array.fromHex", `Uint8Array.fromHex(bigHex)`},
			{"TextEncoder.encode", `te.encode(bigStr)`},
			{"TextDecoder.decode", `td.decode(bigBuf)`},
			{"RegExp.replace /g", `bigStr.replace(/a/g, "b")`},
			{"RegExp.split", `bigStr.split(/a/)`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rt := moejs.NewRuntime(moejs.Options{})
				setup, err := moejs.CompileScript("setup_bulk.js", setupSrc)
				require.NoError(t, err)
				_, err = rt.RunScript(setup)
				require.NoError(t, err)

				rt.SetMaxSteps(5)
				s, err := moejs.CompileScript("bulk_op.js", tc.expr)
				require.NoError(t, err)
				_, err = rt.RunScript(s)
				require.ErrorIs(t, err, moejs.ErrStepLimit)
				assert.False(t, rt.Realm().Interrupted())
			})
		}
	})

	t.Run("Host APIs ParseJSON/AppendJSON/Unmarshal/ToGo/ToGoInto obey MaxSteps", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{})
		s, err := moejs.CompileScript("big_arr.js", `new Array(50000).fill(1)`)
		require.NoError(t, err)
		bigArr, err := rt.RunScript(s)
		require.NoError(t, err)
		jsonBytes, err := rt.AppendJSON(nil, bigArr)
		require.NoError(t, err)

		rt.SetMaxSteps(3)

		_, err = rt.ParseJSON(jsonBytes)
		require.ErrorIs(t, err, moejs.ErrStepLimit)
		assert.False(t, rt.Realm().Interrupted())

		_, err = rt.AppendJSON(nil, bigArr)
		require.ErrorIs(t, err, moejs.ErrStepLimit)
		assert.False(t, rt.Realm().Interrupted())

		var dst1 []int
		err = rt.Unmarshal(bigArr, &dst1)
		require.ErrorIs(t, err, moejs.ErrStepLimit)
		assert.False(t, rt.Realm().Interrupted())

		_, err = rt.ToGo(bigArr)
		require.ErrorIs(t, err, moejs.ErrStepLimit)
		assert.False(t, rt.Realm().Interrupted())

		var dst2 []int
		err = rt.ToGoInto(bigArr, &dst2)
		require.ErrorIs(t, err, moejs.ErrStepLimit)
		assert.False(t, rt.Realm().Interrupted())
	})
}

func TestP3P2_ThrownValueTypedNilAndCallReturnUndefinedOnError(t *testing.T) {
	rt := moejs.NewRuntime(moejs.Options{MaxSteps: 5})

	// Typed-nil (*moejs.Exception)(nil) returns Undefined without panic.
	var typedNil *moejs.Exception
	assert.True(t, rt.ThrownValue(typedNil).IsUndefined())

	// Call and CallFunction return Undefined() on Go panic and on microtask overrun/throw.
	mod, err := moejs.Compile("ret_undef.js", `
export function retThenSpin() {
  queueMicrotask(() => { while (true) {} });
  return 42;
}
export function retThenThrow() {
  queueMicrotask(() => { throw new Error("job boom"); });
  return 42;
}
`)
	require.NoError(t, err)
	require.NoError(t, rt.Load(mod))

	panicFn := rt.Function("panicFn", 0, func(*moejs.Realm, moejs.Value, []moejs.Value) (moejs.Value, error) {
		panic("kaboom")
	})
	v, err := rt.CallFunction(panicFn, moejs.Undefined())
	var ie *moejs.InternalError
	require.ErrorAs(t, err, &ie)
	assert.True(t, v.IsUndefined(), "CallFunction must return Undefined on panic")

	spinHook := mustHook(t, mod, "retThenSpin")
	v, err = rt.Call(spinHook)
	require.ErrorIs(t, err, moejs.ErrStepLimit)
	assert.True(t, v.IsUndefined(), "Call must return Undefined on microtask step limit")

	spinFn, _ := rt.Export("retThenSpin")
	v, err = rt.CallFunction(spinFn, moejs.Undefined())
	require.ErrorIs(t, err, moejs.ErrStepLimit)
	assert.True(t, v.IsUndefined(), "CallFunction must return Undefined on microtask step limit")

	rt.SetMaxSteps(0)
	throwHook := mustHook(t, mod, "retThenThrow")
	v, err = rt.Call(throwHook)
	require.Error(t, err)
	assert.True(t, v.IsUndefined(), "Call must return Undefined on microtask throw")
}

func TestP3_MeasureLiveWithAndCheckLiveLimitWith(t *testing.T) {
	mod, err := moejs.Compile("live_with.js", `
export const modBuf = new Uint8Array(6 << 20);
export function createFilter() {
  const privateBuf = new Uint8Array(6 << 20);
  return {
    privateBuf,
    sharedRef: modBuf,
  };
}
export function passArg(x, cb) {
  return cb(x);
}
`)
	require.NoError(t, err)
	rt := moejs.NewRuntime(moejs.Options{MaxLiveBytes: 10 << 20})
	require.NoError(t, rt.Load(mod))

	// Create a filter object holding 6 MiB NOT reachable from module env or globals.
	filter, err := rt.Call(mustHook(t, mod, "createFilter"))
	require.NoError(t, err)

	// Module alone is ~6 MiB (< 10 MiB limit).
	modOnly := rt.MeasureLive()
	assert.GreaterOrEqual(t, modOnly, int64(6<<20))
	assert.Less(t, modOnly, int64(10<<20))
	require.NoError(t, rt.CheckLiveLimit())

	// Unified walk with filter captures ~12 MiB (> 10 MiB limit) without double-counting sharedRef!
	combined := rt.MeasureLiveWith(filter)
	assert.GreaterOrEqual(t, combined, int64(12<<20))
	assert.Less(t, combined, int64(14<<20), "sharedRef must be deduplicated in unified walk")
	assert.Equal(t, combined, rt.Stats().LiveBytes)

	err = rt.CheckLiveLimitWith(filter)
	require.ErrorIs(t, err, moejs.ErrLiveLimit)
	var liveErr *moejs.LiveLimitError
	require.ErrorAs(t, err, &liveErr)
	assert.Equal(t, int64(10<<20), liveErr.Limit)
	assert.Equal(t, combined, liveErr.Live)
	assert.Equal(t, combined, rt.Stats().LiveBytes)

	// Calling MeasureLiveWith / CheckLiveLimitWith mid-Call includes BOTH rt.argStack
	// and extraRoots, and does NOT mutate rt.argStack.
	var midLive int64
	var midErr error
	inspectCb := rt.Function("inspect", 1, func(_ *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
		midLive = rt.MeasureLiveWith(filter)
		midErr = rt.CheckLiveLimitWith(filter)
		return moejs.Arg(args, 0), nil
	})
	argBuf, err := rt.FromGo(make([]byte, 3<<20))
	require.NoError(t, err)
	ret, err := rt.Call(mustHook(t, mod, "passArg"), argBuf, inspectCb)
	require.NoError(t, err)
	assert.Equal(t, argBuf, ret, "rt.argStack must not be corrupted by MeasureLiveWith/CheckLiveLimitWith")
	assert.GreaterOrEqual(t, midLive, int64(15<<20), "unified mid-call walk must include mod + argStack + extraRoots")
	require.ErrorIs(t, midErr, moejs.ErrLiveLimit)
}
