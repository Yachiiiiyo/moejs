package engine_test

import (
	"fmt"
	"sync"
	"testing"
	"unsafe"

	"github.com/Yachiiiiyo/moejs/compiler"
	"github.com/Yachiiiiyo/moejs/engine"
	"github.com/Yachiiiiyo/moejs/syntax"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func evalModInRealm(t *testing.T, r *engine.Realm, src string) *engine.ModuleEnv {
	t.Helper()
	m, err := syntax.ParseModule("test.js", src, syntax.Options{})
	require.NoError(t, err)
	fn, err := compiler.CompileModule(m)
	require.NoError(t, err)
	env, err := r.EvaluateModule(fn)
	require.NoError(t, err)
	return env
}

func evalScriptInRealm(t *testing.T, r *engine.Realm, src string) (engine.Value, error) {
	t.Helper()
	s, err := syntax.ParseScript("test.js", src, syntax.Options{})
	require.NoError(t, err)
	fn, err := compiler.CompileScript(s)
	require.NoError(t, err)
	return r.RunScript(fn)
}

func TestHostBridgeStructSizes(t *testing.T) {
	assert.Equal(t, uintptr(96), unsafe.Sizeof(engine.Object{}))
	assert.Equal(t, uintptr(320), unsafe.Sizeof(engine.Realm{}))
	assert.Equal(t, uintptr(120), unsafe.Sizeof(engine.Shape{}))
	assert.Equal(t, uintptr(16), unsafe.Sizeof(engine.Value{}))
}

func TestIsForeignDynamicFunctions(t *testing.T) {
	engine.SetCompiler(compiler.Hook{})
	defer engine.SetCompiler(nil)
	for _, shared := range []bool{true, false} {
		name := "mutable"
		if shared {
			name = "shared"
		}
		t.Run(name, func(t *testing.T) {
			rA := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: shared})
			rB := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: shared})
			envB := evalModInRealm(t, rB, `
export const fnCtor = new Function("x", "return x + 1");
export const evalFn = (0, eval)("(function(x) { return x * 2; })");
export const evalArrow = (0, eval)("x => x + 3");
export const evalGenFn = (0, eval)("(function* () { yield 1; yield 2; })");
export const evalGen = evalGenFn();
export const evalAsyncGen = (0, eval)("(async function* () { yield 1; })")();
export const boundDyn = fnCtor.bind(null);
export const proxyDyn = new Proxy(evalFn, {});
`)
			for _, exp := range []string{"fnCtor", "evalFn", "evalArrow", "evalGenFn", "evalGen", "evalAsyncGen", "boundDyn", "proxyDyn"} {
				v, ok := envB.GetBindingValue(exp)
				require.True(t, ok, exp)
				assert.True(t, rA.IsForeign(v), "%s must be foreign to rA", exp)
				assert.False(t, rB.IsForeign(v), "%s must not be foreign to rB", exp)
			}
		})
	}
}

