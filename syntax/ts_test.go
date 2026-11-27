package syntax

import (
	"strings"
	"testing"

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
