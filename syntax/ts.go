package syntax

// ParseModuleTS parses src as a TypeScript ES module with in-parser type
// stripping, producing a standard JavaScript AST with original byte spans.
func ParseModuleTS(name, src string, opts Options) (*Module, error) {
	opts.TypeScript = true
	return ParseModule(name, src, opts)
}

// ParseScriptTS parses src as a TypeScript classic script with in-parser type
// stripping, producing a standard JavaScript AST with original byte spans.
func ParseScriptTS(name, src string, opts Options) (*Script, error) {
	opts.TypeScript = true
	return ParseScript(name, src, opts)
}

// ---- Scope-level TypeScript elision -----------------------------------------

func (r *resolver) markImportUsed(b *Binding) {
	if r.usedImports == nil {
		r.usedImports = make(map[*Binding]bool)
	}
	r.usedImports[b] = true
}

func rebuildScopeNames(s *Scope) {
	s.names = nil
	if len(s.Bindings) > 8 {
		s.names = make(map[string]*Binding, len(s.Bindings))
		for _, b := range s.Bindings {
			s.names[b.Name] = b
		}
	}
}

// elideTSDefaultTypeExport drops `export default TypeName` when TypeName was
// declared only as a type-only declaration (type/interface/declare/import type)
// and has no runtime binding in the module scope.
func (r *resolver) elideTSDefaultTypeExport(root *Scope, m *Module) {
	if len(m.tsTypeNames) == 0 {
		return
	}
	removed := false
	for i, st := range m.Body {
		ed, ok := st.(*ExportDefault)
		if !ok {
			continue
		}
		id, ok := ed.Decl.(*Ident)
		if !ok || !m.tsTypeNames[id.Name] || root.Lookup(id.Name) != nil {
			continue
		}
		m.Body[i] = &EmptyStmt{Span: ed.Span}
		removed = true
	}
	if !removed {
		return
	}
	kept := root.Bindings[:0]
	for _, b := range root.Bindings {
		if b.Name == "*default*" {
			continue
		}
		b.Slot = len(kept)
		kept = append(kept, b)
	}
	clear(root.Bindings[len(kept):])
	root.Bindings = kept
	rebuildScopeNames(root)
}

// elideTSImports elides value-syntax import bindings that have zero value
// references in the module AST (such as type-only imports written without the
// `type` modifier), and drops any module requests that become completely
// unused (preserving bare side-effect imports `import "m"`, re-exports, and
// star exports).
func (r *resolver) elideTSImports() {
	m := r.module
	if len(m.Imports) == 0 {
		return
	}
	keptImports := make([]*ImportEntry, 0, len(m.Imports))
	for _, ie := range m.Imports {
		if r.usedImports[ie.Binding] {
			keptImports = append(keptImports, ie)
		}
	}
	if len(keptImports) == len(m.Imports) {
		return
	}
	m.Imports = keptImports

	// Compact unused import bindings out of module scope.
	root := m.Scope
	keptBindings := root.Bindings[:0]
	for _, b := range root.Bindings {
		if (b.Kind == BindImport || b.Kind == BindImportNS) && !r.usedImports[b] {
			continue
		}
		b.Slot = len(keptBindings)
		keptBindings = append(keptBindings, b)
	}
	clear(root.Bindings[len(keptBindings):])
	root.Bindings = keptBindings
	rebuildScopeNames(root)

	// Mark all module requests still referenced by side-effect imports,
	// surviving imports, re-exports, or star exports.
	usedReq := make([]bool, len(m.Requests))
	for req := range r.sideEffectReqs {
		usedReq[req] = true
	}
	for _, ie := range m.Imports {
		usedReq[ie.Request] = true
	}
	for _, re := range m.Reexports {
		usedReq[re.Request] = true
	}
	for _, st := range m.Stars {
		usedReq[st.Request] = true
	}

	// Compact m.Requests and remap request indices.
	remap := make([]int, len(m.Requests))
	keptReqs := m.Requests[:0]
	for i, req := range m.Requests {
		if !usedReq[i] {
			remap[i] = -1
			continue
		}
		remap[i] = len(keptReqs)
		keptReqs = append(keptReqs, req)
	}
	clear(m.Requests[len(keptReqs):])
	m.Requests = keptReqs

	for _, ie := range m.Imports {
		ie.Request = remap[ie.Request]
	}
	for _, re := range m.Reexports {
		re.Request = remap[re.Request]
	}
	for _, st := range m.Stars {
		st.Request = remap[st.Request]
	}

	// Keep ImportDecl AST nodes consistent with the elided bindings.
	for i, st := range m.Body {
		id, ok := st.(*ImportDecl)
		if !ok {
			continue
		}
		if id.Default == nil && id.Namespace == nil && len(id.Specs) == 0 {
			continue // bare side-effect import
		}
		if id.Default != nil && !r.usedImports[id.Default.Binding] {
			id.Default = nil
		}
		if id.Namespace != nil && !r.usedImports[id.Namespace.Binding] {
			id.Namespace = nil
		}
		if len(id.Specs) > 0 {
			kept := id.Specs[:0]
			for _, sp := range id.Specs {
				if r.usedImports[sp.Local.Binding] {
					kept = append(kept, sp)
				}
			}
			clear(id.Specs[len(kept):])
			id.Specs = kept
		}
		if id.Default == nil && id.Namespace == nil && len(id.Specs) == 0 {
			m.Body[i] = &EmptyStmt{Span: id.Span}
		}
	}
}

// ---- Speculative backtracking and token splitting ---------------------------

// tryTS runs fn speculatively. If fn returns false or triggers a parser
// bailout error, the lexer, position, recursion depth, and line table are
// restored cleanly so the caller can fall back to JavaScript parsing.
// Interrupt errors (stopped) always propagate.
func (p *parser) tryTS(fn func() bool) (ok bool) {
	savedLexer := p.lexer
	savedPrevEnd := p.prevEnd
	savedDepth := p.depth
	savedLines := len(p.file.lineStarts)
	savedAwait := p.awaitKw
	savedYield := p.yieldKw
	defer func() {
		if r := recover(); r != nil {
			if _, isBail := r.(bailout); isBail {
				p.lexer = savedLexer
				p.prevEnd = savedPrevEnd
				p.depth = savedDepth
				p.awaitKw = savedAwait
				p.yieldKw = savedYield
				p.file.lineStarts = p.file.lineStarts[:savedLines]
				ok = false
				return
			}
			panic(r)
		}
		if !ok {
			p.lexer = savedLexer
			p.prevEnd = savedPrevEnd
			p.depth = savedDepth
			p.awaitKw = savedAwait
			p.yieldKw = savedYield
			p.file.lineStarts = p.file.lineStarts[:savedLines]
		}
	}()
	return fn()
}

// peekTS runs fn purely for lookahead and unconditionally restores parser
// state on return (including on bailout).
func (p *parser) peekTS(fn func() bool) (ok bool) {
	savedLexer := p.lexer
	savedPrevEnd := p.prevEnd
	savedDepth := p.depth
	savedLines := len(p.file.lineStarts)
	savedAwait := p.awaitKw
	savedYield := p.yieldKw
	defer func() {
		if r := recover(); r != nil {
			if _, isBail := r.(bailout); isBail {
				ok = false
			} else {
				p.lexer = savedLexer
				p.prevEnd = savedPrevEnd
				p.depth = savedDepth
				p.awaitKw = savedAwait
				p.yieldKw = savedYield
				p.file.lineStarts = p.file.lineStarts[:savedLines]
				panic(r)
			}
		}
		p.lexer = savedLexer
		p.prevEnd = savedPrevEnd
		p.depth = savedDepth
		p.awaitKw = savedAwait
		p.yieldKw = savedYield
		p.file.lineStarts = p.file.lineStarts[:savedLines]
	}()
	return fn()
}

