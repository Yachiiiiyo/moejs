package syntax

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parseModuleTS(t *testing.T, src string) *Module {
	t.Helper()
	m, err := ParseModuleTS("test.ts", src, Options{})
	require.NoError(t, err, "source:\n%s", src)
	return m
}

func parseScriptTS(t *testing.T, src string) *Script {
	t.Helper()
	s, err := ParseScriptTS("test.ts", src, Options{})
	require.NoError(t, err, "source:\n%s", src)
	return s
}

func TestTSDisabledByDefault(t *testing.T) {
	// Plain JS parsing must still reject TypeScript syntax when Options.TypeScript is false.
	cases := []string{
		`const x: number = 1;`,
		`interface Foo { a: number }`,
		`type Alias = string;`,
		`const x = y as number;`,
		`const x = y!;`,
		`function f<T>(x: T): T { return x; }`,
	}
	for _, src := range cases {
		_, err := ParseModule("test.js", src, Options{})
		assert.Error(t, err, "plain JS should reject: %s", src)
	}
}

func TestTSTypeGrammar(t *testing.T) {
	tests := []struct {
		name string
		src  string
	}{
		{"primitives and keywords", `
			let a: any;
			let b: unknown;
			let c: never;
			let d: void;
			let e: undefined;
			let f: null;
			let g: boolean;
			let h: number;
			let i: string;
			let j: symbol;
			let k: bigint;
			let l: object;
			let m: unique symbol;
			function f1(this: object): this { return this; }
		`},
		{"literals and template literal types", `
			type S = "hello" | 'world';
			type N = 42 | 3.14 | -1 | +2;
			type BI = 100n | -200n;
			type B = true | false;
			type T0 = ` + "`plain`" + `;
			type T1<T extends string> = ` + "`prefix_${T}_suffix`" + `;
			type T2<K extends string> = ` + "`outer_${`inner_${K extends string ? Uppercase<K> : never}`}_end`" + `;
			type T3 = ` + "`${Record<string, number> extends infer R ? keyof R : never}`" + `;
			const x: T1<"ok"> = "prefix_ok_suffix";
		`},
		{"type refs, qualified names, import types, typeof", `
			const obj = { a: { b: 1 } };
			type A = Foo;
			type B = A.B.C<string, number>;
			type C = import("mod").Foo<number>;
			type D = import("mod", { with: { type: "json" } }).Bar;
			type E = typeof obj;
			type F = typeof obj.a.b;
			type G = typeof fn<string>;
			type H = typeof import("mod").default;
			type I = keyof typeof obj;
		`},
		{"type operators, unions, intersections, conditionals, infer", `
			type U = | string | number | boolean;
			type I = & { a: number } & { b: string };
			type K<T> = keyof T;
			type R<T> = readonly T[];
			type RT = readonly [number, string];
			type Cond<T> =
				T
					extends Array<infer U extends string | number>
					? U
					: T extends (...args: any[]) => infer Ret
						? Ret
						: never;
			type Pred1 = (x: unknown) => x is string;
			type Pred2 = (x: unknown) => asserts x is string;
			type Pred3 = (x: unknown) => asserts x;
			type Pred4 = (this: any) => this is { ok: true };
		`},
		{"postfix types and ASI before bracket", `
			type A = string[];
			type B = number[][];
			type C = { a: number; b: string }["a"];
			type D = [1, 2, 3][number];
			type E = (string | number)[];
			type F = ((x: number) => void)[];
			interface WithASI {
				a: Foo
				[k: string]: number
			}
			interface WithGenericCallASI {
				x: Foo
				<T>(y: T): T
			}
		`},
		{"function and constructor types", `
			type F0 = () => void;
			type F1 = (a: number, b?: string, ...rest: boolean[]) => number;
			type F2 = <T>(x: T) => T;
			type F3 = <const in out T extends readonly string[] = []>(x: T) => T;
			type F4 = new (x: number) => object;
			type F5 = new <T>(x: T) => Box<T>;
			type F6 = abstract new () => Base;
			type F7 = ({ a, b }: { a: number; b: string }, [c]: [number]) => void;
			type F8 = Box<<T>(x: T) => T>;
		`},
		{"object, mapped, index, call, construct, accessor literal types", `
			type Obj = {
				readonly [K in keyof T as P]-?: V;
				+readonly [K in keyof U]+?: W,
				[k: string]: unknown
				readonly [i: number]: string;
				a?: number;
				b: string,
				c
				m<T>(x: T): T;
				(x: number): string;
				<T>(x: T): T;
				new (x: string): Obj;
				abstract new (): Obj;
				get val(): number;
				set val(v: number);
				[Symbol.iterator](): Iterator<number>;
				readonly: boolean;
				new: string;
				get: number;
				set: number;
			};
		`},
		{"tuple types named and unnamed", `
			type T1 = [string, number?, ...boolean[]];
			type T2 = [a: string, b?: number, ...rest: readonly string[]];
			type T3 = [default: string, type: number,];
			type T4 = [];
		`},
		{"nested generic closing token splitting >> >>> >= >>= >>>=", `
			const a: Map<string, Array<number>> = new Map();
			const b: Array<Record<string, Map<string, unknown>>> = [];
			const c: Array<number>= [];
			const d: Array<Array<number>>= [];
			const e: Array<Array<Array<number>>>= [];
			type Def<T = Array<number>> = T;
			type Def2<T = Map<string, Array<number>>> = T;
			function id<T>(x: T): T { return x; }
			const r1 = id<Array<number>>([1]);
			const r2 = id<Map<string, Array<number>>>(new Map());
			export { a, b, c, d, e, r1, r2 };
		`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parseModuleTS(t, tt.src)
		})
	}
}

