package bytecode

import (
	"fmt"
	"math"
)

// VerifyError reports a static invariant violation in a compiled *Function.
type VerifyError struct {
	Func    string
	PC      int // instruction word index, or -1 for function-level errors
	Op      Op
	Message string
}

func (e *VerifyError) Error() string {
	name := e.Func
	if name == "" {
		name = "<anonymous>"
	}
	if e.PC >= 0 {
		return fmt.Sprintf("bytecode: verify %s pc=%d (%s): %s", name, e.PC, e.Op.String(), e.Message)
	}
	return fmt.Sprintf("bytecode: verify %s: %s", name, e.Message)
}

const (
	// maxPackedDepth is the maximum PushEnv nesting depth that fits in the
	// unsigned high byte of a packed frame PC (pc | envDepth<<24), matching
	// compiler's genMaxDepth = 255 and engine's unsigned unpack.
	maxPackedDepth = 255
	// maxPackedPC is the exclusive upper bound on a resume PC packed into the
	// low 24 bits of frameInfo.pc (genDepthShift = 24).
	maxPackedPC = 1 << 24

	// Mirror syntax.ScopeKind, syntax.BindKind, and syntax.FuncKind enum
	// values stored untyped in EvalLevel and EvalScope (package bytecode
	// does not import syntax).
	scopeWith       uint8 = 7  // syntax.ScopeWith
	maxScopeKind    uint8 = 7  // syntax.ScopeWith
	bindImport      uint8 = 8  // syntax.BindImport
	maxBindKind     uint8 = 12 // syntax.BindArgs
	funcMethod      uint8 = 2  // syntax.FuncMethod
	funcClassStatic uint8 = 7  // syntax.FuncClassStatic
	maxFuncKind     uint8 = 7  // syntax.FuncClassStatic
)

// Verify checks the structural, operand, inline-cache, control-flow, closure
// environment, module-metadata, and EvalScope invariants of f and every nested
// function reachable through f.Children.
//
// Scope: Verify enforces structural and control-flow/environment/IC safety
// invariants for compiled *Function trees (valid opcodes, register/constant/
// child/IC bounds, 1-to-1 IC ownership, constant string/template consistency,
// strict tree Children, jump/handler boundaries, PopEnv/CopyEnv/PushEnv flow,
// closure env depth/slot and module import-slot validity, module prologue
// restrictions, EvalScope acyclicity and bounds, and packed resume-PC limits).
// It does not perform dynamic JS value-type/tag inference over registers, so
// executing untrusted hand-crafted bytecode still relies on compiler invariants
// or runtime checks for register value kinds.
//
// Verify runs iteratively (no recursion over Children) and rejects nil
// functions, cycles, and shared (diamond DAG) children.
func Verify(f *Function) error {
	if f == nil {
		return &VerifyError{PC: -1, Message: "nil function"}
	}

	const (
		stateUnvisited uint8 = 0
		stateVisiting  uint8 = 1
		stateVisited   uint8 = 2
	)
	type frame struct {
		fn          *Function
		childChains []childEnvInfo
		outerKnown  bool
		childIdx    int
	}

	state := map[*Function]uint8{f: stateVisiting}
	rootChildChains, err := verifyFunc(f, nil, true, true)
	if err != nil {
		return err
	}
	totalICs := uint64(f.ICCount)
	stack := []frame{{
		fn:          f,
		childChains: rootChildChains,
		outerKnown:  true,
		childIdx:    0,
	}}

	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.childIdx >= len(top.fn.Children) {
			state[top.fn] = stateVisited
			stack = stack[:len(stack)-1]
			continue
		}
		idx := top.childIdx
		top.childIdx++
		child := top.fn.Children[idx]
		if child == nil {
			return &VerifyError{
				Func:    top.fn.Name,
				PC:      -1,
				Message: fmt.Sprintf("nil child function at index %d", idx),
			}
		}
		switch state[child] {
		case stateVisiting:
			return &VerifyError{
				Func:    top.fn.Name,
				PC:      -1,
				Message: fmt.Sprintf("cycle in Children at index %d", idx),
			}
		case stateVisited:
			return &VerifyError{
				Func:    top.fn.Name,
				PC:      -1,
				Message: fmt.Sprintf("duplicate child function in Children at index %d", idx),
			}
		}
		state[child] = stateVisiting

		var childOuter []envLevel
		childOuterKnown := false
		if top.outerKnown && idx < len(top.childChains) && top.childChains[idx].reached {
			childOuter = top.childChains[idx].chain
			childOuterKnown = true
		}

		grandChildChains, err := verifyFunc(child, childOuter, childOuterKnown, false)
		if err != nil {
			return err
		}
		totalICs += uint64(child.ICCount)
		if totalICs > math.MaxUint32 {
			return &VerifyError{
				Func:    child.Name,
				PC:      -1,
				Message: fmt.Sprintf("cumulative ICCount %d overflows uint32", totalICs),
			}
		}
		stack = append(stack, frame{
			fn:          child,
			childChains: grandChildChains,
			outerKnown:  childOuterKnown,
			childIdx:    0,
		})
	}
	return nil
}