// isTSLt reports whether the current token starts with `<` (`<` or `<<`).
func (p *parser) isTSLt() bool {
	return p.tok == Lt || p.tok == Shl
}

// expectTSLt consumes a single `<`, splitting `<<` into `<` + `<` when a
// generic type argument list begins with a generic function type such as
// `Box<<T>(x: T) => T>`.
func (p *parser) expectTSLt() {
	switch p.tok {
	case Lt:
		p.next()
	case Shl:
		p.prevEnd = p.start + 1
		p.start++
		p.tok = Lt
		p.nlBefore = false
	default:
		p.unexpected()
	}
}

// isTSGt reports whether the current token starts with `>`.
func (p *parser) isTSGt() bool {
	switch p.tok {
	case Gt, Shr, UShr, GtEq, ShrAssign, UShrAssign:
		return true
	}
	return false
}

// eatTSGt consumes a single `>`, splitting compound tokens (`>>`, `>>>`, `>=`,
// `>>=`, `>>>=`) in place without disturbing lexer offsets or line tables.
func (p *parser) eatTSGt() bool {
	switch p.tok {
	case Gt:
		p.next()
		return true
	case Shr: // >> -> >
		p.prevEnd = p.start + 1
		p.start++
		p.tok = Gt
		p.nlBefore = false
		return true
	case UShr: // >>> -> >>
		p.prevEnd = p.start + 1
		p.start++
		p.tok = Shr
		p.nlBefore = false
		return true
	case GtEq: // >= -> =
		p.prevEnd = p.start + 1
		p.start++
		p.tok = Assign
		p.nlBefore = false
		return true
	case ShrAssign: // >>= -> >=
		p.prevEnd = p.start + 1
		p.start++
		p.tok = GtEq
		p.nlBefore = false
		return true
	case UShrAssign: // >>>= -> >>=
		p.prevEnd = p.start + 1
		p.start++
		p.tok = ShrAssign
		p.nlBefore = false
		return true
	}
	return false
}

func (p *parser) expectTSGt() {
	if !p.eatTSGt() {
		p.unexpected()
	}
}

func (p *parser) isTSKeyword(kw Token, name string) bool {
	return p.tok == kw || (p.tok == Identifier && p.val == name && !p.escaped)
}

func (p *parser) recordTSTypeName(name string) {
	if !p.isModule || p.funcDepth != 0 || p.blockDepth != 0 || name == "" {
		return
	}
	if p.tsTypeNames == nil {
		p.tsTypeNames = make(map[string]bool)
	}
	p.tsTypeNames[name] = true
}

func (p *parser) isTSIdentNameTok(tok Token) bool {
	return tok == Identifier || tok == EscapedWord || tok.IsKeyword()
}

func (p *parser) skipTSIdentName() string {
	if !p.isTSIdentNameTok(p.tok) {
		p.unexpected()
	}
	name := p.val
	if p.tok != Identifier && p.tok != EscapedWord {
		name = p.text()
	}
	p.next()
	return name
}

func (p *parser) isTSTypeNameTok(tok Token) bool {
	if tok == Identifier || tok == KwAwait || tok == KwYield || tok == KwLet {
		return true
	}
	return false
}

// ---- TypeScript declarations & statements -----------------------------------

// tryParseTSDeclStmt checks whether an Identifier in statement-list position
// begins a TypeScript-only declaration (type alias, sloppy interface, declare,
// abstract class, or unsupported namespace/module). Returns nil when normal
// JS parsing should proceed.
func (p *parser) tryParseTSDeclStmt() Stmt {
	switch {
	case p.isIdent("type"):
		if p.isTSTypeAliasDecl() {
			return p.parseTSTypeAliasDecl()
		}
	case p.isIdent("interface"):
		if p.isTSInterfaceDecl() {
			return p.parseTSInterfaceDecl()
		}
	case p.isIdent("declare"):
		if p.isTSDeclareStmt() {
			return p.parseTSDeclareStmt()
		}
	case p.isIdent("abstract"):
		if tok, nl, _ := p.peek(); tok == KwClass && !nl {
			p.next()
			return p.parseClassDecl(true)
		}
	case p.isIdent("namespace"), p.isIdent("module"):
		if p.isTSNamespaceDecl() {
			p.fail(p.start, "TypeScript 'namespace' is not supported in type-stripping mode")
		}
	}
	return nil
}

// isTSTypeAliasDecl reports whether the current `type` identifier starts a
// `type Name[<T>] = Type` alias rather than a JS expression such as `type = 1`,
// `type()`, `type as number`, or `type\nx = 1`.
func (p *parser) isTSTypeAliasDecl() bool {
	return p.peekTS(func() bool {
		p.next() // past `type`
		if p.nlBefore || !p.isTSTypeNameTok(p.tok) {
			return false
		}
		name := p.val
		p.next() // past name
		if p.tok == Assign {
			return true
		}
		if p.isTSLt() {
			p.skipTSTypeParams()
			return p.tok == Assign
		}
		_ = name
		return false
	})
}

func (p *parser) parseTSTypeAliasDecl() Stmt {
	start := p.start
	p.next() // consume `type`
	if !p.isTSTypeNameTok(p.tok) {
		p.unexpected()
	}
	name := p.val
	p.recordTSTypeName(name)
	p.next()
	if p.isTSLt() {
		p.skipTSTypeParams()
	}
	p.expect(Assign)
	p.skipTSType()
	p.semicolon()
	return &EmptyStmt{Span{start, p.prevEnd}}
}

// isTSInterfaceDecl reports whether the current `interface` token starts an
// interface declaration (with no line break before its name).
func (p *parser) isTSInterfaceDecl() bool {
	return p.peekTS(func() bool {
		p.next() // past `interface`
		if p.nlBefore || !p.isTSTypeNameTok(p.tok) {
			return false
		}
		p.next() // past name
		return p.tok == LBrace || p.isTSLt() || p.tok == KwExtends
	})
}

func (p *parser) parseTSInterfaceDecl() Stmt {
	start := p.start
	p.next() // consume `interface`
	if !p.isTSTypeNameTok(p.tok) {
		p.unexpected()
	}
	p.recordTSTypeName(p.val)
	p.next()
	if p.isTSLt() {
		p.skipTSTypeParams()
	}
	if p.eat(KwExtends) {
		p.skipTSHeritageList()
	}
	p.skipTSTypeLiteral()
	return &EmptyStmt{Span{start, p.prevEnd}}
}

// isTSNamespaceDecl reports whether the current `namespace` or `module` token
// begins a TypeScript namespace/module declaration (not `module.exports = 1`
// or `namespace = 1`).
func (p *parser) isTSNamespaceDecl() bool {
	isModuleKw := p.val == "module"
	return p.peekTS(func() bool {
		p.next() // past `namespace` / `module`
		if p.nlBefore {
			return false
		}
		if isModuleKw && p.tok == String {
			p.next()
			return p.tok == LBrace || p.tok == Semicolon || p.nlBefore || p.tok == EOF
		}
		if !p.isTSTypeNameTok(p.tok) {
			return false
		}
		p.next()
		for p.eat(Dot) {
			if !p.isTSIdentNameTok(p.tok) {
				return false
			}
			p.next()
		}
		return p.tok == LBrace
	})
}