func TestTSDeclarationsAndContextualJS(t *testing.T) {
	// Contextual JS uses of `type`, `declare`, `abstract`, `namespace`, `module` must keep working.
	m := parseModuleTS(t, `
		let type = 1;
		type = 2;
		const a = type as number;
		const b = type satisfies number;
		const c = type as <T>(x: T) => T;
		const declare = () => 1;
		declare();
		const abstract = 3;
		const namespace = 4;
		const module = { exports: 5 };
		module.exports = 6;
		type: for (;;) { break type; }
		export { a, b, c, abstract, namespace, module };
	`)
	assert.Len(t, m.Exports, 6)

	// Sloppy script allows `interface` as a variable when not declaring an interface.
	s := parseScriptTS(t, `
		interface Foo { x: number }
		var interface = 1;
		interface = 2;
		var x: Foo = { x: interface };
	`)
	assert.False(t, s.Strict)

	// Ambient `declare` statements emit zero runtime bindings.
	m = parseModuleTS(t, `
		declare const A: number;
		declare let B: string;
		declare var C: boolean;
		declare function f<T>(x: T): T;
		declare async function af(x: string): Promise<void>;
		declare class Cls<T> extends Base<T> implements I {
			constructor(public x: number);
			abstract m(): void;
			prop: string;
		}
		declare abstract class AbsCls { abstract run(): void; }
		declare type Alias = number;
		declare interface Iface { a: number }
		declare enum E { X, Y = 1 }
		declare const enum CE { Z = "z" }
		declare namespace NS.Sub {
			export const v: number;
			export enum Inner { A }
		}
		declare module "ambient-mod" {
			export = something;
		}
		declare module "shorthand-mod";
		declare global {
			interface Window { custom: ` + "`x_${string}`" + `; }
		}
		export const real = 42;
	`)
	assert.Empty(t, m.Requests)
	assert.Len(t, m.Exports, 1)
	assert.Equal(t, "real", m.Exports[0].Name)
	assert.Len(t, m.Scope.Bindings, 1)
}

func TestTSFunctionOverloadsAndThisParam(t *testing.T) {
	m := parseModuleTS(t, `
		function parse(x: number): number;
		function parse(x: string): string;
		function parse(x: number | string): number | string {
			return x;
		}

		export function exported(a: number): number;
		export function exported(a: string): string;
		export function exported(a: any): any { return a; }

		export default function (x: number): number;
		export default function (x: number | string): number | string { return x; }

		export function withThis(this: { v: number }, a: number, b?: string, c: number = 1): number {
			return this.v + a + c;
		}

		export function onlyThis(this: { v: number }): number {
			return this.v;
		}

		export const obj = {
			get x(this: { _x: number }): number { return this._x; },
			set x(this: { _x: number }, v: number) { this._x = v; },
			generic<T>(x: T): T { return x; },
			async fetch<T>(url: string): Promise<T> { return url as T; },
		};
	`)

	// Check `withThis` stripped `this:` parameter: Params = [a, b, c=1], ParamCount = 3, Length = 2.
	var withThisFn, onlyThisFn *Function
	Inspect(m, func(n Node) bool {
		if fn, ok := n.(*Function); ok && fn.Name != nil {
			switch fn.Name.Name {
			case "withThis":
				withThisFn = fn
			case "onlyThis":
				onlyThisFn = fn
			}
		}
		return true
	})
	require.NotNil(t, withThisFn)
	assert.Equal(t, 3, withThisFn.ParamCount)
	assert.Equal(t, 2, withThisFn.Length)
	require.NotNil(t, onlyThisFn)
	assert.Equal(t, 0, onlyThisFn.ParamCount)
	assert.Equal(t, 0, onlyThisFn.Length)
}

func TestTSArrowsAndDisambiguation(t *testing.T) {
	m := parseModuleTS(t, `
		export const f1 = (x: number, y?: string): number => x;
		export const f2 = async (x: number): Promise<number> => x;
		export const f3 = <T>(x: T): T => x;
		export const f4 = <T,>(x: T) => x;
		export const f5 = async <T extends string>(x: T): Promise<T> => x;
		export const f6 = (x: unknown): x is string => typeof x === "string";
		export const f7 = (this: { a: number }, x: number): number => x;
		export const f8 = ({ a }: { a: number } = { a: 1 }, ...rest: number[]): number => a + rest.length;
		export const f9 = (m = new Map<string, number>(), n = 1 as number): number => n;
		export const f10 = (x = a as Map<string, number>, y = 1) => x;
		export const f11 = (r: RegExp = /a,b/) => r;

		// Ternary disambiguation: (x) followed by : y MUST NOT be misparsed as arrow return type.
		declare const cond: boolean;
		declare const a: any;
		const x = 1, y = 2;
		export const t1 = cond ? (x) : y;
		export const t2 = cond ? (x) : (z: number) => z;
		export const t3 = cond ? (z: number): number => z : (z: number) => z + 1;

		// Comparison vs generic call disambiguation.
		const b = 2, c = 3, d = 4, async = 1;
		export const cmp1 = a < b && c > d;
		export const cmp2 = a < b > c;
		export const cmp3 = a < b >= c;
		export const cmp4 = a < b >> c;
		export const cmp5 = async < 5;
	`)
	assert.NotEmpty(t, m.Exports)
}

func TestTSClasses(t *testing.T) {
	m := parseModuleTS(t, `
		interface Runnable { run(): void }
		interface Named<T> { name: T }
		class Base<T> {
			baseProp: T;
			constructor(v: T) { this.baseProp = v; }
		}
		export abstract class Worker<T extends string> extends Base<T> implements Runnable, Named<T> {
			public static readonly kind: string = "worker";
			protected override baseProp!: T;
			private count?: number = 0;
			readonly #secret: number = 7;
			declare ambientField: number;
			abstract name: T;
			[key: string]: unknown;
			readonly [idx: number]: string;

			// Members named after contextual modifiers.
			readonly: boolean = true;
			override = 1;
			get: number = 2;
			async<U>(x: U): U { return x; }

			constructor(v: T);
			constructor(v: T, extra?: number);
			constructor(v: T, extra?: number) {
				super(v);
				this.count = extra ?? 0;
			}

			abstract run(): void;
			abstract get label(): string;
			abstract set label(v: string);

			public work(x: number): number;
			public work(x: string): string;
			public work(x: number | string): number | string {
				return x;
			}

			static {
				const init: number = 1;
			}
		}
	`)
	require.Len(t, m.Exports, 1)
	var cls *Class
	Inspect(m, func(n Node) bool {
		if c, ok := n.(*Class); ok && c.Name != nil && c.Name.Name == "Worker" {
			cls = c
			return false
		}
		return true
	})
	require.NotNil(t, cls)
	// Verify `declare ambientField` and `abstract name` were stripped completely (no ClassField emitted).
	for _, mem := range cls.Members {
		if id, ok := mem.Key.(*Ident); ok && !mem.Computed {
			assert.NotEqual(t, "ambientField", id.Name, "declare field must be stripped")
			assert.NotEqual(t, "name", id.Name, "abstract field must be stripped")
			assert.NotEqual(t, "run", id.Name, "abstract method must be stripped")
			assert.NotEqual(t, "label", id.Name, "abstract accessor must be stripped")
		}
	}
}