// VerifyAll verifies every root *Function in fns (for example, all module
// templates in a linked module graph). Duplicate identical root pointers are
// verified once; nil entries are rejected.
func VerifyAll(fns []*Function) error {
	seen := make(map[*Function]bool, len(fns))
	for _, f := range fns {
		if f == nil {
			return &VerifyError{PC: -1, Message: "nil function"}
		}
		if seen[f] {
			continue
		}
		seen[f] = true
		if err := Verify(f); err != nil {
			return err
		}
	}
	return nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// envLevel describes one static closure environment in a chain.
type envLevel struct {
	slots int // guaranteed minimum number of slots in this Env
	// importSlots holds non-namespace module import slot indices guaranteed
	// to exist on all paths reaching this Env (nil when not a module root env).
	importSlots map[int]bool
	// mayBeImport holds non-namespace module import slot indices that may
	// exist on any path reaching this Env (must not be read by GetEnv* or
	// overwritten by SetEnv*).
	mayBeImport map[int]bool
}

type childEnvInfo struct {
	reached bool
	chain   []envLevel // innermost-first
}

type icOwner struct {
	used     bool
	op       Op
	constIdx uint16
	paired   bool // true once ResolveGlobal + SetGlobalRef share this slot
}

func isArrayIndexName(s string) bool {
	n := len(s)
	if n == 0 || n > 10 {
		return false
	}
	if s[0] == '0' {
		return n == 1
	}
	var v uint64
	for i := range n {
		c := s[i]
		if c < '0' || c > '9' {
			return false
		}
		v = v*10 + uint64(c-'0')
	}
	return v <= 1<<32-2
}

func isASCIIBytes(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// opCanThrow reports whether op can enter findHandlerChecked in
// engine/interp_run.go. Ops that never produce a catchable error (including
// jumps whose back-edge check returns *InterruptedError directly, returns,
// pure register/env ops, and Yield which only suspends via *genFrame) return
// false. Defaults to true so any future opcode is checked conservatively.
func opCanThrow(op Op) bool {
	switch op {
	case LoadConst, LoadInt, LoadUndef, LoadNull, LoadTrue, LoadFalse, LoadHole,
		LoadThis, LoadCallee, Move, UndefRange,
		GetEnv, SetEnv, GetEnvW, SetEnvW, PushEnv, PopEnv, CopyEnv,
		NewObject, NewArray, SetProto, ArrayPush, Closure, GetTemplate,
		Not, Typeof, TypeofIs, StrictEq, StrictNe,
		Jmp, JmpT, JmpF, JmpNullish, JmpNotNullish, JmpNotUndef,
		Ret, RetUndef, ForInNext,
		LoadNewTarget, LoadHome, SetHome, GetProtoOf, NewPrivateName, SetPrivateMethod,
		GenFunc, Yield, AsyncFunc, AsyncStart, AsyncThrow,
		CoerceThis, MapArguments:
		return false
	default:
		return true
	}
}

func verifyEvalScope(f *Function, pc int, op Op, idx int, sc *EvalScope) error {
	if sc.FuncKind > maxFuncKind {
		return &VerifyError{
			Func:    f.Name,
			PC:      pc,
			Op:      op,
			Message: fmt.Sprintf("Extra.Evals[%d] invalid FuncKind %d", idx, sc.FuncKind),
		}
	}
	var seen map[*EvalLevel]struct{}
	var thisLvl *EvalLevel
	depth := 0
	for l := sc.Env; l != nil; l = l.Outer {
		if seen == nil {
			seen = make(map[*EvalLevel]struct{}, 4)
		}
		if _, dup := seen[l]; dup {
			return &VerifyError{
				Func:    f.Name,
				PC:      pc,
				Op:      op,
				Message: fmt.Sprintf("Extra.Evals[%d] contains a cycle in EvalLevel.Outer", idx),
			}
		}
		seen[l] = struct{}{}
		if l.Kind > maxScopeKind {
			return &VerifyError{
				Func:    f.Name,
				PC:      pc,
				Op:      op,
				Message: fmt.Sprintf("Extra.Evals[%d] level %d invalid ScopeKind %d", idx, depth, l.Kind),
			}
		}
		if len(l.Kinds) != len(l.Names) {
			return &VerifyError{
				Func:    f.Name,
				PC:      pc,
				Op:      op,
				Message: fmt.Sprintf("Extra.Evals[%d] level %d Kinds length %d != Names length %d", idx, depth, len(l.Kinds), len(l.Names)),
			}
		}
		if len(l.TDZ) != len(l.Names) {
			return &VerifyError{
				Func:    f.Name,
				PC:      pc,
				Op:      op,
				Message: fmt.Sprintf("Extra.Evals[%d] level %d TDZ length %d != Names length %d", idx, depth, len(l.TDZ), len(l.Names)),
			}
		}
		for s, k := range l.Kinds {
			if k > maxBindKind {
				return &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: fmt.Sprintf("Extra.Evals[%d] level %d slot %d invalid BindKind %d", idx, depth, s, k),
				}
			}
		}
		if l.Kind == scopeWith && (len(l.Names) < 1 || l.Names[0] != "%with") {
			return &VerifyError{
				Func:    f.Name,
				PC:      pc,
				Op:      op,
				Message: fmt.Sprintf("Extra.Evals[%d] level %d ScopeWith missing %%with binding at slot 0", idx, depth),
			}
		}
		if depth == sc.This {
			thisLvl = l
		}
		depth++
	}
	if sc.Var < -1 || sc.Var >= depth {
		return &VerifyError{
			Func:    f.Name,
			PC:      pc,
			Op:      op,
			Message: fmt.Sprintf("Extra.Evals[%d] Var %d out of range [-1, %d)", idx, sc.Var, depth),
		}
	}
	if sc.This < -1 || sc.This >= depth {
		return &VerifyError{
			Func:    f.Name,
			PC:      pc,
			Op:      op,
			Message: fmt.Sprintf("Extra.Evals[%d] This %d out of range [-1, %d)", idx, sc.This, depth),
		}
	}
	if sc.Fields < -1 || sc.Fields >= depth {
		return &VerifyError{
			Func:    f.Name,
			PC:      pc,
			Op:      op,
			Message: fmt.Sprintf("Extra.Evals[%d] Fields %d out of range [-1, %d)", idx, sc.Fields, depth),
		}
	}
	if thisLvl != nil {
		hasNewTarget := false
		hasHome := false
		hasThis := false
		hasCallee := false
		for _, name := range thisLvl.Names {
			switch name {
			case "%newtarget":
				hasNewTarget = true
			case "%home":
				hasHome = true
			case "%this":
				hasThis = true
			case "%callee":
				hasCallee = true
			}
		}
		if !hasNewTarget {
			return &VerifyError{
				Func:    f.Name,
				PC:      pc,
				Op:      op,
				Message: fmt.Sprintf("Extra.Evals[%d] This level %d missing %%newtarget binding", idx, sc.This),
			}
		}
		if sc.FuncKind >= funcMethod && sc.FuncKind <= funcClassStatic && !hasHome {
			return &VerifyError{
				Func:    f.Name,
				PC:      pc,
				Op:      op,
				Message: fmt.Sprintf("Extra.Evals[%d] This level %d missing %%home binding for FuncKind %d", idx, sc.This, sc.FuncKind),
			}
		}
		if sc.Derived {
			if !hasThis {
				return &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: fmt.Sprintf("Extra.Evals[%d] This level %d missing %%this binding for derived constructor", idx, sc.This),
				}
			}
			if !hasCallee {
				return &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: fmt.Sprintf("Extra.Evals[%d] This level %d missing %%callee binding for derived constructor", idx, sc.This),
				}
			}
		}
	}
	return nil
}