// isTSDeclareStmt reports whether the current `declare` identifier starts an
// ambient TypeScript declaration (no line break before the declared keyword).
func (p *parser) isTSDeclareStmt() bool {
	tok, nl, val := p.peek()
	if nl {
		return false
	}
	switch tok {
	case KwVar, KwLet, KwConst, KwFunction, KwClass, KwEnum, KwInterface:
		return true
	case Identifier:
		switch val {
		case "type", "interface", "namespace", "module", "global", "async", "abstract":
			return true
		}
	}
	return false
}

// parseTSDeclareStmt strips any ambient `declare ...` statement into an
// *EmptyStmt while recording top-level declared names in tsTypeNames.
func (p *parser) parseTSDeclareStmt() Stmt {
	start := p.start
	p.next() // consume `declare`
	switch {
	case p.tok == KwVar || p.tok == KwLet || p.tok == KwConst:
		isConst := p.tok == KwConst
		p.next()
		if isConst && p.tok == KwEnum {
			return p.parseTSAmbientEnum(start)
		}
		// Ambient variable declaration: `declare const x: T, y?: U;`
		for {
			target := p.parseBindingTarget()
			for _, id := range boundNames(target, nil) {
				p.recordTSTypeName(id.Name)
			}
			if p.tok == Not && !p.nlBefore {
				p.next()
			}
			if p.eat(Colon) {
				p.skipTSType()
			}
			if p.eat(Assign) {
				p.parseAssign(false)
			}
			if !p.eat(Comma) {
				break
			}
		}
		p.semicolon()
		return &EmptyStmt{Span{start, p.prevEnd}}

	case p.tok == KwFunction:
		return p.parseTSAmbientFunc(start)

	case p.isIdent("async"):
		if tok, nl, _ := p.peek(); tok == KwFunction && !nl {
			p.next() // consume `async`
			return p.parseTSAmbientFunc(start)
		}

	case p.tok == KwClass:
		return p.parseTSAmbientClass(start)

	case p.isIdent("abstract"):
		if tok, nl, _ := p.peek(); tok == KwClass && !nl {
			p.next() // consume `abstract`
			return p.parseTSAmbientClass(start)
		}

	case p.isIdent("type"):
		return p.parseTSTypeAliasDecl()

	case p.isTSKeyword(KwInterface, "interface"):
		return p.parseTSInterfaceDecl()

	case p.tok == KwEnum:
		return p.parseTSAmbientEnum(start)

	case p.isIdent("global"):
		p.next()
		p.skipTSBalancedBraces()
		return &EmptyStmt{Span{start, p.prevEnd}}

	case p.isIdent("namespace"), p.isIdent("module"):
		p.next()
		if p.tok == String {
			p.next()
		} else {
			name := p.skipTSIdentName()
			p.recordTSTypeName(name)
			for p.eat(Dot) {
				p.skipTSIdentName()
			}
		}
		if p.tok == LBrace {
			p.skipTSBalancedBraces()
		} else {
			p.semicolon()
		}
		return &EmptyStmt{Span{start, p.prevEnd}}
	}
	p.unexpected()
	return nil
}

func (p *parser) parseTSAmbientFunc(start int) Stmt {
	p.expect(KwFunction)
	p.eat(Mul)
	if p.isTSTypeNameTok(p.tok) {
		p.recordTSTypeName(p.val)
		p.next()
	}
	if p.isTSLt() {
		p.skipTSTypeParams()
	}
	p.skipTSParamList()
	if p.eat(Colon) {
		p.skipTSReturnType()
	}
	p.semicolon()
	return &EmptyStmt{Span{start, p.prevEnd}}
}

func (p *parser) parseTSAmbientClass(start int) Stmt {
	p.expect(KwClass)
	if p.isTSTypeNameTok(p.tok) {
		p.recordTSTypeName(p.val)
		p.next()
	}
	if p.isTSLt() {
		p.skipTSTypeParams()
	}
	if p.eat(KwExtends) {
		p.skipTSHeritageList()
	}
	if p.isTSKeyword(KwImplements, "implements") {
		p.next()
		p.skipTSHeritageList()
	}
	p.skipTSBalancedBraces()
	return &EmptyStmt{Span{start, p.prevEnd}}
}

func (p *parser) parseTSAmbientEnum(start int) Stmt {
	p.expect(KwEnum)
	if p.isTSTypeNameTok(p.tok) {
		p.recordTSTypeName(p.val)
		p.next()
	}
	p.skipTSBalancedBraces()
	return &EmptyStmt{Span{start, p.prevEnd}}
}

// skipTSBalancedBraces skips a `{ ... }` block (used for ambient `declare`
// namespaces, modules, globals, classes, and enums), respecting strings,
// comments, line numbers, and template literals with `${...}` interpolations.
func (p *parser) skipTSBalancedBraces() {
	p.expect(LBrace)
	depth := 1
	for depth > 0 {
		switch p.tok {
		case EOF:
			p.unexpected()
		case LBrace:
			depth++
			p.next()
		case RBrace:
			depth--
			p.next()
		case Template:
			p.skipTSTemplate()
		default:
			p.next()
		}
	}
}

func (p *parser) skipTSTemplate() {
	for {
		if p.tail {
			p.next()
			return
		}
		p.next() // past `${`
		depth := 0
		for {
			switch p.tok {
			case EOF:
				p.unexpected()
			case LBrace:
				depth++
				p.next()
			case RBrace:
				if depth == 0 {
					goto cont
				}
				depth--
				p.next()
			case Template:
				p.skipTSTemplate()
			default:
				p.next()
			}
		}
	cont:
		p.rescanTemplateContinuation()
	}
}

// skipTSVarTypeAnnotation skips optional `!` (definite assignment assertion)
// and `: Type` on a variable declarator.
func (p *parser) skipTSVarTypeAnnotation(target Pattern) {
	if _, isIdent := target.(*Ident); isIdent && p.tok == Not && !p.nlBefore {
		if tok, _, _ := p.peek(); tok == Colon {
			p.next() // consume `!`
		}
	}
	if p.eat(Colon) {
		p.skipTSType()
	}
}

// ---- Imports & Exports ------------------------------------------------------

// isTSImportEquals reports whether the current `import` keyword is followed by
// `Ident =` (used in script mode to report a clear `import =` error).
func (p *parser) isTSImportEquals() bool {
	return p.peekTS(func() bool {
		p.next() // past `import`
		if p.tok != Identifier {
			return false
		}
		p.next()
		return p.tok == Assign
	})
}

// isTSImportType reports whether the token immediately following `import` is a
// TypeScript `type` modifier (not a default import binding literally named
// `type`, as in `import type from "m"` or `import type, { a } from "m"`).
func (p *parser) isTSImportType() bool {
	if !p.isIdent("type") {
		return false
	}
	return p.peekTS(func() bool {
		p.next() // past `type`
		switch p.tok {
		case LBrace, Mul:
			return true
		case Identifier:
			if p.val != "from" {
				return true
			}
			// `import type from from "m"` vs `import type from "m"`
			p.next()
			return p.isIdent("from")
		}
		return false
	})
}