func TestTSExpressionsAndASI(t *testing.T) {
	m := parseModuleTS(t, `
		function fn<T>(x: T): T { return x; }
		function tag<T>(s: TemplateStringsArray, v: T): T { return v; }
		class Box<T> { constructor(public_v?: T) {} }

		const v1 = (1 as number) + (2 as const);
		const v2 = { a: 1 } satisfies Record<string, number>;
		const v3 = (v2 as any)!.a!;
		const v4 = fn<Array<number>>([1, 2]);
		const v5 = fn?.<string>("ok");
		const v6 = new Box<Map<string, number>>(new Map());
		const v7 = new Box<string>;
		const v8 = tag<number>` + "`val=${1}`" + `;
		const v9 = <number>v1;
		const v10 = <const>[1, 2];
		const v11 = fn<string>;

		// [no LineTerminator here] before as / satisfies / !
		let as = 1, satisfies = 2, x = 3, y = 4;
		x
		as = 10
		x
		satisfies = 20
		x
		!y
		const neq = x != y && x !== y;
		export { v1, v2, v3, v4, v5, v6, v7, v8, v9, v10, v11, as, satisfies, neq };
	`)
	assert.Len(t, m.Exports, 14)
}

func TestTSImportsAndExportsElision(t *testing.T) {
	t.Run("explicit type-only imports and exports emit zero requests", func(t *testing.T) {
		m := parseModuleTS(t, `
			import type Foo from "./a";
			import type { Bar, Baz as Qux } from "./b";
			import type * as NS from "./c";
			import { type OnlyA, type OnlyB as B2 } from "./d";
			import type from from "./e";
			export type { Foo, Bar };
			export type { X } from "./f";
			export type * from "./g";
			export type * as All from "./h";
			export { type Foo as F2 };
			export { type Y } from "./i";
			export type Alias = Foo | Bar | Qux | NS.T | OnlyA | B2 | from;
			export interface Iface { a: Alias }
			export const ok: Alias = 1 as any;
		`)
		assert.Empty(t, m.Requests)
		assert.Empty(t, m.Imports)
		assert.Empty(t, m.Reexports)
		assert.Empty(t, m.Stars)
		require.Len(t, m.Exports, 1)
		assert.Equal(t, "ok", m.Exports[0].Name)
	})

	t.Run("mixed type and value specifiers preserve value bindings", func(t *testing.T) {
		m := parseModuleTS(t, `
			import { type A, b, type C as D, type, type as t } from "./m";
			export { type A as A2, b, type, t };
		`)
		require.Len(t, m.Requests, 1)
		assert.Equal(t, "./m", m.Requests[0].Specifier)
		require.Len(t, m.Imports, 3)
		assert.Equal(t, "b", m.Imports[0].Binding.Name)
		assert.Equal(t, "type", m.Imports[1].Binding.Name)
		assert.Equal(t, "t", m.Imports[2].Binding.Name)
		require.Len(t, m.Reexports, 3)
	})

	t.Run("default import named type is preserved when used", func(t *testing.T) {
		m := parseModuleTS(t, `
			import type from "./m";
			export const v = type;
		`)
		require.Len(t, m.Requests, 1)
		assert.Equal(t, "./m", m.Requests[0].Specifier)
		require.Len(t, m.Imports, 1)
		assert.Equal(t, "type", m.Imports[0].Binding.Name)
	})

	t.Run("value-syntax unused import elision and side-effect preservation", func(t *testing.T) {
		m := parseModuleTS(t, `
			import { UnusedType, usedVal } from "./mixed";
			import { OnlyType } from "./types-only";
			import DefType from "./def-type";
			import * as TypesNS from "./ns-type";
			import "./side-effect";
			import {} from "./empty-side-effect";
			import { Shadowed } from "./shadowed";
			import { Reexp } from "./reexp";

			function f(Shadowed: number) { return Shadowed; }
			export const val: OnlyType = (usedVal as DefType) as TypesNS.X;
			export { Reexp, f };
		`)
		var specs []string
		for _, r := range m.Requests {
			specs = append(specs, r.Specifier)
		}
		assert.Equal(t, []string{"./mixed", "./side-effect", "./empty-side-effect", "./reexp"}, specs)
		require.Len(t, m.Imports, 2)
		assert.Equal(t, "usedVal", m.Imports[0].Binding.Name)
		assert.Equal(t, 0, m.Imports[0].Request)
		assert.Equal(t, "Reexp", m.Imports[1].Binding.Name)
		assert.Equal(t, 3, m.Imports[1].Request)
		require.Len(t, m.Reexports, 1)
		assert.Equal(t, 3, m.Reexports[0].Request)
	})

	t.Run("local export elides type-only declarations while keeping merged values", func(t *testing.T) {
		m := parseModuleTS(t, `
			type LocalType = number;
			interface LocalIface { a: string }
			declare const AmbientVar: number;
			import type { ImportedType } from "./types";
			import { type InlineType } from "./types2";

			type Merged = number;
			const Merged = 42;

			export { LocalType, LocalIface, AmbientVar, ImportedType, InlineType, Merged };
		`)
		assert.Empty(t, m.Requests)
		require.Len(t, m.Exports, 1)
		assert.Equal(t, "Merged", m.Exports[0].Name)
	})

	t.Run("export default of type-only identifier is elided", func(t *testing.T) {
		m := parseModuleTS(t, `
			interface OnlyType { a: number }
			export default OnlyType;
		`)
		assert.Empty(t, m.Exports)

		m2 := parseModuleTS(t, `
			interface Both { a: number }
			const Both = { a: 1 };
			export default Both;
		`)
		require.Len(t, m2.Exports, 1)
		assert.Equal(t, "default", m2.Exports[0].Name)
	})

	t.Run("block-scoped type alias does not satisfy module export", func(t *testing.T) {
		_, err := ParseModuleTS("blk.ts", `{ type Inner = number; } export { Inner };`, Options{})
		var se *Error
		require.ErrorAs(t, err, &se)
		assert.Contains(t, se.Message(), "not defined")
	})

	t.Run("value-syntax import paired with export type is completely elided", func(t *testing.T) {
		m := parseModuleTS(t, `
			import { Foo, bar } from "./m";
			export type { Foo };
			export const x = bar;
		`)
		require.Len(t, m.Requests, 1)
		require.Len(t, m.Imports, 1)
		assert.Equal(t, "bar", m.Imports[0].Binding.Name)
	})
}

