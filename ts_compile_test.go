package moejs_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Yachiiiiyo/moejs"
)

func TestCompileTSRuntimeFeatures(t *testing.T) {
	src := `
import type { NonExistent } from "./never-loaded-types";

type Pair<A, B> = readonly [A, B];
interface Greeter<T = string> {
  greet(target: T): string;
}

declare const NEVER_EMITTED: number;

function add(a: number, b: number): number;
function add(a: string, b: string): string;
function add(a: number | string, b: number | string): number | string {
  return (a as any) + (b as any);
}

export function withThis(this: { base: number }, a: number, b?: number, c: number = 10): number {
  return this.base + a + (b ?? 0) + c;
}

class Base {
  kept = 42;
}

abstract class AbstractGreeter extends Base implements Greeter<string> {
  declare kept: number;
  abstract prefix: string;
  public readonly tag = "ok" as const;
  abstract greet(target: string): string;
}

class LoudGreeter extends AbstractGreeter {
  public prefix: string = "HELLO";
  public override greet(target: string): string {
    return ` + "`${this.prefix}, ${target}!`" + `;
  }
}

const identity = <T>(x: T): T => x;
const identityTrailing = <T,>(x: T) => x;
const asyncIdentity = async <T>(x: T): Promise<T> => x;

function tag<T>(parts: TemplateStringsArray, val: T): string {
  return parts[0] + String(val) + parts[1];
}

export async function run(): Promise<Record<string, unknown>> {
  const m: Map<string, Array<number>> = new Map<string, Array<number>>();
  m.set("nums", [1, 2, 3]);
  const maybeFn: (<T>(x: T) => T) | null = identity;
  const g = new LoudGreeter();
  const obj = { count: 5 } satisfies Record<string, number>;
  const a = 1, b = 2, c = 3, d = 1;
  return {
    sumNum: add(2, 3),
    sumStr: add("a", "b"),
    thisLen: withThis.length,
    thisCall: withThis.call({ base: 100 }, 5),
    kept: g.kept,
    greet: g.greet("TS"),
    id1: identity<Array<number>>([7, 8]).length,
    id2: identityTrailing<number>(9),
    id3: await asyncIdentity<string>("async-ok"),
    optCall: maybeFn?.<string>("opt-ok"),
    tagged: tag<number>` + "`[${99}]`" + `,
    mapSize: m.get("nums")!.length,
    satisfiesVal: obj.count,
    cmp1: a < b && c > d,
    cmp2: a < b > 0,
  };
}

export { Pair, Greeter, NEVER_EMITTED };
`
	mod, err := moejs.CompileTS("features.ts", src)
	require.NoError(t, err)
	assert.Nil(t, mod.Requests(), "import type must not emit requests")
	assert.Equal(t, []string{"run", "withThis"}, mod.Exports())

	rt := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt.Load(mod))

	hook, err := mod.Hook("run")
	require.NoError(t, err)
	res, err := rt.Call(hook)
	require.NoError(t, err)
	state, val, ok := moejs.PromiseResult(res)
	require.True(t, ok, "async function must return a Promise")
	require.Equal(t, moejs.PromiseFulfilled, state)
	got, err := rt.ToGo(val)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"sumNum":       int64(5),
		"sumStr":       "ab",
		"thisLen":      int64(2),
		"thisCall":     int64(115),
		"kept":         int64(42),
		"greet":        "HELLO, TS!",
		"id1":          int64(2),
		"id2":          int64(9),
		"id3":          "async-ok",
		"optCall":      "opt-ok",
		"tagged":       "[99]",
		"mapSize":      int64(3),
		"satisfiesVal": int64(5),
		"cmp1":         true,
		"cmp2":         true,
	}, got)
}

