package bytecode_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Yachiiiiyo/moejs/bytecode"
)

func TestAnalyzeNilAndMalformed(t *testing.T) {
	assert.Equal(t, bytecode.Analysis{}, bytecode.Analyze(nil))

	// Cyclic and malformed bytecode must never panic or infinite-loop.
	fn := &bytecode.Function{
		Name: "bad",
		Code: []uint32{
			bytecode.EncodeABC(bytecode.Op(255), 0, 0, 0),
			bytecode.EncodeABC(bytecode.GetGlobal, 0, 0, 0), // truncated extra
		},
	}
	fn.Children = []*bytecode.Function{nil, fn}
	a := bytecode.Analyze(fn)
	assert.Equal(t, 1, a.FunctionCount)
	assert.Equal(t, 2, a.InstructionCount)
	assert.Equal(t, 2, a.BytecodeWords)
}

func TestAnalyzeExportsImportsAndGlobals(t *testing.T) {
	fn := compileModule(t, `
		import { helper } from "./b.js";
		import other from "./a.js";

		const localConst = 1;
		let localLet = 2;

		export function zeta(param) {
			// Shadowed globals must NOT be reported as globals.
			const Math = { max: () => 0 };
			const inner = (console) => console.log(Math.max());
			// Unbound globals: JSON (read), typeof foo (read), bar (write), baz (read+write).
			const parsed = JSON.parse(param);
			const t = typeof foo;
			bar = 123;
			baz = baz + localConst + localLet + helper() + other;
			return [parsed, t, inner];
		}

		export const alpha = 42;
	`)
	require.NoError(t, bytecode.Verify(fn))

	a := bytecode.Analyze(fn)
	assert.Equal(t, []string{"alpha", "zeta"}, a.Exports)
	assert.Equal(t, []string{"./b.js", "./a.js"}, a.Imports) // source order
	assert.Equal(t, []string{"JSON", "bar", "baz", "foo"}, a.Globals)
	assert.Equal(t, []string{"JSON", "baz", "foo"}, a.GlobalsRead)
	assert.Equal(t, []string{"bar", "baz"}, a.GlobalsWritten)
	assert.False(t, a.UsesEval)
	assert.False(t, a.UsesFunctionCtor)
	assert.False(t, a.UsesDynamicImport)
	assert.False(t, a.UsesImportMeta)
	assert.False(t, a.UsesAsync)
	assert.False(t, a.UsesGenerators)
	assert.False(t, a.UsesWith)
	assert.Equal(t, 4, a.FunctionCount) // module + zeta + Math.max + inner
	assert.Positive(t, a.InstructionCount)
	assert.GreaterOrEqual(t, a.BytecodeWords, a.InstructionCount)
	assert.Positive(t, a.ConstantCount)
	assert.Equal(t, 0, a.RegExpCount)
	assert.Positive(t, a.MaxRegs)
	assert.GreaterOrEqual(t, a.MaxLine, 19)
}