func TestTSUnsupportedFeaturesErrors(t *testing.T) {
	tests := []struct {
		name    string
		src     string
		script  bool
		line    int
		col     int
		contain string
	}{
		{"enum", "const a = 1;\nenum Color { Red, Green }", false, 2, 1, "enum"},
		{"const enum", "const enum Flags { A = 1 }", false, 1, 1, "enum"},
		{"export enum", "export enum Color { Red }", false, 1, 8, "enum"},
		{"export const enum", "export const enum Flags { A = 1 }", false, 1, 8, "enum"},
		{"namespace", "namespace Foo { export const x = 1; }", false, 1, 1, "namespace"},
		{"export namespace", "export namespace Foo { export const x = 1; }", false, 1, 8, "namespace"},
		{"module with body", "module Foo { export const x = 1; }", false, 1, 1, "namespace"},
		{"ctor public param prop", "class C {\n  constructor(public x: number) {}\n}", false, 2, 15, "parameter properties"},
		{"ctor private param prop", "class C { constructor(private x: number) {} }", false, 1, 23, "parameter properties"},
		{"ctor protected param prop", "class C { constructor(protected x: number) {} }", false, 1, 23, "parameter properties"},
		{"ctor readonly param prop", "class C { constructor(readonly x: number) {} }", false, 1, 23, "parameter properties"},
		{"ctor override param prop", "class C { constructor(override x: number) {} }", false, 1, 23, "parameter properties"},
		{"import equals module", `import fs = require("fs");`, false, 1, 1, "import ="},
		{"import equals script", `import fs = require("fs");`, true, 1, 1, "import ="},
		{"export equals module", `export = foo;`, false, 1, 1, "export ="},
		{"export equals script", `export = foo;`, true, 1, 1, "export ="},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			if tt.script {
				_, err = ParseScriptTS("bad.ts", tt.src, Options{})
			} else {
				_, err = ParseModuleTS("bad.ts", tt.src, Options{})
			}
			var se *Error
			require.ErrorAs(t, err, &se)
			assert.Contains(t, se.Message(), tt.contain)
			assert.Equal(t, [2]int{tt.line, tt.col}, [2]int{se.Line, se.Col}, "exact TS position")
		})
	}
}

func TestTSExactErrorPositionAfterStrippedTypes(t *testing.T) {
	src := `import type {
  Alpha,
  Beta,
} from "./types";

interface MultiLine {
  a: Map<string, Array<number>>;
  b: Record<string, unknown>;
}

const ok: Map<string, Array<number>>= new Map();
const bad: number = @;
`
	_, err := ParseModuleTS("pos.ts", src, Options{})
	var se *Error
	require.ErrorAs(t, err, &se)
	assert.Equal(t, "pos.ts", se.Name)
	assert.Equal(t, 12, se.Line)
	assert.Equal(t, 21, se.Col)
}

func TestTSDeepTypeNestingLimit(t *testing.T) {
	// Deeply nested types must hit MaxNestingDepth cleanly instead of overflowing stack.
	n := MaxNestingDepth + 100
	src := "type Deep = " + strings.Repeat("Array<", n) + "number" + strings.Repeat(">", n) + ";"
	_, err := ParseModuleTS("deep.ts", src, Options{})
	var se *Error
	require.ErrorAs(t, err, &se)
	assert.Contains(t, se.Message(), "Nesting too deep")
}

func TestTSBacktrackingMemoAndStop(t *testing.T) {
	t.Run("nested generic-call fallback stays fast at N=30", func(t *testing.T) {
		const n = 30
		src := strings.Repeat("f<(a=", n) + "1" + strings.Repeat(")>+1", n) + ";"
		start := time.Now()
		_, err := ParseModuleTS("dos1.ts", src, Options{})
		elapsed := time.Since(start)
		require.NoError(t, err)
		assert.Less(t, elapsed, 200*time.Millisecond, "speculative backtracking must not be exponential")
	})

	t.Run("nested parens-mapped-as type stays fast at N=30", func(t *testing.T) {
		const n = 30
		src := "type T = " + strings.Repeat("({ [1 as ", n) + "number" + strings.Repeat("]: number })", n) + ";"
		start := time.Now()
		_, err := ParseModuleTS("dos2.ts", src, Options{})
		elapsed := time.Since(start)
		require.NoError(t, err)
		assert.Less(t, elapsed, 200*time.Millisecond, "type backtracking must not be exponential")
	})

	t.Run("nested valid arrows with default initializers stay linear", func(t *testing.T) {
		const n = 40
		src := "const f = " + strings.Repeat("(a: number = ", n) + "1" + strings.Repeat(") => a", n) + ";"
		start := time.Now()
		_, err := ParseModuleTS("arrows.ts", src, Options{})
		elapsed := time.Since(start)
		require.NoError(t, err)
		assert.Less(t, elapsed, 200*time.Millisecond)
	})

	t.Run("Options.Stop interrupts speculative and type loops promptly", func(t *testing.T) {
		sentinel := errors.New("stop-ts-parse")
		calls := 0
		opts := Options{
			Stop: func() error {
				calls++
				if calls >= 2 {
					return sentinel
				}
				return nil
			},
		}
		// Large single-statement type union triggers pollTS without returning to statement loop.
		src := "type Big = " + strings.Repeat("number | ", 5000) + "string;"
		_, err := ParseModuleTS("stop1.ts", src, opts)
		require.ErrorIs(t, err, sentinel)

		// Large speculative expression triggers pollTS inside tryTS/peekTS.
		calls = 0
		src2 := strings.Repeat("f<(a=", 150) + "1" + strings.Repeat(")>+1", 150) + ";"
		_, err = ParseModuleTS("stop2.ts", src2, opts)
		require.ErrorIs(t, err, sentinel)
	})
}

