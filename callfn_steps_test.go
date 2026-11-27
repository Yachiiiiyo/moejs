package moejs_test

import (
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

	// 2. Step overrun takes precedence over later external interrupt.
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
	assert.False(t, rt.Realm().Interrupted())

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
