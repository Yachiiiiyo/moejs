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
	return &Module{name: name, code: code, ts: true}, nil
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