func verifyFunc(f *Function, outerChain []envLevel, outerKnown, isRoot bool) ([]childEnvInfo, error) {
	verr := func(pc int, op Op, msg string) *VerifyError {
		return &VerifyError{Func: f.Name, PC: pc, Op: op, Message: msg}
	}
	verrf := func(pc int, op Op, format string, args ...any) *VerifyError {
		return &VerifyError{Func: f.Name, PC: pc, Op: op, Message: fmt.Sprintf(format, args...)}
	}

	if f.Kind > KindDerivedCtor {
		return nil, verrf(-1, 0, "invalid function kind %d", f.Kind)
	}
	if !isRoot && (f.Kind == KindModule || f.Kind == KindScript) {
		return nil, verrf(-1, 0, "nested child function cannot have top-level kind %s", f.Kind)
	}
	if f.Kind == KindModule && f.Module == nil {
		return nil, verr(-1, 0, "KindModule function missing Module metadata")
	}
	if f.Kind != KindModule && f.Module != nil {
		return nil, verrf(-1, 0, "non-module function (%s) has Module metadata", f.Kind)
	}

	code := f.Code
	if len(code) == 0 {
		return nil, verr(-1, 0, "empty bytecode")
	}

	nregs := int(f.NumRegs)
	nconsts := len(f.Consts)
	nchildren := len(f.Children)
	nic := f.ICCount
	if nic > MaxBx+1 {
		return nil, verrf(-1, 0, "ICCount %d exceeds maximum %d", nic, MaxBx+1)
	}

	// Entry parameter registers: R[0..NumParams-1], optional rest, optional arguments.
	entryRegs := int(f.NumParams) + btoi(f.HasRest) + btoi(f.HasArguments)
	if entryRegs > nregs {
		return nil, verrf(-1, 0, "entry parameter registers (%d) exceed NumRegs (%d)", entryRegs, nregs)
	}

	// CaptureLayout entries must be NoRegister or a valid register.
	for i, reg := range f.CaptureLayout {
		if reg != NoRegister && int(reg) >= nregs {
			return nil, verrf(-1, 0, "CaptureLayout[%d] register %d out of range [0, %d)", i, reg, nregs)
		}
	}

	// Validate constant pool invariants.
	for i, k := range f.Consts {
		switch k.Kind {
		case ConstString:
			if k.IsASCII {
				if !isASCIIBytes(k.Str) {
					return nil, verrf(-1, 0, "constant K[%d] ConstString marked IsASCII contains non-ASCII byte", i)
				}
				if len(k.Units) != 0 {
					return nil, verrf(-1, 0, "constant K[%d] ConstString marked IsASCII has non-empty Units", i)
				}
			} else {
				if len(k.Units) == 0 {
					return nil, verrf(-1, 0, "constant K[%d] non-ASCII ConstString has empty Units", i)
				}
				hasNonASCII := false
				for _, u := range k.Units {
					if u >= 0x80 {
						hasNonASCII = true
						break
					}
				}
				if !hasNonASCII {
					return nil, verrf(-1, 0, "constant K[%d] non-ASCII ConstString Units are all ASCII", i)
				}
			}
		case ConstTemplate:
			if len(k.Cooked) != len(k.Raw) {
				return nil, verrf(-1, 0, "constant K[%d] ConstTemplate Cooked length %d != Raw length %d", i, len(k.Cooked), len(k.Raw))
			}
		}
	}

	checkReg := func(pc int, op Op, label string, r int) error {
		if r < 0 || r >= nregs {
			return verrf(pc, op, "%s register %d out of range [0, %d)", label, r, nregs)
		}
		return nil
	}
	checkRegSpan := func(pc int, op Op, label string, start, count int) error {
		if count < 0 || start < 0 || start+count > nregs {
			return verrf(pc, op, "%s register range [%d, %d) out of range [0, %d)", label, start, start+count, nregs)
		}
		return nil
	}
	checkConstKind := func(pc int, op Op, idx uint32, want ConstKind) error {
		if uint64(idx) >= uint64(nconsts) {
			return verrf(pc, op, "constant index %d out of range [0, %d)", idx, nconsts)
		}
		if got := f.Consts[idx].Kind; got != want {
			return verrf(pc, op, "constant K[%d] has kind %d, expected %d", idx, got, want)
		}
		return nil
	}
	checkKeyConst := func(pc int, op Op, idx uint32) error {
		if err := checkConstKind(pc, op, idx, ConstString); err != nil {
			return err
		}
		k := f.Consts[idx]
		if !k.Key {
			return verrf(pc, op, "constant K[%d] used as property/global key must have Key=true", idx)
		}
		if k.IsASCII && isArrayIndexName(k.Str) {
			return verrf(pc, op, "constant K[%d] (%q) is a canonical array index and cannot be used with %s", idx, k.Str, op.String())
		}
		return nil
	}
	var checkedEvals map[*EvalScope]bool
	checkEval := func(pc int, op Op, idx int, sc *EvalScope) error {
		if checkedEvals[sc] {
			return nil
		}
		if err := verifyEvalScope(f, pc, op, idx, sc); err != nil {
			return err
		}
		if checkedEvals == nil {
			checkedEvals = make(map[*EvalScope]bool, len(f.Extra.Evals))
		}
		checkedEvals[sc] = true
		return nil
	}

	// Track 1-to-1 IC slot ownership lazily so sparse crafted ICCount does not
	// allocate unnecessarily when few/no IC instructions exist.
	var icSlice []icOwner
	var icMap map[uint16]icOwner
	useICSlice := nic > 0 && nic <= uint32(len(code))
	checkIC := func(pc int, op Op, ic, constIdx uint16) error {
		if uint32(ic) >= nic {
			return verrf(pc, op, "IC slot %d out of range [0, %d)", ic, nic)
		}
		var own icOwner
		if useICSlice {
			if icSlice == nil {
				icSlice = make([]icOwner, nic)
			}
			own = icSlice[ic]
		} else if icMap != nil {
			own = icMap[ic]
		}
		if !own.used {
			own = icOwner{used: true, op: op, constIdx: constIdx}
		} else {
			validPair := !own.paired && own.constIdx == constIdx &&
				((own.op == ResolveGlobal && op == SetGlobalRef) || (own.op == SetGlobalRef && op == ResolveGlobal))
			if !validPair {
				return verrf(pc, op, "IC slot %d already owned by %s", ic, own.op.String())
			}
			own.paired = true
		}
		if useICSlice {
			icSlice[ic] = own
		} else {
			if icMap == nil {
				icMap = make(map[uint16]icOwner)
			}
			icMap[ic] = own
		}
		return nil
	}

	validPC := make([]bool, len(code))
	var jumps []int
	instCount := 0
	pushEnvCount := 0

	// Pass 1: decode instructions, record valid instruction boundaries, and
	// verify every non-jump operand and IC ownership.
	for pc := 0; pc < len(code); {
		w := code[pc]
		op := DecodeOp(w)
		if op >= opCount {
			return nil, verrf(pc, op, "invalid opcode %d", op)
		}
		extra := op.ExtraWords()
		if pc+1+extra > len(code) {
			return nil, verrf(pc, op, "truncated instruction: needs %d extra word(s) at pc=%d of %d", extra, pc, len(code))
		}
		validPC[pc] = true
		instCount++

		a := int(DecodeA(w))
		b := int(DecodeB(w))
		c := int(DecodeC(w))
		bx := int(DecodeBx(w))
		var x0, x1 uint32
		if extra >= 1 {
			x0 = code[pc+1]
		}
		if extra >= 2 {
			x1 = code[pc+2]
		}

		switch op {
		// --- loads and moves ---
		case LoadConst:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if bx >= nconsts {
				return nil, verrf(pc, op, "constant index %d out of range [0, %d)", bx, nconsts)
			}
			switch f.Consts[bx].Kind {
			case ConstNumber, ConstString, ConstBigInt:
			default:
				return nil, verrf(pc, op, "constant K[%d] has non-loadable kind %d", bx, f.Consts[bx].Kind)
			}
		case LoadInt, LoadUndef, LoadNull, LoadTrue, LoadFalse, LoadHole, LoadThis, LoadCallee,
			ArrayHole, RequireObjectCoercible, Ret, Throw,
			CtorEntry, LoadNewTarget, LoadHome, CheckSuper,
			GenFunc, GenStart, AsyncFunc, AsyncStart, AsyncGenStart,
			ImportMeta:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
		case MapArguments:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if f.Kind == KindModule || f.Kind == KindScript {
				return nil, verrf(pc, op, "MapArguments is not allowed in %s function", f.Kind)
			}
			if !f.HasArguments {
				return nil, verr(pc, op, "MapArguments requires HasArguments=true")
			}
		case Move, SetProto, CopyDataProps, ArrayPush, AppendSpread,
			Inc, Dec, Neg, Plus, Not, BitNot, ToNumeric, ToStr, Typeof,
			SetHome, ToPropertyKey, GetProtoOf, DerivedResult, AddBrand,
			AsyncReturn, AsyncThrow, ImportCall, ToObject:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
		case UndefRange:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkRegSpan(pc, op, "A..A+B", a, b); err != nil {
				return nil, err
			}

		// --- closure environments ---
		case GetEnv, SetEnv, GetEnvW, SetEnvW:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
		case GetEnvChk, GetImport:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkConstKind(pc, op, x0, ConstString); err != nil {
				return nil, err
			}
		case GetEnvChkW, GetImportW:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkConstKind(pc, op, x1, ConstString); err != nil {
				return nil, err
			}
		case PushEnv:
			pushEnvCount++
		case PopEnv, CopyEnv, RetUndef, CoerceThis:
			// No register or constant operands.
		case CheckTDZ:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkConstKind(pc, op, x0, ConstString); err != nil {
				return nil, err
			}

		// --- globals ---
		case GetGlobal, GetGlobalOrUndef, SetGlobal, SetGlobalSloppy, ResolveGlobal:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkKeyConst(pc, op, uint32(ExtraLo(x0))); err != nil {
				return nil, err
			}
			if err := checkIC(pc, op, ExtraHi(x0), ExtraLo(x0)); err != nil {
				return nil, err
			}
		case SetGlobalRef:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if err := checkKeyConst(pc, op, uint32(ExtraLo(x0))); err != nil {
				return nil, err
			}
			if err := checkIC(pc, op, ExtraHi(x0), ExtraLo(x0)); err != nil {
				return nil, err
			}
		case InitGlobal:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkKeyConst(pc, op, uint32(ExtraLo(x0))); err != nil {
				return nil, err
			}
			if ExtraHi(x0) > 1 {
				return nil, verrf(pc, op, "invalid InitGlobal const flag %d", ExtraHi(x0))
			}
		case SetGlobalVar, DelGlobal:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkKeyConst(pc, op, x0); err != nil {
				return nil, err
			}

		// --- properties ---
		case GetProp, SetProp, DefineField, SetPropSloppy:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if err := checkKeyConst(pc, op, uint32(ExtraLo(x0))); err != nil {
				return nil, err
			}
			if err := checkIC(pc, op, ExtraHi(x0), ExtraLo(x0)); err != nil {
				return nil, err
			}
		case GetLen:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if err := checkIC(pc, op, ExtraHi(x0), 0); err != nil {
				return nil, err
			}
		case DelProp, DelPropSloppy:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if err := checkKeyConst(pc, op, x0); err != nil {
				return nil, err
			}
		case GetElem, SetElem, DelElem, In, InstanceOf,
			DefineElem, DefineMethod, CopyDataPropsEx,
			Add, Sub, Mul, Div, Mod, Exp, Concat,
			BitAnd, BitOr, BitXor, Shl, Shr, UShr,
			Eq, Ne, StrictEq, StrictNe, Lt, Le, Gt, Ge,
			DefineClassMethod, GetPrivate, SetPrivate, DefPrivate, InPrivate,
			SetElemSloppy, DelElemSloppy:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return nil, err
			}
		case GetElemRef:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return nil, err
			}
			if x0 > MaxRegister {
				return nil, verrf(pc, op, "X register %d exceeds MaxRegister (%d)", x0, MaxRegister)
			}
			if int(x0) >= nregs {
				return nil, verrf(pc, op, "X register %d out of range [0, %d)", x0, nregs)
			}

		// --- literals ---
		case NewObject, NewArray:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
		case DefineAccessor:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return nil, err
			}
			if x0&^(AccessorSetter|AccessorEnumerable|AccessorNameKey) != 0 {
				return nil, verrf(pc, op, "invalid DefineAccessor flags 0x%x", x0)
			}
		case Closure:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if bx >= nchildren {
				return nil, verrf(pc, op, "child index %d out of range [0, %d)", bx, nchildren)
			}
		case NewRegExp:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkConstKind(pc, op, uint32(bx), ConstRegExp); err != nil {
				return nil, err
			}
		case GetTemplate:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkConstKind(pc, op, uint32(ExtraLo(x0)), ConstTemplate); err != nil {
				return nil, err
			}
			if err := checkIC(pc, op, ExtraHi(x0), ExtraLo(x0)); err != nil {
				return nil, err
			}

		// --- arithmetic ---
		case AddImm, SubImm:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
		case TypeofIs:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if c >= len(TypeNames) {
				return nil, verrf(pc, op, "TypeofIs type index %d out of range [0, %d)", c, len(TypeNames))
			}

		// --- control flow ---
		case Jmp:
			jumps = append(jumps, pc)
		case JmpT, JmpF, JmpNullish, JmpNotNullish, JmpNotUndef:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			jumps = append(jumps, pc)

		// --- calls ---
		case Call, New, SuperCall:
			if err := checkRegSpan(pc, op, "call frame", a, 2+b); err != nil {
				return nil, err
			}
		case CallSpread, NewSpread, SuperCallSpread:
			if err := checkRegSpan(pc, op, "spread call frame", a, 3); err != nil {
				return nil, err
			}
		case ThrowConstAssign:
			if err := checkConstKind(pc, op, x0, ConstString); err != nil {
				return nil, err
			}
		case CallEval:
			if c > 1 {
				return nil, verrf(pc, op, "invalid CallEval spread flag %d", c)
			}
			if c != 0 {
				if err := checkRegSpan(pc, op, "spread CallEval frame", a, 3); err != nil {
					return nil, err
				}
			} else {
				if err := checkRegSpan(pc, op, "CallEval frame", a, 2+b); err != nil {
					return nil, err
				}
			}
			if f.Extra == nil || uint64(x0) >= uint64(len(f.Extra.Evals)) || f.Extra.Evals[x0] == nil {
				return nil, verrf(pc, op, "eval scope index %d out of range", x0)
			}
			if err := checkEval(pc, op, int(x0), f.Extra.Evals[x0]); err != nil {
				return nil, err
			}

		// --- iteration ---
		case IterInit, IterValue, IterRest, IterThrow, GenIter, AsyncIterInit:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
		case IterNext:
			if err := checkRegSpan(pc, op, "A..A+2", a, 3); err != nil {
				return nil, err
			}
			jumps = append(jumps, pc)
		case IterClose:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return nil, err
			}
			jumps = append(jumps, pc)
		case ForInInit:
			if err := checkRegSpan(pc, op, "A..A+2", a, 3); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
		case ForInNext:
			if err := checkRegSpan(pc, op, "A..A+3", a, 4); err != nil {
				return nil, err
			}
			jumps = append(jumps, pc)

		// --- classes ---
		case CreateClass:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if c&^3 != 0 {
				return nil, verrf(pc, op, "invalid CreateClass flags 0x%x", c)
			}
		case GetSuper:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkRegSpan(pc, op, "B..B+1", b, 2); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return nil, err
			}
		case SetSuper, SetSuperSloppy:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return nil, err
			}
		case NewPrivateName:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkConstKind(pc, op, uint32(bx), ConstString); err != nil {
				return nil, err
			}
		case SetPrivateMethod:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return nil, err
			}
			if x0&^(PrivateGetter|PrivateSetter|PrivateStatic) != 0 {
				return nil, verrf(pc, op, "invalid SetPrivateMethod flags 0x%x", x0)
			}
		case ThrowError:
			if a != int(ThrowTypeError) && a != int(ThrowReferenceError) {
				return nil, verrf(pc, op, "invalid ThrowError kind %d", a)
			}
			if err := checkConstKind(pc, op, uint32(bx), ConstString); err != nil {
				return nil, err
			}

		// --- generators & async ---
		case Yield:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if c > 1 {
				return nil, verrf(pc, op, "invalid Yield flag %d", c)
			}
		case Delegate:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return nil, err
			}
			if err := checkRegSpan(pc, op, "B..B+1", b, 2); err != nil {
				return nil, err
			}
		case Await, AsyncYield:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
		case AsyncIterNext, AsyncIterClosed:
			if err := checkRegSpan(pc, op, "A..A+2", a, 3); err != nil {
				return nil, err
			}
		case AsyncIterResult, AsyncIterClose:
			if err := checkRegSpan(pc, op, "A..A+2", a, 3); err != nil {
				return nil, err
			}
			jumps = append(jumps, pc)
		case AsyncDelegate:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return nil, err
			}
			if err := checkRegSpan(pc, op, "B..B+2", b, 3); err != nil {
				return nil, err
			}
			if c > 1 {
				return nil, verrf(pc, op, "invalid AsyncDelegate phase %d", c)
			}

		// --- with ---
		case JmpWith:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkKeyConst(pc, op, x0); err != nil {
				return nil, err
			}
			jumps = append(jumps, pc)
		case WithGet, WithSet:
			if err := checkReg(pc, op, "A", a); err != nil {
				return nil, err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return nil, err
			}
			if err := checkKeyConst(pc, op, uint32(ExtraLo(x0))); err != nil {
				return nil, err
			}
			if ExtraHi(x0) > 1 {
				return nil, verrf(pc, op, "invalid %s strict flag %d", op.String(), ExtraHi(x0))
			}

		default:
			return nil, verrf(pc, op, "unhandled opcode %d", op)
		}

		pc += 1 + extra
	}

	// Validate any remaining non-nil Extra.Evals entries even if unreferenced.
	if f.Extra != nil {
		for i, sc := range f.Extra.Evals {
			if sc == nil {
				continue
			}
			if err := checkEval(-1, 0, i, sc); err != nil {
				return nil, err
			}
		}
	}

	// Pass 2: verify every jump target lands on a valid instruction boundary.
	for _, pc := range jumps {
		w := code[pc]
		op := DecodeOp(w)
		target := pc + 1 + int(DecodeSBx(w))
		if target < 0 || target >= len(code) {
			return nil, verrf(pc, op, "jump target %d out of range [0, %d)", target, len(code))
		}
		if !validPC[target] {
			return nil, verrf(pc, op, "jump target %d lands inside an instruction's extra word", target)
		}
	}

	// Verify exception handlers.
	for i, h := range f.Handlers {
		if h.Start >= h.End {
			return nil, verrf(-1, 0, "handler[%d] has invalid range [%d, %d)", i, h.Start, h.End)
		}
		if uint64(h.End) > uint64(len(code)) {
			return nil, verrf(-1, 0, "handler[%d] End %d exceeds code length %d", i, h.End, len(code))
		}
		if !validPC[h.Start] {
			return nil, verrf(-1, 0, "handler[%d] Start %d is not an instruction boundary", i, h.Start)
		}
		if int(h.End) < len(code) && !validPC[h.End] {
			return nil, verrf(-1, 0, "handler[%d] End %d is not an instruction boundary", i, h.End)
		}
		if uint64(h.Handler) >= uint64(len(code)) || !validPC[h.Handler] {
			return nil, verrf(-1, 0, "handler[%d] target %d is not a valid instruction boundary", i, h.Handler)
		}
		switch h.Kind {
		case HandlerCatch:
			if int(h.Reg) >= nregs {
				return nil, verrf(-1, 0, "handler[%d] catch register %d out of range [0, %d)", i, h.Reg, nregs)
			}
		case HandlerFinally:
			if int(h.Reg)+1 >= nregs {
				return nil, verrf(-1, 0, "handler[%d] finally register range [%d, %d] out of range [0, %d)", i, h.Reg, h.Reg+1, nregs)
			}
		default:
			return nil, verrf(-1, 0, "handler[%d] has invalid kind %d", i, h.Kind)
		}
		if int(h.StackDepth) > pushEnvCount {
			return nil, verrf(-1, 0, "handler[%d] StackDepth %d exceeds PushEnv count %d", i, h.StackDepth, pushEnvCount)
		}
	}

	// Verify LineTable monotonicity and PC bounds.
	for i, le := range f.LineTable {
		if uint64(le.PC) >= uint64(len(code)) {
			return nil, verrf(-1, 0, "LineTable[%d] PC %d out of range [0, %d)", i, le.PC, len(code))
		}
		if i > 0 && le.PC < f.LineTable[i-1].PC {
			return nil, verrf(-1, 0, "LineTable[%d] PC %d precedes previous PC %d", i, le.PC, f.LineTable[i-1].PC)
		}
	}

	// Verify Module metadata and prologue instructions [0, BodyPC).
	var modImportSlots map[int]bool
	if m := f.Module; m != nil {
		if m.BodyPC < 0 || m.BodyPC >= len(code) {
			return nil, verrf(-1, 0, "Module.BodyPC %d out of range [0, %d)", m.BodyPC, len(code))
		}
		if m.BodyPC >= maxPackedPC {
			return nil, verrf(-1, 0, "Module.BodyPC %d exceeds maximum %d", m.BodyPC, maxPackedPC-1)
		}
		if !validPC[m.BodyPC] {
			return nil, verrf(-1, 0, "Module.BodyPC %d is not an instruction boundary", m.BodyPC)
		}
		envSlots := len(f.CaptureLayout)
		if l := m.Links; l != nil {
			nreq := len(l.Requests)
			var seenImportSlot map[int]bool
			if len(l.Imports) > 0 {
				seenImportSlot = make(map[int]bool, len(l.Imports))
			}
			for i, imp := range l.Imports {
				if imp.Request < 0 || imp.Request >= nreq {
					return nil, verrf(-1, 0, "Module.Links.Imports[%d] request %d out of range [0, %d)", i, imp.Request, nreq)
				}
				if imp.Slot < 0 || imp.Slot >= envSlots {
					return nil, verrf(-1, 0, "Module.Links.Imports[%d] slot %d out of range [0, %d)", i, imp.Slot, envSlots)
				}
				if seenImportSlot[imp.Slot] {
					return nil, verrf(-1, 0, "Module.Links.Imports[%d] duplicate slot %d", i, imp.Slot)
				}
				seenImportSlot[imp.Slot] = true
				if !imp.Namespace {
					if modImportSlots == nil {
						modImportSlots = make(map[int]bool, len(l.Imports))
					}
					modImportSlots[imp.Slot] = true
				}
			}
			for i, re := range l.Reexports {
				if re.Request < 0 || re.Request >= nreq {
					return nil, verrf(-1, 0, "Module.Links.Reexports[%d] request %d out of range [0, %d)", i, re.Request, nreq)
				}
			}
			for i, st := range l.Stars {
				if st.Request < 0 || st.Request >= nreq {
					return nil, verrf(-1, 0, "Module.Links.Stars[%d] request %d out of range [0, %d)", i, st.Request, nreq)
				}
			}
		}
		for i, e := range m.Exports {
			if e.Slot < 0 || e.Slot >= envSlots {
				return nil, verrf(-1, 0, "Module.Exports[%d] (%q) slot %d out of range [0, %d)", i, e.Name, e.Slot, envSlots)
			}
			if i > 0 && m.Exports[i-1].Name >= e.Name {
				return nil, verrf(-1, 0, "Module.Exports not strictly sorted at index %d (%q >= %q)", i, m.Exports[i-1].Name, e.Name)
			}
			if modImportSlots[e.Slot] {
				return nil, verrf(-1, 0, "Module.Exports[%d] (%q) slot %d overlaps non-namespace import slot", i, e.Name, e.Slot)
			}
		}
		// Validate prologue instructions in [0, m.BodyPC) match runModulePrologue.
		var closureReg []bool
		if m.BodyPC > 0 && nregs > 0 {
			closureReg = make([]bool, nregs)
		}
		for pc := 0; pc < m.BodyPC; {
			w := code[pc]
			op := DecodeOp(w)
			a := int(DecodeA(w))
			switch op {
			case LoadHole:
				closureReg[a] = false
			case SetEnv:
				b := int(DecodeB(w))
				c := int(DecodeC(w))
				if b != 0 {
					return nil, verrf(pc, op, "module prologue SetEnv depth %d must be 0", b)
				}
				if c >= envSlots {
					return nil, verrf(pc, op, "module prologue SetEnv slot %d out of range [0, %d)", c, envSlots)
				}
				if modImportSlots[c] {
					return nil, verrf(pc, op, "module prologue SetEnv cannot overwrite import slot %d", c)
				}
			case SetEnvW:
				b := int(DecodeB(w))
				slot := code[pc+1]
				if b != 0 {
					return nil, verrf(pc, op, "module prologue SetEnvW depth %d must be 0", b)
				}
				if uint64(slot) >= uint64(envSlots) {
					return nil, verrf(pc, op, "module prologue SetEnvW slot %d out of range [0, %d)", slot, envSlots)
				}
				if modImportSlots[int(slot)] {
					return nil, verrf(pc, op, "module prologue SetEnvW cannot overwrite import slot %d", slot)
				}
			case Closure:
				closureReg[a] = true
			case AsyncFunc, GenFunc:
				if !closureReg[a] {
					return nil, verrf(pc, op, "module prologue %s on register %d not initialized by Closure", op.String(), a)
				}
			default:
				return nil, verrf(pc, op, "unexpected instruction %s in module prologue [0, %d)", op.String(), m.BodyPC)
			}
			pc += 1 + op.ExtraWords()
		}
	}

	// Construct the initial env chain (innermost-first) active at function entry.
	var baseTop []envLevel
	switch {
	case f.Kind == KindModule:
		baseTop = []envLevel{{
			slots:       len(f.CaptureLayout),
			importSlots: modImportSlots,
			mayBeImport: modImportSlots,
		}}
	case f.Kind == KindScript:
		// instantiateTopLevel always allocates NewEnv(nil, len(CaptureLayout)).
		baseTop = []envLevel{{slots: len(f.CaptureLayout)}}
	case len(f.CaptureLayout) > 0:
		if outerKnown {
			baseTop = make([]envLevel, 1+len(outerChain))
			baseTop[0] = envLevel{slots: len(f.CaptureLayout)}
			copy(baseTop[1:], outerChain)
		} else {
			baseTop = []envLevel{{slots: len(f.CaptureLayout)}}
		}
	default:
		if outerKnown && len(outerChain) > 0 {
			baseTop = make([]envLevel, len(outerChain))
			copy(baseTop, outerChain)
		}
	}

	// Pass 3: control-flow reachability, fall-off-the-end, PushEnv/PopEnv/CopyEnv,
	// handler stack-depth unwinding, packed resume-PC limits, closure env
	// depth/slot/import checks, and child closure env propagation.
	childChains, err := verifyFlow(f, instCount, pushEnvCount, baseTop, outerKnown)
	if err != nil {
		return nil, err
	}

	return childChains, nil
}