func TestCompileScriptTS(t *testing.T) {
	script, err := moejs.CompileScriptTS("calc.ts", `
		interface Item { value: number }
		type Sum = (xs: readonly Item[]) => number;
		const sum: Sum = (xs) => xs.reduce((acc: number, it: Item): number => acc + it.value, 0);
		sum([{ value: 10 }, { value: 32 }] as const);
	`)
	require.NoError(t, err)
	assert.Equal(t, "calc.ts", script.Name())

	rt := moejs.NewRuntime(moejs.Options{})
	val, err := rt.RunScript(script)
	require.NoError(t, err)
	goVal, err := rt.ToGo(val)
	require.NoError(t, err)
	assert.Equal(t, int64(42), goVal)
}

func TestCompileTSSourcePositionsAndStackTrace(t *testing.T) {
	src := `import type { Foo } from "./types";

interface A {
  x: number;
  y: string;
}

type B = Map<string, Array<number>>;

export function boom(v: Foo | A | B): never {
  const x: number = 1;
  throw new Error("ts-boom");
}

export function describe(a: number, b?: string): string {
  return String(a) + (b ?? "");
}

export function describeSource(): string {
  return describe.toString();
}
`
	mod, err := moejs.CompileTS("plugin.ts", src)
	require.NoError(t, err)

	rt := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt.Load(mod))

	// Runtime Error.stack must point to exact original TypeScript file & line (line 12).
	boomHook, err := mod.Hook("boom")
	require.NoError(t, err)
	_, err = rt.Call(boomHook)
	var exc *moejs.Exception
	require.ErrorAs(t, err, &exc)
	stackVal, err := rt.Get(exc.Value, "stack")
	require.NoError(t, err)
	stackStr, err := rt.ToGo(stackVal)
	require.NoError(t, err)
	assert.Contains(t, stackStr, "plugin.ts:12:")
	assert.Contains(t, rt.StackTrace(exc), "plugin.ts:12:")

	// Function.prototype.toString() must return original TS source slice (both module and script).
	descSrcHook, err := mod.Hook("describeSource")
	require.NoError(t, err)
	modSrcVal, err := rt.Call(descSrcHook)
	require.NoError(t, err)
	modSrc, err := rt.ToGo(modSrcVal)
	require.NoError(t, err)
	assert.Equal(t, "function describe(a: number, b?: string): string {\n  return String(a) + (b ?? \"\");\n}", modSrc)

	s, err := moejs.CompileScriptTS("inspect.ts", `
		function sample(a: number, b?: string): number { return a; }
		sample.toString();
	`)
	require.NoError(t, err)
	toStrVal, err := rt.RunScript(s)
	require.NoError(t, err)
	toStr, err := rt.ToGo(toStrVal)
	require.NoError(t, err)
	assert.Equal(t, "function sample(a: number, b?: string): number { return a; }", toStr)
}

func TestCompileTSUnsupportedSyntaxErrors(t *testing.T) {
	tests := []struct {
		name    string
		src     string
		script  bool
		line    int
		col     int
		contain string
	}{
		{"enum", "type A = number;\nenum E { A, B }", false, 2, 1, "enum"},
		{"const enum", "const enum E { A }", false, 1, 1, "enum"},
		{"namespace", "namespace N { export const x = 1; }", false, 1, 1, "namespace"},
		{"param prop", "class C {\n  constructor(public x: number) {}\n}", false, 2, 15, "parameter properties"},
		{"import equals", `import x = require("mod");`, false, 1, 1, "import ="},
		{"export equals", `export = 1;`, false, 1, 1, "export ="},
		{"script enum", "enum E { A }", true, 1, 1, "enum"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			if tt.script {
				_, err = moejs.CompileScriptTS("err.ts", tt.src)
			} else {
				_, err = moejs.CompileTS("err.ts", tt.src)
			}
			var se *moejs.SyntaxError
			require.ErrorAs(t, err, &se)
			assert.Equal(t, "err.ts", se.File)
			assert.Equal(t, tt.line, se.Line)
			assert.Equal(t, tt.col, se.Column)
			assert.Contains(t, se.Message, tt.contain)
		})
	}
}