func TestArrayProtoConcatBoundedPrealloc(t *testing.T) {
	t.Run("huge dense concat rejects without OOM", func(t *testing.T) {
		r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: true})
		// 4001 * 100_000 = 400_100_000 > 1<<27: previously requested ~6.4 GB upfront.
		_, err := evalScriptInRealm(t, r, `
			const a = new Array(100000).fill(1);
			a.concat(...new Array(4000).fill(a));
		`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "RangeError: Invalid array length")
	})

	t.Run("chunked dense concat over 64K elements succeeds", func(t *testing.T) {
		r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: true})
		v, err := evalScriptInRealm(t, r, `
			const a = new Array(40000).fill(7);
			const b = new Array(40000).fill(9);
			const c = a.concat(b, 42);
			[c.length, c[0], c[39999], c[40000], c[79999], c[80000]].join(",");
		`)
		require.NoError(t, err)
		assert.Equal(t, "80001,7,7,9,9,42", v.String())
	})

	t.Run("dense concat respects MaxAllocBytes", func(t *testing.T) {
		r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: true})
		_, err := evalScriptInRealm(t, r, `var big = new Array(40000).fill(1);`)
		require.NoError(t, err)
		r.SetAllocBudget(256 * 1024)
		_, err = evalScriptInRealm(t, r, `big.concat(big, big, big);`)
		require.Error(t, err)
		assert.ErrorIs(t, err, engine.ErrAllocLimit)
	})

	t.Run("dense concat respects interrupt", func(t *testing.T) {
		r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: true})
		_, err := evalScriptInRealm(t, r, `var big = new Array(70000).fill(1);`)
		require.NoError(t, err)
		concatFn, err := r.ArrayPrototype.GetProp(r, r.KeyFromGoString("concat"))
		require.NoError(t, err)
		bigVal, err := r.Global.GetProp(r, r.KeyFromGoString("big"))
		require.NoError(t, err)
		r.Interrupt("stop")
		_, err = r.Call(concatFn, bigVal, []engine.Value{bigVal})
		var ie *engine.InterruptedError
		require.ErrorAs(t, err, &ie)
		assert.Equal(t, "stop", ie.Value)
	})
}