// parseTSImportType parses and strips `import type ... from "m"` (or
// `import type X = ...`) to an *EmptyStmt, recording imported local names as
// type-only names.
func (p *parser) parseTSImportType(start int) Stmt {
	p.next() // consume `type`
	switch p.tok {
	case Mul:
		p.next()
		if !p.isIdent("as") {
			p.unexpected()
		}
		p.next()
		local := p.parseBindingIdent()
		p.recordTSTypeName(local.Name)
	case LBrace:
		p.next()
		for p.tok != RBrace {
			impPos := p.start
			impTok := p.tok
			imported := p.parseModuleExportName()
			if p.isIdent("as") {
				p.next()
				local := p.parseBindingIdent()
				p.recordTSTypeName(local.Name)
			} else {
				if impTok == EscapedWord {
					p.unexpectedAt(EscapedWord, impPos, "")
				}
				if impTok != Identifier {
					p.fail(impPos, "Unexpected token '"+imported.Name+"'")
				}
				p.checkBindingName(imported)
				p.recordTSTypeName(imported.Name)
			}
			if p.tok != RBrace {
				p.expect(Comma)
			}
		}
		p.next()
	case Identifier:
		local := p.parseBindingIdent()
		p.recordTSTypeName(local.Name)
		if p.eat(Assign) {
			// `import type Foo = require("m")` or `import type Foo = A.B`
			if p.isIdent("require") {
				p.next()
				p.expect(LParen)
				p.parseModuleSource()
				p.expect(RParen)
			} else {
				p.skipTSIdentName()
				for p.eat(Dot) {
					p.skipTSIdentName()
				}
			}
			p.semicolon()
			return &EmptyStmt{Span{start, p.prevEnd}}
		}
		if p.eat(Comma) {
			if p.tok == Mul {
				p.next()
				if !p.isIdent("as") {
					p.unexpected()
				}
				p.next()
				ns := p.parseBindingIdent()
				p.recordTSTypeName(ns.Name)
			} else if p.tok == LBrace {
				p.next()
				for p.tok != RBrace {
					imported := p.parseModuleExportName()
					if p.isIdent("as") {
						p.next()
						loc := p.parseBindingIdent()
						p.recordTSTypeName(loc.Name)
					} else {
						p.recordTSTypeName(imported.Name)
					}
					if p.tok != RBrace {
						p.expect(Comma)
					}
				}
				p.next()
			} else {
				p.unexpected()
			}
		}
	default:
		p.unexpected()
	}
	if !p.isIdent("from") {
		p.unexpected()
	}
	p.next()
	p.parseModuleSource()
	p.semicolon()
	return &EmptyStmt{Span{start, p.prevEnd}}
}

// isTSTypeModifierInImportExport reports whether `type` inside `import { ... }`
// or `export { ... }` is the TypeScript type-only specifier modifier rather
// than a specifier named `type` (e.g. `{ type }` or `{ type as t }`).
func (p *parser) isTSTypeModifierInImportExport() bool {
	if !p.isIdent("type") {
		return false
	}
	return p.peekTS(func() bool {
		p.next() // past `type`
		if p.tok == Comma || p.tok == RBrace {
			return false
		}
		if p.isIdent("as") {
			p.next() // past `as`
			// `{ type as }` or `{ type as as x }` -> `type` is the modifier.
			// `{ type as x }` -> `type` is the imported/exported name.
			return p.tok == Comma || p.tok == RBrace || p.isIdent("as")
		}
		return p.tok == String || p.isTSIdentNameTok(p.tok)
	})
}

// tryParseTSExport handles TypeScript-specific forms immediately after
// `export`: `export =`, `export as namespace`, `export type ...`,
// `export interface ...`, `export declare ...`, `export abstract class ...`,
// `export enum ...`, and `export namespace/module ...`.
func (p *parser) tryParseTSExport(start int) Stmt {
	switch p.tok {
	case Assign:
		p.fail(start, "TypeScript 'export =' is not supported in type-stripping mode")
	case KwEnum:
		p.fail(p.start, "TypeScript 'enum' is not supported in type-stripping mode")
	case KwInterface:
		if p.isTSInterfaceDecl() {
			return p.parseTSInterfaceDecl()
		}
	case Identifier:
		switch {
		case p.isIdent("as"):
			if tok, nl, val := p.peek(); !nl && tok == Identifier && val == "namespace" {
				p.next() // consume `as`
				p.next() // consume `namespace`
				p.skipTSIdentName()
				p.semicolon()
				return &EmptyStmt{Span{start, p.prevEnd}}
			}
		case p.isIdent("type"):
			tok, nl, _ := p.peek()
			if !nl {
				switch {
				case tok == LBrace:
					return p.parseTSExportTypeNamed(start)
				case tok == Mul:
					return p.parseTSExportTypeAll(start)
				case p.isTSTypeAliasDecl():
					return p.parseTSTypeAliasDecl()
				}
			}
		case p.isIdent("declare"):
			if p.isTSDeclareStmt() {
				return p.parseTSDeclareStmt()
			}
		case p.isIdent("abstract"):
			if tok, nl, _ := p.peek(); tok == KwClass && !nl {
				p.next() // consume `abstract`
				decl := p.parseClassDecl(true)
				return &ExportDecl{Span{start, p.prevEnd}, decl}
			}
		case p.isIdent("namespace"), p.isIdent("module"):
			if p.isTSNamespaceDecl() {
				p.fail(p.start, "TypeScript 'namespace' is not supported in type-stripping mode")
			}
		}
	}
	return nil
}

func (p *parser) parseTSExportTypeNamed(start int) Stmt {
	p.next() // consume `type`
	p.expect(LBrace)
	for p.tok != RBrace {
		p.parseModuleExportName()
		if p.isIdent("as") {
			p.next()
			p.parseModuleExportName()
		}
		if p.tok != RBrace {
			p.expect(Comma)
		}
	}
	p.next() // consume `}`
	if p.isIdent("from") {
		p.next()
		p.parseModuleSource()
	}
	p.semicolon()
	return &EmptyStmt{Span{start, p.prevEnd}}
}

func (p *parser) parseTSExportTypeAll(start int) Stmt {
	p.next() // consume `type`
	p.expect(Mul)
	if p.isIdent("as") {
		p.next()
		p.parseModuleExportName()
	}
	if !p.isIdent("from") {
		p.unexpected()
	}
	p.next()
	p.parseModuleSource()
	p.semicolon()
	return &EmptyStmt{Span{start, p.prevEnd}}
}

// ---- Arrow functions --------------------------------------------------------

// isTSArrowHead reports whether the current `(` (or `async (` when isAsync is
// true) begins a TypeScript arrow function parameter list (with optional type
// annotations and optional `: ReturnType`) followed by `=>` on the same line.
func (p *parser) isTSArrowHead(isAsync bool) bool {
	return p.peekTS(func() bool {
		if isAsync {
			p.next() // past `async`
		}
		if p.tok != LParen {
			return false
		}
		p.skipTSParamList()
		if p.eat(Colon) {
			p.skipTSReturnType()
		}
		return p.tok == Arrow && !p.nlBefore
	})
}