func TestCompileTSLinkAndImportElision(t *testing.T) {
	// Entry imports a value from "./dep" and a value-syntax type from "./ghost" (which doesn't exist).
	// Because the type import is elided, Link must NEVER ask to resolve "./ghost".
	dep, err := moejs.CompileTS("dep.ts", `
		export type Secret = { n: number };
		export function double(n: number): number { return n * 2; }
	`)
	require.NoError(t, err)

	entry, err := moejs.CompileTS("entry.ts", `
		import { Secret, double } from "./dep";
		import { GhostType } from "./ghost";
		import type { AlsoGhost } from "./ghost2";
		export function compute(x: number): number {
			const s: Secret = { n: x as GhostType as number };
			const y: AlsoGhost = s.n as any;
			return double(y as number);
		}
	`)
	require.NoError(t, err)
	assert.Equal(t, []string{"./dep"}, entry.Requests())

	linked, err := moejs.Link(entry, func(_ moejs.Referrer, spec string) (*moejs.Module, error) {
		require.Equal(t, "./dep", spec)
		return dep, nil
	})
	require.NoError(t, err)

	rt := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt.Load(linked))
	hook, err := linked.Hook("compute")
	require.NoError(t, err)
	res, err := rt.Call(hook, moejs.Int(21))
	require.NoError(t, err)
	v, err := rt.ToGo(res)
	require.NoError(t, err)
	assert.Equal(t, int64(42), v)
}

func TestCompileTSLinkCycleEarlyExports(t *testing.T) {
	// Import-free TS module called early from a cyclic graph must still work via EarlyExports.
	leaf, err := moejs.CompileTS("leaf.ts", `
		import type { T } from "./types";
		let val: number = 99 as T as number;
		export function getVal(): number { return val; }
	`)
	require.NoError(t, err)
	assert.Nil(t, leaf.Requests())

	bMod, err := moejs.CompileTS("b.ts", `
		import { callLeaf } from "./a";
		export let earlyErr: string = "";
		try { callLeaf(); } catch (e: unknown) { earlyErr = (e as Error).name; }
	`)
	require.NoError(t, err)

	aMod, err := moejs.CompileTS("a.ts", `
		import { earlyErr } from "./b";
		import { getVal } from "./leaf";
		export function callLeaf(): number { return getVal(); }
		export function result(): { earlyErr: string; after: number } {
			return { earlyErr, after: getVal() };
		}
	`)
	require.NoError(t, err)

	mods := map[string]*moejs.Module{"./a": aMod, "./b": bMod, "./leaf": leaf}
	linked, err := moejs.Link(aMod, func(_ moejs.Referrer, spec string) (*moejs.Module, error) {
		return mods[spec], nil
	})
	require.NoError(t, err)

	rt := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt.Load(linked))
	hook, err := linked.Hook("result")
	require.NoError(t, err)
	res, err := rt.Call(hook)
	require.NoError(t, err)
	v, err := rt.ToGo(res)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"earlyErr": "ReferenceError", "after": int64(99)}, v)
}