func TestUint8ArrayHostBridge(t *testing.T) {
	for _, shared := range []bool{true, false} {
		mode := "mutable"
		if shared {
			mode = "shared"
		}
		t.Run(mode, func(t *testing.T) {
			r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: shared})

			// Create Uint8Array BEFORE JS ever touches Uint8Array/ArrayBuffer (tests lateBinary init).
			raw := []byte{1, 2, 3, 4, 5}
			u8Obj, err := r.NewUint8Array(raw)
			require.NoError(t, err)
			u8Val := engine.ObjectValue(u8Obj)
			assert.True(t, u8Obj.IsUint8Array())
			assert.True(t, u8Val.IsUint8Array())

			// Zero-copy read from both *Object and Value.
			b1, ok := u8Obj.Uint8ArrayBytes()
			require.True(t, ok)
			assert.Equal(t, raw, b1)
			assert.Equal(t, len(raw), cap(b1))
			b2, ok := u8Val.Uint8ArrayBytes()
			require.True(t, ok)
			assert.Same(t, &raw[0], &b1[0])
			assert.Same(t, &raw[0], &b2[0])

			bv, ok := u8Val.BytesView()
			require.True(t, ok)
			assert.Same(t, &raw[0], &bv[0])

			// Visible in JS as real Uint8Array, mutations reflected zero-copy in Go.
			require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("u8"), u8Val))
			res, err := evalScriptInRealm(t, r, `
				u8[0] = 99;
				u8[4] = 42;
				[u8 instanceof Uint8Array, u8.buffer instanceof ArrayBuffer, u8.byteLength, u8.length, u8.subarray(1, 4).join(",")].join("|");
			`)
			require.NoError(t, err)
			assert.Equal(t, "true|true|5|5|2,3,4", res.String())
			assert.Equal(t, byte(99), raw[0])
			assert.Equal(t, byte(42), raw[4])

			// Subview preserves offset/length without copying.
			subVal, err := evalScriptInRealm(t, r, `u8.subarray(1, 4)`)
			require.NoError(t, err)
			subBytes, ok := subVal.Uint8ArrayBytes()
			require.True(t, ok)
			assert.Equal(t, []byte{2, 3, 4}, subBytes)
			assert.Equal(t, 3, cap(subBytes))
			assert.Same(t, &raw[1], &subBytes[0])

			// nil and 0-length Uint8Array return non-nil empty []byte{} and true.
			e1, err := r.NewUint8Array(nil)
			require.NoError(t, err)
			e2, err := r.NewUint8Array([]byte{})
			require.NoError(t, err)
			for _, empty := range []*engine.Object{e1, e2} {
				assert.True(t, empty.IsUint8Array())
				eb, ok := empty.Uint8ArrayBytes()
				require.True(t, ok)
				assert.NotNil(t, eb)
				assert.Empty(t, eb)

				ev, ok := empty.BytesView()
				require.True(t, ok)
				assert.NotNil(t, ev)
				assert.Empty(t, ev)
			}

			// Other TypedArrays, DataView, ArrayBuffer, SharedArrayBuffer:
			// Uint8ArrayBytes MUST return false; BytesView MUST return true without copying.
			otherCases := []struct {
				expr    string
				wantLen int
			}{
				{`new Uint8ClampedArray([10, 20])`, 2},
				{`new Int8Array([10, 20])`, 2},
				{`new Uint16Array([0x0102, 0x0304])`, 4},
				{`new Int32Array([1, 2])`, 8},
				{`new Float64Array([1.5])`, 8},
				{`new BigInt64Array([1n])`, 8},
				{`new DataView(u8.buffer, 1, 3)`, 3},
				{`new DataView(u8.buffer, 2, 0)`, 0},
				{`u8.buffer`, 5},
				{`new ArrayBuffer(0)`, 0},
				{`new SharedArrayBuffer(4)`, 4},
				{`new SharedArrayBuffer(0)`, 0},
			}
			for _, tc := range otherCases {
				v, err := evalScriptInRealm(t, r, tc.expr)
				require.NoError(t, err, tc.expr)
				assert.False(t, v.IsUint8Array(), "IsUint8Array must be false for %s", tc.expr)
				b, ok := v.Uint8ArrayBytes()
				assert.False(t, ok, "Uint8ArrayBytes must be false for %s", tc.expr)
				assert.Nil(t, b)

				vb, ok := v.BytesView()
				require.True(t, ok, "BytesView must be true for %s", tc.expr)
				assert.NotNil(t, vb, "BytesView must return non-nil slice for %s", tc.expr)
				assert.Len(t, vb, tc.wantLen, tc.expr)
			}

			// Non-binary values return false.
			var nilObj *engine.Object
			assert.False(t, nilObj.IsUint8Array())
			_, ok = nilObj.Uint8ArrayBytes()
			assert.False(t, ok)
			_, ok = nilObj.BytesView()
			assert.False(t, ok)
			for _, v := range []engine.Value{
				engine.Undefined(),
				engine.Null(),
				engine.IntValue(1),
				engine.StringValue(engine.FromGoString("abc")),
				engine.ObjectValue(r.NewObject()),
				engine.ObjectValue(r.NewArray()),
			} {
				assert.False(t, v.IsUint8Array())
				_, ok := v.Uint8ArrayBytes()
				assert.False(t, ok)
				_, ok = v.BytesView()
				assert.False(t, ok)
			}

			// Detached ArrayBuffer and views return nil, false for bytes, while IsUint8Array stays true for detU8.
			detBuf, err := evalScriptInRealm(t, r, `var detAB = new ArrayBuffer(8); var detU8 = new Uint8Array(detAB); var detDV = new DataView(detAB); detAB`)
			require.NoError(t, err)
			require.NoError(t, r.DetachArrayBuffer(detBuf))
			for _, name := range []string{"detAB", "detU8", "detDV"} {
				v, err := r.Global.GetProp(r, r.KeyFromGoString(name))
				require.NoError(t, err)
				assert.Equal(t, name == "detU8", v.IsUint8Array(), "detached %s IsUint8Array", name)
				_, ok := v.Uint8ArrayBytes()
				assert.False(t, ok, "detached %s Uint8ArrayBytes", name)
				_, ok = v.BytesView()
				assert.False(t, ok, "detached %s BytesView", name)
			}

			// Resizable ArrayBuffer: in-bounds -> empty -> out-of-bounds.
			_, err = evalScriptInRealm(t, r, `
				var rab = new ArrayBuffer(8, {maxByteLength: 16});
				var fixedView = new Uint8Array(rab, 4, 4);
				var trackView = new Uint8Array(rab, 2);
				var trackDV = new DataView(rab, 2);
			`)
			require.NoError(t, err)
			fv, _ := r.Global.GetProp(r, r.KeyFromGoString("fixedView"))
			tv, _ := r.Global.GetProp(r, r.KeyFromGoString("trackView"))
			tdv, _ := r.Global.GetProp(r, r.KeyFromGoString("trackDV"))

			b, ok := fv.Uint8ArrayBytes()
			require.True(t, ok)
			assert.Len(t, b, 4)

			// Shrink to 2: fixedView is OOB, trackView & trackDV are valid 0-length.
			_, err = evalScriptInRealm(t, r, `rab.resize(2);`)
			require.NoError(t, err)
			assert.True(t, fv.IsUint8Array(), "OOB Uint8Array must still report IsUint8Array() == true")
			_, ok = fv.Uint8ArrayBytes()
			assert.False(t, ok)
			_, ok = fv.BytesView()
			assert.False(t, ok)

			b, ok = tv.Uint8ArrayBytes()
			require.True(t, ok)
			assert.NotNil(t, b)
			assert.Empty(t, b)
			b, ok = tdv.BytesView()
			require.True(t, ok)
			assert.NotNil(t, b)
			assert.Empty(t, b)

			// Shrink to 1: trackView and trackDV are now OOB too.
			_, err = evalScriptInRealm(t, r, `rab.resize(1);`)
			require.NoError(t, err)
			assert.True(t, tv.IsUint8Array())
			assert.False(t, tdv.IsUint8Array())
			_, ok = tv.Uint8ArrayBytes()
			assert.False(t, ok)
			_, ok = tv.BytesView()
			assert.False(t, ok)
			_, ok = tdv.BytesView()
			assert.False(t, ok)

			// MaxAllocBytes charging on NewUint8Array.
			r.SetAllocBudget(1024)
			overObj, err := r.NewUint8Array(make([]byte, 2048))
			assert.Nil(t, overObj)
			require.ErrorIs(t, err, engine.ErrAllocLimit)
			assert.Greater(t, r.AllocatedBytes(), int64(2048))
			assert.True(t, r.Interrupted())
			r.SetAllocBudget(0)
			r.ClearInterrupt()
		})
	}
}

