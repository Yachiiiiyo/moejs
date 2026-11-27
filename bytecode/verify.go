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

// Verify checks the structural and operand invariants of f and every nested
// function reachable through f.Children. It runs iteratively (no recursion
// over Children) and rejects nil functions and cycles in Children.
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
		fn       *Function
		childIdx int
	}

	state := map[*Function]uint8{f: stateVisiting}
	if err := verifyFunc(f); err != nil {
		return err
	}
	stack := []frame{{fn: f, childIdx: 0}}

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
			continue
		}
		state[child] = stateVisiting
		if err := verifyFunc(child); err != nil {
			return err
		}
		stack = append(stack, frame{fn: child, childIdx: 0})
	}
	return nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func verifyFunc(f *Function) error {
	verr := func(pc int, op Op, msg string) *VerifyError {
		return &VerifyError{Func: f.Name, PC: pc, Op: op, Message: msg}
	}
	verrf := func(pc int, op Op, format string, args ...any) *VerifyError {
		return &VerifyError{Func: f.Name, PC: pc, Op: op, Message: fmt.Sprintf(format, args...)}
	}

	code := f.Code
	if len(code) == 0 {
		return verr(-1, 0, "empty bytecode")
	}

	nregs := int(f.NumRegs)
	nconsts := len(f.Consts)
	nchildren := len(f.Children)
	nic := f.ICCount

	// Entry parameter registers: R[0..NumParams-1], optional rest, optional arguments.
	entryRegs := int(f.NumParams) + btoi(f.HasRest) + btoi(f.HasArguments)
	if entryRegs > nregs {
		return verrf(-1, 0, "entry parameter registers (%d) exceed NumRegs (%d)", entryRegs, nregs)
	}

	// CaptureLayout entries must be NoRegister or a valid register.
	for i, reg := range f.CaptureLayout {
		if reg != NoRegister && int(reg) >= nregs {
			return verrf(-1, 0, "CaptureLayout[%d] register %d out of range [0, %d)", i, reg, nregs)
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
	checkIC := func(pc int, op Op, ic uint16) error {
		if uint32(ic) >= nic {
			return verrf(pc, op, "IC slot %d out of range [0, %d)", ic, nic)
		}
		return nil
	}

	validPC := make([]bool, len(code))
	var jumps []int
	instCount := 0
	pushEnvCount := 0

	// Pass 1: decode instructions, record valid instruction boundaries, and
	// verify every non-jump operand.
	for pc := 0; pc < len(code); {
		w := code[pc]
		op := DecodeOp(w)
		if op >= opCount {
			return verrf(pc, op, "invalid opcode %d", op)
		}
		extra := op.ExtraWords()
		if pc+1+extra > len(code) {
			return verrf(pc, op, "truncated instruction: needs %d extra word(s) at pc=%d of %d", extra, pc, len(code))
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
				return err
			}
			if bx >= nconsts {
				return verrf(pc, op, "constant index %d out of range [0, %d)", bx, nconsts)
			}
			switch f.Consts[bx].Kind {
			case ConstNumber, ConstString, ConstBigInt:
			default:
				return verrf(pc, op, "constant K[%d] has non-loadable kind %d", bx, f.Consts[bx].Kind)
			}
		case LoadInt, LoadUndef, LoadNull, LoadTrue, LoadFalse, LoadHole, LoadThis, LoadCallee,
			ArrayHole, RequireObjectCoercible, Ret, Throw,
			CtorEntry, LoadNewTarget, LoadHome, CheckSuper,
			GenFunc, GenStart, AsyncFunc, AsyncStart, AsyncGenStart,
			ImportMeta, MapArguments:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
		case Move, SetProto, CopyDataProps, ArrayPush, AppendSpread,
			Inc, Dec, Neg, Plus, Not, BitNot, ToNumeric, ToStr, Typeof,
			SetHome, ToPropertyKey, GetProtoOf, DerivedResult, AddBrand,
			AsyncReturn, AsyncThrow, ImportCall, ToObject:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
		case UndefRange:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkRegSpan(pc, op, "A..A+B", a, b); err != nil {
				return err
			}

		// --- closure environments ---
		case GetEnv, SetEnv, GetEnvW, SetEnvW:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
		case GetEnvChk, GetImport:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, x0, ConstString); err != nil {
				return err
			}
		case GetEnvChkW, GetImportW:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, x1, ConstString); err != nil {
				return err
			}
		case PushEnv:
			pushEnvCount++
		case PopEnv, CopyEnv, RetUndef, CoerceThis:
			// No register or constant operands.
		case CheckTDZ:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, x0, ConstString); err != nil {
				return err
			}

		// --- globals ---
		case GetGlobal, GetGlobalOrUndef, SetGlobal, SetGlobalSloppy, ResolveGlobal:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, uint32(ExtraLo(x0)), ConstString); err != nil {
				return err
			}
			if err := checkIC(pc, op, ExtraHi(x0)); err != nil {
				return err
			}
		case SetGlobalRef:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, uint32(ExtraLo(x0)), ConstString); err != nil {
				return err
			}
			if err := checkIC(pc, op, ExtraHi(x0)); err != nil {
				return err
			}
		case InitGlobal:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, uint32(ExtraLo(x0)), ConstString); err != nil {
				return err
			}
			if ExtraHi(x0) > 1 {
				return verrf(pc, op, "invalid InitGlobal const flag %d", ExtraHi(x0))
			}
		case SetGlobalVar, DelGlobal:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, x0, ConstString); err != nil {
				return err
			}

		// --- properties ---
		case GetProp, SetProp, DefineField, SetPropSloppy:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, uint32(ExtraLo(x0)), ConstString); err != nil {
				return err
			}
			if err := checkIC(pc, op, ExtraHi(x0)); err != nil {
				return err
			}
		case GetLen:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if err := checkIC(pc, op, ExtraHi(x0)); err != nil {
				return err
			}
		case DelProp, DelPropSloppy:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, x0, ConstString); err != nil {
				return err
			}
		case GetElem, SetElem, DelElem, In, InstanceOf,
			DefineElem, DefineMethod, CopyDataPropsEx,
			Add, Sub, Mul, Div, Mod, Exp, Concat,
			BitAnd, BitOr, BitXor, Shl, Shr, UShr,
			Eq, Ne, StrictEq, StrictNe, Lt, Le, Gt, Ge,
			DefineClassMethod, GetPrivate, SetPrivate, DefPrivate, InPrivate,
			SetElemSloppy, DelElemSloppy:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return err
			}
		case GetElemRef:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return err
			}
			if uint64(x0) >= uint64(nregs) {
				return verrf(pc, op, "X register %d out of range [0, %d)", x0, nregs)
			}

		// --- literals ---
		case NewObject, NewArray:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
		case DefineAccessor:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return err
			}
			if x0&^(AccessorSetter|AccessorEnumerable|AccessorNameKey) != 0 {
				return verrf(pc, op, "invalid DefineAccessor flags 0x%x", x0)
			}
		case Closure:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if bx >= nchildren {
				return verrf(pc, op, "child index %d out of range [0, %d)", bx, nchildren)
			}
		case NewRegExp:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, uint32(bx), ConstRegExp); err != nil {
				return err
			}
		case GetTemplate:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, uint32(ExtraLo(x0)), ConstTemplate); err != nil {
				return err
			}
			if err := checkIC(pc, op, ExtraHi(x0)); err != nil {
				return err
			}

		// --- arithmetic ---
		case AddImm, SubImm:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
		case TypeofIs:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if c >= len(TypeNames) {
				return verrf(pc, op, "TypeofIs type index %d out of range [0, %d)", c, len(TypeNames))
			}

		// --- control flow ---
		case Jmp:
			jumps = append(jumps, pc)
		case JmpT, JmpF, JmpNullish, JmpNotNullish, JmpNotUndef:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			jumps = append(jumps, pc)

		// --- calls ---
		case Call, New, SuperCall:
			if err := checkRegSpan(pc, op, "call frame", a, 2+b); err != nil {
				return err
			}
		case CallSpread, NewSpread, SuperCallSpread:
			if err := checkRegSpan(pc, op, "spread call frame", a, 3); err != nil {
				return err
			}
		case ThrowConstAssign:
			if err := checkConstKind(pc, op, x0, ConstString); err != nil {
				return err
			}
		case CallEval:
			if c > 1 {
				return verrf(pc, op, "invalid CallEval spread flag %d", c)
			}
			if c != 0 {
				if err := checkRegSpan(pc, op, "spread CallEval frame", a, 3); err != nil {
					return err
				}
			} else {
				if err := checkRegSpan(pc, op, "CallEval frame", a, 2+b); err != nil {
					return err
				}
			}
			if f.Extra == nil || uint64(x0) >= uint64(len(f.Extra.Evals)) || f.Extra.Evals[x0] == nil {
				return verrf(pc, op, "eval scope index %d out of range", x0)
			}

		// --- iteration ---
		case IterInit, IterValue, IterRest, IterThrow, GenIter, AsyncIterInit:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
		case IterNext:
			if err := checkRegSpan(pc, op, "A..A+2", a, 3); err != nil {
				return err
			}
			jumps = append(jumps, pc)
		case IterClose:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return err
			}
			jumps = append(jumps, pc)
		case ForInInit:
			if err := checkRegSpan(pc, op, "A..A+2", a, 3); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
		case ForInNext:
			if err := checkRegSpan(pc, op, "A..A+3", a, 4); err != nil {
				return err
			}
			jumps = append(jumps, pc)

		// --- classes ---
		case CreateClass:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if c&^3 != 0 {
				return verrf(pc, op, "invalid CreateClass flags 0x%x", c)
			}
		case GetSuper:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkRegSpan(pc, op, "B..B+1", b, 2); err != nil {
				return err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return err
			}
		case SetSuper, SetSuperSloppy:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return err
			}
		case NewPrivateName:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, uint32(bx), ConstString); err != nil {
				return err
			}
		case SetPrivateMethod:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if err := checkReg(pc, op, "C", c); err != nil {
				return err
			}
			if x0&^(PrivateGetter|PrivateSetter|PrivateStatic) != 0 {
				return verrf(pc, op, "invalid SetPrivateMethod flags 0x%x", x0)
			}
		case ThrowError:
			if a != int(ThrowTypeError) && a != int(ThrowReferenceError) {
				return verrf(pc, op, "invalid ThrowError kind %d", a)
			}
			if err := checkConstKind(pc, op, uint32(bx), ConstString); err != nil {
				return err
			}

		// --- generators & async ---
		case Yield:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if c > 1 {
				return verrf(pc, op, "invalid Yield flag %d", c)
			}
		case Delegate:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return err
			}
			if err := checkRegSpan(pc, op, "B..B+1", b, 2); err != nil {
				return err
			}
		case Await, AsyncYield:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
		case AsyncIterNext, AsyncIterClosed:
			if err := checkRegSpan(pc, op, "A..A+2", a, 3); err != nil {
				return err
			}
		case AsyncIterResult, AsyncIterClose:
			if err := checkRegSpan(pc, op, "A..A+2", a, 3); err != nil {
				return err
			}
			jumps = append(jumps, pc)
		case AsyncDelegate:
			if err := checkRegSpan(pc, op, "A..A+1", a, 2); err != nil {
				return err
			}
			if err := checkRegSpan(pc, op, "B..B+2", b, 3); err != nil {
				return err
			}
			if c > 1 {
				return verrf(pc, op, "invalid AsyncDelegate phase %d", c)
			}

		// --- with ---
		case JmpWith:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, x0, ConstString); err != nil {
				return err
			}
			jumps = append(jumps, pc)
		case WithGet, WithSet:
			if err := checkReg(pc, op, "A", a); err != nil {
				return err
			}
			if err := checkReg(pc, op, "B", b); err != nil {
				return err
			}
			if err := checkConstKind(pc, op, uint32(ExtraLo(x0)), ConstString); err != nil {
				return err
			}
			if ExtraHi(x0) > 1 {
				return verrf(pc, op, "invalid %s strict flag %d", op.String(), ExtraHi(x0))
			}

		default:
			return verrf(pc, op, "unhandled opcode %d", op)
		}

		pc += 1 + extra
	}

	// Pass 2: verify every jump target lands on a valid instruction boundary.
	for _, pc := range jumps {
		w := code[pc]
		op := DecodeOp(w)
		target := pc + 1 + int(DecodeSBx(w))
		if target < 0 || target >= len(code) {
			return verrf(pc, op, "jump target %d out of range [0, %d)", target, len(code))
		}
		if !validPC[target] {
			return verrf(pc, op, "jump target %d lands inside an instruction's extra word", target)
		}
	}

	// Verify exception handlers.
	for i, h := range f.Handlers {
		if h.Start >= h.End {
			return verrf(-1, 0, "handler[%d] has invalid range [%d, %d)", i, h.Start, h.End)
		}
		if uint64(h.End) > uint64(len(code)) {
			return verrf(-1, 0, "handler[%d] End %d exceeds code length %d", i, h.End, len(code))
		}
		if !validPC[h.Start] {
			return verrf(-1, 0, "handler[%d] Start %d is not an instruction boundary", i, h.Start)
		}
		if int(h.End) < len(code) && !validPC[h.End] {
			return verrf(-1, 0, "handler[%d] End %d is not an instruction boundary", i, h.End)
		}
		if uint64(h.Handler) >= uint64(len(code)) || !validPC[h.Handler] {
			return verrf(-1, 0, "handler[%d] target %d is not a valid instruction boundary", i, h.Handler)
		}
		switch h.Kind {
		case HandlerCatch:
			if int(h.Reg) >= nregs {
				return verrf(-1, 0, "handler[%d] catch register %d out of range [0, %d)", i, h.Reg, nregs)
			}
		case HandlerFinally:
			if int(h.Reg)+1 >= nregs {
				return verrf(-1, 0, "handler[%d] finally register range [%d, %d] out of range [0, %d)", i, h.Reg, h.Reg+1, nregs)
			}
		default:
			return verrf(-1, 0, "handler[%d] has invalid kind %d", i, h.Kind)
		}
		if int(h.StackDepth) > pushEnvCount {
			return verrf(-1, 0, "handler[%d] StackDepth %d exceeds PushEnv count %d", i, h.StackDepth, pushEnvCount)
		}
	}

	// Verify LineTable monotonicity and PC bounds.
	for i, le := range f.LineTable {
		if uint64(le.PC) >= uint64(len(code)) {
			return verrf(-1, 0, "LineTable[%d] PC %d out of range [0, %d)", i, le.PC, len(code))
		}
		if i > 0 && le.PC < f.LineTable[i-1].PC {
			return verrf(-1, 0, "LineTable[%d] PC %d precedes previous PC %d", i, le.PC, f.LineTable[i-1].PC)
		}
	}

	// Verify Module metadata.
	if m := f.Module; m != nil {
		if m.BodyPC < 0 || m.BodyPC > len(code) {
			return verrf(-1, 0, "Module.BodyPC %d out of range [0, %d]", m.BodyPC, len(code))
		}
		if m.BodyPC < len(code) && !validPC[m.BodyPC] {
			return verrf(-1, 0, "Module.BodyPC %d is not an instruction boundary", m.BodyPC)
		}
		envSlots := len(f.CaptureLayout)
		for i, e := range m.Exports {
			if e.Slot < 0 || e.Slot >= envSlots {
				return verrf(-1, 0, "Module.Exports[%d] (%q) slot %d out of range [0, %d)", i, e.Name, e.Slot, envSlots)
			}
		}
		if l := m.Links; l != nil {
			nreq := len(l.Requests)
			for i, imp := range l.Imports {
				if imp.Request < 0 || imp.Request >= nreq {
					return verrf(-1, 0, "Module.Links.Imports[%d] request %d out of range [0, %d)", i, imp.Request, nreq)
				}
				if imp.Slot < 0 || imp.Slot >= envSlots {
					return verrf(-1, 0, "Module.Links.Imports[%d] slot %d out of range [0, %d)", i, imp.Slot, envSlots)
				}
			}
			for i, re := range l.Reexports {
				if re.Request < 0 || re.Request >= nreq {
					return verrf(-1, 0, "Module.Links.Reexports[%d] request %d out of range [0, %d)", i, re.Request, nreq)
				}
			}
			for i, st := range l.Stars {
				if st.Request < 0 || st.Request >= nreq {
					return verrf(-1, 0, "Module.Links.Stars[%d] request %d out of range [0, %d)", i, st.Request, nreq)
				}
			}
		}
	}

	// Pass 3: control-flow reachability, fall-off-the-end, and PushEnv/PopEnv
	// underflow checks.
	if err := verifyFlow(f, instCount); err != nil {
		return err
	}

	return nil
}