func TestCompileTSLinkedImportMetaInCycle(t *testing.T) {
	// Pre-linking an import-free TS module that uses import.meta / import()
	// must preserve its TS mode when subsequently linked into a cyclic graph.
	leaf, err := moejs.CompileTS("leaf.ts", `
		let val: number = 99;
		export function getVal(): number { return val; }
		export const meta: any = import.meta;
	`)
	require.NoError(t, err)
	assert.Nil(t, leaf.Requests())

	linkedLeaf, err := moejs.Link(leaf, nil)
	require.NoError(t, err)

	bMod, err := moejs.CompileTS("b.ts", `
		import { callLeaf } from "./a";
		export let earlyErr: string = "";
		try { callLeaf(); } catch (e: unknown) { earlyErr = (e as Error).name; }
	`)
	require.NoError(t, err)

	aMod, err := moejs.CompileTS("a.ts", `
		import { earlyErr } from "./b";
		import { getVal } from "./leaf";
		export function callLeaf(): number { return getVal(); }
		export function result(): { earlyErr: string; after: number } {
			return { earlyErr, after: getVal() };
		}
	`)
	require.NoError(t, err)

	mods := map[string]*moejs.Module{"./a": aMod, "./b": bMod, "./leaf": linkedLeaf}
	linked, err := moejs.Link(aMod, func(_ moejs.Referrer, spec string) (*moejs.Module, error) {
		return mods[spec], nil
	})
	require.NoError(t, err)

	rt := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt.Load(linked))
	hook, err := linked.Hook("result")
	require.NoError(t, err)
	res, err := rt.Call(hook)
	require.NoError(t, err)
	v, err := rt.ToGo(res)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"earlyErr": "ReferenceError", "after": int64(99)}, v)

	// Also verify dynamic import() leaf pre-linked with Link(leaf2, nil).
	leaf2, err := moejs.CompileTS("leaf2.ts", `
		let val: number = 77;
		export function getVal(): number { return val; }
		export function dyn(s: string): Promise<unknown> { return import(s); }
	`)
	require.NoError(t, err)
	linkedLeaf2, err := moejs.Link(leaf2, nil)
	require.NoError(t, err)
	mods2 := map[string]*moejs.Module{"./a": aMod, "./b": bMod, "./leaf": linkedLeaf2}
	linked2, err := moejs.Link(aMod, func(_ moejs.Referrer, spec string) (*moejs.Module, error) {
		return mods2[spec], nil
	})
	require.NoError(t, err)
	rt2 := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt2.Load(linked2))
	hook2, err := linked2.Hook("result")
	require.NoError(t, err)
	res2, err := rt2.Call(hook2)
	require.NoError(t, err)
	v2, err := rt2.ToGo(res2)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"earlyErr": "ReferenceError", "after": int64(77)}, v2)
}