func TestGlobalKeepShape(t *testing.T) {
	for _, shared := range []bool{true, false} {
		mode := "mutable"
		if shared {
			mode = "shared"
		}
		t.Run(mode, func(t *testing.T) {
			r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: shared})
			require.False(t, r.Global.IsDictionaryMode())

			// Install 100 globals (> maxShapeProps = 64) and verify global stays in shape mode.
			for i := range 100 {
				k := r.KeyFromGoString(fmt.Sprintf("g_%03d", i))
				require.NoError(t, r.Global.SetProp(r, k, engine.IntValue(i)))
			}
			assert.False(t, r.Global.IsDictionaryMode(), "Global must stay in shape mode with 100+ properties")

			// Install __tmp followed by target globals, warm up global ICs, then delete __tmp.
			_, err := evalScriptInRealm(t, r, `
				globalThis.__tmp = 12345;
				globalThis.__afterA = 100;
				globalThis.__afterB = 200;
				function readGlobals() {
					return __afterA + __afterB + g_050 + g_099;
				}
				readGlobals();
				readGlobals();
			`)
			require.NoError(t, err)
			require.False(t, r.Global.IsDictionaryMode())

			shapeBefore := r.Global.Shape()
			hasIC := func(want *engine.Shape) bool {
				for _, e := range r.ICSlots() {
					if e.Shape == want {
						return true
					}
				}
				return false
			}
			require.True(t, hasIC(shapeBefore), "expected global IC entry pointing at Global's shape before delete")

			// Delete interior property __tmp.
			delRes, err := evalScriptInRealm(t, r, `delete globalThis.__tmp`)
			require.NoError(t, err)
			assert.True(t, delRes.AsBool())
			assert.False(t, r.Global.IsDictionaryMode(), "delete globalThis.__tmp must keep Global in shape mode")

			shapeAfter := r.Global.Shape()
			assert.NotSame(t, shapeBefore, shapeAfter, "compacting shape on delete must produce a distinct shape")

			// Subsequent reads must miss old IC, return exact values, and refill IC on shapeAfter.
			v, err := evalScriptInRealm(t, r, `
				const r1 = readGlobals();
				const r2 = readGlobals();
				const absent = ("__tmp" in globalThis);
				[r1, r2, absent].join(",");
			`)
			require.NoError(t, err)
			assert.Equal(t, "449,449,false", v.String())
			assert.True(t, hasIC(shapeAfter), "global IC must refill and hit on compacted Global shape")

			// Delete several more interior properties and verify values and order remain intact.
			v, err = evalScriptInRealm(t, r, `
				delete globalThis.g_000;
				delete globalThis.g_050;
				globalThis.__tmp = 777;
				[globalThis.g_001, globalThis.g_049, globalThis.g_051, globalThis.__afterA, globalThis.__afterB, globalThis.__tmp].join(",");
			`)
			require.NoError(t, err)
			assert.Equal(t, "1,49,51,100,200,777", v.String())
			assert.False(t, r.Global.IsDictionaryMode())
		})
	}

	t.Run("ordinary object still switches to dict mode", func(t *testing.T) {
		r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: true})
		o := r.NewObject()
		o.DefineOwnDataFast(r, r.KeyFromGoString("a"), engine.IntValue(1), 0x7)
		o.DefineOwnDataFast(r, r.KeyFromGoString("b"), engine.IntValue(2), 0x7)
		assert.False(t, o.IsDictionaryMode())
		assert.True(t, o.Delete(r, r.KeyFromGoString("a")))
		assert.True(t, o.IsDictionaryMode(), "ordinary objects switch to dict mode on interior delete")
	})

	t.Run("KeepShape falls back cleanly past limits", func(t *testing.T) {
		r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: true})
		// > 256 properties: interior delete falls back to dict mode cleanly.
		o := r.NewObject()
		o.KeepShape()
		for i := range 270 {
			require.NoError(t, o.SetProp(r, r.KeyFromGoString(fmt.Sprintf("p%d", i)), engine.IntValue(i)))
		}
		assert.False(t, o.IsDictionaryMode())
		assert.True(t, o.Delete(r, r.KeyFromGoString("p10")))
		assert.True(t, o.IsDictionaryMode())
		v, err := o.GetProp(r, r.KeyFromGoString("p269"))
		require.NoError(t, err)
		assert.Equal(t, engine.IntValue(269), v)

		// > 512 properties: addNamed falls back to dict mode cleanly.
		o2 := r.NewObject()
		o2.KeepShape()
		for i := range 520 {
			require.NoError(t, o2.SetProp(r, r.KeyFromGoString(fmt.Sprintf("k%d", i)), engine.IntValue(i)))
		}
		assert.True(t, o2.IsDictionaryMode())
		v, err = o2.GetProp(r, r.KeyFromGoString("k519"))
		require.NoError(t, err)
		assert.Equal(t, engine.IntValue(519), v)
	})

	t.Run("KeepShape prototype invalidates inherited IC on interior delete", func(t *testing.T) {
		r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: true})
		proto := r.NewObject()
		proto.KeepShape()
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("kp"), engine.ObjectValue(proto)))
		v, err := evalScriptInRealm(t, r, `
			kp.a = 1; kp.b = 2; kp.c = 3;
			const child = Object.create(kp);
			function getB(o) { return o.b; }
			function getC(o) { return o.c; }
			const before = [getB(child), getB(child), getC(child), getC(child)];
			delete kp.a;
			const after = [getB(child), getB(child), getC(child), getC(child), ("a" in child)];
			before.concat(after).join(",");
		`)
		require.NoError(t, err)
		assert.Equal(t, "2,2,3,3,2,2,3,3,false", v.String())
		assert.False(t, proto.IsDictionaryMode())
	})
}

