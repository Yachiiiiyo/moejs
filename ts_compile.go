package moejs

import (
	"github.com/Yachiiiiyo/moejs/compiler"
	"github.com/Yachiiiiyo/moejs/syntax"
)

// CompileTS parses and compiles a TypeScript ES module using in-parser type
// stripping (matching Node.js --experimental-strip-types). Type annotations,
// type-only declarations, and type-only imports/exports are erased directly
// into a standard JavaScript AST with original source byte spans, so
// *SyntaxError positions, runtime Error.stack frames, and
// Function.prototype.toString() point to the original TypeScript source.
// Unsupported runtime-emitting TypeScript constructs (enum, namespace,
// constructor parameter properties, import=, export=) return a *SyntaxError.
func CompileTS(name, source string) (*Module, error) {
	mod, err := syntax.ParseModuleTS(name, source, syntax.Options{})
	if err != nil {
		return nil, syntaxError(err)
	}
	code, err := compiler.CompileModule(mod)
	if err != nil {
		return nil, syntaxError(err)
	}
	m := &Module{name: name, code: code}
	if len(mod.Requests) == 0 {
		// Populate EarlyExports eagerly so that if Link places this import-free
		// TS module into a cyclic graph, earlyExports() uses the TS-stripped
		// variant rather than re-parsing TS source as plain JavaScript.
		if tsNeedsEarlyVariant(mod) {
			earlyMod, err := syntax.ParseModuleTS(name, source, syntax.Options{EarlyExports: true})
			if err != nil {
				return nil, syntaxError(err)
			}
			earlyCode, err := compiler.CompileModule(earlyMod)
			if err != nil {
				return nil, syntaxError(err)
			}
			m.early.Store(earlyCode)
		} else {
			m.early.Store(code)
		}
	}
	return m, nil
}

// tsNeedsEarlyVariant reports whether compiling an import-free module with
// Options.EarlyExports could add TDZ checks not already present in mod.
func tsNeedsEarlyVariant(mod *syntax.Module) bool {
	if mod.Scope == nil || len(mod.Exports) == 0 {
		return false
	}
	hasExportedFunc := false
	for _, e := range mod.Exports {
		if e.Binding != nil && e.Binding.Kind == syntax.BindFunction {
			hasExportedFunc = true
			break
		}
	}
	if !hasExportedFunc {
		return false
	}
	for _, b := range mod.Scope.Bindings {
		if b.Kind.IsLexical() && !b.NeedsTDZ {
			return true
		}
	}
	return false
}

// CompileScriptTS parses and compiles a TypeScript classic script using
// in-parser type stripping. Bad source or unsupported runtime-emitting
// TypeScript constructs return a *SyntaxError with original TypeScript source
// line and column numbers.
func CompileScriptTS(name, source string) (*Script, error) {
	s, err := syntax.ParseScriptTS(name, source, syntax.Options{})
	if err != nil {
		return nil, syntaxError(err)
	}
	code, err := compiler.CompileScript(s)
	if err != nil {
		return nil, syntaxError(err)
	}
	return &Script{name: name, code: code}, nil
}
