package moejs

import "github.com/Yachiiiiyo/moejs/bytecode"

// ModuleAnalysis is the static security and complexity analysis of a compiled
// Module or Script, computed directly from its bytecode without running code.
type ModuleAnalysis = bytecode.Analysis

// Verify statically verifies the module's compiled bytecode (and all nested
// functions) for structural and operand integrity.
func (m *Module) Verify() error {
	if m == nil {
		return bytecode.Verify(nil)
	}
	return bytecode.Verify(m.code)
}

// Verify statically verifies the script's compiled bytecode (and all nested
// functions) for structural and operand integrity.
func (s *Script) Verify() error {
	if s == nil {
		return bytecode.Verify(nil)
	}
	return bytecode.Verify(s.code)
}

// Analyze statically inspects the module's compiled bytecode and returns its
// exports, imports, referenced globals, capability flags, and complexity
// metrics. For a linked module returned by Link, Exports includes re-exported
// names from the module graph.
func (m *Module) Analyze() ModuleAnalysis {
	if m == nil {
		return ModuleAnalysis{}
	}
	a := bytecode.Analyze(m.code)
	if m.graph != nil {
		a.Exports = m.Exports()
	}
	return a
}

// Analyze statically inspects the script's compiled bytecode and returns its
// referenced globals, capability flags, and complexity metrics.
func (s *Script) Analyze() ModuleAnalysis {
	if s == nil {
		return ModuleAnalysis{}
	}
	return bytecode.Analyze(s.code)
}
