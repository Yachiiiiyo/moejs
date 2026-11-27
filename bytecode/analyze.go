package bytecode

import "slices"

// Analysis is the static summary of a compiled *Function tree (or linked
// module graph) produced by Analyze or AnalyzeAll. It is computed purely from
// bytecode without executing any code.
//
// Note: UsesEval and UsesFunctionCtor are static heuristics for direct
// eval(...) calls (CallEval) and bare global "eval"/"Function" references.
// They do not detect dynamic indirections such as globalThis.eval,
// globalThis["Function"], or (() => {}).constructor, and are not a substitute
// for runtime enforcement via Options.DisableDynamicCode.
type Analysis struct {
	Exports           []string // sorted exported names (module only)
	Imports           []string // requested module specifiers (module only, source order)
	Globals           []string // sorted deduplicated global names referenced or declared across all functions
	GlobalsRead       []string // sorted deduplicated globals read/typeof'd
	GlobalsWritten    []string // sorted deduplicated globals written/initialized/declared/deleted
	UsesEval          bool     // heuristic: direct eval (CallEval) or bare global "eval" reference
	UsesFunctionCtor  bool     // heuristic: bare global "Function" reference
	UsesDynamicImport bool     // import() (ImportCall) present
	UsesImportMeta    bool     // import.meta (ImportMeta) present
	UsesAsync         bool     // any async function or top-level await
	UsesGenerators    bool     // any generator function
	UsesWith          bool     // any with statement (ToObject)
	FunctionCount     int      // total compiled functions including root(s)
	InstructionCount  int      // total decoded instructions across all functions
	BytecodeWords     int      // total uint32 words across all functions
	ConstantCount     int      // total constant pool entries
	RegExpCount       int      // total RegExp literals across all functions
	MaxRegs           int      // maximum NumRegs of any function
	MaxHandlers       int      // maximum len(Handlers) of any function
	MaxLine           int      // highest source line in LineTables
}

// Analyze statically inspects f and all nested functions in f.Children,
// returning global references, static capability heuristics, and complexity
// metrics. It is safe on nil or malformed bytecode (guarding against cycles
// and out-of-bounds indices).
//
// UsesEval and UsesFunctionCtor are bare-global/direct-eval heuristics and are
// not a security boundary; enforce runtime restrictions with
// Options.DisableDynamicCode.
func Analyze(f *Function) Analysis {
	return AnalyzeAll(f, nil)
}