func TestTSSkipTSTemplateDepthLimit(t *testing.T) {
	n := MaxNestingDepth + 200
	src := "declare global { const s = " + strings.Repeat("`${", n) + "1" + strings.Repeat("}`", n) + "; }"
	_, err := ParseModuleTS("tpldepth.ts", src, Options{})
	var se *Error
	require.ErrorAs(t, err, &se)
	assert.Contains(t, se.Message(), "Nesting too deep")
}

func TestTSAccessorClassFieldRejected(t *testing.T) {
	bad := []string{
		`class C { accessor x: number = 1; }`,
		`class C { static accessor x: number = 1; }`,
		`class C { public accessor x: number = 1; }`,
		`class C { accessor #x = 1; }`,
		`class C { accessor [k] = 1; }`,
		`class C { declare accessor x: number; }`,
	}
	for _, src := range bad {
		_, err := ParseModuleTS("acc.ts", src, Options{})
		var se *Error
		require.ErrorAs(t, err, &se, "expected error for: %s", src)
		assert.Contains(t, se.Message(), "accessor")
	}

	// Plain members named `accessor` or ASI newline after `accessor` remain valid.
	parseModuleTS(t, `
		class C {
			accessor = 1;
			accessor2: number = 2;
		}
		class D {
			accessor: number = 1;
		}
		class E {
			accessor() { return 1; }
		}
		class F {
			accessor<T>(x: T): T { return x; }
		}
		class G {
			accessor
			x = 1
		}
	`)
}

func TestTSClassModifiersASIAndStatic(t *testing.T) {
	m := parseModuleTS(t, `
		const k = "comp";
		class C1 {
			readonly
			x = 1
		}
		class C2 {
			declare
			x = 1
		}
		class C3 {
			public
			private
			protected
			override
			abstract
			x = 1
		}
		class C4 {
			readonly
			*gen() { yield 1; }
		}
		class C5 {
			readonly
			[k] = 2
		}
		class C6 {
			readonly
			#p = 3
		}
		class C7 {
			static static
			x = 1
		}
		class C8 {
			static
			x = 1
			static
			{
				C8.x = 2;
			}
		}
	`)
	classes := make(map[string]*Class)
	Inspect(m, func(n Node) bool {
		if c, ok := n.(*Class); ok && c.Name != nil {
			classes[c.Name.Name] = c
		}
		return true
	})

	require.Len(t, classes["C1"].Members, 2)
	assert.Equal(t, "readonly", classes["C1"].Members[0].Key.(*Ident).Name)
	assert.Equal(t, "x", classes["C1"].Members[1].Key.(*Ident).Name)

	require.Len(t, classes["C2"].Members, 2)
	assert.Equal(t, "declare", classes["C2"].Members[0].Key.(*Ident).Name)
	assert.Equal(t, "x", classes["C2"].Members[1].Key.(*Ident).Name)

	require.Len(t, classes["C3"].Members, 6)
	require.Len(t, classes["C4"].Members, 2)
	assert.Equal(t, ClassField, classes["C4"].Members[0].Kind)
	assert.Equal(t, ClassMethod, classes["C4"].Members[1].Kind)

	require.Len(t, classes["C5"].Members, 2)
	require.Len(t, classes["C6"].Members, 2)

	require.Len(t, classes["C7"].Members, 2)
	assert.True(t, classes["C7"].Members[0].Static)
	assert.Equal(t, "static", classes["C7"].Members[0].Key.(*Ident).Name)
	assert.False(t, classes["C7"].Members[1].Static)
	assert.Equal(t, "x", classes["C7"].Members[1].Key.(*Ident).Name)

	require.Len(t, classes["C8"].Members, 2)
	assert.True(t, classes["C8"].Members[0].Static)
	assert.Equal(t, "x", classes["C8"].Members[0].Key.(*Ident).Name)
	assert.Equal(t, ClassStaticBlock, classes["C8"].Members[1].Kind)
}

func TestTSEatGtTokenSplitting(t *testing.T) {
	parseModuleTS(t, `
		function id<T>(x: T): T { return x; }
		const x: any = 16;
		const y: any = 16;
		export const f1 = (n: number): Array<number>=> [n];
		export const f2 = (n: number): Map<string, Array<number>>=> new Map([["a", [n]]]);
		export const eq1 = x as Array<number>===y;
		export const eq2 = x as Array<number>==y;
		export const eq3 = id<Array<number>>===id;
		export const sh1 = x as Array<number>>>>1;
		export const sh2 = x as Map<string, Array<number>>>>>1;
	`)
}

func TestTSAsyncAsSatisfies(t *testing.T) {
	parseModuleTS(t, `
		const async: any = 42;
		export const a = async as number;
		export const b = async satisfies number;
		export const c = async as const;
		export const f1 = async as => as + 1;
		export const f2 = async satisfies => satisfies + 1;
	`)
}

func TestTSImportExportTypeAsAs(t *testing.T) {
	m1 := parseModuleTS(t, `
		const type = 1;
		export { type as as };
	`)
	require.Len(t, m1.Exports, 1)
	assert.Equal(t, "as", m1.Exports[0].Name)
	assert.Equal(t, "type", m1.Exports[0].Local)

	m2 := parseModuleTS(t, `
		import { type as as } from "./m";
		export const v = as;
	`)
	require.Len(t, m2.Requests, 1)
	require.Len(t, m2.Imports, 1)
	assert.Equal(t, "type", m2.Imports[0].Name)
	assert.Equal(t, "as", m2.Imports[0].Binding.Name)

	m3 := parseModuleTS(t, `
		import { type as as x, type as, type as t } from "./m";
		export const v: x | as = t;
	`)
	require.Len(t, m3.Imports, 1)
	assert.Equal(t, "type", m3.Imports[0].Name)
	assert.Equal(t, "t", m3.Imports[0].Binding.Name)

	m4 := parseModuleTS(t, `
		const type = 1;
		export { type as as x, type as, type as as };
	`)
	require.Len(t, m4.Exports, 1)
	assert.Equal(t, "as", m4.Exports[0].Name)
	assert.Equal(t, "type", m4.Exports[0].Local)
}