func TestObjectTemplate(t *testing.T) {
	tpl := engine.NewObjectTemplate("id", "role", "content", "score")
	assert.Equal(t, 4, tpl.Len())

	for _, shared := range []bool{true, false} {
		mode := "mutable"
		if shared {
			mode = "shared"
		}
		t.Run(mode, func(t *testing.T) {
			r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: shared})
			o1, err := r.NewObjectFrom(tpl,
				engine.StringValue(engine.FromGoString("m1")),
				engine.StringValue(engine.FromGoString("user")),
				engine.StringValue(engine.FromGoString("hello")),
				engine.IntValue(99),
			)
			require.NoError(t, err)
			o2, err := r.NewObjectFrom(tpl,
				engine.StringValue(engine.FromGoString("m2")),
				engine.StringValue(engine.FromGoString("assistant")),
			)
			require.NoError(t, err)
			assert.Same(t, o1.Shape(), o2.Shape(), "objects from same template share one shape")
			assert.False(t, o1.IsDictionaryMode())

			require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("o1"), engine.ObjectValue(o1)))
			require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("o2"), engine.ObjectValue(o2)))
			v, err := evalScriptInRealm(t, r, `
				const d = Object.getOwnPropertyDescriptor(o1, "role");
				[
					Object.keys(o1).join(","),
					o1.id, o1.role, o1.content, o1.score,
					o2.id, o2.role, String(o2.content), String(o2.score),
					"content" in o2, "score" in o2,
					d.writable, d.enumerable, d.configurable,
					Object.getPrototypeOf(o1) === Object.prototype
				].join("|");
			`)
			require.NoError(t, err)
			assert.Equal(t, "id,role,content,score|m1|user|hello|99|m2|assistant|undefined|undefined|true|true|true|true|true|true", v.String())

			// Extra values beyond len(keys) are ignored cleanly.
			o3, err := r.NewObjectFrom(tpl, engine.IntValue(1), engine.IntValue(2), engine.IntValue(3), engine.IntValue(4), engine.IntValue(5))
			require.NoError(t, err)
			assert.Same(t, o1.Shape(), o3.Shape())

			// Mutating a template object later (add/delete) works normally.
			require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("o3"), engine.ObjectValue(o3)))
			v, err = evalScriptInRealm(t, r, `o3.extra = 55; delete o3.score; [o3.id, o3.extra, "score" in o3].join(",")`)
			require.NoError(t, err)
			assert.Equal(t, "1,55,false", v.String())

			// Single-allocation check after warmup (up to 16 fields).
			for _, n := range []int{2, 4, 8, 12, 16} {
				keys := make([]string, n)
				vals := make([]engine.Value, n)
				for i := range n {
					keys[i] = fmt.Sprintf("f%d", i)
					vals[i] = engine.IntValue(i)
				}
				nt := engine.NewObjectTemplate(keys...)
				_, err := r.NewObjectFrom(nt, vals...) // warmup shape cache
				require.NoError(t, err)
				allocs := testing.AllocsPerRun(50, func() {
					_, _ = r.NewObjectFrom(nt, vals...)
				})
				assert.LessOrEqual(t, allocs, 1.0, "mode=%s n=%d expected 1 alloc per NewObjectFrom", mode, n)
			}

			// Budget charging.
			r.SetAllocBudget(256)
			var lastErr error
			for range 10 {
				if _, err := r.NewObjectFrom(tpl, engine.IntValue(1), engine.IntValue(2)); err != nil {
					lastErr = err
				}
			}
			require.ErrorIs(t, lastErr, engine.ErrAllocLimit)
			assert.True(t, r.Interrupted())
			r.SetAllocBudget(0)
			r.ClearInterrupt()
		})
	}

	t.Run("edge cases: empty, nil, unicode, duplicates, indices, wide", func(t *testing.T) {
		r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: true})

		// nil and empty.
		oNil, err := r.NewObjectFrom(nil, engine.IntValue(1))
		require.NoError(t, err)
		assert.Empty(t, oNil.OwnPropertyKeys())
		oEmpty, err := r.NewObjectFrom(engine.NewObjectTemplate(), engine.IntValue(1))
		require.NoError(t, err)
		assert.Empty(t, oEmpty.OwnPropertyKeys())

		// Non-ASCII UTF-8 keys.
		uniTpl := engine.NewObjectTemplate("名称", "emoji😀")
		oUni, err := r.NewObjectFrom(uniTpl, engine.IntValue(1), engine.IntValue(2))
		require.NoError(t, err)
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("oUni"), engine.ObjectValue(oUni)))
		v, err := evalScriptInRealm(t, r, `[oUni["名称"], oUni["emoji😀"], Object.keys(oUni).join(",")].join("|")`)
		require.NoError(t, err)
		assert.Equal(t, "1|2|名称,emoji😀", v.String())

		// Duplicate keys: later value wins, first insertion order preserved.
		dupTpl := engine.NewObjectTemplate("a", "b", "a")
		oDup, err := r.NewObjectFrom(dupTpl, engine.IntValue(1), engine.IntValue(2), engine.IntValue(3))
		require.NoError(t, err)
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("oDup"), engine.ObjectValue(oDup)))
		v, err = evalScriptInRealm(t, r, `[oDup.a, oDup.b, Object.keys(oDup).join(",")].join("|")`)
		require.NoError(t, err)
		assert.Equal(t, "3|2|a,b", v.String())

		// Array index key: stored in indexed elements, not shape.
		idxTpl := engine.NewObjectTemplate("b", "0", "a")
		oIdx, err := r.NewObjectFrom(idxTpl, engine.IntValue(10), engine.IntValue(20), engine.IntValue(30))
		require.NoError(t, err)
		require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("oIdx"), engine.ObjectValue(oIdx)))
		v, err = evalScriptInRealm(t, r, `[oIdx[0], oIdx.b, oIdx.a, Object.keys(oIdx).join(",")].join("|")`)
		require.NoError(t, err)
		assert.Equal(t, "20|10|30|0,b,a", v.String())

		// Wide (> 64 keys) template transitions cleanly to dictionary mode.
		wideKeys := make([]string, 70)
		wideVals := make([]engine.Value, 70)
		for i := range 70 {
			wideKeys[i] = fmt.Sprintf("w%02d", i)
			wideVals[i] = engine.IntValue(i)
		}
		wideTpl := engine.NewObjectTemplate(wideKeys...)
		oWide, err := r.NewObjectFrom(wideTpl, wideVals...)
		require.NoError(t, err)
		assert.True(t, oWide.IsDictionaryMode())
		val69, err := oWide.GetProp(r, r.KeyFromGoString("w69"))
		require.NoError(t, err)
		assert.Equal(t, engine.IntValue(69), val69)
	})

	t.Run("concurrent shared and mutable realms", func(t *testing.T) {
		sharedTpl := engine.NewObjectTemplate("alpha", "beta", "gamma", "delta")
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				shared := id%2 == 0
				r := engine.NewRealmWith(engine.RealmOptions{SharedIntrinsics: shared})
				for i := range 200 {
					o, err := r.NewObjectFrom(sharedTpl,
						engine.IntValue(id),
						engine.IntValue(i),
						engine.Bool(shared),
						engine.IntValue(id*1000+i),
					)
					if err != nil {
						t.Errorf("goroutine %d iter %d: NewObjectFrom failed: %v", id, i, err)
						return
					}
					v, ok := o.GetOwnDataValue(r.KeyFromGoString("delta"))
					if !ok || v != engine.IntValue(id*1000+i) {
						t.Errorf("goroutine %d iter %d: unexpected delta=%v ok=%v", id, i, v, ok)
						return
					}
				}
			}(g)
		}
		wg.Wait()
	})
}