// AnalyzeAll statically inspects entry and every function in all (along with
// all nested functions in their Children), deduplicating functions by pointer
// so entry may appear in all without double-counting. Exports and Imports are
// taken from entry (when non-nil); global references, capability heuristics,
// and metrics are aggregated across the entire set.
func AnalyzeAll(entry *Function, all []*Function) Analysis {
	var out Analysis
	if entry == nil && len(all) == 0 {
		return out
	}

	if entry != nil {
		if m := entry.Module; m != nil {
			if len(m.Exports) > 0 {
				out.Exports = make([]string, len(m.Exports))
				for i, e := range m.Exports {
					out.Exports[i] = e.Name
				}
				slices.Sort(out.Exports)
			}
			if m.Links != nil && len(m.Links.Requests) > 0 {
				out.Imports = make([]string, len(m.Links.Requests))
				for i, req := range m.Links.Requests {
					out.Imports[i] = req.Specifier
				}
			}
		}
	}

	reads := make(map[string]struct{})
	writes := make(map[string]struct{})
	allGlobals := make(map[string]struct{})

	addRead := func(name string) {
		reads[name] = struct{}{}
		allGlobals[name] = struct{}{}
	}
	addWrite := func(name string) {
		writes[name] = struct{}{}
		allGlobals[name] = struct{}{}
	}

	constName := func(fn *Function, idx uint32) (string, bool) {
		if uint64(idx) >= uint64(len(fn.Consts)) {
			return "", false
		}
		k := fn.Consts[idx]
		if k.Kind != ConstString {
			return "", false
		}
		return k.Str, true
	}

	visited := make(map[*Function]bool, 1+len(all))
	work := make([]*Function, 0, 1+len(all))
	pushRoot := func(fn *Function) {
		if fn != nil && !visited[fn] {
			visited[fn] = true
			work = append(work, fn)
		}
	}
	// Push roots in reverse order so pre-order starts with entry, then all[0..].
	for i := len(all) - 1; i >= 0; i-- {
		pushRoot(all[i])
	}
	pushRoot(entry)

	for len(work) > 0 {
		fn := work[len(work)-1]
		work = work[:len(work)-1]

		out.FunctionCount++
		out.BytecodeWords += len(fn.Code)
		out.ConstantCount += len(fn.Consts)
		if int(fn.NumRegs) > out.MaxRegs {
			out.MaxRegs = int(fn.NumRegs)
		}
		if len(fn.Handlers) > out.MaxHandlers {
			out.MaxHandlers = len(fn.Handlers)
		}
		if fn.Async {
			out.UsesAsync = true
		}
		if fn.Generator {
			out.UsesGenerators = true
		}

		if fn.Extra != nil && fn.Extra.Globals != nil {
			g := fn.Extra.Globals
			for _, name := range g.Lexical {
				addWrite(name)
			}
			for _, name := range g.Function {
				addWrite(name)
			}
			for _, name := range g.Var {
				addWrite(name)
			}
			for _, name := range g.AnnexB {
				addWrite(name)
			}
		}

		for _, k := range fn.Consts {
			if k.Kind == ConstRegExp {
				out.RegExpCount++
			}
		}
		for _, le := range fn.LineTable {
			if int(le.Line) > out.MaxLine {
				out.MaxLine = int(le.Line)
			}
		}

		code := fn.Code
		for pc := 0; pc < len(code); {
			w := code[pc]
			op := DecodeOp(w)
			out.InstructionCount++
			if op >= opCount {
				pc++
				continue
			}
			extra := op.ExtraWords()
			hasExtra := pc+1+extra <= len(code)
			var x0 uint32
			if extra >= 1 && hasExtra {
				x0 = code[pc+1]
			}

			switch op {
			case GetGlobal, GetGlobalOrUndef, ResolveGlobal:
				if hasExtra {
					if name, ok := constName(fn, uint32(ExtraLo(x0))); ok {
						addRead(name)
					}
				}
			case SetGlobal, SetGlobalSloppy, SetGlobalRef, InitGlobal:
				if hasExtra {
					if name, ok := constName(fn, uint32(ExtraLo(x0))); ok {
						addWrite(name)
					}
				}
			case SetGlobalVar, DelGlobal:
				if hasExtra {
					if name, ok := constName(fn, x0); ok {
						addWrite(name)
					}
				}
			case CallEval:
				out.UsesEval = true
			case ImportCall:
				out.UsesDynamicImport = true
			case ImportMeta:
				out.UsesImportMeta = true
			case ToObject:
				out.UsesWith = true
			case AsyncFunc, AsyncStart, Await:
				out.UsesAsync = true
			case GenFunc, GenStart, Yield:
				out.UsesGenerators = true
			case AsyncGenStart, AsyncYield:
				out.UsesAsync = true
				out.UsesGenerators = true
			}

			if !hasExtra {
				break
			}
			pc += 1 + extra
		}

		// Push children in reverse order so traversal order is pre-order.
		for i := len(fn.Children) - 1; i >= 0; i-- {
			child := fn.Children[i]
			if child != nil && !visited[child] {
				visited[child] = true
				work = append(work, child)
			}
		}
	}

	if _, ok := allGlobals["eval"]; ok {
		out.UsesEval = true
	}
	if _, ok := allGlobals["Function"]; ok {
		out.UsesFunctionCtor = true
	}

	out.Globals = sortedKeys(allGlobals)
	out.GlobalsRead = sortedKeys(reads)
	out.GlobalsWritten = sortedKeys(writes)
	return out
}

func sortedKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
