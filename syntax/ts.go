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
// declared only as a pure type-only declaration (type/interface/import type),
// is not an ambient runtime value (`declare const/let/var/function/class`),
// and has no runtime binding in the module scope.
func (r *resolver) elideTSDefaultTypeExport(root *Scope, m *Module) {
	if len(m.tsTypeNames) == 0 {
		return
	}
	removed := false
	for i, st := range m.Body {
		ed, ok := st.(*ExportDefault)
		if !ok || !ed.bareIdent {
			continue
		}
		id, ok := ed.Decl.(*Ident)
		if !ok || !m.tsTypeNames[id.Name] || m.tsAmbientNames[id.Name] || root.Lookup(id.Name) != nil {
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

// tsSpecRule identifies a speculative TypeScript lookahead/backtrack rule for
// failure memoization in parser.tsFailMemo (preventing O(2^N) backtracking).
type tsSpecRule uint8

const (
	tsRuleNone tsSpecRule = iota
	tsRuleTypeAliasDecl
	tsRuleInterfaceDecl
	tsRuleNamespaceDecl
	tsRuleImportEquals
	tsRuleImportType
	tsRuleTypeModImportExport
	tsRuleArrowHead
	tsRuleAsyncArrowHead
	tsRuleGenericArrow
	tsRuleAsyncGenericArrow
	tsRuleAsyncSingleArrow
	tsRuleCallTypeArgs
	tsRuleNewTypeArgs
	tsRuleClassIndexSig
	tsRuleFuncType
	tsRuleNamedTupleElem
	tsRuleMappedType
	tsRuleIndexSigInType
	tsRuleInferExtends
	tsRuleDefaultGenericArrow
	tsRuleDefaultAngle
	tsRuleDefaultAsyncGeneric
	tsRuleBalancedAs
)

// Enclosing colon contexts that expect a top-level `:` (or `,` in switch case)
// so speculative TS arrow return-type parsing does not hijack the enclosing `:`.
const (
	colonNone uint8 = iota
	colonTernary
	colonSwitchCase
)

// pollTS checks Options.Stop periodically during TypeScript speculative
// lookahead and type-stripping loops so cancellation is prompt even within a
// single statement.
func (p *parser) pollTS() {
	if p.stop != nil {
		n := p.tsTicks
		p.tsTicks = n + 1
		if n&(stopEvery-1) == 0 {
			stopNow(p.stop)
		}
	}
}

type tsSnapshot struct {
	lexer         lexer
	prevEnd       int
	depth         int
	lines         int
	awaitKw       bool
	yieldKw       bool
	colonCtx      uint8
	funcDepth     int
	nonArrowDepth int
	blockDepth    int
	inLoop        int32
	inSwitch      int32
	labelsLen     int
	labelBase     int
	pendingLabels int
	asyncNL       int
	spreadComma   int
}

func (p *parser) saveTS() tsSnapshot {
	return tsSnapshot{
		lexer:         p.lexer,
		prevEnd:       p.prevEnd,
		depth:         p.depth,
		lines:         len(p.file.lineStarts),
		awaitKw:       p.awaitKw,
		yieldKw:       p.yieldKw,
		colonCtx:      p.colonCtx,
		funcDepth:     p.funcDepth,
		nonArrowDepth: p.nonArrowDepth,
		blockDepth:    p.blockDepth,
		inLoop:        p.inLoop,
		inSwitch:      p.inSwitch,
		labelsLen:     len(p.labels),
		labelBase:     p.labelBase,
		pendingLabels: p.pendingLabels,
		asyncNL:       p.asyncNL,
		spreadComma:   p.spreadComma,
	}
}

func (p *parser) restoreTS(s tsSnapshot) {
	p.lexer = s.lexer
	p.prevEnd = s.prevEnd
	p.depth = s.depth
	p.file.lineStarts = p.file.lineStarts[:s.lines]
	p.awaitKw = s.awaitKw
	p.yieldKw = s.yieldKw
	p.colonCtx = s.colonCtx
	p.funcDepth = s.funcDepth
	p.nonArrowDepth = s.nonArrowDepth
	p.blockDepth = s.blockDepth
	p.inLoop = s.inLoop
	p.inSwitch = s.inSwitch
	p.labels = p.labels[:s.labelsLen]
	p.labelBase = s.labelBase
	p.pendingLabels = s.pendingLabels
	p.asyncNL = s.asyncNL
	p.spreadComma = s.spreadComma
}

func (p *parser) tsMemoKey(rule tsSpecRule) uint64 {
	var mode uint64
	if p.strict {
		mode |= 1
	}
	if p.awaitKw {
		mode |= 2
	}
	if p.yieldKw {
		mode |= 4
	}
	mode |= uint64(p.colonCtx&3) << 3
	return uint64(p.start)<<11 | uint64(rule)<<5 | mode
}

// tryTS runs fn speculatively. If fn returns false or triggers a parser
// bailout error, the lexer, position, recursion depth, statement context, and
// line table are restored cleanly so the caller can fall back to JavaScript
// parsing. Failed attempts are memoized by (byteOffset, rule, mode) across
// backtracks so nested speculative parses cannot blow up exponentially.
// Interrupt errors (stopped) always propagate.
func (p *parser) tryTS(rule tsSpecRule, fn func() bool) (ok bool) {
	p.pollTS()
	var key uint64
	if rule != tsRuleNone {
		key = p.tsMemoKey(rule)
		if _, failed := p.tsFailMemo[key]; failed {
			return false
		}
	}
	snap := p.saveTS()
	prevDepthExceeded := p.depthExceeded
	p.depthExceeded = false
	defer func() {
		hitDepth := p.depthExceeded
		p.depthExceeded = prevDepthExceeded
		if r := recover(); r != nil {
			if _, isBail := r.(bailout); isBail {
				p.restoreTS(snap)
				ok = false
			} else {
				p.restoreTS(snap)
				panic(r)
			}
		} else if !ok {
			p.restoreTS(snap)
		}
		if !ok && !hitDepth && rule != tsRuleNone {
			if p.tsFailMemo == nil {
				p.tsFailMemo = make(map[uint64]struct{})
			}
			p.tsFailMemo[key] = struct{}{}
		}
	}()
	return fn()
}

// peekTS runs fn purely for lookahead and unconditionally restores parser
// state on return (including on bailout), memoizing failed attempts.
func (p *parser) peekTS(rule tsSpecRule, fn func() bool) (ok bool) {
	p.pollTS()
	var key uint64
	if rule != tsRuleNone {
		key = p.tsMemoKey(rule)
		if _, failed := p.tsFailMemo[key]; failed {
			return false
		}
	}
	snap := p.saveTS()
	prevDepthExceeded := p.depthExceeded
	p.depthExceeded = false
	defer func() {
		hitDepth := p.depthExceeded
		p.depthExceeded = prevDepthExceeded
		if r := recover(); r != nil {
			if _, isBail := r.(bailout); isBail {
				ok = false
			} else {
				p.restoreTS(snap)
				panic(r)
			}
		}
		p.restoreTS(snap)
		if !ok && !hitDepth && rule != tsRuleNone {
			if p.tsFailMemo == nil {
				p.tsFailMemo = make(map[uint64]struct{})
			}
			p.tsFailMemo[key] = struct{}{}
		}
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

// eatTSGt consumes a single `>`, rewinding and rescanning the remainder of
// compound `>` tokens (`>>`, `>>>`, `>=`, `>>=`, `>>>=`) so sequences like
// `>=>`, `>===`, `>==`, and `>>>>` produce the exact following token.
func (p *parser) eatTSGt() bool {
	switch p.tok {
	case Gt:
		p.next()
		return true
	case Shr, UShr, GtEq, ShrAssign, UShrAssign:
		p.prevEnd = p.start + 1
		p.lexer.pos = p.start + 1
		p.lexer.next()
		if reclassifiable[p.tok] {
			p.reclassify()
		}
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
	if !p.isModule || p.funcDepth != 0 || p.blockDepth != 0 || p.inSwitch != 0 || name == "" {
		return
	}
	if p.tsTypeNames == nil {
		p.tsTypeNames = make(map[string]bool)
	}
	p.tsTypeNames[name] = true
}

func (p *parser) recordTSAmbientName(name string) {
	if !p.isModule || p.funcDepth != 0 || p.blockDepth != 0 || p.inSwitch != 0 || name == "" {
		return
	}
	if p.tsAmbientNames == nil {
		p.tsAmbientNames = make(map[string]bool)
	}
	p.tsAmbientNames[name] = true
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
		if st := p.tryParseTSTypeAliasDecl(p.start); st != nil {
			return st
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

// tryParseTSTypeAliasDecl speculatively parses `type Name[<T>] = Type;` in a
// single pass (avoiding re-parsing `<T>` on success, which would be O(2^N)
// when computed keys nest inside type-parameter defaults). Returns nil when
// `type` starts a JS expression such as `type = 1`, `type()`, `type as number`,
// or `type\nx = 1`.
func (p *parser) tryParseTSTypeAliasDecl(start int) Stmt {
	var name string
	ok := p.tryTS(tsRuleTypeAliasDecl, func() bool {
		p.next() // past `type`
		if p.nlBefore || !p.isTSTypeNameTok(p.tok) {
			return false
		}
		name = p.val
		p.next() // past name
		if p.tok == Assign {
			return true
		}
		if p.isTSLt() {
			p.skipTSTypeParams()
			return p.tok == Assign
		}
		return false
	})
	if !ok {
		return nil
	}
	p.recordTSTypeName(name)
	p.next() // consume `=`
	p.skipTSType()
	p.semicolon()
	return &EmptyStmt{Span{start, p.prevEnd}}
}

func (p *parser) parseTSTypeAliasDecl(start int) Stmt {
	p.next() // consume `type`
	if p.nlBefore || !p.isTSTypeNameTok(p.tok) {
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
	return p.peekTS(tsRuleInterfaceDecl, func() bool {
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
	return p.peekTS(tsRuleNamespaceDecl, func() bool {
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
			p.pollTS()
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
// *EmptyStmt while recording top-level ambient value names in tsAmbientNames
// (and `declare type`/`declare interface` in tsTypeNames).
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
			p.pollTS()
			target := p.parseBindingTarget()
			for _, id := range boundNames(target, nil) {
				p.recordTSAmbientName(id.Name)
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
		return p.parseTSTypeAliasDecl(start)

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
			p.recordTSAmbientName(name)
			for p.eat(Dot) {
				p.pollTS()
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
		p.recordTSAmbientName(p.val)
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
		p.recordTSAmbientName(p.val)
		p.next()
	}
	if p.isTSLt() {
		p.skipTSTypeParams()
	}
	if p.eat(KwExtends) {
		p.parseLeftHandSide()
		if p.isTSLt() {
			p.skipTSTypeArgs()
		}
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
		p.recordTSAmbientName(p.val)
		p.next()
	}
	p.skipTSBalancedBraces()
	return &EmptyStmt{Span{start, p.prevEnd}}
}

// skipTSBalancedBraces skips a `{ ... }` block (used for ambient `declare`
// namespaces, modules, globals, classes, and enums), respecting strings,
// comments, line numbers, regex literals, and template literals with `${...}`
// interpolations.
func (p *parser) skipTSBalancedBraces() {
	p.expect(LBrace)
	p.skipTSBalancedExpr(RBrace, false, true)
	p.expect(RBrace)
}

func (p *parser) skipTSTemplate() {
	p.enter()
	defer p.leave()
	for {
		p.pollTS()
		if p.tail {
			p.next()
			return
		}
		p.next() // past `${`
		p.skipTSBalancedExpr(RBrace, false, false)
		if p.tok != RBrace {
			p.unexpected()
		}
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
	return p.peekTS(tsRuleImportEquals, func() bool {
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
	return p.peekTS(tsRuleImportType, func() bool {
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
			p.pollTS()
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
					p.pollTS()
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
					p.pollTS()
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
// than a specifier named `type` (e.g. `{ type }`, `{ type as t }`, or
// `{ type as as }`).
func (p *parser) isTSTypeModifierInImportExport() bool {
	if !p.isIdent("type") {
		return false
	}
	return p.peekTS(tsRuleTypeModImportExport, func() bool {
		p.next() // past `type`
		if p.tok == Comma || p.tok == RBrace {
			return false
		}
		if p.isIdent("as") {
			p.next() // past first `as`
			if p.tok == Comma || p.tok == RBrace {
				// `{ type as }` -> `type` is the modifier, `as` is the name.
				return true
			}
			if p.isIdent("as") {
				p.next() // past second `as`
				// `{ type as as }` -> `type` aliased to `as` (JS).
				// `{ type as as x }` -> `type` is the modifier, `as` aliased to `x`.
				return p.tok != Comma && p.tok != RBrace
			}
			// `{ type as x }` -> `type` is the imported/exported name.
			return false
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
			tok, _, _ := p.peek()
			switch {
			case tok == LBrace:
				return p.parseTSExportTypeNamed(start)
			case tok == Mul:
				return p.parseTSExportTypeAll(start)
			default:
				if st := p.tryParseTSTypeAliasDecl(start); st != nil {
					return st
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
		p.pollTS()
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

// isTSAsyncSingleParamArrow reports whether `async as` / `async satisfies`
// is followed on the same line by `=>` (so `async as => body` parses as an
// async arrow, while `async as number` / `async satisfies T` parses as a type
// assertion / satisfies expression).
func (p *parser) isTSAsyncSingleParamArrow() bool {
	return p.peekTS(tsRuleAsyncSingleArrow, func() bool {
		p.next() // past `async`
		p.next() // past `as` / `satisfies`
		return p.tok == Arrow && !p.nlBefore
	})
}

// tryParseTSArrowHead speculatively parses `(params)[: ReturnType] => body`
// (or `async (params)[: ReturnType] => body` when isAsync is true). When inside
// a ternary consequent or switch case (`colonCtx != colonNone`) and a return-type
// `:` was consumed, the arrow body is parsed inside tryTS and must be followed
// by the enclosing `:` (or `,` in a switch case) so `cond ? (a) : b => b + 1`
// and `switch (x) { case (a): b => b; }` backtrack cleanly.
func (p *parser) tryParseTSArrowHead(start int, isAsync, noIn bool) (Expr, bool) {
	rule := tsRuleArrowHead
	if isAsync {
		rule = tsRuleAsyncArrowHead
	}
	var params []Pattern
	var rest Pattern
	var parsedFn Expr
	ok := p.tryTS(rule, func() bool {
		if isAsync {
			p.next() // consume `async`
		}
		if p.tok != LParen {
			return false
		}
		params, rest = p.parseTSArrowParams(isAsync)
		hasRetType := false
		if p.eat(Colon) {
			hasRetType = true
			p.skipTSReturnType()
		}
		if p.tok != Arrow || p.nlBefore {
			return false
		}
		if hasRetType && p.colonCtx != colonNone {
			parsedFn = p.parseArrowBody(start, params, rest, isAsync, noIn)
			return p.tok == Colon || (p.colonCtx == colonSwitchCase && p.tok == Comma)
		}
		return true
	})
	if !ok {
		return nil, false
	}
	if isAsync {
		p.checkAsyncArrowAwait(params, rest)
	}
	if parsedFn != nil {
		return parsedFn, true
	}
	return p.parseArrowBody(start, params, rest, isAsync, noIn), true
}

// tryParseTSGenericArrow speculatively parses `[async] <T>(params)[: ReturnType] => body`.
func (p *parser) tryParseTSGenericArrow(start int, isAsync, noIn bool) (Expr, bool) {
	rule := tsRuleGenericArrow
	if isAsync {
		rule = tsRuleAsyncGenericArrow
	}
	var params []Pattern
	var rest Pattern
	var parsedFn Expr
	ok := p.tryTS(rule, func() bool {
		if isAsync {
			p.next() // consume `async`
		}
		p.skipTSTypeParams()
		if p.tok != LParen {
			return false
		}
		params, rest = p.parseTSArrowParams(isAsync)
		hasRetType := false
		if p.eat(Colon) {
			hasRetType = true
			p.skipTSReturnType()
		}
		if p.tok != Arrow || p.nlBefore {
			return false
		}
		if hasRetType && p.colonCtx != colonNone {
			parsedFn = p.parseArrowBody(start, params, rest, isAsync, noIn)
			return p.tok == Colon || (p.colonCtx == colonSwitchCase && p.tok == Comma)
		}
		return true
	})
	if !ok {
		return nil, false
	}
	if isAsync {
		p.checkAsyncArrowAwait(params, rest)
	}
	if parsedFn != nil {
		return parsedFn, true
	}
	return p.parseArrowBody(start, params, rest, isAsync, noIn), true
}

// parseTSArrowParams parses `(params)` of a TypeScript arrow function,
// stripping `this: T`, `?`, `: Type`, and `: Type` on rest parameters.
// Async arrow `await` validation runs in checkAsyncArrowAwait once `=>` is
// confirmed so calls like `async(a = await 1)` inside async functions still
// backtrack cleanly.
func (p *parser) parseTSArrowParams(isAsync bool) (params []Pattern, rest Pattern) {
	outerAwait := p.awaitKw
	if isAsync {
		p.setAwaitKw(true)
	}
	savedColon := p.colonCtx
	p.colonCtx = colonNone
	p.expect(LParen)
	first := true
	for p.tok != RParen {
		p.pollTS()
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
	p.colonCtx = savedColon
	if isAsync {
		p.awaitKw = outerAwait
		p.reword()
	}
	p.next() // consume `)`
	return params, rest
}

// checkAsyncArrowAwait rejects any `await` expression in an async arrow's
// formal parameters or rest parameter (including nested arrow parameters and
// class heritage/computed keys).
func (p *parser) checkAsyncArrowAwait(params []Pattern, rest Pattern) {
	awaitPos := -1
	var visit func(Node) bool
	visit = func(n Node) bool {
		if awaitPos >= 0 {
			return false
		}
		switch n := n.(type) {
		case *AwaitExpr:
			awaitPos = n.Pos
			return false
		case *Function:
			if n.IsArrow {
				for _, prm := range n.Params {
					Inspect(prm, visit)
				}
				if n.Rest != nil {
					Inspect(n.Rest, visit)
				}
			}
			return false
		case *Class:
			if n.Name != nil {
				visit(n.Name)
			}
			if n.Super != nil {
				Inspect(n.Super, visit)
			}
			for _, m := range n.Members {
				if m.Computed {
					Inspect(m.Key, visit)
				}
			}
			return false
		}
		return true
	}
	for _, prm := range params {
		Inspect(prm, visit)
	}
	if rest != nil {
		Inspect(rest, visit)
	}
	if awaitPos >= 0 {
		p.fail(awaitPos, "Illegal await-expression in formal parameters of async function")
	}
}

// ---- Generic call / new / tagged template type arguments --------------------

// tryTSCallTypeArgs speculatively parses `<TypeArgs>` after a callee expression
// in parseCallTail. It succeeds only when the token following `>` is a valid
// continuation for generic calls, tagged templates, `new C<T>`, or TS 4.7
// instantiation expressions, so `a < b && c > d` and `a < b > c` backtrack
// cleanly into JavaScript relational expressions.
func (p *parser) tryTSCallTypeArgs(allowCall bool) bool {
	rule := tsRuleCallTypeArgs
	if !allowCall {
		rule = tsRuleNewTypeArgs
	}
	return p.tryTS(rule, func() bool {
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
		KwTypeof, KwVoid, KwDelete, KwAwait, KwYield, KwImport:
		return true
	case KwLet:
		return !p.strict && !p.isLetDecl(true)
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
// `override`, `abstract`, `declare`, `accessor`) in any order, respecting ASI
// line breaks, disallowing duplicate `static`, and rejecting runtime-emitting
// `accessor` class fields.
func (p *parser) parseTSClassModifiers() (isStatic, isDeclare, isAbstract, staticBlock bool) {
	hasMod := false
	for {
		p.pollTS()
		tok := p.tok
		isMod := false
		switch tok {
		case KwStatic:
			isMod = !isStatic
		case KwPublic, KwPrivate, KwProtected:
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
		nextTok, nl, _ := p.peek()
		// If followed by a member punctuation token, this word is the member name itself.
		switch nextTok {
		case LParen, Lt, Shl, Assign, Semicolon, RBrace, Colon, Question, Not:
			return isStatic, isDeclare, isAbstract, false
		case LBrace:
			if tok == KwStatic && !hasMod {
				p.next() // consume `static`
				return true, false, false, true
			}
			return isStatic, isDeclare, isAbstract, false
		}
		// TypeScript modifiers (all except `static`) forbid a line terminator
		// before the following modifier or member key; a newline turns the word
		// into a field name via ASI.
		if nl && tok != KwStatic {
			return isStatic, isDeclare, isAbstract, false
		}
		hasMod = true
		switch tok {
		case KwStatic:
			isStatic = true
		case Identifier:
			switch p.val {
			case "declare":
				isDeclare = true
			case "abstract":
				isAbstract = true
			case "accessor":
				p.fail(p.start, "TypeScript 'accessor' class fields are not supported in type-stripping mode")
			}
		}
		p.next()
	}
}

// trySkipTSClassIndexSig checks whether `[` in a class body begins a TypeScript
// index signature `[key: KeyType]: ValType;` rather than a computed class
// member `[expr]`.
func (p *parser) trySkipTSClassIndexSig() bool {
	return p.tryTS(tsRuleClassIndexSig, func() bool {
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
		p.pollTS()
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
	p.pollTS()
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

	p.skipTSUnionType(allowCond)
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
	return p.tryTS(tsRuleFuncType, func() bool {
		p.skipTSParamList()
		if p.tok != Arrow || p.nlBefore {
			return false
		}
		p.next() // consume `=>`
		p.skipTSReturnType()
		return true
	})
}

func (p *parser) skipTSUnionType(allowCond bool) {
	p.eat(BitOr) // optional leading `|`
	p.skipTSIntersectionType(allowCond)
	for p.eat(BitOr) {
		p.pollTS()
		p.skipTSIntersectionType(allowCond)
	}
}

func (p *parser) skipTSIntersectionType(allowCond bool) {
	p.eat(BitAnd) // optional leading `&`
	p.skipTSTypeOperator(allowCond)
	for p.eat(BitAnd) {
		p.pollTS()
		p.skipTSTypeOperator(allowCond)
	}
}

func (p *parser) skipTSTypeOperator(allowCond bool) {
	p.enter()
	defer p.leave()
	if p.tok == Identifier && !p.escaped {
		switch p.val {
		case "keyof", "readonly":
			if tok, _, _ := p.peek(); canStartTSTypeOperand(tok) {
				p.next()
				p.skipTSTypeOperator(allowCond)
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
				if p.tok == KwExtends {
					if allowCond {
						// In conditional-allowed contexts like `(infer U extends string ? 1 : 2)`,
						// `extends` belongs to the enclosing conditional type when `?` follows
						// the constraint.
						p.tryTS(tsRuleInferExtends, func() bool {
							p.next()
							p.skipTSNonConditionalType()
							return p.tok != Question
						})
					} else {
						p.next()
						p.skipTSNonConditionalType()
					}
				}
				return
			}
		}
	}
	p.skipTSPostfixType()
}

// canStartTSTypeOperand reports tokens that can validly start the operand of a
// contextual type operator (`keyof`, `readonly`). Binary/expression operators
// (including `+` and `-`, so `a as keyof + 1` / `a as readonly - 1` do not
// consume `+ 1` / `- 1`) and generic `<` (`keyof<T>`) return false, causing the
// word itself to be parsed as a type reference.
func canStartTSTypeOperand(tok Token) bool {
	switch tok {
	case Identifier, KwAwait, KwYield, KwLet, KwImplements, KwInterface, KwPackage,
		KwPrivate, KwProtected, KwPublic, KwStatic,
		KwVoid, KwNull, KwTrue, KwFalse, KwThis, String, Number, BigInt, Template,
		KwTypeof, KwImport, LParen, LBrack, LBrace:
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
		p.pollTS()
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
			p.pollTS()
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
		p.pollTS()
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
		p.pollTS()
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
		p.pollTS()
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
		p.pollTS()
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
	return p.peekTS(tsRuleNamedTupleElem, func() bool {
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
		p.pollTS()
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
	return p.tryTS(tsRuleMappedType, func() bool {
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
		if tok, nl, _ := p.peek(); !nl && (tok == LParen || tok == Lt || tok == Shl) {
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
		if tok, nl, _ := p.peek(); !nl && tok == KwNew {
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
		if tok, nl, _ := p.peek(); !nl && tok != Colon && tok != Question && tok != LParen && tok != Lt && tok != Shl && tok != Semicolon && tok != Comma && tok != RBrace {
			p.next()
		}
	}
	// Optional `get` / `set` accessor signature.
	if p.isIdent("get") || p.isIdent("set") {
		if tok, nl, _ := p.peek(); !nl && tok != Colon && tok != Question && tok != LParen && tok != Lt && tok != Shl && tok != Semicolon && tok != Comma && tok != RBrace {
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
		savedColon := p.colonCtx
		p.colonCtx = colonNone
		p.parseAssign(false)
		p.colonCtx = savedColon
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
	return p.tryTS(tsRuleIndexSigInType, func() bool {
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
		savedColon := p.colonCtx
		p.colonCtx = colonNone
		p.parseAssign(false)
		p.colonCtx = savedColon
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
		p.pollTS()
		// Type parameter modifiers: `const`, `in`, `out` (in any order).
		for {
			p.pollTS()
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
		p.pollTS()
		p.skipTSType()
		if !p.eat(Comma) {
			break
		}
	}
	p.expectTSGt()
}

// skipTSParamList skips a TypeScript parameter list `(a: A, b?: B = def, ...c: C[])`
// used in function types, call/construct signatures, and ambient declarations.
func (p *parser) skipTSParamList() {
	p.enter()
	defer p.leave()
	p.expect(LParen)
	for p.tok != RParen {
		p.pollTS()
		if p.tok == EOF {
			p.unexpected()
		}
		p.eat(Ellipsis)
		// Parameter modifiers in ambient/abstract signatures (`public`/`private`/`protected`/`readonly`/`override`).
		for (p.isTSKeyword(KwPublic, "public") || p.isTSKeyword(KwPrivate, "private") || p.isTSKeyword(KwProtected, "protected") ||
			p.isIdent("readonly") || p.isIdent("override")) && p.isTSParamModifier() {
			p.pollTS()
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
// (for function types and ambient declarations).
func (p *parser) skipTSBindingPattern(open, close Token) {
	p.enter()
	defer p.leave()
	p.expect(open)
	for p.tok != close {
		p.pollTS()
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
	p.expect(close)
}

// skipTSDefaultExpr skips a default parameter initializer inside `(...)` until
// `,` or `)` at depth 0, while handling regexes, templates, postfix `!`, and
// generic type arguments / angle-bracket assertions.
func (p *parser) skipTSDefaultExpr() {
	p.skipTSBalancedExpr(RParen, true, false)
}

func (p *parser) skipTSDefaultExprUntil(stopClose Token) {
	p.skipTSBalancedExpr(stopClose, true, false)
}

// skipTSBalancedExpr skips balanced expression tokens until stopClose (or `,`
// when stopComma is true) at depth 0, tracking regex-vs-division contexts
// (including postfix `!`, `if`/`while`/`for`/`with` condition parens, generic
// calls/arrows, angle-bracket assertions, and nested templates).
func (p *parser) skipTSBalancedExpr(stopClose Token, stopComma, inDeclare bool) {
	var parenIsCond []bool
	brack, brace := 0, 0
	regexOK := true
	condKw := false
	afterFor := false
	afterDot := false
	prevAsync := false
	for {
		p.pollTS()
		tok := p.tok
		if tok == EOF {
			p.unexpected()
		}
		if len(parenIsCond) == 0 && brack == 0 && brace == 0 && (tok == stopClose || (stopComma && tok == Comma)) {
			return
		}
		switch tok {
		case LParen:
			parenIsCond = append(parenIsCond, condKw)
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
			regexOK = true
			p.next()
		case RParen:
			if len(parenIsCond) == 0 {
				return
			}
			isCond := parenIsCond[len(parenIsCond)-1]
			parenIsCond = parenIsCond[:len(parenIsCond)-1]
			regexOK = isCond
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
			p.next()
		case LBrack:
			brack++
			regexOK = true
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
			p.next()
		case RBrack:
			if brack == 0 {
				return
			}
			brack--
			regexOK = false
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
			p.next()
		case LBrace:
			brace++
			regexOK = true
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
			p.next()
		case RBrace:
			if brace == 0 {
				return
			}
			brace--
			regexOK = false
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
			p.next()
		case Template:
			p.skipTSTemplate()
			regexOK = false
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
		case Div, DivAssign:
			if regexOK {
				p.rescanRegex()
				p.next()
				regexOK = false
			} else {
				p.next()
				regexOK = true
			}
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
		case Not:
			// Postfix non-null assertion (`a! / 2`) keeps regexOK=false;
			// prefix `!` (`!/a/`) or newline-separated `!` sets regexOK=true.
			if regexOK || p.nlBefore {
				regexOK = true
			}
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
			p.next()
		case Lt, Shl:
			if regexOK {
				if p.trySkipTSDefaultAngle() {
					regexOK = true
					condKw, afterFor, afterDot, prevAsync = false, false, false, false
					continue
				}
			} else {
				if p.tryTSCallTypeArgs(true) {
					regexOK = false
					condKw, afterFor, afterDot, prevAsync = false, false, false, false
					continue
				}
				if prevAsync && !p.nlBefore && p.trySkipTSDefaultAsyncGeneric() {
					regexOK = true
					condKw, afterFor, afterDot, prevAsync = false, false, false, false
					continue
				}
			}
			p.next()
			regexOK = true
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
		case Dot, QuestionDot:
			afterDot = true
			regexOK = false
			condKw, afterFor, prevAsync = false, false, false
			p.next()
		case KwIf, KwWhile, KwWith:
			if !afterDot {
				condKw = true
				regexOK = true
			} else {
				condKw = false
				regexOK = false
			}
			afterFor, afterDot, prevAsync = false, false, false
			p.next()
		case KwFor:
			if !afterDot {
				condKw = true
				afterFor = true
				regexOK = true
			} else {
				condKw = false
				afterFor = false
				regexOK = false
			}
			afterDot, prevAsync = false, false
			p.next()
		case KwAwait:
			// Preserve condKw across `for await (...)`.
			if !afterFor {
				condKw = false
			}
			regexOK = !afterDot
			afterFor, afterDot, prevAsync = false, false, false
			p.next()
		case Identifier:
			if !regexOK && !afterDot && !p.nlBefore && (p.isIdent("as") || p.isIdent("satisfies")) {
				isAs := p.val == "as"
				if inDeclare {
					if p.tryTS(tsRuleBalancedAs, func() bool {
						p.next()
						if isAs && p.tok == KwConst {
							p.next()
						} else {
							p.skipTSType()
						}
						return true
					}) {
						regexOK = false
						condKw, afterFor, afterDot, prevAsync = false, false, false, false
						continue
					}
				} else {
					p.next()
					if isAs && p.tok == KwConst {
						p.next()
					} else {
						p.skipTSType()
					}
					regexOK = false
					condKw, afterFor, afterDot, prevAsync = false, false, false, false
					continue
				}
			}
			prevAsync = p.isIdent("async") && !afterDot
			p.next()
			regexOK = false
			condKw, afterFor, afterDot = false, false, false
		case PrivateIdent, EscapedWord, Number, BigInt, String, Regex,
			KwThis, KwSuper, KwTrue, KwFalse, KwNull, Inc, Dec:
			p.next()
			regexOK = false
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
		default:
			p.next()
			regexOK = !afterDot
			condKw, afterFor, afterDot, prevAsync = false, false, false, false
		}
	}
}

func (p *parser) trySkipTSDefaultAngle() bool {
	if p.tryTS(tsRuleDefaultGenericArrow, func() bool {
		p.skipTSTypeParams()
		return p.tok == LParen
	}) {
		return true
	}
	return p.tryTS(tsRuleDefaultAngle, func() bool {
		p.expectTSLt()
		if p.tok == KwConst {
			p.next()
		} else {
			p.skipTSType()
		}
		p.expectTSGt()
		return true
	})
}

func (p *parser) trySkipTSDefaultAsyncGeneric() bool {
	return p.tryTS(tsRuleDefaultAsyncGeneric, func() bool {
		p.skipTSTypeParams()
		return p.tok == LParen
	})
}