// isTSGenericArrow reports whether the current `<` begins a generic arrow
// function `<T>(...)[: R] => ...` rather than an angle-bracket assertion
// `<T>expr`.
func (p *parser) isTSGenericArrow() bool {
	return p.peekTS(func() bool {
		p.skipTSTypeParams()
		if p.tok != LParen {
			return false
		}
		p.skipTSParamList()
		if p.eat(Colon) {
			p.skipTSReturnType()
		}
		return p.tok == Arrow && !p.nlBefore
	})
}

// isTSAsyncGenericArrow reports whether `async <...>` begins an async generic
// arrow function `async <T>(...)[: R] => ...` rather than a comparison
// `async < b`.
func (p *parser) isTSAsyncGenericArrow() bool {
	return p.peekTS(func() bool {
		p.next() // past `async`
		p.skipTSTypeParams()
		if p.tok != LParen {
			return false
		}
		p.skipTSParamList()
		if p.eat(Colon) {
			p.skipTSReturnType()
		}
		return p.tok == Arrow && !p.nlBefore
	})
}

// parseTSArrowParams parses `(params)` of a TypeScript arrow function,
// stripping `this: T`, `?`, `: Type`, and `: Type` on rest parameters while
// enforcing async arrow `await` restrictions when isAsync is true.
func (p *parser) parseTSArrowParams(isAsync bool) (params []Pattern, rest Pattern) {
	outerAwait := p.awaitKw
	if isAsync {
		p.setAwaitKw(true)
	}
	p.expect(LParen)
	first := true
	for p.tok != RParen {
		if first && p.tok == KwThis {
			first = false
			p.next()
			p.expect(Colon)
			p.skipTSType()
			if p.tok != RParen {
				p.expect(Comma)
			}
			continue
		}
		first = false
		if p.eat(Ellipsis) {
			rest = p.parseBindingTarget()
			if p.eat(Colon) {
				p.skipTSType()
			}
			if p.tok == Assign {
				p.fail(p.start, "Rest parameter may not have a default initializer")
			}
			if p.tok != RParen {
				p.fail(p.start, "Rest parameter must be last formal parameter")
			}
			break
		}
		params = append(params, p.parseParamElement())
		if p.tok != RParen {
			p.expect(Comma)
		}
	}
	if isAsync {
		p.awaitKw = outerAwait
		p.reword()
	}
	p.next() // consume `)`
	if isAsync {
		awaitPos := -1
		for _, prm := range params {
			Inspect(prm, func(n Node) bool {
				if awaitPos >= 0 {
					return false
				}
				switch n := n.(type) {
				case *AwaitExpr:
					awaitPos = n.Pos
					return false
				case *Function:
					return false
				}
				return true
			})
		}
		if awaitPos >= 0 {
			p.fail(awaitPos, "Illegal await-expression in formal parameters of async function")
		}
	}
	return params, rest
}

// ---- Generic call / new / tagged template type arguments --------------------

// tryTSCallTypeArgs speculatively parses `<TypeArgs>` after a callee expression
// in parseCallTail. It succeeds only when the token following `>` is a valid
// continuation for generic calls, tagged templates, `new C<T>`, or TS 4.7
// instantiation expressions, so `a < b && c > d` and `a < b > c` backtrack
// cleanly into JavaScript relational expressions.
func (p *parser) tryTSCallTypeArgs(allowCall bool) bool {
	return p.tryTS(func() bool {
		p.skipTSTypeArgs()
		if !allowCall {
			// Inside `new Callee<T>(...)` or `new Callee<T>`
			switch p.tok {
			case LParen, Template, Dot, Semicolon, Comma, RParen, RBrack, RBrace, Colon, EOF:
				return true
			case Identifier:
				if !p.nlBefore && (p.isIdent("as") || p.isIdent("satisfies")) {
					return true
				}
			}
			return p.nlBefore && !p.canStartExpr()
		}
		switch p.tok {
		case LParen, Template, Dot, QuestionDot,
			Semicolon, Comma, RParen, RBrack, RBrace, Colon, EOF,
			Question, Eq, NotEq, StrictEq, StrictNeq, LogAnd, LogOr, Nullish, KwInstanceof, KwIn:
			return true
		case Identifier:
			if !p.nlBefore && (p.isIdent("as") || p.isIdent("satisfies")) {
				return true
			}
		}
		return p.nlBefore && !p.canStartExpr()
	})
}

// canStartExpr reports whether the current token can begin a JavaScript
// UnaryExpression (used after `>` to avoid misreading `(a < b) > expr` as an
// instantiation expression).
func (p *parser) canStartExpr() bool {
	switch p.tok {
	case Identifier, Number, BigInt, String, Template, Regex, PrivateIdent, EscapedWord,
		LParen, LBrack, LBrace,
		Plus, Minus, Not, BitNot, Inc, Dec, Div, DivAssign,
		KwThis, KwSuper, KwNew, KwFunction, KwClass, KwTrue, KwFalse, KwNull,
		KwTypeof, KwVoid, KwDelete, KwAwait, KwYield, KwImport, KwLet:
		return true
	}
	return false
}

// ---- Classes ----------------------------------------------------------------

// checkTSCtorParamProp rejects TypeScript constructor parameter properties
// (`constructor(public x: number)` / `private` / `protected` / `readonly` /
// `override`) with a clear error naming parameter properties.
func (p *parser) checkTSCtorParamProp() {
	switch p.tok {
	case KwPublic, KwPrivate, KwProtected:
		p.fail(p.start, "TypeScript constructor parameter properties are not supported in type-stripping mode")
	case Identifier:
		if p.isIdent("readonly") || p.isIdent("override") {
			tok, _, _ := p.peek()
			switch tok {
			case Colon, Question, Assign, Comma, RParen:
				// Plain parameter literally named `readonly` or `override`.
				return
			}
			p.fail(p.start, "TypeScript constructor parameter properties are not supported in type-stripping mode")
		}
	}
}

// parseTSClassModifiers consumes any leading TypeScript/JS class member
// modifiers (`public`, `private`, `protected`, `static`, `readonly`,
// `override`, `abstract`, `declare`, `accessor`) in any order, without
// mistaking a member literally named after a modifier for a modifier.
func (p *parser) parseTSClassModifiers() (isStatic, isDeclare, isAbstract, staticBlock bool) {
	for {
		tok := p.tok
		isMod := false
		switch tok {
		case KwPublic, KwPrivate, KwProtected, KwStatic:
			isMod = true
		case Identifier:
			if !p.escaped {
				switch p.val {
				case "readonly", "override", "abstract", "declare", "accessor":
					isMod = true
				}
			}
		}
		if !isMod {
			return isStatic, isDeclare, isAbstract, false
		}
		nextTok, _, _ := p.peek()
		// If followed by a member punctuation token, this word is the member name itself.
		switch nextTok {
		case LParen, Lt, Shl, Assign, Semicolon, RBrace, Colon, Question, Not:
			return isStatic, isDeclare, isAbstract, false
		case LBrace:
			if tok == KwStatic && !isStatic && !isDeclare && !isAbstract {
				p.next() // consume `static`
				return true, false, false, true
			}
			return isStatic, isDeclare, isAbstract, false
		}
		switch tok {
		case KwStatic:
			isStatic = true
		case Identifier:
			switch p.val {
			case "declare":
				isDeclare = true
			case "abstract":
				isAbstract = true
			}
		}
		p.next()
	}
}