func TestCompileTSAuditRegressionsRuntime(t *testing.T) {
	t.Run("accessor rejected", func(t *testing.T) {
		_, err := moejs.CompileTS("acc.ts", `class C { accessor x: number = 1; }`)
		var se *moejs.SyntaxError
		require.ErrorAs(t, err, &se)
		assert.Contains(t, se.Message, "accessor")
	})

	t.Run("class modifiers ASI, static static, eatTSGt, async as, arrow defaults, keyof arithmetic", func(t *testing.T) {
		src := `
			class A {
				readonly
				x = 1
			}
			class B {
				declare
				x = 2
			}
			class C {
				static static
				x = 3
			}
			class D {
				readonly
				*gen() { yield 7; }
			}
			function id<T>(v: T): T { return v; }
			const async: any = 42;
			const a: any = 10;
			const m = new Map<string, number>([["k", 5]]);
			type keyof = number;
			type readonly = number;

			const fArrow1 = (n: number): Array<number>=> [n];
			const fArrow2 = (n: number): Map<string, Array<number>>=> new Map([["a", [n]]]);
			const fDef1 = (x: number = a! / 2) => x;
			const fDef2 = (fn: any = <T, U>(p: T, q: U) => p) => fn(11, 22);
			const fDef3 = (x: any = <Map<string, number>>m) => x.get("k");
			const fDef4 = (x: any = function(cond: boolean, s: string) { if (cond) /}/.test(s); return 42; }) => x(true, "}");
			const fDef5 = (x: string = ` + "`${/}`/}`" + `) => x;
			const inst = id<number>
			let g = 13

			export async function run(): Promise<Record<string, unknown>> {
				const fa1 = async as => as + 1;
				const fa2 = async satisfies => satisfies + 2;
				return {
					aHasReadonly: Object.hasOwn(new A(), "readonly"),
					aX: new A().x,
					bHasDeclare: Object.hasOwn(new B(), "declare"),
					bX: new B().x,
					cStaticStatic: Object.hasOwn(C, "static"),
					cStaticX: Object.hasOwn(C, "x"),
					cInstX: new C().x,
					dHasReadonly: Object.hasOwn(new D(), "readonly"),
					dGen: new D().gen().next().value,
					gtArrow1: fArrow1(9)[0],
					gtArrow2: fArrow2(8).get("a")![0],
					gtStrictEq: (10 as Array<number>===10),
					gtEq: (10 as Array<number>==10),
					gtFnEq: (id<Array<number>>===id),
					gtUShr: ((16 as any) as Array<number>>>>1),
					gtUShr2: ((16 as any) as Map<string, Array<number>>>>>1),
					asyncAs: async as number,
					asyncSat: async satisfies number,
					asyncAsArrow: await fa1(41),
					asyncSatArrow: await fa2(40),
					def1: fDef1(),
					def2: fDef2(),
					def3: fDef3(),
					def4: fDef4(),
					def5: fDef5(),
					instLet: inst(g),
					keyofPlus: a as keyof + 1,
					readonlyMinus: a as readonly - 1,
				};
			}
		`
		mod, err := moejs.CompileTS("reg.ts", src)
		require.NoError(t, err)
		rt := moejs.NewRuntime(moejs.Options{})
		require.NoError(t, rt.Load(mod))
		hook, err := mod.Hook("run")
		require.NoError(t, err)
		res, err := rt.Call(hook)
		require.NoError(t, err)
		state, val, ok := moejs.PromiseResult(res)
		require.True(t, ok)
		require.Equal(t, moejs.PromiseFulfilled, state)
		got, err := rt.ToGo(val)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{
			"aHasReadonly":  true,
			"aX":            int64(1),
			"bHasDeclare":   true,
			"bX":            int64(2),
			"cStaticStatic": true,
			"cStaticX":      false,
			"cInstX":        int64(3),
			"dHasReadonly":  true,
			"dGen":          int64(7),
			"gtArrow1":      int64(9),
			"gtArrow2":      int64(8),
			"gtStrictEq":    true,
			"gtEq":          true,
			"gtFnEq":        true,
			"gtUShr":        int64(8),
			"gtUShr2":       int64(8),
			"asyncAs":       int64(42),
			"asyncSat":      int64(42),
			"asyncAsArrow":  int64(42),
			"asyncSatArrow": int64(42),
			"def1":          int64(5),
			"def2":          int64(11),
			"def3":          int64(5),
			"def4":          int64(42),
			"def5":          "/}`/",
			"instLet":       int64(13),
			"keyofPlus":     int64(11),
			"readonlyMinus": int64(9),
		}, got)
	})

	t.Run("export { type as as } and import { type as as } at runtime", func(t *testing.T) {
		exporter, err := moejs.CompileTS("exp.ts", `
			const type = 77;
			export { type as as };
		`)
		require.NoError(t, err)
		assert.Equal(t, []string{"as"}, exporter.Exports())

		srcMod, err := moejs.CompileTS("src.ts", `
			export const type = 88;
		`)
		require.NoError(t, err)

		importer, err := moejs.CompileTS("imp.ts", `
			import { type as as } from "./src";
			export function val(): number { return as; }
		`)
		require.NoError(t, err)
		linked, err := moejs.Link(importer, func(_ moejs.Referrer, spec string) (*moejs.Module, error) {
			require.Equal(t, "./src", spec)
			return srcMod, nil
		})
		require.NoError(t, err)

		rt := moejs.NewRuntime(moejs.Options{})
		require.NoError(t, rt.Load(linked))
		h, err := linked.Hook("val")
		require.NoError(t, err)
		v, err := rt.Call(h)
		require.NoError(t, err)
		gv, err := rt.ToGo(v)
		require.NoError(t, err)
		assert.Equal(t, int64(88), gv)
	})

	t.Run("export {} from side-effect executes even when imports are elided", func(t *testing.T) {
		sideEffect, err := moejs.CompileTS("se.ts", `
			(globalThis as any).__seRan = true;
		`)
		require.NoError(t, err)

		entry, err := moejs.CompileTS("entry.ts", `
			import { Unused } from "./unused";
			export {} from "./se";
			export type T = Unused;
			export function ran(): boolean { return Boolean((globalThis as any).__seRan); }
		`)
		require.NoError(t, err)
		assert.Equal(t, []string{"./se"}, entry.Requests())

		linked, err := moejs.Link(entry, func(_ moejs.Referrer, spec string) (*moejs.Module, error) {
			require.Equal(t, "./se", spec)
			return sideEffect, nil
		})
		require.NoError(t, err)

		rt := moejs.NewRuntime(moejs.Options{})
		require.NoError(t, rt.Load(linked))
		h, err := linked.Hook("ran")
		require.NoError(t, err)
		v, err := rt.Call(h)
		require.NoError(t, err)
		gv, err := rt.ToGo(v)
		require.NoError(t, err)
		assert.Equal(t, true, gv)
	})

	t.Run("declare const + export default exports runtime global", func(t *testing.T) {
		mod, err := moejs.CompileTS("host.ts", `
			declare const HOST_VAL: number;
			export default HOST_VAL;
		`)
		require.NoError(t, err)
		assert.Equal(t, []string{"default"}, mod.Exports())

		rt := moejs.NewRuntime(moejs.Options{})
		require.NoError(t, rt.SetGlobal("HOST_VAL", moejs.Int(1234)))
		require.NoError(t, rt.Load(mod))
		def, ok := rt.Export("default")
		require.True(t, ok)
		gv, err := rt.ToGo(def)
		require.NoError(t, err)
		assert.Equal(t, int64(1234), gv)
	})

	t.Run("ternary and switch arrows execute accurately", func(t *testing.T) {
		mod, err := moejs.CompileTS("ternary_arrow.ts", `
			export function run(cond: boolean): Record<string, unknown> {
				const a = 10;
				const f1 = cond ? (a) : b => b + 1;
				const f2 = cond ? (a): number => a + 1 : 0;
				const f3 = cond ? <number>(a) : b => b + 2;
				let sw = 0;
				switch (a) {
					case (a): b => b; sw = 42; break;
				}
				return {
					t1Val: typeof f1 === "function" ? f1(5) : f1,
					t2Val: typeof f2 === "function" ? f2(5) : f2,
					t3Val: typeof f3 === "function" ? f3(5) : f3,
					sw,
				};
			}
		`)
		require.NoError(t, err)
		rt := moejs.NewRuntime(moejs.Options{})
		require.NoError(t, rt.Load(mod))
		h, err := mod.Hook("run")
		require.NoError(t, err)

		resTrue, err := rt.Call(h, moejs.Bool(true))
		require.NoError(t, err)
		gTrue, err := rt.ToGo(resTrue)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"t1Val": int64(10), "t2Val": int64(6), "t3Val": int64(10), "sw": int64(42)}, gTrue)

		resFalse, err := rt.Call(h, moejs.Bool(false))
		require.NoError(t, err)
		gFalse, err := rt.ToGo(resFalse)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"t1Val": int64(6), "t2Val": int64(0), "t3Val": int64(7), "sw": int64(42)}, gFalse)
	})

	t.Run("wrapped export default with same name as interface preserves runtime export", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{"parenthesized", "interface Foo { a: number }\nexport default (Foo);"},
			{"as any", "interface Foo { a: number }\nexport default Foo as any;"},
			{"satisfies any", "interface Foo { a: number }\nexport default Foo satisfies any;"},
			{"non-null", "interface Foo { a: number }\nexport default Foo!;"},
			{"angle", "interface Foo { a: number }\nexport default <any>Foo;"},
			{"instantiation", "interface Foo { a: number }\nexport default Foo<number>;"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				mod, err := moejs.CompileTS("wrap.ts", tc.src)
				require.NoError(t, err)
				assert.Equal(t, []string{"default"}, mod.Exports())

				rt := moejs.NewRuntime(moejs.Options{})
				require.NoError(t, rt.SetGlobal("Foo", moejs.Int(99)))
				require.NoError(t, rt.Load(mod))
				def, ok := rt.Export("default")
				require.True(t, ok)
				gv, err := rt.ToGo(def)
				require.NoError(t, err)
				assert.Equal(t, int64(99), gv)
			})
		}
	})

	t.Run("CompileTS and CompileScriptTS preserve callee descriptions in TypeError", func(t *testing.T) {
		mod, err := moejs.CompileTS("callee.ts", `
			const obj: { foo?: () => void } = {};
			export function run(): void {
				(obj as any).foo();
			}
			export function runDirect(): void {
				obj.foo!();
			}
		`)
		require.NoError(t, err)
		rt := moejs.NewRuntime(moejs.Options{})
		require.NoError(t, rt.Load(mod))

		h1, err := mod.Hook("run")
		require.NoError(t, err)
		_, err = rt.Call(h1)
		var exc1 *moejs.Exception
		require.ErrorAs(t, err, &exc1)
		assert.Contains(t, exc1.Error(), "obj.foo is not a function")

		h2, err := mod.Hook("runDirect")
		require.NoError(t, err)
		_, err = rt.Call(h2)
		var exc2 *moejs.Exception
		require.ErrorAs(t, err, &exc2)
		assert.Contains(t, exc2.Error(), "obj.foo is not a function")

		sc, err := moejs.CompileScriptTS("callee_script.ts", `
			const obj: { bar?: () => void } = {};
			obj.bar!();
		`)
		require.NoError(t, err)
		_, err = rt.RunScript(sc)
		var exc3 *moejs.Exception
		require.ErrorAs(t, err, &exc3)
		assert.Contains(t, exc3.Error(), "obj.bar is not a function")
	})
}