func TestTSExportEmptyFromPreservedOnElision(t *testing.T) {
	m := parseModuleTS(t, `
		import { Unused } from "./unused";
		export {} from "./side-effect";
		export type T = Unused;
	`)
	require.Len(t, m.Requests, 1)
	assert.Equal(t, "./side-effect", m.Requests[0].Specifier)
}

func TestTSArrowDefaultParamsAndTemplateRegex(t *testing.T) {
	parseModuleTS(t, `
		const a: any = 10;
		const m: any = new Map();
		export const f1 = (x: number = a! / 2) => x;
		export const f2 = (fn: any = <T, U>(p: T, q: U) => p) => fn(1, 2);
		export const f3 = (x: any = <Map<string, number>>m) => x;
		export const f4 = (x: any = function(cond: boolean, s: string) { if (cond) /}/.test(s); return 42; }) => x(true, "}");
		export const f5 = (x: string = ` + "`${/}`/}`" + `) => x;
		export const f6 = async (x: number = a! / 2) => x;
		export const f7 = <T>(x: T = a! / 2 as any) => x;
		type DestrFn = ({ [a! / 2]: b }: any) => void;
		declare global {
			const reStr = ` + "`${/}`/}`" + `;
		}
	`)
}

func TestTSInstantiationBeforeLet(t *testing.T) {
	// Strict / module mode.
	parseModuleTS(t, `
		function id<T>(x: T): T { return x; }
		const f = id<number>
		let g = 1
		export const r = f(g);
	`)
	// Sloppy script with `let` declaration vs `let` identifier.
	parseScriptTS(t, `
		function id<T>(x: T): T { return x; }
		var f = id<number>
		let g = 1;
	`)
	parseScriptTS(t, `
		var a = 1, b = 2, let = 0;
		var c = a < b >
		let;
	`)
}

func TestTSDeclareAmbientExportDefaultPreserved(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"declare const", `declare const HOST_VAL: number; export default HOST_VAL;`},
		{"declare let", `declare let HOST_VAL: number; export default HOST_VAL;`},
		{"declare var", `declare var HOST_VAL: number; export default HOST_VAL;`},
		{"declare function", `declare function HOST_FN(): void; export default HOST_FN;`},
		{"declare class", `declare class HOST_CLS {} export default HOST_CLS;`},
		{"merged interface + declare const", `interface HOST_VAL { a: number } declare const HOST_VAL: HOST_VAL; export default HOST_VAL;`},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			m := parseModuleTS(t, tt.src)
			require.Len(t, m.Exports, 1)
			assert.Equal(t, "default", m.Exports[0].Name)
		})
	}

	// Pure type-only `declare type` / `declare interface` still elide `export default`.
	m1 := parseModuleTS(t, `declare type T = number; export default T;`)
	assert.Empty(t, m1.Exports)
	m2 := parseModuleTS(t, `declare interface I { a: number } export default I;`)
	assert.Empty(t, m2.Exports)
}

func TestTSInvalidAwaitRestAndWrappedTargetsRejected(t *testing.T) {
	bad := []struct {
		name string
		src  string
	}{
		{"async rest array await", `const f = async (...[a = await 1]) => a;`},
		{"async rest object await", `const f = async (...{ a = await 1 }) => a;`},
		{"async typed param await", `const f = async (a: number = await 1) => a;`},
		{"async nested arrow param await", `const f = async (a = (b = await 1) => b) => a;`},
		{"arrow param as", `const f = (a as number) => a;`},
		{"arrow param non-null", `const f = (a!) => a;`},
		{"arrow param angle", `const f = (<number>a) => a;`},
		{"arrow param satisfies", `const f = (a satisfies number) => a;`},
		{"arrow param obj as", `const f = ({ a } as any) => a;`},
		{"arrow param arr as", `const f = ([a] as any) => a;`},
		{"assign obj as", `let a: any; ({ a } as any = { a: 1 });`},
		{"assign ident as", `let a: any; a as any = 1;`},
		{"assign ident non-null", `let a: any; a! = 1;`},
		{"assign ident angle", `let a: any; (<any>a) = 1;`},
		{"update as", `let a: any; (a as number)++;`},
		{"update non-null", `let a: any; a!++;`},
		{"destr elem as", `let a: any; [a as any] = [1];`},
		{"for-of as", `let a: any; for (a as any of [1]) {}`},
	}
	for _, tt := range bad {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseModuleTS("badtarget.ts", tt.src, Options{})
			var se *Error
			require.ErrorAs(t, err, &se, "expected SyntaxError for: %s", tt.src)
		})
	}

	// Valid cases must keep working.
	parseModuleTS(t, `
		async function ok() { async(a = await 1); }
		let o: any = { x: 1 };
		o!.x = 2;
		(o as any).x = 3;
		(<any>o).x = 4;
		export const f = async (a = async () => await 1) => a;
	`)
}

