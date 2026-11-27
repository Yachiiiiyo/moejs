package moejs

import "github.com/Yachiiiiyo/moejs/bytecode"

// ModuleAnalysis is the static bytecode analysis of a compiled Module or
// Script, computed directly from its bytecode without running code.
//
// UsesEval and UsesFunctionCtor are static heuristics for direct eval(...)
// calls and bare global "eval"/"Function" references (they do not detect
// indirect access via globalThis or .constructor). Enforce runtime
// restrictions with Options.DisableDynamicCode.
type ModuleAnalysis = bytecode.Analysis

// Verify statically verifies the module's compiled bytecode (and all nested
// functions) for structural, operand, IC, control-flow, and environment
// integrity. For a linked module returned by Link, every module in the linked
// graph is verified.
func (m *Module) Verify() error {
	if m == nil {
		return bytecode.Verify(nil)
	}
	if m.graph != nil && m.graph.g != nil {
		return bytecode.VerifyAll(m.graph.g.Codes())
	}
	return bytecode.Verify(m.code)
}

// Verify statically verifies the script's compiled bytecode (and all nested
// functions) for structural, operand, IC, control-flow, and environment
// integrity.
func (s *Script) Verify() error {
	if s == nil {
		return bytecode.Verify(nil)
	}
	return bytecode.Verify(s.code)
}

// Analyze statically inspects the module's compiled bytecode and returns its
// exports, imports, referenced globals, static capability heuristics, and
// complexity metrics. For a linked module returned by Link, analysis aggregates
// every module in the linked graph and Exports includes re-exported names.
func (m *Module) Analyze() ModuleAnalysis {
	if m == nil {
		return ModuleAnalysis{}
	}
	var a ModuleAnalysis
	if m.graph != nil && m.graph.g != nil {
		a = bytecode.AnalyzeAll(m.code, m.graph.g.Codes())
		a.Exports = m.Exports()
	} else {
		a = bytecode.Analyze(m.code)
	}
	return a
}

// Analyze statically inspects the script's compiled bytecode and returns its
// referenced/declared globals, static capability heuristics, and complexity
// metrics.
func (s *Script) Analyze() ModuleAnalysis {
	if s == nil {
		return ModuleAnalysis{}
	}
	return bytecode.Analyze(s.code)
}