// verifyFlow verifies that no reachable instruction falls off the end of Code
// and that PopEnv can never underflow the closure environment stack.
func verifyFlow(f *Function, instCount int) error {
	code := f.Code
	minDepth := make([]int, len(code))
	for i := range minDepth {
		minDepth[i] = math.MaxInt
	}
	visits := make([]int, len(code))
	work := make([]int, 0, 16)

	relax := func(pc, depth int) {
		if depth < minDepth[pc] {
			minDepth[pc] = depth
			work = append(work, pc)
		}
	}

	relax(0, 0)
	if f.Module != nil && f.Module.BodyPC < len(code) {
		relax(f.Module.BodyPC, 0)
	}
	for _, h := range f.Handlers {
		relax(int(h.Handler), int(h.StackDepth))
	}

	for len(work) > 0 {
		pc := work[len(work)-1]
		work = work[:len(work)-1]

		d := minDepth[pc]
		visits[pc]++
		w := code[pc]
		op := DecodeOp(w)
		if visits[pc] > instCount+1 {
			return &VerifyError{
				Func:    f.Name,
				PC:      pc,
				Op:      op,
				Message: "PopEnv underflows environment stack across loop",
			}
		}

		outDepth := d
		switch op {
		case PushEnv:
			outDepth = d + 1
		case PopEnv:
			if d <= 0 {
				return &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: "PopEnv underflows environment stack",
				}
			}
			outDepth = d - 1
		}

		nextPC := pc + 1 + op.ExtraWords()
		switch op {
		case Ret, RetUndef, Throw, ThrowConstAssign, ThrowError, IterThrow:
			// Terminators: no fallthrough.
		case Jmp, IterClose:
			target := pc + 1 + int(DecodeSBx(w))
			relax(target, outDepth)
		case JmpT, JmpF, JmpNullish, JmpNotNullish, JmpNotUndef,
			IterNext, ForInNext, AsyncIterResult, AsyncIterClose, JmpWith:
			target := pc + 1 + int(DecodeSBx(w))
			relax(target, outDepth)
			if nextPC >= len(code) {
				return &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: "control flow falls off end of bytecode",
				}
			}
			relax(nextPC, outDepth)
		default:
			if nextPC >= len(code) {
				return &VerifyError{
					Func:    f.Name,
					PC:      pc,
					Op:      op,
					Message: "control flow falls off end of bytecode",
				}
			}
			relax(nextPC, outDepth)
		}
	}

	return nil
}