// trySkipTSClassIndexSig checks whether `[` in a class body begins a TypeScript
// index signature `[key: KeyType]: ValType;` rather than a computed class
// member `[expr]`.
func (p *parser) trySkipTSClassIndexSig() bool {
	return p.tryTS(func() bool {
		p.expect(LBrack)
		if p.tok != Identifier && p.tok != KwLet {
			return false
		}
		p.next()
		if !p.eat(Colon) {
			return false
		}
		p.skipTSType()
		p.expect(RBrack)
		p.eat(Question)
		if p.eat(Colon) {
			p.skipTSType()
		}
		p.semicolon()
		return true
	})
}

// skipTSHeritageList parses a comma-separated list of heritage type references
// in `interface ... extends A<T>, B` or `class ... implements I1<T>, I2`.
func (p *parser) skipTSHeritageList() {
	for {
		p.skipTSTypeRef()
		if !p.eat(Comma) {
			break
		}
	}
}

// ---- Core TypeScript Type Grammar -------------------------------------------

// skipTSType skips any TypeScript type expression (allowing conditional types
// and function/constructor types).
func (p *parser) skipTSType() {
	p.skipTSConditionalType(true)
}

// skipTSNonConditionalType skips a type expression where `extends ... ? :` is
// not parsed as a conditional type (used for the `extends` check type of a
// conditional type and for `infer U extends Constraint`).
func (p *parser) skipTSNonConditionalType() {
	p.skipTSConditionalType(false)
}

// skipTSReturnType skips a function/method/arrow return type, including type
// predicates (`x is T`, `this is T`, `asserts x`, `asserts x is T`,
// `asserts this`, `asserts this is T`).
func (p *parser) skipTSReturnType() {
	p.enter()
	defer p.leave()
	if p.isIdent("asserts") {
		if tok, nl, _ := p.peek(); !nl && (tok == Identifier || tok == KwThis) {
			p.next() // consume `asserts`
			p.next() // consume param name or `this`
			if p.isIdent("is") && !p.nlBefore {
				p.next()
				p.skipTSType()
			}
			return
		}
	}
	if p.tok == Identifier || p.tok == KwThis {
		if tok, nl, val := p.peek(); !nl && tok == Identifier && val == "is" {
			p.next() // consume param name or `this`
			p.next() // consume `is`
			p.skipTSType()
			return
		}
	}
	p.skipTSType()
}

func (p *parser) skipTSConditionalType(allowCond bool) {
	p.enter()
	defer p.leave()
	// Function and constructor types bind looser than union/intersection.
	switch {
	case p.isTSLt():
		// Generic function type: `<T>(...) => R`
		p.skipTSTypeParams()
		p.skipTSParamList()
		p.expect(Arrow)
		p.skipTSReturnType()
		return
	case p.tok == KwNew:
		// Constructor type: `new [<T>](...) => R`
		p.next()
		if p.isTSLt() {
			p.skipTSTypeParams()
		}
		p.skipTSParamList()
		p.expect(Arrow)
		p.skipTSReturnType()
		return
	case p.isIdent("abstract"):
		if tok, nl, _ := p.peek(); tok == KwNew && !nl {
			p.next() // consume `abstract`
			p.next() // consume `new`
			if p.isTSLt() {
				p.skipTSTypeParams()
			}
			p.skipTSParamList()
			p.expect(Arrow)
			p.skipTSReturnType()
			return
		}
	case p.tok == LParen:
		if p.trySkipTSFuncType() {
			return
		}
	}

	p.skipTSUnionType()
	if allowCond && p.tok == KwExtends {
		p.next()
		p.skipTSNonConditionalType()
		p.expect(Question)
		p.skipTSType()
		p.expect(Colon)
		p.skipTSType()
	}
}

// trySkipTSFuncType speculatively parses `(...) => ReturnType`. If `=>` does
// not follow `)`, it backtracks so `(` can be parsed as a parenthesized type.
func (p *parser) trySkipTSFuncType() bool {
	return p.tryTS(func() bool {
		p.skipTSParamList()
		if p.tok != Arrow || p.nlBefore {
			return false
		}
		p.next() // consume `=>`
		p.skipTSReturnType()
		return true
	})
}

func (p *parser) skipTSUnionType() {
	p.eat(BitOr) // optional leading `|`
	p.skipTSIntersectionType()
	for p.eat(BitOr) {
		p.skipTSIntersectionType()
	}
}

func (p *parser) skipTSIntersectionType() {
	p.eat(BitAnd) // optional leading `&`
	p.skipTSTypeOperator()
	for p.eat(BitAnd) {
		p.skipTSTypeOperator()
	}
}

func (p *parser) skipTSTypeOperator() {
	p.enter()
	defer p.leave()
	if p.tok == Identifier && !p.escaped {
		switch p.val {
		case "keyof", "readonly":
			if tok, _, _ := p.peek(); !isTSTypeEndTok(tok) {
				p.next()
				p.skipTSTypeOperator()
				return
			}
		case "unique":
			if tok, nl, val := p.peek(); !nl && tok == Identifier && val == "symbol" {
				p.next() // consume `unique`
				p.next() // consume `symbol`
				return
			}
		case "infer":
			if tok, nl, _ := p.peek(); !nl && p.isTSTypeNameTok(tok) {
				p.next() // consume `infer`
				p.next() // consume inferred type parameter name
				if p.eat(KwExtends) {
					p.skipTSNonConditionalType()
				}
				return
			}
		}
	}
	p.skipTSPostfixType()
}

// isTSTypeEndTok reports tokens that cannot begin a type after a contextual
// type operator (`keyof`, `readonly`), meaning the word itself is a type name.
func isTSTypeEndTok(tok Token) bool {
	switch tok {
	case EOF, Semicolon, Comma, RParen, RBrack, RBrace, Gt, Shr, UShr, GtEq, ShrAssign, UShrAssign,
		BitOr, BitAnd, Assign, Question, Colon, Arrow, Dot:
		return true
	}
	return false
}

func (p *parser) skipTSPostfixType() {
	p.skipTSPrimaryType()
	// `[no LineTerminator here]` before `[` so a property signature without a
	// semicolon is not merged with a `[k: string]: V` index signature or
	// computed member on the next line.
	for p.tok == LBrack && !p.nlBefore {
		p.next()
		if !p.eat(RBrack) {
			p.skipTSType()
			p.expect(RBrack)
		}
	}
}

func (p *parser) skipTSPrimaryType() {
	switch p.tok {
	case KwVoid, KwNull, KwTrue, KwFalse, KwThis, String, Number, BigInt:
		p.next()
	case Minus, Plus:
		p.next()
		if p.tok != Number && p.tok != BigInt {
			p.unexpected()
		}
		p.next()
	case Template:
		p.skipTSTemplateType()
	case KwTypeof:
		p.next()
		if p.tok == KwImport {
			p.skipTSImportType()
			return
		}
		if p.tok == KwThis {
			p.next()
		} else {
			p.skipTSIdentName()
		}
		for p.eat(Dot) {
			p.skipTSIdentName()
		}
		if p.isTSLt() && !p.nlBefore {
			p.skipTSTypeArgs()
		}
	case KwImport:
		p.skipTSImportType()
	case LParen:
		p.next()
		p.skipTSType()
		p.expect(RParen)
	case LBrack:
		p.skipTSTupleType()
	case LBrace:
		p.skipTSTypeLiteral()
	case Identifier, KwAwait, KwYield, KwLet, KwImplements, KwInterface, KwPackage, KwPrivate, KwProtected, KwPublic, KwStatic:
		p.skipTSTypeRef()
	default:
		p.unexpected()
	}
}

