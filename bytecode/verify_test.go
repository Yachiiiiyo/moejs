package bytecode_test

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Yachiiiiyo/moejs/bytecode"
	"github.com/Yachiiiiyo/moejs/compiler"
	"github.com/Yachiiiiyo/moejs/syntax"
)

func compileModule(t *testing.T, src string) *bytecode.Function {
	t.Helper()
	m, err := syntax.ParseModule("test.js", src, syntax.Options{})
	require.NoError(t, err, "parse module:\n%s", src)
	fn, err := compiler.CompileModule(m)
	require.NoError(t, err, "compile module:\n%s", src)
	return fn
}

func compileScript(t *testing.T, src string) *bytecode.Function {
	t.Helper()
	s, err := syntax.ParseScript("test.js", src, syntax.Options{})
	require.NoError(t, err, "parse script:\n%s", src)
	fn, err := compiler.CompileScript(s)
	require.NoError(t, err, "compile script:\n%s", src)
	return fn
}

func assertVerifyErr(t *testing.T, fn *bytecode.Function, substr string) {
	t.Helper()
	err := bytecode.Verify(fn)
	require.Error(t, err)
	var ve *bytecode.VerifyError
	require.True(t, errors.As(err, &ve), "expected *VerifyError, got %T: %v", err, err)
	assert.Contains(t, ve.Error(), substr)
}

// TestVerifyAllOpcodesHandled constructs a minimal valid instruction for every
// defined opcode [0, OpCount) and confirms Verify accepts it (no opcode falls
// into the unhandled default branch).
func TestVerifyAllOpcodesHandled(t *testing.T) {
	for op := bytecode.Op(0); op < bytecode.Op(bytecode.OpCount); op++ {
		t.Run(op.String(), func(t *testing.T) {
			fn := &bytecode.Function{
				Name:    "op_" + op.String(),
				NumRegs: 8,
				ICCount: 2,
				Consts: []bytecode.Const{
					{Kind: bytecode.ConstString, Str: "k", IsASCII: true, Key: true},
					{Kind: bytecode.ConstRegExp, Str: "a+", Flags: "g"},
					{Kind: bytecode.ConstTemplate, Cooked: []string{"a"}, Raw: []string{"a"}},
					{Kind: bytecode.ConstNumber, Num: 1.5},
				},
				Children: []*bytecode.Function{
					{Name: "child", Code: []uint32{bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
				},
				Extra: &bytecode.Extra{
					Evals: []*bytecode.EvalScope{{Var: -1, This: -1, Fields: -1, Strict: true}},
				},
			}

			var words []uint32
			// Ensure PopEnv and CopyEnv have a preceding PushEnv so envDepth > 0.
			switch op {
			case bytecode.MapArguments:
				fn.HasArguments = true
			case bytecode.PopEnv, bytecode.CopyEnv:
				words = append(words, bytecode.EncodeABx(bytecode.PushEnv, 0, 1))
			case bytecode.GetEnv, bytecode.SetEnv, bytecode.GetEnvChk:
				// Provide an own env (depth 1) + pushed env (depth 0) with 3 slots each.
				fn.CaptureLayout = bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister, bytecode.NoRegister}
				words = append(words, bytecode.EncodeABx(bytecode.PushEnv, 0, 3))
			case bytecode.GetEnvW, bytecode.SetEnvW, bytecode.GetEnvChkW:
				// Provide an own env (depth 1) with 301 slots + pushed env (depth 0).
				layout := make(bytecode.CaptureLayout, 301)
				for i := range layout {
					layout[i] = bytecode.NoRegister
				}
				fn.CaptureLayout = layout
				words = append(words, bytecode.EncodeABx(bytecode.PushEnv, 0, 1))
			case bytecode.GetImport, bytecode.GetImportW:
				// GetImport* requires a KindModule root env with a non-namespace import slot.
				layout := make(bytecode.CaptureLayout, 301)
				for i := range layout {
					layout[i] = bytecode.NoRegister
				}
				fn.Kind = bytecode.KindModule
				fn.CaptureLayout = layout
				fn.Module = &bytecode.Module{
					BodyPC: 0,
					Links: &bytecode.Links{
						Requests: []bytecode.Request{{Specifier: "./dep.js"}},
						Imports: []bytecode.Import{
							{Request: 0, Name: "a", Slot: 0},
							{Request: 0, Name: "b", Slot: 300},
						},
					},
				}
			}

			switch op {
			case bytecode.LoadConst:
				words = append(words, bytecode.EncodeABx(op, 0, 3))
			case bytecode.NewRegExp:
				words = append(words, bytecode.EncodeABx(op, 0, 1))
			case bytecode.GetTemplate:
				words = append(words, bytecode.EncodeABC(op, 0, 0, 0), bytecode.ExtraArg(2, 0))
			case bytecode.NewPrivateName:
				words = append(words, bytecode.EncodeABx(op, 0, 0))
			case bytecode.ThrowError:
				words = append(words, bytecode.EncodeABx(op, bytecode.ThrowTypeError, 0))
			case bytecode.Closure:
				words = append(words, bytecode.EncodeABx(op, 0, 0))
			case bytecode.PushEnv:
				words = append(words, bytecode.EncodeABx(op, 0, 2))
			case bytecode.UndefRange:
				words = append(words, bytecode.EncodeABC(op, 0, 2, 0))
			case bytecode.Call, bytecode.New, bytecode.SuperCall:
				words = append(words, bytecode.EncodeABC(op, 0, 2, 0))
			case bytecode.CallEval:
				words = append(words, bytecode.EncodeABC(op, 0, 2, 0), 0)
			case bytecode.GetGlobal, bytecode.GetGlobalOrUndef, bytecode.SetGlobal,
				bytecode.SetGlobalSloppy, bytecode.ResolveGlobal,
				bytecode.GetProp, bytecode.SetProp, bytecode.DefineField, bytecode.SetPropSloppy,
				bytecode.SetGlobalRef:
				words = append(words, bytecode.EncodeABC(op, 0, 1, 0), bytecode.ExtraArg(0, 0))
			case bytecode.GetLen:
				words = append(words, bytecode.EncodeABC(op, 0, 1, 0), bytecode.ExtraArg(0, 1))
			case bytecode.InitGlobal, bytecode.WithGet, bytecode.WithSet:
				words = append(words, bytecode.EncodeABC(op, 0, 1, 0), bytecode.ExtraArg(0, 1))
			case bytecode.GetImport:
				words = append(words, bytecode.EncodeABC(op, 0, 0, 0), 0)
			case bytecode.GetImportW:
				words = append(words, bytecode.EncodeABC(op, 0, 0, 0), 300, 0)
			case bytecode.GetEnvChk, bytecode.CheckTDZ,
				bytecode.DelProp, bytecode.DelPropSloppy, bytecode.ThrowConstAssign,
				bytecode.SetGlobalVar, bytecode.DelGlobal:
				words = append(words, bytecode.EncodeABC(op, 0, 1, 0), 0)
			case bytecode.GetEnvChkW:
				words = append(words, bytecode.EncodeABC(op, 0, 1, 0), 300, 0)
			case bytecode.GetEnvW, bytecode.SetEnvW:
				words = append(words, bytecode.EncodeABC(op, 0, 1, 0), 300)
			case bytecode.GetElemRef:
				words = append(words, bytecode.EncodeABC(op, 0, 1, 2), 3)
			case bytecode.DefineAccessor:
				words = append(words, bytecode.EncodeABC(op, 0, 1, 2), bytecode.AccessorEnumerable|bytecode.AccessorSetter)
			case bytecode.SetPrivateMethod:
				words = append(words, bytecode.EncodeABC(op, 0, 1, 2), bytecode.PrivateGetter|bytecode.PrivateStatic)
			case bytecode.TypeofIs:
				words = append(words, bytecode.EncodeABC(op, 0, 1, bytecode.TypeString))
			case bytecode.CreateClass:
				words = append(words, bytecode.EncodeABC(op, 0, 2, 1))
			case bytecode.Yield, bytecode.AsyncDelegate:
				words = append(words, bytecode.EncodeABC(op, 0, 2, 1))
			case bytecode.Jmp, bytecode.JmpT, bytecode.JmpF, bytecode.JmpNullish,
				bytecode.JmpNotNullish, bytecode.JmpNotUndef,
				bytecode.IterNext, bytecode.IterClose, bytecode.ForInNext,
				bytecode.AsyncIterResult, bytecode.AsyncIterClose:
				// Jump to the trailing RetUndef (offset 0 = next instruction).
				words = append(words, bytecode.EncodeAsBx(op, 0, 0))
			case bytecode.JmpWith:
				// Extra word sits at pc+1, so trailing RetUndef is at pc+2 (offset +1).
				words = append(words, bytecode.EncodeAsBx(op, 0, 1), 0)
			default:
				words = append(words, bytecode.EncodeABC(op, 0, 1, 2))
			}

			words = append(words, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0))
			fn.Code = words
			require.NoError(t, bytecode.Verify(fn))
		})
	}
}