func TestTSP2Fixes(t *testing.T) {
	t.Run("switch-scoped type/interface does not leak to module top level", func(t *testing.T) {
		_, err := ParseModuleTS("sw.ts", `switch (0) { case 0: type Inner = number; } export { Inner };`, Options{})
		var se *Error
		require.ErrorAs(t, err, &se)
		assert.Contains(t, se.Message(), "not defined")

		m := parseModuleTS(t, `switch (0) { case 0: interface GlobalVal {} } export default GlobalVal;`)
		require.Len(t, m.Exports, 1)
		assert.Equal(t, "default", m.Exports[0].Name)
	})

	t.Run("infer extends inside conditional-allowed contexts", func(t *testing.T) {
		parseModuleTS(t, `
			type X<T> = T extends { a: (infer U extends string ? 1 : 2) } ? U : never;
			type Y<T> = T extends { a: infer U extends string ? 1 : 2 } ? U : never;
			type Z<T> = T extends infer U extends string ? U : never;
			type W<T> = T extends Array<infer U extends string | number> ? U : never;
		`)
	})

	t.Run("keyof/readonly do not consume Plus/Minus operands", func(t *testing.T) {
		m := parseModuleTS(t, `
			type keyof = number;
			type readonly = number;
			const a: any = 10;
			export const r1 = a as keyof + 1;
			export const r2 = a as readonly - 1;
			export const r3 = a as keyof * 2;
		`)
		// Each initializer must be a BinaryExpr, not a bare Ident with dropped operator.
		var binCount int
		Inspect(m, func(n Node) bool {
			if _, ok := n.(*BinaryExpr); ok {
				binCount++
			}
			return true
		})
		assert.Equal(t, 3, binCount)

		_, err := ParseModuleTS("badkeyof.ts", `type K = keyof + 1;`, Options{})
		require.Error(t, err)
		_, err = ParseModuleTS("badro.ts", `type R = readonly - 1;`, Options{})
		require.Error(t, err)
	})

	t.Run("interface and object type literal get/set/readonly/abstract/new ASI", func(t *testing.T) {
		parseModuleTS(t, `
			interface I {
				get
				a: number
				set
				b: string
				readonly
				c: boolean
				abstract
				new(): void
				new
				(): void
			}
			type O = {
				get
				a: number
				set
				b: string
			};
		`)
	})

	t.Run("export type across newline before brace or star", func(t *testing.T) {
		m := parseModuleTS(t, `
			type A = number;
			export type
			{ A };
			export type
			* from "./m";
			export type
			* as NS from "./m2";
		`)
		assert.Empty(t, m.Exports)
		assert.Empty(t, m.Requests)
	})
}