func TestCompileTSRealXLyraPlugins(t *testing.T) {
	baseDir := "/Users/nanako/WorkSpace/Yachiyo/xlyra-plugins"
	if _, err := os.Stat(baseDir); err != nil {
		t.Skipf("real xLyra plugins directory not present on disk: %v", err)
	}

	plugins := []string{
		"quota-auto-reset",
		"site-balance-alert",
		"workbuddy",
		"qoder",
		"pii-redact",
	}

	for _, name := range plugins {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(baseDir, name, "src", "index.ts")
			data, err := os.ReadFile(path)
			if os.IsNotExist(err) {
				t.Skipf("plugin source not found: %s", path)
			}
			require.NoError(t, err)

			mod, err := moejs.CompileTS(name+"/src/index.ts", string(data))
			require.NoError(t, err, "failed to CompileTS real plugin %s", name)
			assert.Nil(t, mod.Requests(), "real plugin %s should have all import-type requests stripped", name)
			assert.Contains(t, mod.Exports(), "meta")

			// Verify the compiled module also loads cleanly in a Runtime!
			rt := moejs.NewRuntime(moejs.Options{})
			require.NoError(t, rt.Load(mod), "failed to Load compiled TS plugin %s", name)
			metaVal, ok := rt.Export("meta")
			require.True(t, ok)
			metaGo, err := rt.ToGo(metaVal)
			require.NoError(t, err)
			metaMap, ok := metaGo.(map[string]any)
			require.True(t, ok)
			assert.NotEmpty(t, strings.TrimSpace(metaMap["id"].(string)))

			// Execute exported handle() on quota-auto-reset to prove stripped TS runs accurately.
			if name == "quota-auto-reset" {
				handleHook, err := mod.Hook("handle")
				require.NoError(t, err)
				ctxVal, err := rt.FromGo(map[string]any{
					"now":    int64(2000000000000),
					"inputs": map[string]any{"keys": []any{map[string]any{"id": "key-1"}}, "resetOnRecovery": true},
				})
				require.NoError(t, err)
				evVal, err := rt.FromGo(map[string]any{
					"previous": map[string]any{"weekly": map[string]any{"reset_at": int64(1999999000000), "remaining_percent": 10}},
					"current":  map[string]any{"weekly": map[string]any{"reset_at": int64(2000600000000), "remaining_percent": 100}},
				})
				require.NoError(t, err)
				outVal, err := rt.Call(handleHook, ctxVal, evVal)
				require.NoError(t, err)
				outGo, err := rt.ToGo(outVal)
				require.NoError(t, err)
				outMap := outGo.(map[string]any)
				actions := outMap["actions"].([]any)
				require.Len(t, actions, 1)
				assert.Equal(t, "apikey.reset_usage", actions[0].(map[string]any)["type"])
				assert.Equal(t, "key-1", actions[0].(map[string]any)["target"])
			}
		})
	}
}
