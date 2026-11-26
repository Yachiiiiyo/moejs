package moejs_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yachiiiiyo/moejs"
	"github.com/Yachiiiiyo/moejs/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRuntimeUint8ArrayAndBytesView(t *testing.T) {
	mod, err := moejs.Compile("bin.js", `
export function mutateAndSlice(u) {
	if (!(u instanceof Uint8Array)) throw new TypeError("not Uint8Array");
	u[0] ^= 0xff;
	return u.subarray(1, 4);
}
export function makeTypes() {
	const ab = new ArrayBuffer(8);
	const u8 = new Uint8Array(ab);
	for (let i = 0; i < 8; i++) u8[i] = i + 10;
	return {
		ab,
		u8,
		u16: new Uint16Array(ab, 2, 2),
		dv: new DataView(ab, 4, 3),
		clamped: new Uint8ClampedArray(ab, 0, 2),
		sab: new SharedArrayBuffer(4),
	};
}
export function callHostAlloc(n) {
	let last;
	for (let i = 0; i < n; i++) last = makeBuf();
	return last.byteLength;
}
`)
	require.NoError(t, err)
	mutateHook := mustHook(t, mod, "mutateAndSlice")
	makeTypesHook := mustHook(t, mod, "makeTypes")
	callHostAllocHook := mustHook(t, mod, "callHostAlloc")

	for _, mutable := range []bool{false, true} {
		rt := moejs.NewRuntime(moejs.Options{MutableIntrinsics: mutable})
		require.NoError(t, rt.Load(mod))

		raw := []byte{0x10, 0x20, 0x30, 0x40, 0x50}
		arg := rt.NewUint8Array(raw)
		res, err := rt.Call(mutateHook, arg)
		require.NoError(t, err)

		// Zero-copy mutation in raw and zero-copy subarray return.
		assert.Equal(t, byte(0xef), raw[0])
		sub, ok := res.Uint8ArrayBytes()
		require.True(t, ok)
		assert.Equal(t, []byte{0x20, 0x30, 0x40}, sub)
		assert.Same(t, &raw[1], &sub[0])

		// nil produces valid 0-length Uint8Array.
		emptyVal := rt.NewUint8Array(nil)
		eb, ok := emptyVal.Uint8ArrayBytes()
		require.True(t, ok)
		assert.NotNil(t, eb)
		assert.Empty(t, eb)

		// Mixed binary objects: Uint8ArrayBytes only matches Uint8Array; BytesView matches all.
		typesVal, err := rt.Call(makeTypesHook)
		require.NoError(t, err)
		u8v, err := rt.Get(typesVal, "u8")
		require.NoError(t, err)
		b, ok := u8v.Uint8ArrayBytes()
		require.True(t, ok)
		assert.Equal(t, []byte{10, 11, 12, 13, 14, 15, 16, 17}, b)

		for _, k := range []struct {
			name string
			len  int
		}{
			{"ab", 8},
			{"u16", 4},
			{"dv", 3},
			{"clamped", 2},
			{"sab", 4},
		} {
			v, err := rt.Get(typesVal, k.name)
			require.NoError(t, err)
			_, ok := v.Uint8ArrayBytes()
			assert.False(t, ok, k.name)
			vb, ok := v.BytesView()
			require.True(t, ok, k.name)
			assert.Len(t, vb, k.len, k.name)
		}
	}

	// Outer rt.NewUint8Array does not leave a stale interrupt when budget is small,
	// whereas host NativeFunc calls to r.NewUint8Array inside Call DO enforce MaxAllocBytes.
	rtBudget := moejs.NewRuntime(moejs.Options{MaxAllocBytes: 4096})
	require.NoError(t, rtBudget.SetGlobal("makeBuf", moejs.NativeFunc(func(r *moejs.Realm, _ moejs.Value, _ []moejs.Value) (moejs.Value, error) {
		return engine.ObjectValue(r.NewUint8Array(make([]byte, 2048))), nil
	})))
	require.NoError(t, rtBudget.Load(mod))

	// Large host input created outside Call must NOT leave rtBudget interrupted.
	bigInput := rtBudget.NewUint8Array(make([]byte, 16384))
	_, err = rtBudget.Call(mutateHook, bigInput)
	require.NoError(t, err)

	// Unbounded allocation via NativeFunc calling r.NewUint8Array hits ErrAllocLimit.
	_, err = rtBudget.Call(callHostAllocHook, moejs.Int(10))
	require.Error(t, err)
	assert.ErrorIs(t, err, moejs.ErrAllocLimit)
}