func TestTSSecondPassAuditFixes(t *testing.T) {
	t.Run("#7 single-pass type alias avoids O(2^N) backtracking at N=25", func(t *testing.T) {
		const n = 25
		src := strings.Repeat("type T<A = { [() => { ", n) + "type Z = 1;" + strings.Repeat(" }]: 1 }> = 1;", n)
		start := time.Now()
		_, err := ParseModuleTS("alias_dos.ts", src, Options{})
		elapsed := time.Since(start)
		require.NoError(t, err)
		assert.Less(t, elapsed, 50*time.Millisecond, "nested type alias must parse linearly, took %v", elapsed)

		expSrc := "export " + src
		start = time.Now()
		m, err := ParseModuleTS("exp_alias_dos.ts", expSrc, Options{})
		elapsed = time.Since(start)
		require.NoError(t, err)
		assert.Empty(t, m.Exports)
		assert.Less(t, elapsed, 50*time.Millisecond, "nested export type alias must parse linearly, took %v", elapsed)

		// Contextual JS uses of `type` must still fall back cleanly.
		parseModuleTS(t, `
			let type = 1, a = 2, b = 3;
			type = 2;
			const r1 = type < a && b > 1;
			type
			a = 4;
		`)
	})

	t.Run("#8 ternary and switch case colon disambiguation vs typed arrows", func(t *testing.T) {
		// All valid JS/TS forms that used to hijack enclosing `:` as arrow return type.
		m := parseModuleTS(t, `
			declare const cond: boolean;
			declare const cond2: boolean;
			declare const f: any;
			declare const async: any;
			let x = 0, a = 1, b = 2;
			export const t1 = cond ? (a) : b => b + 1;
			export const t2 = cond ? (a): number => a + 1 : 0;
			export const t3 = cond ? (a = 2) : b => b + 1;
			export const t4 = cond ? ({ a }) : b => b + 1;
			export const t5 = cond ? ([a]) : b => b + 1;
			export const t6 = cond ? async(a) : b => b + 1;
			export const t7 = cond ? async (a): Promise<number> => a + 1 : 0;
			export const t8 = cond ? <number>(a) : b => b + 1;
			export const t9 = cond ? <T>(v: T): T => v : 0;
			export const t10 = cond ? async < a > (b) : c => c;
			export const t11 = cond ? async <T>(v: T): Promise<T> => v : 0;
			export const t12 = cond ? x = (a) : b => b + 1;
			export const t13 = cond ? (v) => (a) : b => b + 1;
			export const t14 = cond ? (v): number => { const inner = (y): string => "ok"; return v + inner(1).length; } : 0;
			export const t15 = cond ? (v): number => ({ g: (y): string => "ok" }).g(v).length : 0;
			export const t16 = cond ? f((v): number => v) : 0;
			export const t17 = cond ? [(v): number => v] : 0;
			export const t18 = cond ? { g: (v): number => v } : 0;
			export const t19 = cond ? (x = (y): number => y) : b => b;
			export const t20 = cond ? cond2 ? x : (a) : b => b + 1;
			export async function tAsync() {
				return cond ? async(a = await 1) : b => b + 1;
			}
			export function tSwitch(v: any) {
				switch (v) {
					case (a): b => b;
					case 1, (a): b => b;
					case (a): number => a + 1: break;
					case (a): number => a + 1, 2: break;
					case (a): b => b
				}
			}
		`)
		assert.NotEmpty(t, m.Exports)

		// Verify t1 parsed as CondExpr{Cons: Ident(a), Alt: Function(b => b + 1)}
		// and t2 parsed as CondExpr{Cons: Function((a) => a + 1), Alt: NumberLit(0)}.
		conds := make(map[string]*CondExpr)
		Inspect(m, func(n Node) bool {
			if vd, ok := n.(*VarDecl); ok {
				for _, d := range vd.Decls {
					if id, ok := d.Target.(*Ident); ok {
						if ce, ok := d.Init.(*CondExpr); ok {
							conds[id.Name] = ce
						}
					}
				}
			}
			return true
		})
		require.Contains(t, conds, "t1")
		_, t1ConsIsIdent := conds["t1"].Cons.(*Ident)
		_, t1AltIsFunc := conds["t1"].Alt.(*Function)
		assert.True(t, t1ConsIsIdent, "t1 cons must be Ident(a)")
		assert.True(t, t1AltIsFunc, "t1 alt must be arrow Function")

		require.Contains(t, conds, "t2")
		_, t2ConsIsFunc := conds["t2"].Cons.(*Function)
		_, t2AltIsNum := conds["t2"].Alt.(*NumberLit)
		assert.True(t, t2ConsIsFunc, "t2 cons must be typed arrow Function")
		assert.True(t, t2AltIsNum, "t2 alt must be NumberLit(0)")
	})

	t.Run("#9 export default preserves parenthesized and TS-wrapped identifiers", func(t *testing.T) {
		elided := parseModuleTS(t, `
			interface Foo { a: number }
			export default Foo;
		`)
		assert.Empty(t, elided.Exports)

		preserved := []struct {
			name string
			src  string
		}{
			{"parenthesized", "interface Foo { a: number }\nexport default (Foo);"},
			{"as assertion", "interface Foo { a: number }\nexport default Foo as any;"},
			{"satisfies", "interface Foo { a: number }\nexport default Foo satisfies any;"},
			{"non-null", "interface Foo { a: number }\nexport default Foo!;"},
			{"angle assertion", "interface Foo { a: number }\nexport default <any>Foo;"},
			{"instantiation", "interface Foo { a: number }\nexport default Foo<number>;"},
		}
		for _, tc := range preserved {
			t.Run(tc.name, func(t *testing.T) {
				m := parseModuleTS(t, tc.src)
				require.Len(t, m.Exports, 1, "wrapped export default must be preserved: %s", tc.src)
				assert.Equal(t, "default", m.Exports[0].Name)
			})
		}
	})

	t.Run("#10 skipTSBalancedExpr handles .as / ?.as / .satisfies / ?.satisfies", func(t *testing.T) {
		parseModuleTS(t, `
			type F1 = ({ [obj.as]: a }: any) => void;
			type F2 = ({ [obj?.as]: a }: any) => void;
			type F3 = ({ [obj.satisfies]: a }: any) => void;
			type F4 = ({ [obj?.satisfies]: a }: any) => void;
			declare function f(x?: any = obj.as, y?: any = obj?.as, z?: any = obj.satisfies, w?: any = obj?.satisfies): void;
			declare function g(x?: any = obj.as as number, y?: any = obj?.satisfies satisfies number): void;
			declare global {
				const s = ` + "`${obj.as} ${obj?.satisfies}`" + `;
			}
		`)
	})

	t.Run("#14 skipTSBalancedBraces handles regex literals with quotes/braces/backticks", func(t *testing.T) {
		parseModuleTS(t, `
			declare global {
				const r1 = /}/;
				const r2 = /'/;
				const r3 = /"/;
				const r4 = /` + "`" + `/;
				const r5 = /}[a-z]'` + "`" + `"/gi;
			}
			declare module "m" {
				export const re = /}/;
				export { Foo as default };
			}
			declare class C {
				readonly as: number;
				readonly satisfies: string;
			}
		`)
	})

	t.Run("#15 skipTSParamList allows strict-mode-reserved parameter names", func(t *testing.T) {
		parseModuleTS(t, `
			type F1 = (public: number) => void;
			type F2 = (private?: string) => void;
			type F3 = (protected: boolean = true) => void;
			type F4 = (public, private, protected, readonly, override) => void;
			declare function f(public: number, private?: string, protected?: boolean): void;
			declare class C {
				constructor(public readonly x: number, private y?: string, protected override z?: boolean);
			}
		`)
		parseScriptTS(t, `
			type F = (public: number, private: string, protected: boolean) => void;
			declare class C {
				constructor(public x: number);
			}
		`)
	})

	t.Run("#16 skipTSBindingPattern rejects trailing comma or elements after rest", func(t *testing.T) {
		bad := []string{
			`type F = ([...a,]: number[]) => void;`,
			`type F = ([...a, b]: number[]) => void;`,
			`type F = ({ ...a, }: Record<string, number>) => void;`,
			`type F = ({ ...a, b }: Record<string, number>) => void;`,
		}
		for _, src := range bad {
			_, err := ParseModuleTS("badrest.ts", src, Options{})
			var se *Error
			require.ErrorAs(t, err, &se, "expected SyntaxError for: %s", src)
		}
		parseModuleTS(t, `
			type Ok1 = ([a, ...b]: number[]) => void;
			type Ok2 = ({ a, ...b }: Record<string, number>) => void;
			type Ok3 = ([a, b,]: [number, number]) => void;
		`)
	})

	t.Run("#17 class modifiers before static block rejected and ambient class expression extends accepted", func(t *testing.T) {
		bad := []string{
			`class C { public static {} }`,
			`class C { private static {} }`,
			`class C { protected static {} }`,
			`class C { readonly static {} }`,
			`class C { override static {} }`,
			`class C { declare static {} }`,
			`class C { abstract static {} }`,
		}
		for _, src := range bad {
			_, err := ParseModuleTS("badstatic.ts", src, Options{})
			var se *Error
			require.ErrorAs(t, err, &se, "expected SyntaxError for: %s", src)
		}
		parseModuleTS(t, `
			class Ok1 {
				static {}
			}
			class Ok2 {
				public
				static {}
			}
			declare class C1 extends Mixin(Base) {}
			declare class C2<T> extends Mixin<string>(Base)<T> implements I1, I2 {}
			declare abstract class C3 extends (Base as any) {}
		`)
	})

	t.Run("#18 Options.Stop cancels long heritage, dotted-chain, and modifier loops", func(t *testing.T) {
		sentinel := errors.New("stop-ts-loop")
		makeOpts := func() Options {
			calls := 0
			return Options{
				Stop: func() error {
					calls++
					if calls >= 2 {
						return sentinel
					}
					return nil
				},
			}
		}

		cases := []struct {
			name string
			src  string
		}{
			{"heritage list", "interface I extends " + strings.Repeat("A, ", 4000) + "B {}"},
			{"type ref dot chain", "type T = A" + strings.Repeat(".B", 4000) + ";"},
			{"typeof dot chain", "type T = typeof A" + strings.Repeat(".B", 4000) + ";"},
			{"import type dot chain", `type T = import("m")` + strings.Repeat(".B", 4000) + ";"},
			{"declare namespace dot chain", "declare namespace A" + strings.Repeat(".B", 4000) + " {}"},
			{"type params modifier loop", "type T<" + strings.Repeat("const ", 4000) + "U> = U;"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := ParseModuleTS("stop.ts", tc.src, makeOpts())
				require.ErrorIs(t, err, sentinel)
			})
		}
	})
}