func TestVerifyCompiledCorpus(t *testing.T) {
	// Generate a module with >256 bindings (and captured closure bindings) to
	// exercise GetEnvW/SetEnvW/GetEnvChkW/GetImportW.
	var wideEnv strings.Builder
	for i := range 270 {
		wideEnv.WriteString("let x_")
		wideEnv.WriteString(strconv.Itoa(i))
		wideEnv.WriteString(" = 1;\n")
	}
	wideEnv.WriteString("import { imp } from \"./dep.js\";\n")
	wideEnv.WriteString("export function wide() { return ")
	for i := range 270 {
		if i > 0 {
			wideEnv.WriteString(" + ")
		}
		wideEnv.WriteString("x_")
		wideEnv.WriteString(strconv.Itoa(i))
	}
	wideEnv.WriteString(" + imp; }\n")

	modules := []struct {
		name string
		src  string
	}{
		{"empty_module", ``},
		{"expressions_and_typeof", `
			export function exprs(a, b = 10, ...rest) {
				const x = (a + 1) - 2 * 3 / 4 % 5 ** 2;
				const y = (a & b) | (a ^ b) | (a << 1) | (a >> 1) | (a >>> 1);
				const z = ~a + (-b) + (+a) + (!a);
				const t = [
					typeof x === "number",
					typeof y !== "string",
					typeof undefGlobal === "undefined",
					typeof z === "boolean",
					typeof a === "object",
					typeof a === "symbol",
					typeof a === "bigint",
					typeof exprs === "function",
					typeof a,
				];
				return { x, y, z, t, rest, len: rest.length, big: 12345678901234567890n };
			}
		`},
		{"objects_arrays_destructuring", `
			export function literals(src, key, extra) {
				const o = {
					a: 1,
					"2": 2,
					__proto__: null,
					[key]: 3,
					[key + "m"]() { return this.a; },
					get g() { return 1; },
					set g(v) {},
					get [key + "g"]() { return 2; },
					...extra,
				};
				const arr = [1, , 3, ...src];
				const { a, [key]: kv, ...restObj } = o;
				const {} = o;
				const [first, , third = 9, ...restArr] = arr;
				const obj = { [key]: 0 };
				obj[{ toString() { return "k"; } }] += 1;
				return [a, kv, restObj, first, third, restArr, delete o.a, delete o[key]];
			}
		`},
		{"loops_switch_try_finally", `
			export function control(items, obj) {
				let sum = 0;
				const fns = [];
				outer: for (let i = 0; i < 5; i++) {
					fns.push(() => i);
					if (i === 1) continue outer;
					if (i === 4) break outer;
				}
				for (const k in obj) {
					sum += k.length;
				}
				for (let item of items) {
					fns.push(() => item);
					try {
						if (item === 0) continue;
						if (item < 0) break;
						if (item === 99) return sum;
					} catch (e) {
						sum += 1;
					} finally {
						sum += 2;
					}
				}
				switch (sum) {
					case 0: {
						let s = 1;
						fns.push(() => s);
						break;
					}
					default:
						sum++;
				}
				// Dead code inside PushEnv blocks and folded-false try blocks.
				if (false) {
					let dead = 1;
					const g = () => dead;
					try { throw g(); } catch (e) {}
				}
				{
					let scoped = 42;
					const c = () => scoped;
					if (sum > 0) return c();
				}
				return fns.length;
			}
		`},
		{"classes_private_super", `
			class Base {
				#priv = 1;
				static #sPriv = 2;
				static #sMethod() { return Base.#sPriv; }
				#method() { return this.#priv; }
				get #acc() { return this.#priv; }
				set #acc(v) { this.#priv = v; }
				constructor(x) { this.x = x; this.nt = new.target; }
				greet() { return this.#method() + this.#acc + Base.#sMethod(); }
				hasPriv(o) { return #priv in o; }
			}
			export class Sub extends Base {
				["comp"] = 10;
				static { this.ready = true; }
				constructor(x = 1) {
					let captured = x;
					const fn = () => captured;
					if (x === 0) {
						super(0);
						return { fn };
					}
					super(x);
					this.fn = fn;
				}
				greet() {
					super.foo = 1;
					super.foo += 2;
					++super.foo;
					return super.greet();
				}
				badDelete() { delete super.foo; }
			}
			export class DefaultDerived extends Base {}
		`},
		{"generators_and_yield_star", `
			export function* gen(xs) {
				const a = yield 1;
				const b = yield* xs;
				for (const x of xs) {
					const [u, v] = [x, a];
					if (u === 0) return v;
					yield u + b;
				}
			}
		`},
		{"async_and_async_generators", `
			export async function af(a = 1) {
				let cap = a;
				const fn = () => cap;
				if (a === 0) return fn();
				return await Promise.resolve(fn());
			}
			export const asyncArrow = async (x) => await x;
			export async function* agen(xs) {
				const a = yield 1;
				const b = yield* xs;
				for await (const x of xs) {
					if (x === 0) return a + b;
					yield x;
				}
			}
		`},
		{"top_level_await", `
			export const v = await Promise.resolve(42);
		`},
		{"templates_regexp_optchain", `
			function tag(strings, ...vals) { return strings.raw.join("") + vals.join(""); }
			export function f(a, b) {
				const r = /foo\d+/gi;
				const t1 = tag` + "`a\\u{1f600}${a}b${b}`" + `;
				const t2 = ` + "`head ${a} tail`" + `;
				const o = a?.b?.(1)?.[b];
				const d = delete a?.c;
				return { r, t1, t2, o, d };
			}
		`},
		{"imports_exports_meta_dynamic", `
			import def, { a, b as bb } from "./dep1.js";
			import * as ns from "./dep2.js";
			export { a as reA } from "./dep1.js";
			export * as reNS from "./dep2.js";
			export * from "./dep3.js";
			export default function main(spec) {
				return [def, a, bb, ns, import.meta.url, import(spec)];
			}
		`},
		{"direct_eval_in_module", `
			export function run(code, args) {
				let x = 1;
				return [eval(code), eval(...args), x];
			}
		`},
		{"strict_resolve_global", `
			export function setUndeclared(f) {
				undeclaredGlobal = f();
			}
		`},
		{"wide_env", wideEnv.String()},
	}

	for _, tc := range modules {
		t.Run("module/"+tc.name, func(t *testing.T) {
			fn := compileModule(t, tc.src)
			require.NoError(t, bytecode.Verify(fn))
		})
	}

	scripts := []struct {
		name string
		src  string
	}{
		{"sloppy_globals_with_eval_arguments", `
			let lexA = 1;
			const lexB = 2;
			var varC = 3;
			function sloppyFn(a, b) {
				this.x = a;
				arguments[0] = b;
				undeclared = 10;
				a.p = 1;
				a[0] = 2;
				delete a.p;
				delete a[0];
				delete varC;
				with (a) {
					lexA = foo + 1;
					bar();
					delete baz;
				}
				{
					function annexBFn() { return 1; }
				}
				eval("var ev = 1;");
				return lexA + lexB + varC;
			}
			{
				function topAnnexB() { return 2; }
			}
			if (false) {
				sloppyFn() = 1;
			}
			sloppyFn(1, 2);
		`},
		{"sloppy_super_set", `
			var obj = {
				m() {
					super.x = 1;
					super.x += 2;
				}
			};
			obj.m();
		`},
		{"strict_script", `
			"use strict";
			let x = 1;
			undeclared = sideEffect();
			x;
		`},
	}

	for _, tc := range scripts {
		t.Run("script/"+tc.name, func(t *testing.T) {
			fn := compileScript(t, tc.src)
			require.NoError(t, bytecode.Verify(fn))
		})
	}

	t.Run("hook_eval_and_dynamic_func", func(t *testing.T) {
		var h compiler.Hook
		efn, err := h.CompileEval("eval", "var a = 1; let b = 2; a + b;", nil, nil)
		require.NoError(t, err)
		require.NoError(t, bytecode.Verify(efn))

		ffn, err := h.CompileFunction("fn", "a, b", "return a + b;", false, false, nil)
		require.NoError(t, err)
		require.NoError(t, bytecode.Verify(ffn))

		agfn, err := h.CompileFunction("agen", "a", "yield await a;", true, true, nil)
		require.NoError(t, err)
		require.NoError(t, bytecode.Verify(agfn))
	})
}