func cloneEnvLevels(src []envLevel) []envLevel {
	if len(src) == 0 {
		return nil
	}
	dst := make([]envLevel, len(src))
	copy(dst, src)
	return dst
}

func intersectImportSlots(a, b map[int]bool) map[int]bool {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	var out map[int]bool
	for k := range a {
		if b[k] {
			if out == nil {
				out = make(map[int]bool, len(a))
			}
			out[k] = true
		}
	}
	return out
}

func unionImportSlots(a, b map[int]bool) map[int]bool {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	if mapsEqual(a, b) {
		return a
	}
	out := make(map[int]bool, len(a)+len(b))
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

func mapsEqual(a, b map[int]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// meetEnvChains computes the sound greatest lower bound of two env chains
// (both innermost-first, or both bottom-anchored): length and slot counts take
// min, guaranteed importSlots take intersection, and mayBeImport takes union.
func meetEnvChains(cur, in []envLevel) ([]envLevel, bool) {
	n := min(len(cur), len(in))
	changed := n < len(cur)
	var out []envLevel
	if changed {
		out = make([]envLevel, n)
		copy(out, cur[:n])
	}
	for i := range n {
		c := cur[i]
		if out != nil {
			c = out[i]
		}
		slots := min(c.slots, in[i].slots)
		imp := c.importSlots
		if !mapsEqual(c.importSlots, in[i].importSlots) {
			imp = intersectImportSlots(c.importSlots, in[i].importSlots)
		}
		may := c.mayBeImport
		if !mapsEqual(c.mayBeImport, in[i].mayBeImport) {
			may = unionImportSlots(c.mayBeImport, in[i].mayBeImport)
		}
		if slots != c.slots || !mapsEqual(imp, c.importSlots) || !mapsEqual(may, c.mayBeImport) {
			if out == nil {
				out = make([]envLevel, n)
				copy(out, cur[:n])
			}
			out[i] = envLevel{slots: slots, importSlots: imp, mayBeImport: may}
			changed = true
		}
	}
	if out == nil {
		return cur, false
	}
	return out, changed
}

// verifyFlow verifies control-flow reachability, no fall-off-the-end,
// PushEnv/PopEnv/CopyEnv balance, handler StackDepth safety, packed resume-PC
// bounds, closure env/import bounds, and computes outer env chains for every
// reachable Closure child site.
func verifyFlow(f *Function, instCount, pushEnvCount int, baseTop []envLevel, outerKnown bool) ([]childEnvInfo, error) {
	code := f.Code

	type flowState struct {
		reached  bool
		minDepth int
		maxDepth int
		topChain []envLevel // innermost-first: topChain[0] is env.up(0)
		botStack []envLevel // bottom-anchored pushed envs: len == minDepth
	}

	states := make([]flowState, len(code))
	visits := make([]int, len(code))
	inWork := make([]bool, len(code))
	work := make([]int, 0, 16)
	maxVisits := max(256, instCount+1)

	var childChains []childEnvInfo
	if len(f.Children) > 0 {
		childChains = make([]childEnvInfo, len(f.Children))
	}

	enqueue := func(pc int) {
		if !inWork[pc] {
			inWork[pc] = true
			work = append(work, pc)
		}
	}

	relax := func(pc, inMin, inMax int, inTop, inBot []envLevel) {
		st := &states[pc]
		if !st.reached {
			st.reached = true
			st.minDepth = inMin
			st.maxDepth = inMax
			st.topChain = cloneEnvLevels(inTop)
			st.botStack = cloneEnvLevels(inBot)
			enqueue(pc)
			return
		}
		changed := false
		if inMin < st.minDepth {
			st.minDepth = inMin
			changed = true
		}
		if inMax > st.maxDepth {
			st.maxDepth = inMax
			changed = true
		}
		if newTop, c := meetEnvChains(st.topChain, inTop); c {
			st.topChain = newTop
			changed = true
		}
		newBot, c := meetEnvChains(st.botStack, inBot)
		if len(newBot) > st.minDepth {
			newBot = newBot[:st.minDepth]
			c = true
		}
		if c {
			st.botStack = newBot
			changed = true
		}
		if changed {
			enqueue(pc)
		}
	}

	relax(0, 0, 0, baseTop, nil)
	if f.Module != nil {
		relax(f.Module.BodyPC, 0, 0, baseTop, nil)
	}

	for len(work) > 0 {
		pc := work[len(work)-1]
		work = work[:len(work)-1]
		inWork[pc] = false

		st := states[pc]
		visits[pc]++
		w := code[pc]
		op := DecodeOp(w)
		if visits[pc] > maxVisits {
			return nil, &VerifyError{
				Func:    f.Name,
				PC:      pc,
				Op:      op,
				Message: "environment stack flow did not converge across loop",
			}
		}

		// Relax any exception handlers covering this reachable PC if the op
		// can enter findHandlerChecked.
		if opCanThrow(op) {
			for hi, h := range f.Handlers {
				if uint32(pc) >= h.Start && uint32(pc) < h.End {
					sd := int(h.StackDepth)
					if st.minDepth < sd {
						return nil, &VerifyError{
							Func:    f.Name,
							PC:      pc,
							Op:      op,
							Message: fmt.Sprintf("handler[%d] StackDepth %d exceeds active env depth %d", hi, sd, st.minDepth),
						}
					}
					hBot := st.botStack[:sd]
					var hTop []envLevel
					if sd == 0 {
						hTop = baseTop
					} else {
						hTop = make([]envLevel, sd+len(baseTop))
						for k := range sd {
							hTop[k] = hBot[sd-1-k]
						}
						copy(hTop[sd:], baseTop)
					}
					relax(int(h.Handler), sd, sd, hTop, hBot)
				}
			}
		}

		nextPC := pc + 1 + op.ExtraWords()

		// Enforce packed fr.pc (pc | envDepth<<24) limits at ops that pack it.
		switch op {
		case GenStart, Yield, AsyncStart, AsyncGenStart, Await, AsyncYield, CallEval, CoerceThis:
			if st.maxDepth > maxPackedDepth {
				return nil, &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: fmt.Sprintf("environment depth %d exceeds maximum %d for packed resume PC", st.maxDepth, maxPackedDepth),
				}
			}
			if nextPC >= maxPackedPC {
				return nil, &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: fmt.Sprintf("resume PC %d exceeds maximum %d", nextPC, maxPackedPC-1),
				}
			}
		}

		// Check EvalScope.Env against active env chain on reachable CallEval.
		if op == CallEval {
			sc := f.Extra.Evals[code[pc+1]]
			lvlIdx := 0
			for l := sc.Env; l != nil; l = l.Outer {
				if lvlIdx >= len(st.topChain) {
					if outerKnown {
						return nil, &VerifyError{
							Func:    f.Name,
							PC:      pc,
							Op:      op,
							Message: fmt.Sprintf("EvalScope.Env depth exceeds active env chain length %d", len(st.topChain)),
						}
					}
					break
				}
				lvl := st.topChain[lvlIdx]
				if len(l.Names) > lvl.slots {
					return nil, &VerifyError{
						Func:    f.Name,
						PC:      pc,
						Op:      op,
						Message: fmt.Sprintf("EvalScope.Env level %d has %d slots, exceeding active env slots %d", lvlIdx, len(l.Names), lvl.slots),
					}
				}
				for s, k := range l.Kinds {
					if k == bindImport && !lvl.importSlots[s] {
						return nil, &VerifyError{
							Func:    f.Name,
							PC:      pc,
							Op:      op,
							Message: fmt.Sprintf("EvalScope.Env level %d slot %d marked BindImport is not a non-namespace module import", lvlIdx, s),
						}
					}
					if lvl.mayBeImport[s] && l.Names[s] != "" && k != bindImport {
						return nil, &VerifyError{
							Func:    f.Name,
							PC:      pc,
							Op:      op,
							Message: fmt.Sprintf("EvalScope.Env level %d slot %d aliases module import slot with non-import BindKind %d", lvlIdx, s, k),
						}
					}
				}
				lvlIdx++
			}
		}

		// Check closure env opcodes against active env chain.
		switch op {
		case MapArguments:
			if st.maxDepth != 0 {
				return nil, &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: fmt.Sprintf("MapArguments requires envDepth 0, got max depth %d", st.maxDepth),
				}
			}
		case GetEnv, GetEnvChk, SetEnv, GetImport, GetEnvW, GetEnvChkW, SetEnvW, GetImportW:
			depth := int(DecodeB(w))
			var slot uint64
			switch op {
			case GetEnv, GetEnvChk, SetEnv, GetImport:
				slot = uint64(DecodeC(w))
			default:
				slot = uint64(code[pc+1])
			}
			if depth >= len(st.topChain) {
				if outerKnown {
					return nil, &VerifyError{
						Func:    f.Name,
						PC:      pc,
						Op:      op,
						Message: fmt.Sprintf("env depth %d out of range [0, %d)", depth, len(st.topChain)),
					}
				}
			} else {
				lvl := st.topChain[depth]
				if slot >= uint64(lvl.slots) {
					return nil, &VerifyError{
						Func:    f.Name,
						PC:      pc,
						Op:      op,
						Message: fmt.Sprintf("env slot %d out of range [0, %d) at depth %d", slot, lvl.slots, depth),
					}
				}
				switch op {
				case GetImport, GetImportW:
					if !lvl.importSlots[int(slot)] {
						return nil, &VerifyError{
							Func:    f.Name,
							PC:      pc,
							Op:      op,
							Message: fmt.Sprintf("env slot %d at depth %d is not a non-namespace module import", slot, depth),
						}
					}
				case GetEnv, GetEnvChk, GetEnvW, GetEnvChkW:
					if lvl.mayBeImport[int(slot)] {
						return nil, &VerifyError{
							Func:    f.Name,
							PC:      pc,
							Op:      op,
							Message: fmt.Sprintf("cannot read module import slot %d at depth %d with %s", slot, depth, op.String()),
						}
					}
				case SetEnv, SetEnvW:
					if lvl.mayBeImport[int(slot)] {
						return nil, &VerifyError{
							Func:    f.Name,
							PC:      pc,
							Op:      op,
							Message: fmt.Sprintf("cannot overwrite module import slot %d at depth %d with %s", slot, depth, op.String()),
						}
					}
				}
			}
		case Closure:
			childIdx := int(DecodeBx(w))
			ci := &childChains[childIdx]
			if !ci.reached {
				ci.reached = true
				ci.chain = cloneEnvLevels(st.topChain)
			} else {
				ci.chain, _ = meetEnvChains(ci.chain, st.topChain)
			}
		}

		outMin := st.minDepth
		outMax := st.maxDepth
		outTop := st.topChain
		outBot := st.botStack

		switch op {
		case PushEnv:
			slots := int(DecodeBx(w))
			outMin = st.minDepth + 1
			outMax = st.maxDepth + 1
			if outMax > pushEnvCount {
				return nil, &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: "PushEnv grows environment stack across loop",
				}
			}
			if outMax > MaxRegister {
				return nil, &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: fmt.Sprintf("environment depth %d exceeds maximum %d", outMax, MaxRegister),
				}
			}
			outTop = make([]envLevel, len(st.topChain)+1)
			outTop[0] = envLevel{slots: slots}
			copy(outTop[1:], st.topChain)

			outBot = make([]envLevel, len(st.botStack)+1)
			copy(outBot, st.botStack)
			if st.minDepth == st.maxDepth {
				outBot[len(st.botStack)] = envLevel{slots: slots}
			} else {
				outBot[len(st.botStack)] = envLevel{slots: 0}
			}
		case PopEnv:
			if st.minDepth <= 0 {
				return nil, &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: "PopEnv underflows environment stack",
				}
			}
			outMin = st.minDepth - 1
			outMax = st.maxDepth - 1
			outTop = st.topChain[1:]
			outBot = st.botStack[:outMin]
		case CopyEnv:
			if st.minDepth <= 0 {
				return nil, &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: "CopyEnv requires active PushEnv (envDepth > 0)",
				}
			}
		}

		switch op {
		case Ret, RetUndef, Throw, ThrowConstAssign, ThrowError, IterThrow:
			// Terminators: no fallthrough.
		case Jmp, IterClose:
			target := pc + 1 + int(DecodeSBx(w))
			relax(target, outMin, outMax, outTop, outBot)
		case JmpT, JmpF, JmpNullish, JmpNotNullish, JmpNotUndef,
			IterNext, ForInNext, AsyncIterResult, AsyncIterClose, JmpWith:
			target := pc + 1 + int(DecodeSBx(w))
			relax(target, outMin, outMax, outTop, outBot)
			if nextPC >= len(code) {
				return nil, &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: "control flow falls off end of bytecode",
				}
			}
			relax(nextPC, outMin, outMax, outTop, outBot)
		default:
			if nextPC >= len(code) {
				return nil, &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: "control flow falls off end of bytecode",
				}
			}
			relax(nextPC, outMin, outMax, outTop, outBot)
		}
	}

	return childChains, nil
}