func TestRuntimeObjectTemplate(t *testing.T) {
	tpl := moejs.NewObjectTemplate("type", "text", "index")
	mod, err := moejs.Compile("tpl.js", `
export function format(o) {
	return [o.type, o.text, String(o.index), Object.keys(o).join(",")].join("|");
}
export function fromNative() {
	const a = makeItem("delta", "hi", 1);
	const b = makeItem("delta", "bye");
	return format(a) + ";" + format(b);
}
`)
	require.NoError(t, err)
	formatHook := mustHook(t, mod, "format")
	fromNativeHook := mustHook(t, mod, "fromNative")

	rt := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt.SetGlobal("makeItem", moejs.NativeFunc(func(r *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
		return engine.ObjectValue(r.NewObjectFrom(tpl, args...)), nil
	})))
	require.NoError(t, rt.Load(mod))

	obj := rt.NewObjectFrom(tpl, moejs.String("msg"), moejs.String("ok"), moejs.Int(7))
	res, err := rt.Call(formatHook, obj)
	require.NoError(t, err)
	assert.Equal(t, "msg|ok|7|type,text,index", res.String())

	res, err = rt.Call(fromNativeHook)
	require.NoError(t, err)
	assert.Equal(t, "delta|hi|1|type,text,index;delta|bye|undefined|type,text,index", res.String())
}

func TestRuntimeRunContext(t *testing.T) {
	mod, err := moejs.Compile("ctx.js", `
export function spin() {
	let n = 0;
	while (true) { n++; }
}
export function add(a, b) { return a + b; }
`)
	require.NoError(t, err)
	spinHook := mustHook(t, mod, "spin")
	addHook := mustHook(t, mod, "add")

	t.Run("already canceled context rejects without calling fn", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{})
		require.NoError(t, rt.Load(mod))

		cause := errors.New("custom cancel cause")
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(cause)

		called := false
		err := rt.RunContext(ctx, func(*moejs.Runtime) error {
			called = true
			return nil
		})
		assert.False(t, called)
		var ie *moejs.InterruptedError
		require.ErrorAs(t, err, &ie)
		assert.ErrorIs(t, err, cause)

		// Runtime remains clean and usable since fn never ran.
		v, err := rt.Call(addHook, moejs.Int(2), moejs.Int(3))
		require.NoError(t, err)
		assert.Equal(t, "5", v.String())
	})

	t.Run("pending interrupt rejects without calling fn", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{})
		rt.Interrupt("prior-stop")
		called := false
		err := rt.RunContext(context.Background(), func(*moejs.Runtime) error {
			called = true
			return nil
		})
		assert.False(t, called)
		var ie *moejs.InterruptedError
		require.ErrorAs(t, err, &ie)
		assert.Equal(t, "prior-stop", ie.Value)
	})

	t.Run("background fast path has zero allocations", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{})
		noop := func(*moejs.Runtime) error { return nil }
		require.NoError(t, rt.RunContext(context.Background(), noop))
		require.NoError(t, rt.RunContext(nil, noop))

		allocs := testing.AllocsPerRun(100, func() {
			if err := rt.RunContext(context.Background(), noop); err != nil {
				t.Fatal(err)
			}
		})
		assert.Equal(t, 0.0, allocs)
	})

	t.Run("deadline interrupts infinite JS loop", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{})
		require.NoError(t, rt.Load(mod))

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		err := rt.RunContext(ctx, func(rt *moejs.Runtime) error {
			_, err := rt.Call(spinHook)
			return err
		})
		var ie *moejs.InterruptedError
		require.ErrorAs(t, err, &ie)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("fn error returned unchanged even if ctx cancels", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{})
		sentinel := errors.New("fn failed")
		ctx, cancel := context.WithCancel(context.Background())
		err := rt.RunContext(ctx, func(*moejs.Runtime) error {
			cancel()
			return sentinel
		})
		assert.ErrorIs(t, err, sentinel)
	})

	t.Run("fn returning nil after ctx cancels returns InterruptedError", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{})
		cause := errors.New("timed out after work")
		ctx, cancel := context.WithCancelCause(context.Background())
		err := rt.RunContext(ctx, func(*moejs.Runtime) error {
			cancel(cause)
			return nil
		})
		var ie *moejs.InterruptedError
		require.ErrorAs(t, err, &ie)
		assert.ErrorIs(t, err, cause)
	})

	t.Run("panic in fn joins AfterFunc before propagating", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{})
		ctx, cancel := context.WithCancel(context.Background())
		var panicked any
		func() {
			defer func() { panicked = recover() }()
			_ = rt.RunContext(ctx, func(*moejs.Runtime) error {
				cancel()
				panic("boom")
			})
		}()
		assert.Equal(t, "boom", panicked)
		// AfterFunc already completed before panic propagated, so clearing interrupt
		// now leaves rt permanently clean with no late callback race.
		rt.ClearInterrupt()
		time.Sleep(5 * time.Millisecond)
		assert.NoError(t, rt.Realm().CheckInterrupt())
	})

	t.Run("pooled reuse never sees leaked callback after return", func(t *testing.T) {
		rt := moejs.NewRuntime(moejs.Options{})
		require.NoError(t, rt.Load(mod))

		var count atomic.Int64
		for i := range 200 {
			ctx, cancel := context.WithCancel(context.Background())
			err := rt.RunContext(ctx, func(rt *moejs.Runtime) error {
				v, err := rt.Call(addHook, moejs.Int(int64(i)), moejs.Int(1))
				if err != nil {
					return err
				}
				if v.String() != fmt.Sprintf("%d", i+1) {
					return fmt.Errorf("got %s", v.String())
				}
				count.Add(1)
				return nil
			})
			require.NoError(t, err)
			// Cancel immediately after RunContext returned: must NEVER touch rt.
			cancel()
		}
		assert.Equal(t, int64(200), count.Load())
		assert.NoError(t, rt.Realm().CheckInterrupt())
	})
}