func TestAnalyzeCapabilities(t *testing.T) {
	t.Run("direct_eval", func(t *testing.T) {
		fn := compileModule(t, `export function f(s) { return eval(s); }`)
		a := bytecode.Analyze(fn)
		assert.True(t, a.UsesEval)
		assert.False(t, a.UsesFunctionCtor)
	})

	t.Run("indirect_eval", func(t *testing.T) {
		fn := compileModule(t, `export function f(s) { const e = eval; return e(s); }`)
		a := bytecode.Analyze(fn)
		assert.True(t, a.UsesEval)
		assert.Contains(t, a.GlobalsRead, "eval")
	})

	t.Run("shadowed_eval_and_function_not_flagged", func(t *testing.T) {
		fn := compileModule(t, `
			export function f() {
				const Function = 2;
				return Function;
			}
		`)
		a := bytecode.Analyze(fn)
		assert.False(t, a.UsesEval)
		assert.False(t, a.UsesFunctionCtor)
		assert.Empty(t, a.Globals)

		// In sloppy script, `eval` can be bound as a local parameter/var.
		sfn := compileScript(t, `
			function g(eval, Function) {
				return eval + Function;
			}
		`)
		sa := bytecode.Analyze(sfn)
		assert.False(t, sa.UsesEval)
		assert.False(t, sa.UsesFunctionCtor)
	})

	t.Run("function_constructor", func(t *testing.T) {
		fn := compileModule(t, `export function f() { return new Function("return 1")(); }`)
		a := bytecode.Analyze(fn)
		assert.True(t, a.UsesFunctionCtor)
		assert.False(t, a.UsesEval)
		assert.Contains(t, a.GlobalsRead, "Function")
	})

	t.Run("dynamic_import_and_import_meta", func(t *testing.T) {
		fn := compileModule(t, `
			export function load(p) { return import(p); }
			export function meta() { return import.meta.url; }
		`)
		a := bytecode.Analyze(fn)
		assert.True(t, a.UsesDynamicImport)
		assert.True(t, a.UsesImportMeta)
	})

	t.Run("async_and_tla", func(t *testing.T) {
		fn1 := compileModule(t, `export async function f() { return await 1; }`)
		assert.True(t, bytecode.Analyze(fn1).UsesAsync)
		assert.False(t, bytecode.Analyze(fn1).UsesGenerators)

		fn2 := compileModule(t, `export const v = await Promise.resolve(1);`)
		assert.True(t, bytecode.Analyze(fn2).UsesAsync)
	})

	t.Run("generators_and_async_generators", func(t *testing.T) {
		fn1 := compileModule(t, `export function* g() { yield 1; }`)
		a1 := bytecode.Analyze(fn1)
		assert.True(t, a1.UsesGenerators)
		assert.False(t, a1.UsesAsync)

		fn2 := compileModule(t, `export async function* ag() { yield await 1; }`)
		a2 := bytecode.Analyze(fn2)
		assert.True(t, a2.UsesGenerators)
		assert.True(t, a2.UsesAsync)
	})

	t.Run("with_and_sloppy_global_ops", func(t *testing.T) {
		fn := compileScript(t, `
			with (obj) {
				a = b;
			}
			delete doomedGlobal;
			{
				function annexBFn() {}
			}
		`)
		a := bytecode.Analyze(fn)
		assert.True(t, a.UsesWith)
		assert.Contains(t, a.GlobalsRead, "obj")
		assert.Contains(t, a.GlobalsRead, "b")
		assert.Contains(t, a.GlobalsWritten, "a")
		assert.Contains(t, a.GlobalsWritten, "doomedGlobal")
		assert.Contains(t, a.GlobalsWritten, "annexBFn")
	})

	t.Run("strict_resolve_global_and_set_global_ref", func(t *testing.T) {
		fn := compileModule(t, `export function f(g) { targetGlobal = g(); }`)
		a := bytecode.Analyze(fn)
		assert.Equal(t, []string{"targetGlobal"}, a.Globals)
		assert.Equal(t, []string{"targetGlobal"}, a.GlobalsRead)
		assert.Equal(t, []string{"targetGlobal"}, a.GlobalsWritten)
	})

	t.Run("regexp_and_handler_metrics", func(t *testing.T) {
		fn := compileModule(t, `
			const r1 = /abc/g;
			export function match(s) {
				try {
					try {
						return s.match(/def/i) || r1.test(s);
					} catch (e) {
						return /ghi/.test(s);
					}
				} finally {
					console.log(s);
				}
			}
		`)
		a := bytecode.Analyze(fn)
		assert.Equal(t, 3, a.RegExpCount)
		assert.GreaterOrEqual(t, a.MaxHandlers, 2)
		assert.Equal(t, []string{"console"}, a.Globals)
		assert.Equal(t, []string{"console"}, a.GlobalsRead)
		assert.Empty(t, a.GlobalsWritten)
	})
}
