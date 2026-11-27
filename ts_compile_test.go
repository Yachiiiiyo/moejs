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