// skipTSTypeRef skips a type reference: `Foo`, `A.B.C`, `Foo<T, U>`.
func (p *parser) skipTSTypeRef() {
	p.skipTSIdentName()
	for p.eat(Dot) {
		p.skipTSIdentName()
	}
	if p.isTSLt() && !p.nlBefore {
		p.skipTSTypeArgs()
	}
}

// skipTSImportType skips `import("mod"[, { with: ... }])[.A.B][<T>]`.
func (p *parser) skipTSImportType() {
	p.expect(KwImport)
	p.expect(LParen)
	p.skipTSType()
	if p.eat(Comma) && p.tok != RParen {
		p.skipTSType()
		p.eat(Comma)
	}
	p.expect(RParen)
	for p.eat(Dot) {
		p.skipTSIdentName()
	}
	if p.isTSLt() && !p.nlBefore {
		p.skipTSTypeArgs()
	}
}

// skipTSTemplateType skips a template literal type `` `a${T}b` `` with
// arbitrarily nested type expressions inside `${...}`.
func (p *parser) skipTSTemplateType() {
	for {
		if p.tail {
			p.next()
			return
		}
		p.next() // past `${`
		p.skipTSType()
		if p.tok != RBrace {
			p.unexpected()
		}
		p.rescanTemplateContinuation()
	}
}

// skipTSTupleType skips `[T, U?, ...V[]]` and named tuples
// `[a: T, b?: U, ...rest: V[]]`.
func (p *parser) skipTSTupleType() {
	p.expect(LBrack)
	for p.tok != RBrack {
		p.eat(Ellipsis)
		// Check for named tuple element: `label[?]: Type`.
		if p.isTSIdentNameTok(p.tok) && p.isTSNamedTupleElem() {
			p.next()
			p.eat(Question)
			p.expect(Colon)
			p.skipTSType()
		} else {
			p.skipTSType()
			p.eat(Question)
		}
		if p.tok != RBrack {
			p.expect(Comma)
		}
	}
	p.next() // consume `]`
}

func (p *parser) isTSNamedTupleElem() bool {
	return p.peekTS(func() bool {
		p.next() // past label
		p.eat(Question)
		return p.tok == Colon
	})
}

// skipTSTypeLiteral skips `{ ... }` in object type literals and interface
// bodies, handling mapped types, call/construct signatures, index signatures,
// getters/setters, readonly modifiers, methods, and properties separated by
// `;`, `,`, or newlines.
func (p *parser) skipTSTypeLiteral() {
	p.expect(LBrace)
	for p.tok != RBrace {
		if p.tok == EOF {
			p.unexpected()
		}
		if p.eat(Semicolon) || p.eat(Comma) {
			continue
		}
		if p.trySkipTSMappedType() {
			p.skipTSTypeMemberSep()
			continue
		}
		p.skipTSTypeMember()
		p.skipTSTypeMemberSep()
	}
	p.next() // consume `}`
}

func (p *parser) skipTSTypeMemberSep() {
	if p.tok == Semicolon || p.tok == Comma {
		p.next()
		return
	}
	if p.tok == RBrace || p.nlBefore {
		return
	}
	p.unexpected()
}

// trySkipTSMappedType skips `[+|-]readonly [K in T [as P]][+|-]?[: V]`.
func (p *parser) trySkipTSMappedType() bool {
	return p.tryTS(func() bool {
		if p.tok == Plus || p.tok == Minus {
			p.next()
			if !p.isIdent("readonly") {
				return false
			}
			p.next()
		} else if p.isIdent("readonly") {
			p.next()
		}
		if !p.eat(LBrack) {
			return false
		}
		if !p.isTSTypeNameTok(p.tok) {
			return false
		}
		p.next()
		if !p.eat(KwIn) {
			return false
		}
		p.skipTSType()
		if p.isIdent("as") {
			p.next()
			p.skipTSType()
		}
		p.expect(RBrack)
		if p.tok == Plus || p.tok == Minus {
			p.next()
			p.expect(Question)
		} else {
			p.eat(Question)
		}
		if p.eat(Colon) {
			p.skipTSType()
		}
		return true
	})
}

func (p *parser) skipTSTypeMember() {
	// Call signature: `[<T>](params)[: R]`
	if p.tok == LParen || p.isTSLt() {
		if p.isTSLt() {
			p.skipTSTypeParams()
		}
		p.skipTSParamList()
		if p.eat(Colon) {
			p.skipTSReturnType()
		}
		return
	}
	// Construct signature: `[abstract] new [<T>](params)[: R]`
	if p.tok == KwNew {
		if tok, _, _ := p.peek(); tok == LParen || tok == Lt || tok == Shl {
			p.next()
			if p.isTSLt() {
				p.skipTSTypeParams()
			}
			p.skipTSParamList()
			if p.eat(Colon) {
				p.skipTSReturnType()
			}
			return
		}
	}
	if p.isIdent("abstract") {
		if tok, _, _ := p.peek(); tok == KwNew {
			p.next()
			p.next()
			if p.isTSLt() {
				p.skipTSTypeParams()
			}
			p.skipTSParamList()
			if p.eat(Colon) {
				p.skipTSReturnType()
			}
			return
		}
	}
	// Optional `readonly` modifier (not a property named `readonly`).
	if p.isIdent("readonly") {
		if tok, _, _ := p.peek(); tok != Colon && tok != Question && tok != LParen && tok != Lt && tok != Shl && tok != Semicolon && tok != Comma && tok != RBrace {
			p.next()
		}
	}
	// Optional `get` / `set` accessor signature.
	if p.isIdent("get") || p.isIdent("set") {
		if tok, _, _ := p.peek(); tok != Colon && tok != Question && tok != LParen && tok != Lt && tok != Shl && tok != Semicolon && tok != Comma && tok != RBrace {
			p.next()
			p.skipTSTypeMemberKey()
			p.eat(Question)
			p.skipTSParamList()
			if p.eat(Colon) {
				p.skipTSReturnType()
			}
			return
		}
	}
	// Index signature `[k: KeyType]: ValType` vs computed property/method `[expr]`.
	if p.tok == LBrack {
		if p.trySkipTSIndexSigInType() {
			return
		}
		p.next() // consume `[`
		p.parseAssign(false)
		p.expect(RBrack)
	} else {
		p.skipTSTypeMemberKey()
	}
	p.eat(Question)
	if p.tok == LParen || p.isTSLt() {
		if p.isTSLt() {
			p.skipTSTypeParams()
		}
		p.skipTSParamList()
		if p.eat(Colon) {
			p.skipTSReturnType()
		}
		return
	}
	if p.eat(Colon) {
		p.skipTSType()
	}
}

func (p *parser) trySkipTSIndexSigInType() bool {
	return p.tryTS(func() bool {
		p.expect(LBrack)
		if !p.isTSIdentNameTok(p.tok) {
			return false
		}
		p.next()
		if !p.eat(Colon) {
			return false
		}
		p.skipTSType()
		p.expect(RBrack)
		p.eat(Question)
		if p.eat(Colon) {
			p.skipTSType()
		}
		return true
	})
}

func (p *parser) skipTSTypeMemberKey() {
	switch p.tok {
	case String, Number, BigInt:
		p.next()
	case LBrack:
		p.next()
		p.parseAssign(false)
		p.expect(RBrack)
	default:
		p.skipTSIdentName()
	}
}