func TestGlobalKeepShapeEndToEnd(t *testing.T) {
	mod, err := moejs.Compile("globals.js", `
export function setupAndDelete() {
	globalThis.__tmp = "ephemeral";
	globalThis.__keep = 42;
	delete globalThis.__tmp;
}
export function readKeep() {
	return __keep + host_075;
}
`)
	require.NoError(t, err)
	setupHook := mustHook(t, mod, "setupAndDelete")
	readHook := mustHook(t, mod, "readKeep")

	for _, mutable := range []bool{false, true} {
		rt := moejs.NewRuntime(moejs.Options{MutableIntrinsics: mutable})
		for i := range 80 {
			require.NoError(t, rt.SetGlobal(fmt.Sprintf("host_%03d", i), i))
		}
		require.NoError(t, rt.Load(mod))
		_, err := rt.Call(setupHook)
		require.NoError(t, err)
		assert.False(t, rt.Realm().Global.IsDictionaryMode())

		v, err := rt.Call(readHook)
		require.NoError(t, err)
		assert.Equal(t, "117", v.String())
		v, err = rt.Call(readHook)
		require.NoError(t, err)
		assert.Equal(t, "117", v.String())
		assert.False(t, rt.Realm().Global.IsDictionaryMode())
	}
}

func TestForeignDynamicEvalAndGenerators(t *testing.T) {
	rtB, _ := loadRuntime(t, `
export const evalFn = (0, eval)("(x) => x + 1");
export const evalGen = (0, eval)("(function* () { yield 99; })")();
export const boundFn = new Function("x", "return x").bind(null);
`)
	rtA, mA := loadRuntime(t, `
export function callIt(f, x) { return f(x); }
export function nextOf(it) { return it.next().value; }
`)
	callIt := mustHook(t, mA, "callIt")
	nextOf := mustHook(t, mA, "nextOf")

	for _, name := range []string{"evalFn", "boundFn"} {
		v, ok := rtB.Export(name)
		require.True(t, ok)
		_, err := rtA.Call(callIt, v, moejs.Int(1))
		assert.ErrorIs(t, err, moejs.ErrForeign, name)
	}
	gen, ok := rtB.Export("evalGen")
	require.True(t, ok)
	_, err := rtA.Call(nextOf, gen)
	assert.ErrorIs(t, err, moejs.ErrForeign)
}

func TestArrayConcatOOMPrevented(t *testing.T) {
	rt := moejs.NewRuntime(moejs.Options{})
	mod, err := moejs.Compile("concat.js", `
export function boom() {
	const a = new Array(100000).fill(1);
	return a.concat(...new Array(4000).fill(a));
}
`)
	require.NoError(t, err)
	require.NoError(t, rt.Load(mod))
	_, err = rt.Call(mustHook(t, mod, "boom"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "RangeError: Invalid array length")
}