func TestVerifyMalformed(t *testing.T) {
	validRet := []uint32{bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}

	t.Run("nil_root", func(t *testing.T) {
		assertVerifyErr(t, nil, "nil function")
	})

	t.Run("nil_child", func(t *testing.T) {
		fn := &bytecode.Function{Name: "p", Code: validRet, Children: []*bytecode.Function{nil}}
		assertVerifyErr(t, fn, "nil child")
	})

	t.Run("self_cycle_in_children", func(t *testing.T) {
		fn := &bytecode.Function{Name: "self", Code: validRet}
		fn.Children = []*bytecode.Function{fn}
		assertVerifyErr(t, fn, "cycle in Children")
	})

	t.Run("indirect_cycle_in_children", func(t *testing.T) {
		a := &bytecode.Function{Name: "a", Code: validRet}
		b := &bytecode.Function{Name: "b", Code: validRet}
		c := &bytecode.Function{Name: "c", Code: validRet}
		a.Children = []*bytecode.Function{b}
		b.Children = []*bytecode.Function{c}
		c.Children = []*bytecode.Function{a}
		assertVerifyErr(t, a, "cycle in Children")
	})

	t.Run("error_in_nested_child", func(t *testing.T) {
		badChild := &bytecode.Function{Name: "innerBad", Code: nil}
		root := &bytecode.Function{Name: "outer", Code: validRet, Children: []*bytecode.Function{badChild}}
		err := bytecode.Verify(root)
		require.Error(t, err)
		var ve *bytecode.VerifyError
		require.True(t, errors.As(err, &ve))
		assert.Equal(t, "innerBad", ve.Func)
		assert.Equal(t, -1, ve.PC)
	})

	t.Run("empty_code", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{Name: "empty"}, "empty bytecode")
	})

	t.Run("params_exceed_numregs", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{NumParams: 2, NumRegs: 1, Code: validRet}, "entry parameter registers")
		assertVerifyErr(t, &bytecode.Function{NumParams: 1, HasRest: true, NumRegs: 1, Code: validRet}, "entry parameter registers")
		assertVerifyErr(t, &bytecode.Function{NumParams: 1, HasRest: true, HasArguments: true, NumRegs: 2, Code: validRet}, "entry parameter registers")
		// Exact fit succeeds.
		require.NoError(t, bytecode.Verify(&bytecode.Function{NumParams: 1, HasRest: true, HasArguments: true, NumRegs: 3, Code: validRet}))
	})

	t.Run("capture_layout_oob", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{
			NumRegs:       2,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, 2},
			Code:          validRet,
		}, "CaptureLayout[1]")
	})

	t.Run("invalid_opcode", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{
			Code: []uint32{bytecode.EncodeABC(bytecode.Op(bytecode.OpCount), 0, 0, 0)},
		}, "invalid opcode")
		assertVerifyErr(t, &bytecode.Function{
			Code: []uint32{bytecode.EncodeABC(bytecode.Op(255), 0, 0, 0)},
		}, "invalid opcode")
	})

	t.Run("truncated_extra_words", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2,
			Code:    []uint32{bytecode.EncodeABC(bytecode.GetProp, 0, 1, 0)},
		}, "truncated instruction")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2,
			Code:    []uint32{bytecode.EncodeABC(bytecode.GetEnvChkW, 0, 0, 0), 10},
		}, "truncated instruction")
	})

	t.Run("out_of_range_registers", func(t *testing.T) {
		cases := []struct {
			name    string
			numRegs uint16
			code    []uint32
		}{
			{"A_LoadUndef", 1, []uint32{bytecode.EncodeABC(bytecode.LoadUndef, 1, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"B_Move", 2, []uint32{bytecode.EncodeABC(bytecode.Move, 0, 2, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"C_Add", 2, []uint32{bytecode.EncodeABC(bytecode.Add, 0, 1, 2), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"UndefRange_span", 3, []uint32{bytecode.EncodeABC(bytecode.UndefRange, 1, 3, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"Call_argc0_needs_2", 2, []uint32{bytecode.EncodeABC(bytecode.Call, 1, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"Call_argc2_needs_4", 4, []uint32{bytecode.EncodeABC(bytecode.Call, 1, 2, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"CallSpread_needs_3", 2, []uint32{bytecode.EncodeABC(bytecode.CallSpread, 0, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"New_argc1_needs_3", 2, []uint32{bytecode.EncodeABC(bytecode.New, 0, 1, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"NewSpread_needs_3", 2, []uint32{bytecode.EncodeABC(bytecode.NewSpread, 0, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"SuperCall_needs_2_plus_b", 3, []uint32{bytecode.EncodeABC(bytecode.SuperCall, 1, 1, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"SuperCallSpread_needs_3", 3, []uint32{bytecode.EncodeABC(bytecode.SuperCallSpread, 1, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"IterInit_needs_A2", 2, []uint32{bytecode.EncodeABC(bytecode.IterInit, 1, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"IterNext_needs_A3", 2, []uint32{bytecode.EncodeAsBx(bytecode.IterNext, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"IterClose_needs_A2", 1, []uint32{bytecode.EncodeAsBx(bytecode.IterClose, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"ForInInit_needs_A3", 2, []uint32{bytecode.EncodeABC(bytecode.ForInInit, 0, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"ForInNext_needs_A4", 3, []uint32{bytecode.EncodeAsBx(bytecode.ForInNext, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"GetElemRef_X_oob", 3, []uint32{bytecode.EncodeABC(bytecode.GetElemRef, 0, 1, 2), 3, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"CreateClass_A2", 1, []uint32{bytecode.EncodeABC(bytecode.CreateClass, 0, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"GetSuper_B2", 2, []uint32{bytecode.EncodeABC(bytecode.GetSuper, 0, 1, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"SetSuper_A2", 2, []uint32{bytecode.EncodeABC(bytecode.SetSuper, 1, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"SetSuperSloppy_A2", 2, []uint32{bytecode.EncodeABC(bytecode.SetSuperSloppy, 1, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"Yield_A2", 2, []uint32{bytecode.EncodeABC(bytecode.Yield, 1, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"Await_A2", 2, []uint32{bytecode.EncodeABC(bytecode.Await, 1, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"AsyncYield_A2", 2, []uint32{bytecode.EncodeABC(bytecode.AsyncYield, 1, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"Delegate_B2", 2, []uint32{bytecode.EncodeABC(bytecode.Delegate, 0, 1, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"AsyncDelegate_B3", 3, []uint32{bytecode.EncodeABC(bytecode.AsyncDelegate, 0, 1, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"AsyncIterNext_A3", 2, []uint32{bytecode.EncodeABC(bytecode.AsyncIterNext, 0, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"AsyncIterResult_A3", 2, []uint32{bytecode.EncodeAsBx(bytecode.AsyncIterResult, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"AsyncIterClose_A3", 2, []uint32{bytecode.EncodeAsBx(bytecode.AsyncIterClose, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{"AsyncIterClosed_A3", 2, []uint32{bytecode.EncodeABC(bytecode.AsyncIterClosed, 0, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				assertVerifyErr(t, &bytecode.Function{NumRegs: tc.numRegs, Code: tc.code}, "out of range")
			})
		}
	})

	t.Run("constants_and_kinds", func(t *testing.T) {
		numOnly := []bytecode.Const{{Kind: bytecode.ConstNumber, Num: 1}}
		strOnly := []bytecode.Const{{Kind: bytecode.ConstString, Str: "s", IsASCII: true, Key: true}}
		rxOnly := []bytecode.Const{{Kind: bytecode.ConstRegExp, Str: "a", Flags: ""}}

		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1, Consts: nil,
			Code: []uint32{bytecode.EncodeABx(bytecode.LoadConst, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "constant index")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1, Consts: rxOnly,
			Code: []uint32{bytecode.EncodeABx(bytecode.LoadConst, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "non-loadable kind")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1, ICCount: 1, Consts: numOnly,
			Code: []uint32{bytecode.EncodeABC(bytecode.GetGlobal, 0, 0, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "expected")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1, Consts: strOnly,
			Code: []uint32{bytecode.EncodeABx(bytecode.NewRegExp, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "expected")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1, ICCount: 1, Consts: strOnly,
			Code: []uint32{bytecode.EncodeABC(bytecode.GetTemplate, 0, 0, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "expected")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1, Consts: numOnly,
			Code: []uint32{bytecode.EncodeABx(bytecode.NewPrivateName, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "expected")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 0, Consts: numOnly,
			Code: []uint32{bytecode.EncodeABx(bytecode.ThrowError, bytecode.ThrowTypeError, 0)},
		}, "expected")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 0, Consts: strOnly,
			Code: []uint32{bytecode.EncodeABx(bytecode.ThrowError, 99, 0)},
		}, "invalid ThrowError kind")
	})

	t.Run("closure_child_oob", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1,
			Code:    []uint32{bytecode.EncodeABx(bytecode.Closure, 0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "child index")
	})

	t.Run("ic_slot_oob_all_ic_ops", func(t *testing.T) {
		consts := []bytecode.Const{
			{Kind: bytecode.ConstString, Str: "k", IsASCII: true, Key: true},
			{Kind: bytecode.ConstTemplate, Cooked: []string{"a"}, Raw: []string{"a"}},
		}
		icOps := []struct {
			op       bytecode.Op
			constIdx uint16
		}{
			{bytecode.GetGlobal, 0},
			{bytecode.GetGlobalOrUndef, 0},
			{bytecode.SetGlobal, 0},
			{bytecode.GetProp, 0},
			{bytecode.GetLen, 0},
			{bytecode.SetProp, 0},
			{bytecode.DefineField, 0},
			{bytecode.GetTemplate, 1},
			{bytecode.SetGlobalSloppy, 0},
			{bytecode.ResolveGlobal, 0},
			{bytecode.SetGlobalRef, 0},
			{bytecode.SetPropSloppy, 0},
		}
		for _, tc := range icOps {
			t.Run(tc.op.String(), func(t *testing.T) {
				assertVerifyErr(t, &bytecode.Function{
					NumRegs: 2,
					ICCount: 1,
					Consts:  consts,
					Code: []uint32{
						bytecode.EncodeABC(tc.op, 0, 1, 0),
						bytecode.ExtraArg(tc.constIdx, 1), // IC slot 1 >= ICCount 1
						bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
					},
				}, "IC slot")
			})
		}
	})

	t.Run("calleval_invalid", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 4,
			Code:    []uint32{bytecode.EncodeABC(bytecode.CallEval, 0, 1, 0), 0, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "eval scope index")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 4,
			Extra:   &bytecode.Extra{Evals: []*bytecode.EvalScope{nil}},
			Code:    []uint32{bytecode.EncodeABC(bytecode.CallEval, 0, 1, 0), 0, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "eval scope index")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2,
			Extra:   &bytecode.Extra{Evals: []*bytecode.EvalScope{{}}},
			Code:    []uint32{bytecode.EncodeABC(bytecode.CallEval, 0, 0, 1), 0, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "spread CallEval frame")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 4,
			Extra:   &bytecode.Extra{Evals: []*bytecode.EvalScope{{}}},
			Code:    []uint32{bytecode.EncodeABC(bytecode.CallEval, 0, 0, 2), 0, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "invalid CallEval spread flag")
	})

	t.Run("invalid_flags_and_typeofis", func(t *testing.T) {
		strOnly := []bytecode.Const{{Kind: bytecode.ConstString, Str: "k", IsASCII: true, Key: true}}
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2,
			Code:    []uint32{bytecode.EncodeABC(bytecode.TypeofIs, 0, 1, 99), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "TypeofIs type index")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3,
			Code:    []uint32{bytecode.EncodeABC(bytecode.DefineAccessor, 0, 1, 2), 0xFF, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "invalid DefineAccessor flags")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3,
			Code:    []uint32{bytecode.EncodeABC(bytecode.SetPrivateMethod, 0, 1, 2), 0x80, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "invalid SetPrivateMethod flags")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, Consts: strOnly,
			Code: []uint32{bytecode.EncodeABC(bytecode.InitGlobal, 0, 0, 0), bytecode.ExtraArg(0, 2), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "invalid InitGlobal")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, Consts: strOnly,
			Code: []uint32{bytecode.EncodeABC(bytecode.WithGet, 0, 1, 0), bytecode.ExtraArg(0, 2), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "invalid WithGet")
	})

	t.Run("jump_targets", func(t *testing.T) {
		strOnly := []bytecode.Const{{Kind: bytecode.ConstString, Str: "k", IsASCII: true, Key: true}}
		// Out of bounds negative.
		assertVerifyErr(t, &bytecode.Function{
			Code: []uint32{bytecode.EncodeAsBx(bytecode.Jmp, 0, -2)},
		}, "jump target -1 out of range")
		// Out of bounds past end.
		assertVerifyErr(t, &bytecode.Function{
			Code: []uint32{bytecode.EncodeAsBx(bytecode.Jmp, 0, 1), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)},
		}, "jump target 2 out of range")
		// Landing on ExtraArg word of GetProp.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, ICCount: 1, Consts: strOnly,
			Code: []uint32{
				bytecode.EncodeAsBx(bytecode.Jmp, 0, 1),
				bytecode.EncodeABC(bytecode.GetProp, 0, 1, 0),
				bytecode.ExtraArg(0, 0), // pc=2 is extra word!
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "lands inside an instruction's extra word")
		// JmpWith with sBx=0 lands on its own ExtraArg word at pc=1.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1, Consts: strOnly,
			Code: []uint32{
				bytecode.EncodeAsBx(bytecode.JmpWith, 0, 0),
				0,
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "lands inside an instruction's extra word")
	})

	t.Run("fall_off_end_of_code", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1,
			Code:    []uint32{bytecode.EncodeABC(bytecode.LoadUndef, 0, 0, 0)},
		}, "falls off end of bytecode")
	})

	t.Run("popenv_underflow", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{
			Code: []uint32{
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "PopEnv underflows")
		assertVerifyErr(t, &bytecode.Function{
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0),
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "PopEnv underflows")
		// Loop that decrements envDepth on every iteration.
		assertVerifyErr(t, &bytecode.Function{
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0),
				bytecode.EncodeAsBx(bytecode.Jmp, 0, -2),
			},
		}, "PopEnv underflows")
	})

	t.Run("handlers", func(t *testing.T) {
		strOnly := []bytecode.Const{{Kind: bytecode.ConstString, Str: "k", IsASCII: true, Key: true}}
		baseCode := []uint32{
			bytecode.EncodeABC(bytecode.GetProp, 0, 1, 0),  // pc=0
			bytecode.ExtraArg(0, 0),                        // pc=1 (extra)
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0), // pc=2
		}
		makeFn := func(h bytecode.Handler) *bytecode.Function {
			return &bytecode.Function{NumRegs: 2, ICCount: 1, Consts: strOnly, Code: baseCode, Handlers: []bytecode.Handler{h}}
		}
		assertVerifyErr(t, makeFn(bytecode.Handler{Start: 2, End: 2, Handler: 2, Kind: bytecode.HandlerCatch, Reg: 0}), "invalid range")
		assertVerifyErr(t, makeFn(bytecode.Handler{Start: 0, End: 4, Handler: 2, Kind: bytecode.HandlerCatch, Reg: 0}), "End 4 exceeds")
		assertVerifyErr(t, makeFn(bytecode.Handler{Start: 1, End: 2, Handler: 2, Kind: bytecode.HandlerCatch, Reg: 0}), "Start 1 is not an instruction boundary")
		assertVerifyErr(t, makeFn(bytecode.Handler{Start: 0, End: 1, Handler: 2, Kind: bytecode.HandlerCatch, Reg: 0}), "End 1 is not an instruction boundary")
		assertVerifyErr(t, makeFn(bytecode.Handler{Start: 0, End: 2, Handler: 1, Kind: bytecode.HandlerCatch, Reg: 0}), "target 1 is not a valid instruction boundary")
		assertVerifyErr(t, makeFn(bytecode.Handler{Start: 0, End: 2, Handler: 2, Kind: bytecode.HandlerCatch, Reg: 2}), "catch register 2 out of range")
		assertVerifyErr(t, makeFn(bytecode.Handler{Start: 0, End: 2, Handler: 2, Kind: bytecode.HandlerFinally, Reg: 1}), "finally register range [1, 2] out of range")
		assertVerifyErr(t, makeFn(bytecode.Handler{Start: 0, End: 2, Handler: 2, Kind: bytecode.HandlerKind(9), Reg: 0}), "invalid kind")
		assertVerifyErr(t, makeFn(bytecode.Handler{Start: 0, End: 2, Handler: 2, Kind: bytecode.HandlerCatch, Reg: 0, StackDepth: 1}), "StackDepth 1 exceeds PushEnv count 0")
		// Valid catch & valid finally pass.
		require.NoError(t, bytecode.Verify(makeFn(bytecode.Handler{Start: 0, End: 2, Handler: 2, Kind: bytecode.HandlerCatch, Reg: 1})))
		require.NoError(t, bytecode.Verify(makeFn(bytecode.Handler{Start: 0, End: 2, Handler: 2, Kind: bytecode.HandlerFinally, Reg: 0})))
	})

	t.Run("line_table", func(t *testing.T) {
		code := []uint32{
			bytecode.EncodeABC(bytecode.LoadUndef, 0, 0, 0),
			bytecode.EncodeABC(bytecode.Ret, 0, 0, 0),
		}
		assertVerifyErr(t, &bytecode.Function{
			NumRegs:   1,
			Code:      code,
			LineTable: []bytecode.LineEntry{{PC: 2, Line: 1, Col: 1}},
		}, "LineTable[0] PC 2 out of range")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs:   1,
			Code:      code,
			LineTable: []bytecode.LineEntry{{PC: 1, Line: 1, Col: 1}, {PC: 0, Line: 2, Col: 1}},
		}, "precedes previous PC")
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			NumRegs:   1,
			Code:      code,
			LineTable: []bytecode.LineEntry{{PC: 0, Line: 1, Col: 1}, {PC: 0, Line: 1, Col: 2}, {PC: 1, Line: 2, Col: 1}},
		}))
	})

	t.Run("module_metadata", func(t *testing.T) {
		strOnly := []bytecode.Const{{Kind: bytecode.ConstString, Str: "k", IsASCII: true, Key: true}}
		code := []uint32{
			bytecode.EncodeABC(bytecode.GetProp, 0, 1, 0),  // pc=0
			bytecode.ExtraArg(0, 0),                        // pc=1 (extra)
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0), // pc=2
		}
		makeMod := func(m *bytecode.Module) *bytecode.Function {
			return &bytecode.Function{
				Kind:          bytecode.KindModule,
				NumRegs:       2,
				ICCount:       1,
				Consts:        strOnly,
				Code:          code,
				CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister},
				Module:        m,
			}
		}
		assertVerifyErr(t, makeMod(&bytecode.Module{BodyPC: -1}), "BodyPC -1 out of range")
		assertVerifyErr(t, makeMod(&bytecode.Module{BodyPC: 3}), "BodyPC 3 out of range")
		assertVerifyErr(t, makeMod(&bytecode.Module{BodyPC: 4}), "BodyPC 4 out of range")
		assertVerifyErr(t, makeMod(&bytecode.Module{BodyPC: 1}), "BodyPC 1 is not an instruction boundary")
		assertVerifyErr(t, makeMod(&bytecode.Module{BodyPC: 2}), "unexpected instruction GetProp in module prologue")
		assertVerifyErr(t, makeMod(&bytecode.Module{BodyPC: 0, Exports: []bytecode.Export{{Name: "a", Slot: 2}}}), "Exports[0]")
		assertVerifyErr(t, makeMod(&bytecode.Module{BodyPC: 0, Exports: []bytecode.Export{{Name: "a", Slot: -1}}}), "Exports[0]")
		assertVerifyErr(t, makeMod(&bytecode.Module{BodyPC: 0, Exports: []bytecode.Export{{Name: "b", Slot: 0}, {Name: "a", Slot: 1}}}), "not strictly sorted")
		assertVerifyErr(t, makeMod(&bytecode.Module{BodyPC: 0, Exports: []bytecode.Export{{Name: "a", Slot: 0}, {Name: "a", Slot: 1}}}), "not strictly sorted")
		assertVerifyErr(t, makeMod(&bytecode.Module{
			BodyPC: 0,
			Links:  &bytecode.Links{Requests: []bytecode.Request{{Specifier: "./a"}}, Imports: []bytecode.Import{{Request: 1, Slot: 0}}},
		}), "Imports[0] request")
		assertVerifyErr(t, makeMod(&bytecode.Module{
			BodyPC: 0,
			Links:  &bytecode.Links{Requests: []bytecode.Request{{Specifier: "./a"}}, Imports: []bytecode.Import{{Request: 0, Slot: 2}}},
		}), "Imports[0] slot")
		assertVerifyErr(t, makeMod(&bytecode.Module{
			BodyPC: 0,
			Links:  &bytecode.Links{Requests: []bytecode.Request{{Specifier: "./a"}}, Reexports: []bytecode.Reexport{{Name: "x", Request: 2}}},
		}), "Reexports[0] request")
		assertVerifyErr(t, makeMod(&bytecode.Module{
			BodyPC: 0,
			Links:  &bytecode.Links{Requests: []bytecode.Request{{Specifier: "./a"}}, Stars: []bytecode.Star{{Request: -1}}},
		}), "Stars[0] request")
		// Valid BodyPC < len(code) and valid distinct slots pass.
		require.NoError(t, bytecode.Verify(makeMod(&bytecode.Module{
			BodyPC:  0,
			Exports: []bytecode.Export{{Name: "a", Slot: 0}},
			Links: &bytecode.Links{
				Requests:  []bytecode.Request{{Specifier: "./a"}},
				Imports:   []bytecode.Import{{Request: 0, Name: "imp", Slot: 1}},
				Reexports: []bytecode.Reexport{{Name: "b", Request: 0}},
				Stars:     []bytecode.Star{{Request: 0}},
			},
		})))
	})

	t.Run("verify_error_formatting", func(t *testing.T) {
		e1 := &bytecode.VerifyError{Func: "foo", PC: 3, Op: bytecode.Add, Message: "bad"}
		assert.Equal(t, "bytecode: verify foo pc=3 (Add): bad", e1.Error())
		e2 := &bytecode.VerifyError{Func: "", PC: -1, Message: "bad"}
		assert.Equal(t, "bytecode: verify <anonymous>: bad", e2.Error())
	})
}

func TestVerifyAuditRegressions(t *testing.T) {
	validRet := []uint32{bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}
	keyConst := func(s string) bytecode.Const {
		return bytecode.Const{Kind: bytecode.ConstString, Str: s, IsASCII: true, Key: true}
	}

	// [P0-4] 1-to-1 IC slot ownership (only ResolveGlobal + SetGlobalRef with same const allowed).
	t.Run("ic_slot_ownership", func(t *testing.T) {
		consts := []bytecode.Const{
			keyConst("map"),
			keyConst("x"),
			keyConst("undefined"),
			{Kind: bytecode.ConstTemplate, Cooked: []string{"a"}, Raw: []string{"a"}},
		}
		// GetProp + SetProp sharing IC 0
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, ICCount: 1, Consts: consts,
			Code: []uint32{
				bytecode.EncodeABx(bytecode.NewArray, 0, 0),
				bytecode.EncodeABC(bytecode.GetProp, 1, 0, 0), bytecode.ExtraArg(0, 0),
				bytecode.EncodeABC(bytecode.SetProp, 0, 1, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "IC slot 0 already owned")
		// GetProp + GetTemplate sharing IC 0
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, ICCount: 1, Consts: consts,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetProp, 1, 0, 0), bytecode.ExtraArg(0, 0),
				bytecode.EncodeABC(bytecode.GetTemplate, 1, 0, 0), bytecode.ExtraArg(3, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "IC slot 0 already owned")
		// GetGlobal + SetGlobal sharing IC 0
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, ICCount: 1, Consts: consts,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetGlobal, 0, 0, 0), bytecode.ExtraArg(2, 0),
				bytecode.EncodeABC(bytecode.SetGlobal, 1, 0, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "IC slot 0 already owned")
		// DefineField + GetProp sharing IC 0
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, ICCount: 1, Consts: consts,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.DefineField, 0, 1, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.GetProp, 1, 0, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "IC slot 0 already owned")
		// GetLen + SetPropSloppy sharing IC 0
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, ICCount: 1, Consts: consts,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetLen, 1, 0, 0), bytecode.ExtraArg(0, 0),
				bytecode.EncodeABC(bytecode.SetPropSloppy, 0, 1, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "IC slot 0 already owned")
		// Duplicate GetProp on same IC 0
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, ICCount: 1, Consts: consts,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetProp, 1, 0, 0), bytecode.ExtraArg(0, 0),
				bytecode.EncodeABC(bytecode.GetProp, 1, 0, 0), bytecode.ExtraArg(0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "IC slot 0 already owned")
		// Valid ResolveGlobal + SetGlobalRef pair on IC 0 with identical const index
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			NumRegs: 2, ICCount: 1, Consts: consts,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.ResolveGlobal, 0, 0, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.SetGlobalRef, 1, 0, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}))
		// ResolveGlobal + SetGlobalRef with DIFFERENT const index rejected
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, ICCount: 1, Consts: consts,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.ResolveGlobal, 0, 0, 0), bytecode.ExtraArg(0, 0),
				bytecode.EncodeABC(bytecode.SetGlobalRef, 1, 0, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "IC slot 0 already owned")
		// Third instruction reusing paired ResolveGlobal + SetGlobalRef IC slot rejected
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, ICCount: 1, Consts: consts,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.ResolveGlobal, 0, 0, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.SetGlobalRef, 1, 0, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.SetGlobalRef, 1, 0, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "IC slot 0 already owned")
		// Two ResolveGlobals sharing IC 0 rejected
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 2, ICCount: 1, Consts: consts,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.ResolveGlobal, 0, 0, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.ResolveGlobal, 1, 0, 0), bytecode.ExtraArg(1, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "IC slot 0 already owned")
	})

	// [P0-5] Closure env opcodes (GetEnv*, SetEnv*, GetImport*) depth, slot, and import-ref validity.
	t.Run("closure_env_and_imports", func(t *testing.T) {
		strName := []bytecode.Const{{Kind: bytecode.ConstString, Str: "x", IsASCII: true}}
		// Root KindScript with GetEnv depth 1 (only depth 0 exists).
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindScript, NumRegs: 1,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetEnv, 0, 1, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "env depth 1 out of range")
		// Root KindScript with 0-slot env and GetEnv depth 0 slot 5.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindScript, NumRegs: 1,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetEnv, 0, 0, 5),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "env slot 5 out of range")
		// Root KindNormal with nil CaptureLayout has 0 env levels.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindNormal, NumRegs: 1,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.SetEnv, 0, 0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "env depth 0 out of range")
		// Wide env opcodes OOB slot.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindNormal, NumRegs: 1, Consts: strName,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetEnvChkW, 0, 0, 0), 1, 0,
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "env slot 1 out of range")
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindNormal, NumRegs: 1,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.SetEnvW, 0, 0, 0), 300,
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "env slot 300 out of range")
		// GetImport on non-module KindScript with CaptureLayout rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindScript, NumRegs: 1, Consts: strName,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetImport, 0, 0, 0), 0,
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "not a non-namespace module import")

		// KindModule with slot 0 = local, slot 1 = non-namespace import, slot 2 = namespace import.
		makeMod := func(body []uint32, children ...*bytecode.Function) *bytecode.Function {
			return &bytecode.Function{
				Kind:          bytecode.KindModule,
				NumRegs:       2,
				Consts:        strName,
				CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister, bytecode.NoRegister},
				Children:      children,
				Module: &bytecode.Module{
					BodyPC:  0,
					Exports: []bytecode.Export{{Name: "loc", Slot: 0}},
					Links: &bytecode.Links{
						Requests: []bytecode.Request{{Specifier: "./dep.js"}},
						Imports: []bytecode.Import{
							{Request: 0, Name: "a", Namespace: false, Slot: 1},
							{Request: 0, Namespace: true, Slot: 2},
						},
					},
				},
				Code: body,
			}
		}
		// Valid GetImport on slot 1 + valid GetEnv on namespace slot 2 + valid SetEnv on local slot 0.
		require.NoError(t, bytecode.Verify(makeMod([]uint32{
			bytecode.EncodeABC(bytecode.GetImport, 0, 0, 1), 0,
			bytecode.EncodeABC(bytecode.GetEnv, 1, 0, 2),
			bytecode.EncodeABC(bytecode.SetEnv, 1, 0, 0),
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
		})))
		// GetImport on local slot 0 rejected.
		assertVerifyErr(t, makeMod([]uint32{
			bytecode.EncodeABC(bytecode.GetImport, 0, 0, 0), 0,
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
		}), "not a non-namespace module import")
		// GetImport on namespace import slot 2 rejected.
		assertVerifyErr(t, makeMod([]uint32{
			bytecode.EncodeABC(bytecode.GetImport, 0, 0, 2), 0,
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
		}), "not a non-namespace module import")
		// GetImportW on namespace import slot 2 rejected.
		assertVerifyErr(t, makeMod([]uint32{
			bytecode.EncodeABC(bytecode.GetImportW, 0, 0, 0), 2, 0,
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
		}), "not a non-namespace module import")
		// SetEnv overwriting non-namespace import slot 1 rejected.
		assertVerifyErr(t, makeMod([]uint32{
			bytecode.EncodeABC(bytecode.SetEnv, 0, 0, 1),
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
		}), "cannot overwrite module import slot 1")
		// GetEnv reading non-namespace import slot 1 directly rejected.
		assertVerifyErr(t, makeMod([]uint32{
			bytecode.EncodeABC(bytecode.GetEnv, 0, 0, 1),
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
		}), "cannot read module import slot 1")
		// Nested child reading module import at depth 1 (own env at depth 0, module at depth 1) passes.
		goodChild := &bytecode.Function{
			Name: "goodChild", NumRegs: 1, Consts: strName,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetImport, 0, 1, 1), 0,
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}
		require.NoError(t, bytecode.Verify(makeMod([]uint32{
			bytecode.EncodeABx(bytecode.Closure, 0, 0),
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
		}, goodChild)))
		// Nested child reading module import at wrong depth 0 (own env!) rejected.
		badChildDepth := &bytecode.Function{
			Name: "badChildDepth", NumRegs: 1, Consts: strName,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetImport, 0, 0, 0), 0,
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}
		assertVerifyErr(t, makeMod([]uint32{
			bytecode.EncodeABx(bytecode.Closure, 0, 0),
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
		}, badChildDepth), "not a non-namespace module import")

		// Child captured at two PushEnv sites (sizes 5 and 2): slot 1 passes, slot 2 fails.
		multiChildOK := &bytecode.Function{
			Name: "multiOK", NumRegs: 1,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetEnv, 0, 0, 1),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}
		multiChildBad := &bytecode.Function{
			Name: "multiBad", NumRegs: 1,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetEnv, 0, 0, 2),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}
		parentCode := []uint32{
			bytecode.EncodeABx(bytecode.PushEnv, 0, 5),
			bytecode.EncodeABx(bytecode.Closure, 0, 0),
			bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0),
			bytecode.EncodeABx(bytecode.PushEnv, 0, 2),
			bytecode.EncodeABx(bytecode.Closure, 0, 0),
			bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0),
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
		}
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			NumRegs: 1, Children: []*bytecode.Function{multiChildOK}, Code: parentCode,
		}))
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1, Children: []*bytecode.Function{multiChildBad}, Code: parentCode,
		}, "env slot 2 out of range [0, 2)")

		// Duplicate Module.Links.Imports slot rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindModule, NumRegs: 1,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Module: &bytecode.Module{
				BodyPC: 0,
				Links: &bytecode.Links{
					Requests: []bytecode.Request{{Specifier: "./dep.js"}},
					Imports: []bytecode.Import{
						{Request: 0, Name: "a", Namespace: false, Slot: 0},
						{Request: 0, Namespace: true, Slot: 0},
					},
				},
			},
			Code: validRet,
		}, "duplicate slot 0")

		// Module.Exports overlapping non-namespace import slot rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindModule, NumRegs: 1,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Module: &bytecode.Module{
				BodyPC:  0,
				Exports: []bytecode.Export{{Name: "a", Slot: 0}},
				Links: &bytecode.Links{
					Requests: []bytecode.Request{{Specifier: "./dep.js"}},
					Imports:  []bytecode.Import{{Request: 0, Name: "a", Namespace: false, Slot: 0}},
				},
			},
			Code: validRet,
		}, "overlaps non-namespace import slot")
	})

	// [P0-6] Handler StackDepth checked against active envDepth; CopyEnv rejected at depth 0.
	t.Run("handler_stackdepth_and_copyenv", func(t *testing.T) {
		// Repro from audit #46: PushEnv x2, PopEnv x2, Throw at depth 0 with handler StackDepth=2.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1,
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),   // pc=0
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),   // pc=1
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0), // pc=2
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0), // pc=3
				bytecode.EncodeABC(bytecode.Throw, 0, 0, 0),  // pc=4 (depth 0!)
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0), // pc=5 (handler)
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0), // pc=6
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
			Handlers: []bytecode.Handler{{
				Start: 4, End: 5, Handler: 5, StackDepth: 2, Kind: bytecode.HandlerCatch, Reg: 0,
			}},
		}, "StackDepth 2 exceeds active env depth 0")

		// CopyEnv at depth 0 rejected.
		assertVerifyErr(t, &bytecode.Function{
			Code: []uint32{
				bytecode.EncodeABC(bytecode.CopyEnv, 0, 0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "CopyEnv requires active PushEnv")

		// CopyEnv at depth 1 passes.
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),
				bytecode.EncodeABC(bytecode.CopyEnv, 0, 0, 0),
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}))
	})

	// [P0-7] ConstTemplate len(Cooked) == len(Raw).
	t.Run("const_template_lengths", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1, ICCount: 1,
			Consts: []bytecode.Const{{Kind: bytecode.ConstTemplate, Cooked: []string{"a", "b"}, Raw: []string{"a"}}},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetTemplate, 0, 0, 0), bytecode.ExtraArg(0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "Cooked length 2 != Raw length 1")
		assertVerifyErr(t, &bytecode.Function{
			Consts: []bytecode.Const{{Kind: bytecode.ConstTemplate, Cooked: []string{"a"}, Raw: []string{"a", "b"}}},
			Code:   validRet,
		}, "Cooked length 1 != Raw length 2")
	})

	// [P0-8] KindModule / Module pairing, BodyPC bounds, and prologue validation.
	t.Run("module_kind_and_prologue", func(t *testing.T) {
		// KindModule with nil Module rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindModule, Code: validRet,
		}, "KindModule function missing Module metadata")
		// Non-module with non-nil Module rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindScript, Module: &bytecode.Module{BodyPC: 0}, Code: validRet,
		}, "non-module function")
		// KindModule / KindScript as nested child rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindScript,
			Children: []*bytecode.Function{{
				Kind: bytecode.KindModule, Module: &bytecode.Module{BodyPC: 0}, Code: validRet,
			}},
			Code: validRet,
		}, "top-level kind")
		assertVerifyErr(t, &bytecode.Function{
			Kind:     bytecode.KindScript,
			Children: []*bytecode.Function{{Kind: bytecode.KindScript, Code: validRet}},
			Code:     validRet,
		}, "top-level kind")

		// Prologue SetEnv with non-zero depth rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindModule, NumRegs: 1,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Module:        &bytecode.Module{BodyPC: 2},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.LoadHole, 0, 0, 0),
				bytecode.EncodeABC(bytecode.SetEnv, 0, 1, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "module prologue SetEnv depth 1 must be 0")
		// Prologue SetEnv OOB slot rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindModule, NumRegs: 1,
			Module: &bytecode.Module{BodyPC: 1},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.SetEnv, 0, 0, 5),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "module prologue SetEnv slot 5 out of range")
		// Prologue SetEnvW OOB slot rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindModule, NumRegs: 1,
			Module: &bytecode.Module{BodyPC: 2},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.SetEnvW, 0, 0, 0), 5,
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "module prologue SetEnvW slot 5 out of range")
		// Prologue AsyncFunc without prior Closure rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindModule, NumRegs: 1,
			Module: &bytecode.Module{BodyPC: 1},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.AsyncFunc, 0, 0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "not initialized by Closure")
		// Valid full prologue (LoadHole, SetEnv, Closure, AsyncFunc, GenFunc, SetEnvW) passes.
		childAsync := &bytecode.Function{Name: "af", Async: true, Code: validRet}
		childGen := &bytecode.Function{Name: "gf", Generator: true, Code: validRet}
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			Kind: bytecode.KindModule, NumRegs: 2,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister, bytecode.NoRegister},
			Children:      []*bytecode.Function{childAsync, childGen},
			Module:        &bytecode.Module{BodyPC: 9},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.LoadHole, 0, 0, 0),   // 0
				bytecode.EncodeABC(bytecode.SetEnv, 0, 0, 0),     // 1
				bytecode.EncodeABx(bytecode.Closure, 0, 0),       // 2
				bytecode.EncodeABC(bytecode.AsyncFunc, 0, 0, 0),  // 3
				bytecode.EncodeABC(bytecode.SetEnv, 0, 0, 1),     // 4
				bytecode.EncodeABx(bytecode.Closure, 1, 1),       // 5
				bytecode.EncodeABC(bytecode.GenFunc, 1, 0, 0),    // 6
				bytecode.EncodeABC(bytecode.SetEnvW, 1, 0, 0), 2, // 7..8
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0), // 9 (BodyPC)
			},
		}))
	})

	// [P0-9] EvalScope / EvalLevel cycle, parallel slice lengths, and Var/This/Fields bounds.
	t.Run("eval_scope_validation", func(t *testing.T) {
		callEvalCode := []uint32{
			bytecode.EncodeABC(bytecode.CallEval, 0, 0, 0), 0,
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
		}
		// Self-cycle in EvalLevel.Outer.
		cyc := &bytecode.EvalLevel{Names: []string{"a"}, Kinds: []uint8{0}, TDZ: []bool{false}}
		cyc.Outer = cyc
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3, CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{Env: cyc, Var: -1, This: -1, Fields: -1}}},
			Code:  callEvalCode,
		}, "cycle in EvalLevel.Outer")
		// Mismatched Kinds length.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3, CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{Names: []string{"a"}, TDZ: []bool{false}},
				Var: -1, This: -1, Fields: -1,
			}}},
			Code: callEvalCode,
		}, "Kinds length 0 != Names length 1")
		// Mismatched TDZ length.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3, CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{Names: []string{"a"}, Kinds: []uint8{0}},
				Var: -1, This: -1, Fields: -1,
			}}},
			Code: callEvalCode,
		}, "TDZ length 0 != Names length 1")
		// Out-of-range This / Var / Fields.
		validLvl := &bytecode.EvalLevel{
			Names: []string{"a", "%newtarget"},
			Kinds: []uint8{uint8(syntax.BindVar), uint8(syntax.BindHidden)},
			TDZ:   []bool{false, false},
		}
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3, CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{Env: validLvl, Var: 1, This: -1, Fields: -1}}},
			Code:  callEvalCode,
		}, "Var 1 out of range")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3, CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{Env: validLvl, Var: -1, This: 5, Fields: -1}}},
			Code:  callEvalCode,
		}, "This 5 out of range")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3, CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{Env: validLvl, Var: -1, This: -1, Fields: -2}}},
			Code:  callEvalCode,
		}, "Fields -2 out of range")
		// EvalScope.Env deeper than active env chain rejected.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3, // no CaptureLayout -> active chain length 0
			Extra:   &bytecode.Extra{Evals: []*bytecode.EvalScope{{Env: validLvl, Var: 0, This: 0, Fields: -1}}},
			Code:    callEvalCode,
		}, "EvalScope.Env depth exceeds active env chain length 0")
		// Valid EvalScope matching active env chain passes.
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			NumRegs: 3, CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{Env: validLvl, Var: 0, This: 0, Fields: -1}}},
			Code:  callEvalCode,
		}))
	})

	// [P1-10] Keyed opcodes Key==true, array-index rejection, and IsASCII consistency.
	t.Run("keyed_opcodes_and_string_invariants", func(t *testing.T) {
		noKey := []bytecode.Const{{Kind: bytecode.ConstString, Str: "foo", IsASCII: true, Key: false}}
		arrIdxKey := []bytecode.Const{{Kind: bytecode.ConstString, Str: "0", IsASCII: true, Key: true}}
		maxArrIdxKey := []bytecode.Const{{Kind: bytecode.ConstString, Str: "4294967294", IsASCII: true, Key: true}}

		// All 18 keyed opcodes must reject Key==false and canonical array indices.
		type keyedCase struct {
			op   bytecode.Op
			code []uint32
		}
		keyedOps := []keyedCase{
			{bytecode.GetGlobal, []uint32{bytecode.EncodeABC(bytecode.GetGlobal, 0, 0, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.GetGlobalOrUndef, []uint32{bytecode.EncodeABC(bytecode.GetGlobalOrUndef, 0, 0, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.SetGlobal, []uint32{bytecode.EncodeABC(bytecode.SetGlobal, 0, 0, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.SetGlobalSloppy, []uint32{bytecode.EncodeABC(bytecode.SetGlobalSloppy, 0, 0, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.ResolveGlobal, []uint32{bytecode.EncodeABC(bytecode.ResolveGlobal, 0, 0, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.SetGlobalRef, []uint32{bytecode.EncodeABC(bytecode.SetGlobalRef, 0, 1, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.InitGlobal, []uint32{bytecode.EncodeABC(bytecode.InitGlobal, 0, 0, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.SetGlobalVar, []uint32{bytecode.EncodeABC(bytecode.SetGlobalVar, 0, 0, 0), 0, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.DelGlobal, []uint32{bytecode.EncodeABC(bytecode.DelGlobal, 0, 0, 0), 0, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.GetProp, []uint32{bytecode.EncodeABC(bytecode.GetProp, 0, 1, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.SetProp, []uint32{bytecode.EncodeABC(bytecode.SetProp, 0, 1, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.SetPropSloppy, []uint32{bytecode.EncodeABC(bytecode.SetPropSloppy, 0, 1, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.DefineField, []uint32{bytecode.EncodeABC(bytecode.DefineField, 0, 1, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.DelProp, []uint32{bytecode.EncodeABC(bytecode.DelProp, 0, 1, 0), 0, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.DelPropSloppy, []uint32{bytecode.EncodeABC(bytecode.DelPropSloppy, 0, 1, 0), 0, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.JmpWith, []uint32{bytecode.EncodeAsBx(bytecode.JmpWith, 0, 1), 0, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.WithGet, []uint32{bytecode.EncodeABC(bytecode.WithGet, 0, 1, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
			{bytecode.WithSet, []uint32{bytecode.EncodeABC(bytecode.WithSet, 0, 1, 0), bytecode.ExtraArg(0, 0), bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)}},
		}
		for _, tc := range keyedOps {
			t.Run(tc.op.String()+"_missing_key", func(t *testing.T) {
				assertVerifyErr(t, &bytecode.Function{NumRegs: 2, ICCount: 1, Consts: noKey, Code: tc.code}, "Key=true")
			})
			t.Run(tc.op.String()+"_array_index", func(t *testing.T) {
				assertVerifyErr(t, &bytecode.Function{NumRegs: 2, ICCount: 1, Consts: arrIdxKey, Code: tc.code}, "canonical array index")
				assertVerifyErr(t, &bytecode.Function{NumRegs: 2, ICCount: 1, Consts: maxArrIdxKey, Code: tc.code}, "canonical array index")
			})
		}

		// Non-array-index numeric strings ("4294967295", "01", "-1") are allowed as named keys.
		for _, validName := range []string{"4294967295", "01", "-1", ""} {
			require.NoError(t, bytecode.Verify(&bytecode.Function{
				NumRegs: 2, ICCount: 1,
				Consts: []bytecode.Const{keyConst(validName)},
				Code: []uint32{
					bytecode.EncodeABC(bytecode.GetProp, 0, 1, 0), bytecode.ExtraArg(0, 0),
					bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
				},
			}), "valid key %q should pass", validName)
		}

		// ConstString IsASCII consistency.
		assertVerifyErr(t, &bytecode.Function{
			Consts: []bytecode.Const{{Kind: bytecode.ConstString, Str: "héllo", IsASCII: true}},
			Code:   validRet,
		}, "contains non-ASCII byte")
		assertVerifyErr(t, &bytecode.Function{
			Consts: []bytecode.Const{{Kind: bytecode.ConstString, Str: "abc", IsASCII: true, Units: []uint16{'a'}}},
			Code:   validRet,
		}, "non-empty Units")
		assertVerifyErr(t, &bytecode.Function{
			Consts: []bytecode.Const{{Kind: bytecode.ConstString, Str: "é", IsASCII: false}},
			Code:   validRet,
		}, "empty Units")
		assertVerifyErr(t, &bytecode.Function{
			Consts: []bytecode.Const{{Kind: bytecode.ConstString, Str: "abc", IsASCII: false, Units: []uint16{'a', 'b', 'c'}}},
			Code:   validRet,
		}, "Units are all ASCII")
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			Consts: []bytecode.Const{{Kind: bytecode.ConstString, Str: "é", IsASCII: false, Units: []uint16{0xe9}, Key: true}},
			Code:   validRet,
		}))
	})

	// [P1-11] Reject diamond DAG and duplicate children in Children.
	t.Run("diamond_dag_rejected", func(t *testing.T) {
		shared := &bytecode.Function{Name: "shared", Code: validRet}
		a := &bytecode.Function{Name: "a", Code: validRet, Children: []*bytecode.Function{shared}}
		b := &bytecode.Function{Name: "b", Code: validRet, Children: []*bytecode.Function{shared}}
		root := &bytecode.Function{Name: "root", Code: validRet, Children: []*bytecode.Function{a, b}}
		assertVerifyErr(t, root, "duplicate child function")

		dupSame := &bytecode.Function{Name: "dup", Code: validRet, Children: []*bytecode.Function{shared, shared}}
		assertVerifyErr(t, dupSame, "duplicate child function")
	})

	// [P1-12] Bound ICCount <= MaxBx+1 and cumulative totalICs <= math.MaxUint32.
	t.Run("ic_count_bounds_and_overflow", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{ICCount: bytecode.MaxBx + 2, Code: validRet}, "ICCount 65537 exceeds maximum 65536")
		require.NoError(t, bytecode.Verify(&bytecode.Function{ICCount: bytecode.MaxBx + 1, Code: validRet}))

		// 257 * 257 = 66049 functions * 65536 ICs = 4,328,587,264 > MaxUint32.
		mids := make([]*bytecode.Function, 257)
		for i := range mids {
			leaves := make([]*bytecode.Function, 257)
			for j := range leaves {
				leaves[j] = &bytecode.Function{ICCount: bytecode.MaxBx + 1, Code: validRet}
			}
			mids[i] = &bytecode.Function{ICCount: bytecode.MaxBx + 1, Children: leaves, Code: validRet}
		}
		root := &bytecode.Function{ICCount: bytecode.MaxBx + 1, Children: mids, Code: validRet}
		assertVerifyErr(t, root, "overflows uint32")
	})

	// [P1-13] Prevent packed fr.pc overflow (PushEnv loops, envDepth > 127, nextPC >= 1<<24).
	t.Run("packed_pc_and_pushenv_loops", func(t *testing.T) {
		// Positive-depth PushEnv loop rejected.
		assertVerifyErr(t, &bytecode.Function{
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),
				bytecode.EncodeAsBx(bytecode.Jmp, 0, -2),
			},
		}, "PushEnv grows environment stack across loop")
		// Net +1 PushEnv loop rejected.
		assertVerifyErr(t, &bytecode.Function{
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0),
				bytecode.EncodeAsBx(bytecode.Jmp, 0, -4),
			},
		}, "PushEnv grows environment stack across loop")
		// Balanced PushEnv/PopEnv loop passes.
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0),
				bytecode.EncodeAsBx(bytecode.Jmp, 0, -3),
			},
		}))

		// 256 nested PushEnv before suspending ops / CallEval / CoerceThis rejected; 255 passes.
		packedOps := []struct {
			name string
			code []uint32
		}{
			{"GenStart", []uint32{bytecode.EncodeABC(bytecode.GenStart, 0, 0, 0)}},
			{"Yield", []uint32{bytecode.EncodeABC(bytecode.Yield, 0, 2, 0)}},
			{"AsyncStart", []uint32{bytecode.EncodeABC(bytecode.AsyncStart, 0, 0, 0)}},
			{"AsyncGenStart", []uint32{bytecode.EncodeABC(bytecode.AsyncGenStart, 0, 0, 0)}},
			{"Await", []uint32{bytecode.EncodeABC(bytecode.Await, 0, 2, 0)}},
			{"AsyncYield", []uint32{bytecode.EncodeABC(bytecode.AsyncYield, 0, 2, 0)}},
			{"CallEval", []uint32{bytecode.EncodeABC(bytecode.CallEval, 0, 0, 0), 0}},
			{"CoerceThis", []uint32{bytecode.EncodeABC(bytecode.CoerceThis, 0, 0, 0)}},
		}
		for _, tc := range packedOps {
			t.Run(tc.name+"_depth_256", func(t *testing.T) {
				code := make([]uint32, 0, 260)
				for range 256 {
					code = append(code, bytecode.EncodeABx(bytecode.PushEnv, 0, 1))
				}
				code = append(code, tc.code...)
				code = append(code, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0))
				assertVerifyErr(t, &bytecode.Function{
					NumRegs: 4,
					Extra:   &bytecode.Extra{Evals: []*bytecode.EvalScope{{Var: -1, This: -1, Fields: -1}}},
					Code:    code,
				}, "exceeds maximum 255")
			})
			t.Run(tc.name+"_depth_255", func(t *testing.T) {
				code := make([]uint32, 0, 259)
				for range 255 {
					code = append(code, bytecode.EncodeABx(bytecode.PushEnv, 0, 1))
				}
				code = append(code, tc.code...)
				code = append(code, bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0))
				require.NoError(t, bytecode.Verify(&bytecode.Function{
					NumRegs: 4,
					Extra:   &bytecode.Extra{Evals: []*bytecode.EvalScope{{Var: -1, This: -1, Fields: -1}}},
					Code:    code,
				}))
			})
		}

		// nextPC >= 1<<24 at packed-PC op (CoerceThis) and Module.BodyPC >= 1<<24 rejected.
		if !testing.Short() {
			const limit = 1 << 24
			big := make([]uint32, limit+2)
			for i := range big {
				big[i] = bytecode.EncodeABC(bytecode.LoadHole, 0, 0, 0)
			}
			// Jump forward in 32767-word hops from pc=0 to pc=limit-1 so verifyFlow visits ~513 PCs.
			for pc := 0; pc < limit-1; {
				step := min(32767, (limit-1)-(pc+1))
				big[pc] = bytecode.EncodeAsBx(bytecode.Jmp, 0, int16(step))
				pc += 1 + step
			}
			big[limit-1] = bytecode.EncodeABC(bytecode.CoerceThis, 0, 0, 0) // nextPC == 1<<24
			big[limit] = bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)
			big[limit+1] = bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0)
			assertVerifyErr(t, &bytecode.Function{NumRegs: 1, Code: big}, "resume PC 16777216 exceeds maximum")

			// Module.BodyPC == 1<<24 rejected (even when < len(code)).
			big[0] = bytecode.EncodeABC(bytecode.LoadHole, 0, 0, 0)
			big[limit-1] = bytecode.EncodeABC(bytecode.LoadHole, 0, 0, 0)
			assertVerifyErr(t, &bytecode.Function{
				Kind:    bytecode.KindModule,
				NumRegs: 1,
				Module:  &bytecode.Module{BodyPC: limit},
				Code:    big,
			}, "Module.BodyPC 16777216 exceeds maximum")
		}
	})

	// [P2] GetElemRef x0 <= MaxRegister, Function.Kind range, and VerifyAll.
	t.Run("p2_getelemref_kind_and_verifyall", func(t *testing.T) {
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 260,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.GetElemRef, 3, 1, 2), 256,
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "exceeds MaxRegister (255)")

		assertVerifyErr(t, &bytecode.Function{
			Kind: bytecode.KindDerivedCtor + 1,
			Code: validRet,
		}, "invalid function kind")

		// VerifyAll checks.
		require.NoError(t, bytecode.VerifyAll(nil))
		require.NoError(t, bytecode.VerifyAll([]*bytecode.Function{}))
		mod1 := compileModule(t, `export const a = 1;`)
		mod2 := compileModule(t, `export const b = 2;`)
		require.NoError(t, bytecode.VerifyAll([]*bytecode.Function{mod1, mod2, mod1}))
		require.Error(t, bytecode.VerifyAll([]*bytecode.Function{mod1, nil}))
		bad := &bytecode.Function{Name: "bad", Code: nil}
		require.Error(t, bytecode.VerifyAll([]*bytecode.Function{mod1, bad}))
	})
}

func TestVerifySecondPassRegressions(t *testing.T) {
	// [#1 P0] Handler StackDepth check must ignore infallible ops (e.g. PopEnv/Jmp
	// emitted on break/continue/return out of try/for-of inside captured lexical scopes)
	// while still rejecting throwing ops with st.minDepth < h.StackDepth.
	t.Run("handler_stackdepth_infallible_ops", func(t *testing.T) {
		validModules := []struct {
			name string
			src  string
		}{
			{
				"async_return_in_try_inside_captured_block",
				`export async function f() { { let a = 1; const ga = () => a; try { return ga(); } catch (e) {} } }`,
			},
			{
				"switch_break_in_try_inside_captured_block",
				`export function f(x) { switch (x) { case 1: { let a = 1; const ga = () => a; try { if (ga()) break; } catch (e) {} } } return 1; }`,
			},
			{
				"labeled_break_outer_two_captured_blocks_in_try",
				`export function f(c) { outer: { let a = 1; const ga = () => a; { let b = 2; const gb = () => b; try { if (c) break outer; ga(); gb(); } catch (e) {} } } }`,
			},
			{
				"derived_ctor_return_in_try_catch",
				`class Base {}
				export class Sub extends Base {
					constructor(c) {
						super();
						{
							let a = 1;
							const ga = () => a;
							try {
								if (c) return { ga };
							} catch (e) {}
						}
					}
				}`,
			},
			{
				"for_of_break_continue_return_in_try_finally",
				`export function f(xs) {
					outer: for (let x of xs) {
						const gx = () => x;
						try {
							if (gx() === 1) continue outer;
							if (gx() === 2) break outer;
							if (gx() === 3) return gx();
						} finally {
							gx();
						}
					}
				}`,
			},
			{
				"for_await_break_return_in_try_finally",
				`export async function f(xs) {
					outer: for await (let x of xs) {
						const gx = () => x;
						try {
							if (gx() === 1) break outer;
							if (gx() === 2) return gx();
						} finally {
							gx();
						}
					}
				}`,
			},
		}
		for _, tc := range validModules {
			t.Run(tc.name, func(t *testing.T) {
				fn := compileModule(t, tc.src)
				require.NoError(t, bytecode.Verify(fn))
			})
		}

		// Crafted: PopEnv + Jmp inside handler[StackDepth=1] passes because neither can throw.
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			NumRegs: 1,
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),   // pc=0 (depth 0->1)
				bytecode.EncodeABC(bytecode.Throw, 0, 0, 0),  // pc=1 (depth 1, can throw)
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0), // pc=2 (depth 1->0, infallible)
				bytecode.EncodeAsBx(bytecode.Jmp, 0, 1),      // pc=3 (depth 0, infallible -> pc=5)
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0), // pc=4 (handler at depth 1->0)
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
			Handlers: []bytecode.Handler{{
				Start: 1, End: 4, Handler: 4, StackDepth: 1, Kind: bytecode.HandlerCatch, Reg: 0,
			}},
		}))

		// Crafted: PopEnv + Throw inside handler[StackDepth=1] MUST STILL be rejected.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 1,
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),   // pc=0 (depth 0->1)
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0), // pc=1 (depth 1->0)
				bytecode.EncodeABC(bytecode.Throw, 0, 0, 0),  // pc=2 (depth 0 < StackDepth 1!)
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0), // pc=3 (handler)
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
			Handlers: []bytecode.Handler{{
				Start: 1, End: 3, Handler: 3, StackDepth: 1, Kind: bytecode.HandlerCatch, Reg: 0,
			}},
		}, "StackDepth 1 exceeds active env depth 0")

		// Crafted: Call inside handler[StackDepth=1] after PopEnv MUST STILL be rejected.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3,
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),   // pc=0
				bytecode.EncodeABC(bytecode.PopEnv, 0, 0, 0), // pc=1
				bytecode.EncodeABC(bytecode.Call, 0, 0, 0),   // pc=2 (can throw at depth 0!)
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
			Handlers: []bytecode.Handler{{
				Start: 1, End: 3, Handler: 3, StackDepth: 1, Kind: bytecode.HandlerCatch, Reg: 0,
			}},
		}, "StackDepth 1 exceeds active env depth 0")
	})

	// [#5 P1] MapArguments restricted to non-module/non-script, HasArguments=true, and envDepth == 0.
	t.Run("map_arguments_restrictions", func(t *testing.T) {
		// Confirmed repro from #65: PushEnv(0) before MapArguments -> OOB slice panic.
		assertVerifyErr(t, &bytecode.Function{
			Kind:          bytecode.KindNormal,
			NumRegs:       3,
			NumParams:     1,
			HasArguments:  true,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, 0},
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 0),
				bytecode.EncodeABC(bytecode.MapArguments, 1, 0, 0),
				bytecode.EncodeAsBx(bytecode.LoadInt, 2, 0),
				bytecode.EncodeABC(bytecode.GetElem, 0, 1, 2),
				bytecode.EncodeABC(bytecode.Ret, 0, 0, 0),
			},
		}, "MapArguments requires envDepth 0")

		// Conditional PushEnv before MapArguments (minDepth 0, maxDepth 1) rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind:          bytecode.KindNormal,
			NumRegs:       2,
			NumParams:     1,
			HasArguments:  true,
			CaptureLayout: bytecode.CaptureLayout{0},
			Code: []uint32{
				bytecode.EncodeAsBx(bytecode.JmpF, 0, 1),
				bytecode.EncodeABx(bytecode.PushEnv, 0, 0),
				bytecode.EncodeABC(bytecode.MapArguments, 1, 0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "MapArguments requires envDepth 0")

		// MapArguments in KindModule rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind:          bytecode.KindModule,
			NumRegs:       2,
			HasArguments:  true,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Module:        &bytecode.Module{BodyPC: 0},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.MapArguments, 0, 0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "MapArguments is not allowed in module function")

		// MapArguments in KindScript rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind:         bytecode.KindScript,
			NumRegs:      2,
			HasArguments: true,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.MapArguments, 0, 0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "MapArguments is not allowed in script function")

		// MapArguments with HasArguments=false rejected.
		assertVerifyErr(t, &bytecode.Function{
			Kind:    bytecode.KindNormal,
			NumRegs: 2,
			Code: []uint32{
				bytecode.EncodeABC(bytecode.MapArguments, 0, 0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "MapArguments requires HasArguments=true")

		// Valid MapArguments at envDepth 0 with HasArguments=true passes.
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			Kind:          bytecode.KindNormal,
			NumRegs:       2,
			NumParams:     1,
			HasArguments:  true,
			CaptureLayout: bytecode.CaptureLayout{0},
			Code: []uint32{
				bytecode.EncodeABC(bytecode.MapArguments, 1, 0, 0),
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}))

		// Valid compiled sloppy JS with mapped arguments passes.
		require.NoError(t, bytecode.Verify(compileScript(t, `
			function noParams() { return arguments.callee; }
			function oneParam(a) { arguments[0] = 2; return a; }
			function dupParams(a, a) { return arguments[1]; }
			var obj = { m(x) { arguments[0] = 9; return x; } };
		`)))
	})

	// [#6 P1] EvalScope/EvalLevel validation: enum bounds, BindImport agreement,
	// ScopeWith %with binding, and This hidden bindings.
	t.Run("eval_scope_hardening", func(t *testing.T) {
		// Sanity-check enum constants match syntax definitions.
		assert.Equal(t, uint8(7), uint8(syntax.ScopeWith))
		assert.Equal(t, uint8(8), uint8(syntax.BindImport))
		assert.Equal(t, uint8(12), uint8(syntax.BindArgs))
		assert.Equal(t, uint8(2), uint8(syntax.FuncMethod))
		assert.Equal(t, uint8(7), uint8(syntax.FuncClassStatic))

		callEvalCode := []uint32{
			bytecode.EncodeABC(bytecode.CallEval, 0, 0, 0), 0,
			bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
		}

		// Invalid FuncKind / ScopeKind / BindKind rejected.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3,
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Var: -1, This: -1, Fields: -1, FuncKind: uint8(syntax.FuncClassStatic) + 1,
			}}},
			Code: callEvalCode,
		}, "invalid FuncKind")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs:       3,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{
					Kind:  uint8(syntax.ScopeWith) + 1,
					Names: []string{"a"}, Kinds: []uint8{uint8(syntax.BindLet)}, TDZ: []bool{false},
				},
				Var: -1, This: -1, Fields: -1,
			}}},
			Code: callEvalCode,
		}, "invalid ScopeKind")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs:       3,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{
					Kind:  uint8(syntax.ScopeBlock),
					Names: []string{"a"}, Kinds: []uint8{uint8(syntax.BindArgs) + 1}, TDZ: []bool{false},
				},
				Var: -1, This: -1, Fields: -1,
			}}},
			Code: callEvalCode,
		}, "invalid BindKind")

		// BindImport on a non-import slot (normal function) rejected.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs:       3,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{
					Kind:  uint8(syntax.ScopeFunction),
					Names: []string{"fakeImp"}, Kinds: []uint8{uint8(syntax.BindImport)}, TDZ: []bool{false},
				},
				Var: -1, This: -1, Fields: -1,
			}}},
			Code: callEvalCode,
		}, "marked BindImport is not a non-namespace module import")

		// Module with slot 0 = local, slot 1 = non-namespace import, slot 2 = namespace import.
		makeModEval := func(lvl *bytecode.EvalLevel) *bytecode.Function {
			return &bytecode.Function{
				Kind:          bytecode.KindModule,
				NumRegs:       3,
				CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister, bytecode.NoRegister},
				Module: &bytecode.Module{
					BodyPC:  0,
					Exports: []bytecode.Export{{Name: "loc", Slot: 0}},
					Links: &bytecode.Links{
						Requests: []bytecode.Request{{Specifier: "./dep.js"}},
						Imports: []bytecode.Import{
							{Request: 0, Name: "imp", Namespace: false, Slot: 1},
							{Request: 0, Namespace: true, Slot: 2},
						},
					},
				},
				Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
					Env: lvl, Var: -1, This: -1, Fields: -1, Strict: true, Module: true,
				}}},
				Code: callEvalCode,
			}
		}

		// Valid module EvalLevel: slot 0 BindLet, slot 1 BindImport, slot 2 BindImportNS.
		require.NoError(t, bytecode.Verify(makeModEval(&bytecode.EvalLevel{
			Kind:  uint8(syntax.ScopeModule),
			Names: []string{"loc", "imp", "ns"},
			Kinds: []uint8{uint8(syntax.BindLet), uint8(syntax.BindImport), uint8(syntax.BindImportNS)},
			TDZ:   []bool{true, false, false},
		})))
		// Valid module EvalLevel with empty slot 1 name (not exposed to eval).
		require.NoError(t, bytecode.Verify(makeModEval(&bytecode.EvalLevel{
			Kind:  uint8(syntax.ScopeModule),
			Names: []string{"loc", "", "ns"},
			Kinds: []uint8{uint8(syntax.BindLet), 0, uint8(syntax.BindImportNS)},
			TDZ:   []bool{true, false, false},
		})))
		// BindImport on local slot 0 rejected.
		assertVerifyErr(t, makeModEval(&bytecode.EvalLevel{
			Kind:  uint8(syntax.ScopeModule),
			Names: []string{"loc", "imp", "ns"},
			Kinds: []uint8{uint8(syntax.BindImport), uint8(syntax.BindImport), uint8(syntax.BindImportNS)},
			TDZ:   []bool{false, false, false},
		}), "marked BindImport is not a non-namespace module import")
		// BindImport on namespace import slot 2 rejected.
		assertVerifyErr(t, makeModEval(&bytecode.EvalLevel{
			Kind:  uint8(syntax.ScopeModule),
			Names: []string{"loc", "imp", "ns"},
			Kinds: []uint8{uint8(syntax.BindLet), uint8(syntax.BindImport), uint8(syntax.BindImport)},
			TDZ:   []bool{false, false, false},
		}), "marked BindImport is not a non-namespace module import")
		// BindLet on non-namespace import slot 1 rejected.
		assertVerifyErr(t, makeModEval(&bytecode.EvalLevel{
			Kind:  uint8(syntax.ScopeModule),
			Names: []string{"loc", "imp", "ns"},
			Kinds: []uint8{uint8(syntax.BindLet), uint8(syntax.BindLet), uint8(syntax.BindImportNS)},
			TDZ:   []bool{false, false, false},
		}), "aliases module import slot with non-import BindKind")

		// ScopeWith without %with at slot 0 rejected.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3,
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{Kind: uint8(syntax.ScopeWith)},
				Var: -1, This: -1, Fields: -1,
			}}},
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),
				bytecode.EncodeABC(bytecode.CallEval, 0, 0, 0), 0,
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "ScopeWith missing %with binding at slot 0")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs: 3,
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{
					Kind:  uint8(syntax.ScopeWith),
					Names: []string{"other"}, Kinds: []uint8{uint8(syntax.BindHidden)}, TDZ: []bool{false},
				},
				Var: -1, This: -1, Fields: -1,
			}}},
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),
				bytecode.EncodeABC(bytecode.CallEval, 0, 0, 0), 0,
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}, "ScopeWith missing %with binding at slot 0")
		// ScopeWith with %with at slot 0 passes.
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			NumRegs: 3,
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{
					Kind:  uint8(syntax.ScopeWith),
					Names: []string{"%with"}, Kinds: []uint8{uint8(syntax.BindHidden)}, TDZ: []bool{false},
				},
				Var: -1, This: -1, Fields: -1,
			}}},
			Code: []uint32{
				bytecode.EncodeABx(bytecode.PushEnv, 0, 1),
				bytecode.EncodeABC(bytecode.CallEval, 0, 0, 0), 0,
				bytecode.EncodeABC(bytecode.RetUndef, 0, 0, 0),
			},
		}))

		// This >= 0 missing %newtarget rejected.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs:       3,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{
					Kind:  uint8(syntax.ScopeFunction),
					Names: []string{"a"}, Kinds: []uint8{uint8(syntax.BindVar)}, TDZ: []bool{false},
				},
				Var: -1, This: 0, Fields: -1, FuncKind: uint8(syntax.FuncNormal),
			}}},
			Code: callEvalCode,
		}, "missing %newtarget binding")

		// Method/getter/setter/ctor/fields/static FuncKind missing %home rejected.
		for _, fk := range []syntax.FuncKind{
			syntax.FuncMethod, syntax.FuncGetter, syntax.FuncSetter,
			syntax.FuncClassConstructor, syntax.FuncClassFields, syntax.FuncClassStatic,
		} {
			assertVerifyErr(t, &bytecode.Function{
				NumRegs:       3,
				CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister},
				Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
					Env: &bytecode.EvalLevel{
						Kind:  uint8(syntax.ScopeFunction),
						Names: []string{"%newtarget"}, Kinds: []uint8{uint8(syntax.BindHidden)}, TDZ: []bool{false},
					},
					Var: -1, This: 0, Fields: -1, FuncKind: uint8(fk),
				}}},
				Code: callEvalCode,
			}, "missing %home binding")
		}

		// Derived constructor missing %this or %callee rejected; having all 4 passes.
		assertVerifyErr(t, &bytecode.Function{
			NumRegs:       3,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister, bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{
					Kind:  uint8(syntax.ScopeFunction),
					Names: []string{"%newtarget", "%home", "%callee"},
					Kinds: []uint8{uint8(syntax.BindHidden), uint8(syntax.BindHidden), uint8(syntax.BindHidden)},
					TDZ:   []bool{false, false, false},
				},
				Var: -1, This: 0, Fields: -1, FuncKind: uint8(syntax.FuncClassConstructor), Derived: true,
			}}},
			Code: callEvalCode,
		}, "missing %this binding")
		assertVerifyErr(t, &bytecode.Function{
			NumRegs:       3,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister, bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{
					Kind:  uint8(syntax.ScopeFunction),
					Names: []string{"%newtarget", "%home", "%this"},
					Kinds: []uint8{uint8(syntax.BindHidden), uint8(syntax.BindHidden), uint8(syntax.BindHidden)},
					TDZ:   []bool{false, false, true},
				},
				Var: -1, This: 0, Fields: -1, FuncKind: uint8(syntax.FuncClassConstructor), Derived: true,
			}}},
			Code: callEvalCode,
		}, "missing %callee binding")
		require.NoError(t, bytecode.Verify(&bytecode.Function{
			NumRegs:       3,
			CaptureLayout: bytecode.CaptureLayout{bytecode.NoRegister, bytecode.NoRegister, bytecode.NoRegister, bytecode.NoRegister},
			Extra: &bytecode.Extra{Evals: []*bytecode.EvalScope{{
				Env: &bytecode.EvalLevel{
					Kind:  uint8(syntax.ScopeFunction),
					Names: []string{"%newtarget", "%home", "%this", "%callee"},
					Kinds: []uint8{uint8(syntax.BindHidden), uint8(syntax.BindHidden), uint8(syntax.BindHidden), uint8(syntax.BindHidden)},
					TDZ:   []bool{false, false, true, false},
				},
				Var: -1, This: 0, Fields: -1, FuncKind: uint8(syntax.FuncClassConstructor), Derived: true,
			}}},
			Code: callEvalCode,
		}))

		// Valid real compiled JS eval call sites across all scope/function forms must pass.
		require.NoError(t, bytecode.Verify(compileScript(t, `
			eval("1");
			const topArrow = () => eval("1");
			function sloppyFn(a, b = eval("a")) {
				let l = 1;
				with ({ p: 2 }) {
					eval("p + l + b");
				}
				try { throw 1; } catch (e) { eval("e"); }
				return () => eval("eval('new.target')");
			}
			function strictFn() { "use strict"; return eval("new.target"); }
			var obj = {
				m() { return eval("super.x"); },
				get g() { return eval("super.x"); },
				set s(v) { eval("super.x = v"); },
			};
			class Base { constructor() { eval("new.target"); } }
			class Sub extends Base {
				f = eval("super.x");
				static sf = eval("super.y");
				static { eval("super.y"); }
				constructor() {
					eval("super()");
					eval("this.f");
				}
			}
		`)))
		require.NoError(t, bytecode.Verify(compileModule(t, `
			import { a } from "./dep.js";
			import * as ns from "./ns.js";
			const local = 1;
			eval("a + ns.x + local");
			export function f() { return eval("a + local + new.target"); }
			export const arrow = () => eval("a");
		`)))
	})

	// [#13 P2] Aligned maxPackedDepth = 255: real compiled JS with 130 nested captured
	// lexical scopes around yield, await, and eval passes Verify().
	t.Run("deep_nested_scopes_above_127", func(t *testing.T) {
		buildDeep := func(header, inner, footer string, depth int) string {
			var sb strings.Builder
			sb.WriteString(header)
			for i := range depth {
				sb.WriteString("{ let v")
				sb.WriteString(strconv.Itoa(i))
				sb.WriteString(" = ")
				sb.WriteString(strconv.Itoa(i))
				sb.WriteString("; const g")
				sb.WriteString(strconv.Itoa(i))
				sb.WriteString(" = () => v")
				sb.WriteString(strconv.Itoa(i))
				sb.WriteString("; ")
			}
			sb.WriteString(inner)
			for range depth {
				sb.WriteString(" }")
			}
			sb.WriteString(footer)
			return sb.String()
		}
		require.NoError(t, bytecode.Verify(compileModule(t, buildDeep("export function* gen() { ", "yield g0();", " }", 130))))
		require.NoError(t, bytecode.Verify(compileModule(t, buildDeep("export async function af() { ", "return await g0();", " }", 130))))
		require.NoError(t, bytecode.Verify(compileModule(t, buildDeep("export function ev() { ", `return eval("v0");`, " }", 130))))
	})

	// Verify the entire bench/corpus differential JS suite passes Verify() with zero false positives.
	t.Run("bench_corpus", func(t *testing.T) {
		paths, err := filepath.Glob(filepath.Join("..", "bench", "corpus", "*.js"))
		require.NoError(t, err)
		require.NotEmpty(t, paths)
		for _, p := range paths {
			t.Run(filepath.Base(p), func(t *testing.T) {
				src, err := os.ReadFile(p)
				require.NoError(t, err)
				if m, perr := syntax.ParseModule(p, string(src), syntax.Options{}); perr == nil {
					fn, cerr := compiler.CompileModule(m)
					require.NoError(t, cerr)
					require.NoError(t, bytecode.Verify(fn))
					return
				}
				s, serr := syntax.ParseScript(p, string(src), syntax.Options{})
				require.NoError(t, serr)
				fn, cerr := compiler.CompileScript(s)
				require.NoError(t, cerr)
				require.NoError(t, bytecode.Verify(fn))
			})
		}
	})
}