// skipTSTypeParams skips `<[const][in][out] T [extends U] [= V], ...>` with
// optional trailing comma.
func (p *parser) skipTSTypeParams() {
	p.enter()
	defer p.leave()
	p.expectTSLt()
	if p.isTSGt() {
		p.unexpected() // empty `<>` is invalid
	}
	for {
		// Type parameter modifiers: `const`, `in`, `out` (in any order).
		for {
			if p.tok == KwConst || p.tok == KwIn {
				p.next()
				continue
			}
			if p.isIdent("out") {
				if tok, _, _ := p.peek(); tok != Comma && tok != Assign && tok != KwExtends && tok != Gt && tok != Shr && tok != UShr && tok != GtEq && tok != ShrAssign && tok != UShrAssign {
					p.next()
					continue
				}
			}
			break
		}
		if !p.isTSTypeNameTok(p.tok) {
			p.unexpected()
		}
		p.next()
		if p.eat(KwExtends) {
			p.skipTSType()
		}
		if p.eat(Assign) {
			p.skipTSType()
		}
		if !p.eat(Comma) {
			break
		}
		if p.isTSGt() {
			break // trailing comma
		}
	}
	p.expectTSGt()
}

// skipTSTypeArgs skips `<T, U, ...>` using `>` token splitting.
func (p *parser) skipTSTypeArgs() {
	p.enter()
	defer p.leave()
	p.expectTSLt()
	if p.isTSGt() {
		p.unexpected() // empty `<>` is invalid
	}
	for {
		p.skipTSType()
		if !p.eat(Comma) {
			break
		}
	}
	p.expectTSGt()
}

// skipTSParamList skips a TypeScript parameter list `(a: A, b?: B = def, ...c: C[])`
// used in function types, call/construct signatures, ambient declarations, and
// speculative arrow lookahead.
func (p *parser) skipTSParamList() {
	p.enter()
	defer p.leave()
	p.expect(LParen)
	for p.tok != RParen {
		if p.tok == EOF {
			p.unexpected()
		}
		p.eat(Ellipsis)
		// Parameter modifiers in ambient/abstract signatures (`public`/`private`/`protected`/`readonly`/`override`).
		for p.tok == KwPublic || p.tok == KwPrivate || p.tok == KwProtected ||
			((p.isIdent("readonly") || p.isIdent("override")) && p.isTSParamModifier()) {
			p.next()
		}
		switch p.tok {
		case LBrace:
			p.skipTSBindingPattern(LBrace, RBrace)
		case LBrack:
			p.skipTSBindingPattern(LBrack, RBrack)
		case KwThis:
			p.next()
		default:
			if !p.isTSIdentNameTok(p.tok) {
				p.unexpected()
			}
			p.next()
		}
		p.eat(Question)
		if p.eat(Colon) {
			p.skipTSType()
		}
		if p.eat(Assign) {
			p.skipTSDefaultExpr()
		}
		if p.tok != RParen {
			p.expect(Comma)
		}
	}
	p.next() // consume `)`
}

func (p *parser) isTSParamModifier() bool {
	tok, _, _ := p.peek()
	switch tok {
	case Colon, Question, Assign, Comma, RParen:
		return false
	}
	return true
}

// skipTSBindingPattern skips `{ ... }` or `[ ... ]` inside a parameter list
// (for function types and arrow lookahead).
func (p *parser) skipTSBindingPattern(open, close Token) {
	p.enter()
	defer p.leave()
	p.expect(open)
	for p.tok != close {
		if p.tok == EOF {
			p.unexpected()
		}
		if open == LBrack && p.eat(Comma) {
			continue
		}
		if p.eat(Ellipsis) {
			switch p.tok {
			case LBrace:
				p.skipTSBindingPattern(LBrace, RBrace)
			case LBrack:
				p.skipTSBindingPattern(LBrack, RBrack)
			default:
				p.skipTSIdentName()
			}
			p.eat(Comma)
			break
		}
		if open == LBrace {
			// Property key: ident/keyword, string, number, bigint, or `[expr]`.
			switch p.tok {
			case LBrack:
				p.next()
				p.skipTSDefaultExprUntil(RBrack)
				p.expect(RBrack)
			case String, Number, BigInt:
				p.next()
			default:
				p.skipTSIdentName()
			}
			if p.eat(Colon) {
				switch p.tok {
				case LBrace:
					p.skipTSBindingPattern(LBrace, RBrace)
				case LBrack:
					p.skipTSBindingPattern(LBrack, RBrack)
				default:
					p.skipTSIdentName()
				}
			}
		} else {
			switch p.tok {
			case LBrace:
				p.skipTSBindingPattern(LBrace, RBrace)
			case LBrack:
				p.skipTSBindingPattern(LBrack, RBrack)
			default:
				p.skipTSIdentName()
			}
		}
		if p.eat(Assign) {
			p.skipTSDefaultExprUntil(close)
		}
		if p.tok != close {
			p.expect(Comma)
		}
	}
	p.next() // consume close
}

// skipTSDefaultExpr skips a default parameter initializer inside `(...)` until
// `,` or `)` at depth 0, in linear time, while handling regexes, templates, and
// generic type arguments like `new Map<string, number>()`.
func (p *parser) skipTSDefaultExpr() {
	p.skipTSDefaultExprUntil(RParen)
}

func (p *parser) skipTSDefaultExprUntil(stopClose Token) {
	paren, brack, brace := 0, 0, 0
	regexOK := true
	for {
		tok := p.tok
		if tok == EOF {
			p.unexpected()
		}
		if paren == 0 && brack == 0 && brace == 0 && (tok == Comma || tok == stopClose) {
			return
		}
		switch tok {
		case LParen:
			paren++
			regexOK = true
			p.next()
		case RParen:
			if paren == 0 {
				return
			}
			paren--
			regexOK = false
			p.next()
		case LBrack:
			brack++
			regexOK = true
			p.next()
		case RBrack:
			if brack == 0 {
				return
			}
			brack--
			regexOK = false
			p.next()
		case LBrace:
			brace++
			regexOK = true
			p.next()
		case RBrace:
			if brace == 0 {
				return
			}
			brace--
			regexOK = false
			p.next()
		case Template:
			p.skipTSTemplate()
			regexOK = false
		case Div, DivAssign:
			if regexOK {
				p.rescanRegex()
				p.next()
				regexOK = false
			} else {
				p.next()
				regexOK = true
			}
		case Lt, Shl:
			// Handle generic calls/instantiations with commas inside defaults,
			// e.g. `(m = new Map<string, number>()) => m`.
			if !regexOK && p.tryTSCallTypeArgs(true) {
				regexOK = false
				continue
			}
			p.next()
			regexOK = true
		case Identifier:
			if !regexOK && !p.nlBefore && (p.isIdent("as") || p.isIdent("satisfies")) {
				isAs := p.val == "as"
				p.next()
				if isAs && p.tok == KwConst {
					p.next()
				} else {
					p.skipTSType()
				}
				regexOK = false
				continue
			}
			p.next()
			regexOK = false
		case PrivateIdent, EscapedWord, Number, BigInt, String, Regex,
			KwThis, KwSuper, KwTrue, KwFalse, KwNull, Inc, Dec:
			p.next()
			regexOK = false
		default:
			p.next()
			regexOK = true
		}
	}
}
