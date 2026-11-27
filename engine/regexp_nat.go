package engine

import (
	"errors"
	"strings"
	"unicode/utf16"
)

// Native O(n*m) NFA matcher directly over ASCII bytes or UTF-16 code units.
//
// For RE2-exact patterns (reExact), compileNat builds a compact NFA bytecode
// program executed in JavaScript leftmost-first order with a (pos, visitID)
// memoization bitset (Thompson/BitState DFS). Because reExact rejects
// backreferences, lookarounds, nullable variable-count repeats, and
// conditional captures inside repeats, whether a state (pc, pos) can reach
// natMatch depends solely on (pc, pos) and the immutable subject. Marking
// visited states on entry guarantees O(n*m) worst-case time across the entire
// unanchored search while preserving exact JavaScript leftmost-first captures
// and avoiding any UTF-16 -> UTF-8 conversion copy or eager RE2 compilation.
//
// Unlike RE2, this matcher implements exact JavaScript semantics for m-mode
// ^/$ line terminators (\r, U+2028, U+2029), u+i \b/\B word folding (U+017F,
// U+212A), and private-use code points U+F0000..U+F07FF, so those subjects do
// not need to fall back to the exponential backtracking VM.
//
// Scratch memory (visited bitset + backtrack stack) lives on r.regexps.nat,
// is capped at natMaxScratchBytes (1 MiB), charged under MaxAllocBytes when
// active, and freed by Realm.ReleaseCallData. Searches whose subject*program
// exceeds the cap return handled=false and fall back cleanly to lazy RE2.

const (
	// natMaxInsts bounds compiled native program size so huge unrolled
	// repetitions fall back to lazy RE2 instead of bloating regexpPrograms.
	natMaxInsts = 512
	// natMaxUnroll bounds unrolling of bounded variable repetitions {min,max}.
	natMaxUnroll = 64
	// natMaxUnrollLits bounds total literal storage produced by repeat unrolling.
	natMaxUnrollLits = 2048
	// natMaxScratchBytes is the 1 MiB total per-matcher scratch budget, split
	// between the visited bitset (768 KiB) and the backtrack stack (256 KiB).
	natMaxScratchBytes = 1 << 20
	natMaxVisitBytes   = 768 << 10
	natMaxStackBytes   = 256 << 10
	natMaxStackEntries = natMaxStackBytes / 16
	natCheckInterval   = 4096
)

// errNatCap signals that the native matcher hit its scratch memory cap and
// the caller should fall back cleanly to RE2. Never returned to JS/host code.
var errNatCap = errors.New("engine: native regexp scratch cap exceeded")

type natOp uint8

const (
	natMatch    natOp = iota // match succeeded
	natUnit                  // single BMP code unit a (never surrogate in u mode)
	natLit                   // exact code-unit slice lits[a : a+b]
	natChar                  // one character of sets[a]
	natCharN                 // fixed count b of characters of sets[a]
	natStar                  // greedy unbounded run (0..∞) of sets[a]
	natStarLazy              // lazy unbounded run (0..∞) of sets[a]
	natSplit                 // try a first, backtrack to b
	natJmp                   // jump to a
	natSave                  // capture slot a := pos
	natBegin                 // ^ (flag: multiline)
	natEnd                   // $ (flag: multiline)
	natWordB                 // \b (flag: fold U+017F and U+212A)
	natNotWordB              // \B (flag: fold U+017F and U+212A)
)

type natInst struct {
	op    natOp
	flag  bool
	visit int16 // 0..numVisit-1 if memoized, else -1
	a     int32
	b     int32
}

// natProg is an immutable compiled native NFA program shared across realms.
type natProg struct {
	insts         []natInst
	sets          []btSet
	lits          []uint16
	nslots        int
	numVisit      int
	unicode       bool
	anchored      bool
	first         int32  // first-char set index, or -1
	firstByte     int16  // single ASCII byte of first, or -1
	firstLitASCII string // leading ASCII literal from start of match (for SIMD skip)
	firstLitOff   int32  // offset in lits of leading literal (for Two-Way UTF-16 skip)
	firstLitLen   int32  // length in code units of leading literal, or 0
	firstLitHigh  bool   // true if leading literal contains any unit >= 0x80
}

func (s *btSet) hasASCII(b byte) bool {
	return b < 0x80 && s.ascii[b>>6]&(1<<(b&63)) != 0
}

// compileNat compiles an RE2-exact AST into a native NFA program, or returns
// nil if the pattern exceeds natMaxInsts / natMaxUnroll.
func compileNat(ast *reAST, flags regexpFlags) *natProg {
	c := natCompiler{
		p: &natProg{
			insts:     make([]natInst, 0, 16),
			sets:      make([]btSet, 0, 4),
			nslots:    2 * len(ast.Names),
			unicode:   flags.unicode,
			first:     -1,
			firstByte: -1,
		},
	}
	c.litBuf = c.litBacking[:0]
	c.node(ast.Root)
	c.flushLit()
	if c.abort || len(c.p.insts) >= natMaxInsts {
		return nil
	}
	c.emit(natInst{op: natMatch})
	c.p.anchored = isAnchoredStart(ast.Root)
	if set, nullable, ok := btFirst(ast.Root); ok && !nullable {
		c.p.first = c.set(set)
		if r, single := set.Single(); single && r < 0x80 {
			c.p.firstByte = int16(r)
		}
	}
	c.assignVisits()
	c.extractFirstLit()
	return c.p
}

type natCompiler struct {
	p          *natProg
	litBuf     []uint16
	litBacking [32]uint16
	abort      bool
}

func (c *natCompiler) emit(in natInst) int {
	in.visit = -1
	c.p.insts = append(c.p.insts, in)
	if len(c.p.insts) >= natMaxInsts {
		c.abort = true
	}
	return len(c.p.insts) - 1
}

func (c *natCompiler) pc() int32 { return int32(len(c.p.insts)) }

func (c *natCompiler) set(set runeSet) int32 {
	c.p.sets = append(c.p.sets, newBTSet(set))
	return int32(len(c.p.sets) - 1)
}

func (c *natCompiler) flushLit() {
	n := len(c.litBuf)
	if n == 0 {
		return
	}
	if n == 1 {
		c.emit(natInst{op: natUnit, a: int32(c.litBuf[0])})
	} else {
		off := int32(len(c.p.lits))
		c.p.lits = append(c.p.lits, c.litBuf...)
		c.emit(natInst{op: natLit, a: off, b: int32(n)})
	}
	c.litBuf = c.litBuf[:0]
}

func (c *natCompiler) node(n *reNode) {
	if c.abort {
		return
	}
	switch n.Op {
	case reOpEmpty:
	case reOpChar:
		c.char(n.Set)
	case reOpSeq:
		for _, s := range n.Subs {
			c.node(s)
			if c.abort {
				return
			}
		}
	case reOpAlt:
		c.flushLit()
		if len(n.Subs) == 0 {
			return
		}
		var jumps []int
		for i, s := range n.Subs {
			if i == len(n.Subs)-1 {
				c.node(s)
				c.flushLit()
				break
			}
			split := c.emit(natInst{op: natSplit, a: c.pc() + 1})
			c.node(s)
			c.flushLit()
			jumps = append(jumps, c.emit(natInst{op: natJmp}))
			c.p.insts[split].b = c.pc()
			if c.abort {
				return
			}
		}
		end := c.pc()
		for _, j := range jumps {
			c.p.insts[j].a = end
		}
	case reOpCapture:
		c.flushLit()
		c.emit(natInst{op: natSave, a: int32(2 * n.Index)})
		c.node(n.Subs[0])
		c.flushLit()
		c.emit(natInst{op: natSave, a: int32(2*n.Index + 1)})
	case reOpRepeat:
		c.repeat(n)
	case reOpBegin:
		c.flushLit()
		c.emit(natInst{op: natBegin, flag: n.Multiline})
	case reOpEnd:
		c.flushLit()
		c.emit(natInst{op: natEnd, flag: n.Multiline})
	case reOpWordB:
		c.flushLit()
		c.emit(natInst{op: natWordB, flag: n.Icase && c.p.unicode})
	case reOpNotWordB:
		c.flushLit()
		c.emit(natInst{op: natNotWordB, flag: n.Icase && c.p.unicode})
	default:
		// Lookarounds and backreferences are excluded by reExact.
		c.abort = true
	}
}

func (c *natCompiler) char(set runeSet) {
	if r, ok := set.Single(); ok {
		if r <= 0xFFFF && (!c.p.unicode || !isSurrogateUnit(r)) {
			c.litBuf = append(c.litBuf, uint16(r))
			return
		}
		if r > 0xFFFF && c.p.unicode {
			r1, r2 := utf16.EncodeRune(r)
			c.litBuf = append(c.litBuf, uint16(r1), uint16(r2))
			return
		}
	}
	c.flushLit()
	c.emit(natInst{op: natChar, a: c.set(set)})
}

func (c *natCompiler) emitSingleChar(set runeSet, setIdx int32) {
	if r, ok := set.Single(); ok {
		if r <= 0xFFFF && (!c.p.unicode || !isSurrogateUnit(r)) {
			c.emit(natInst{op: natUnit, a: r})
			return
		}
		if r > 0xFFFF && c.p.unicode {
			r1, r2 := utf16.EncodeRune(r)
			off := int32(len(c.p.lits))
			c.p.lits = append(c.p.lits, uint16(r1), uint16(r2))
			c.emit(natInst{op: natLit, a: off, b: 2})
			return
		}
	}
	c.emit(natInst{op: natChar, a: setIdx})
}

func (c *natCompiler) repeat(n *reNode) {
	body := n.Subs[0]
	if n.Max == 0 {
		return
	}
	if n.Min == 1 && n.Max == 1 {
		c.node(body)
		return
	}
	c.flushLit()
	if body.Op == reOpChar {
		setIdx := c.set(body.Set)
		if n.Min == n.Max {
			c.emit(natInst{op: natCharN, a: setIdx, b: int32(n.Min)})
			return
		}
		if n.Min == 1 {
			c.emitSingleChar(body.Set, setIdx)
		} else if n.Min > 1 {
			c.emit(natInst{op: natCharN, a: setIdx, b: int32(n.Min)})
		}
		if n.Max < 0 {
			op := natStar
			if !n.Greedy {
				op = natStarLazy
			}
			c.emit(natInst{op: op, a: setIdx})
			return
		}
		opt := n.Max - n.Min
		if opt > natMaxUnroll {
			c.abort = true
			return
		}
		splits := make([]int, 0, opt)
		for range opt {
			s := c.emit(natInst{op: natSplit})
			splits = append(splits, s)
			c.emitSingleChar(body.Set, setIdx)
			if c.abort {
				return
			}
		}
		end := c.pc()
		for _, s := range splits {
			if n.Greedy {
				c.p.insts[s].a, c.p.insts[s].b = int32(s+1), end
			} else {
				c.p.insts[s].a, c.p.insts[s].b = end, int32(s+1)
			}
		}
		return
	}

	// General sub-expression repeat (reExact guarantees body cannot match empty
	// when Min != Max, and has no conditional captures when Max != 1).
	if n.Max < 0 {
		if n.Min > natMaxUnroll {
			c.abort = true
			return
		}
		if n.Min == 0 {
			// body* / body*?
			loop := c.emit(natInst{op: natSplit})
			c.node(body)
			c.flushLit()
			c.emit(natInst{op: natJmp, a: int32(loop)})
			exit := c.pc()
			if n.Greedy {
				c.p.insts[loop].a, c.p.insts[loop].b = int32(loop+1), exit
			} else {
				c.p.insts[loop].a, c.p.insts[loop].b = exit, int32(loop+1)
			}
			return
		}
		// body{min,} / body+: min-1 mandatory copies, then 1-copy loop.
		for range n.Min - 1 {
			c.node(body)
			c.flushLit()
			if c.abort || len(c.p.lits) > natMaxUnrollLits {
				c.abort = true
				return
			}
		}
		start := c.pc()
		c.node(body)
		c.flushLit()
		split := c.emit(natInst{op: natSplit})
		exit := c.pc()
		if n.Greedy {
			c.p.insts[split].a, c.p.insts[split].b = start, exit
		} else {
			c.p.insts[split].a, c.p.insts[split].b = exit, start
		}
		return
	}

	// Bounded general repeat {min, max}.
	if n.Max > natMaxUnroll {
		c.abort = true
		return
	}
	for range n.Min {
		c.node(body)
		c.flushLit()
		if c.abort || (n.Max > 1 && len(c.p.lits) > natMaxUnrollLits) {
			c.abort = true
			return
		}
	}
	opt := n.Max - n.Min
	if opt == 0 {
		return
	}
	splits := make([]int, 0, opt)
	for range opt {
		s := c.emit(natInst{op: natSplit})
		splits = append(splits, s)
		c.node(body)
		c.flushLit()
		if c.abort || len(c.p.lits) > natMaxUnrollLits {
			c.abort = true
			return
		}
	}
	end := c.pc()
	for _, s := range splits {
		if n.Greedy {
			c.p.insts[s].a, c.p.insts[s].b = int32(s+1), end
		} else {
			c.p.insts[s].a, c.p.insts[s].b = end, int32(s+1)
		}
	}
}

// assignVisits numbers only the instructions that can be entered from multiple
// paths (in-degree >= 2), the program entry, and natStar/natStarLazy plus
// their immediate successor. Purely linear programs (no split/star) get
// numVisit == 0 and allocate no visited bitset at all.
func (c *natCompiler) assignVisits() {
	insts := c.p.insts
	hasBranch := false
	for i := range insts {
		switch insts[i].op {
		case natSplit, natStar, natStarLazy:
			hasBranch = true
		}
	}
	if !hasBranch {
		return
	}
	n := len(insts)
	var inDegBuf [natMaxInsts]uint16
	var forceBuf [natMaxInsts]bool
	inDeg := inDegBuf[:n]
	force := forceBuf[:n]
	inDeg[0] = 1
	force[0] = true
	for i := range insts {
		inst := &insts[i]
		switch inst.op {
		case natMatch:
		case natJmp:
			inDeg[inst.a]++
		case natSplit:
			inDeg[inst.a]++
			inDeg[inst.b]++
		case natStar, natStarLazy:
			force[i] = true
			if i+1 < n {
				inDeg[i+1]++
				force[i+1] = true
			}
		default:
			if i+1 < n {
				inDeg[i+1]++
			}
		}
	}
	id := int16(0)
	for i := range insts {
		if insts[i].op == natMatch {
			continue
		}
		if force[i] || inDeg[i] >= 2 {
			insts[i].visit = id
			id++
		}
	}
	c.p.numVisit = int(id)
}

// extractFirstLit finds a leading literal (skipping leading zero-width
// instructions) so unanchored searches can skip in O(n+m) linear time via SIMD
// strings.Index on ASCII subjects and Two-Way indexUnits on UTF-16 subjects.
func (c *natCompiler) extractFirstLit() {
	insts := c.p.insts
	i := 0
	for i < len(insts) {
		switch insts[i].op {
		case natSave, natBegin, natWordB, natNotWordB:
			i++
			continue
		}
		break
	}
	if i >= len(insts) || insts[i].op != natLit {
		return
	}
	off, n := insts[i].a, insts[i].b
	lit := c.p.lits[off : off+n]
	c.p.firstLitOff = off
	c.p.firstLitLen = n
	for _, u := range lit {
		if u >= 0x80 {
			c.p.firstLitHigh = true
			return
		}
	}
	b := make([]byte, len(lit))
	for j, u := range lit {
		b[j] = byte(u)
	}
	c.p.firstLitASCII = string(b)
}

func isAnchoredStart(n *reNode) bool {
	switch n.Op {
	case reOpBegin:
		return !n.Multiline
	case reOpSeq:
		for _, s := range n.Subs {
			if s.Op == reOpEmpty {
				continue
			}
			return isAnchoredStart(s)
		}
		return false
	case reOpCapture:
		return isAnchoredStart(n.Subs[0])
	case reOpAlt:
		if len(n.Subs) == 0 {
			return false
		}
		for _, s := range n.Subs {
			if !isAnchoredStart(s) {
				return false
			}
		}
		return true
	case reOpRepeat:
		return n.Min >= 1 && isAnchoredStart(n.Subs[0])
	}
	return false
}

// --- execution ---------------------------------------------------------------

const (
	natJobChoice = iota // resume at pc=a, pos=b
	natJobCap           // undo caps[a] = b
	natJobStar          // greedy natStar at pc=a, minPos=b, cur=c
	natJobStarLazy      // lazy natStarLazy at pc=a, pos=b
)

type natJob struct {
	kind, a, b, c int32
}

// natMachine holds reusable per-realm scratch for natProg execution
// (r.regexps.nat). Between calls, all entries of visited are guaranteed zero.
type natMachine struct {
	r       *Realm
	visited []uint64
	stack   []natJob
	caps    []int
	dirtyLo int
	dirtyHi int
	budget  int
	end     int
}

func (r *Realm) natScratch() *natMachine {
	st := r.regexpState()
	if st.nat == nil {
		r.chargeNote(128)
		st.nat = &natMachine{}
	}
	return st.nat
}

// exec finds the leftmost match of p on s starting at or after code-unit index
// start (exactly at start when sticky). handled is false if the scratch memory
// cap was exceeded and the caller must fall back to RE2.
func (p *natProg) exec(r *Realm, s *String, start int, sticky bool) (m []int, handled bool, err error) {
	in := newBTInput(s, p.unicode)
	matched, matchStart, matchEnd, handled, err := p.search(r, &in, start, sticky, true)
	if !handled || err != nil || !matched {
		return nil, handled, err
	}
	mach := r.regexps.nat
	if p.nslots > 16 && r.allocMax > 0 {
		if err := r.charge(int64(p.nslots) * 8); err != nil {
			return nil, true, err
		}
	}
	out := make([]int, p.nslots)
	copy(out, mach.caps[:p.nslots])
	out[0], out[1] = matchStart, matchEnd
	for i := 2; i < len(out); i += 2 {
		if out[i] < 0 || out[i+1] < 0 {
			out[i], out[i+1] = -1, -1
		}
	}
	return out, true, nil
}

// test reports whether p matches s starting at or after code-unit index start
// without tracking capture groups or allocating a result slice.
func (p *natProg) test(r *Realm, s *String, start int, sticky bool) (ok bool, handled bool, err error) {
	in := newBTInput(s, p.unicode)
	ok, _, _, handled, err = p.search(r, &in, start, sticky, false)
	return ok, handled, err
}

func (p *natProg) search(r *Realm, in *btInput, start int, sticky, wantCaps bool) (matched bool, matchStart, matchEnd int, handled bool, err error) {
	if p.anchored && start > 0 {
		return false, 0, 0, true, nil
	}
	if start > in.n {
		return false, 0, 0, true, nil
	}
	span := in.n - start + 1
	wordsNeeded := 0
	if p.numVisit > 0 {
		bitsNeeded := int64(p.numVisit) * int64(span)
		words := (bitsNeeded + 63) / 64
		if words*8 > natMaxVisitBytes {
			return false, 0, 0, false, nil
		}
		wordsNeeded = int(words)
	}
	m := r.natScratch()
	m.r = r
	if m.budget <= 0 {
		m.budget = natCheckInterval
	}
	if wordsNeeded > len(m.visited) {
		if wordsNeeded > cap(m.visited) {
			newCap := max(wordsNeeded, 64)
			if dbl := cap(m.visited) * 2; dbl > newCap {
				newCap = dbl
			}
			maxWords := natMaxVisitBytes / 8
			if newCap > maxWords {
				newCap = maxWords
			}
			if r.allocMax > 0 {
				if err := r.charge(int64(newCap) * 8); err != nil {
					m.r = nil
					return false, 0, 0, true, err
				}
			}
			m.visited = make([]uint64, wordsNeeded, newCap)
		} else {
			m.visited = m.visited[:wordsNeeded]
		}
	}
	if wantCaps {
		if cap(m.caps) < p.nslots {
			if r.allocMax > 0 {
				if err := r.charge(int64(p.nslots) * 8); err != nil {
					m.r = nil
					return false, 0, 0, true, err
				}
			}
			m.caps = make([]int, p.nslots)
		}
		m.caps = m.caps[:p.nslots]
		for i := range m.caps {
			m.caps[i] = -1
		}
	}
	m.dirtyLo = len(m.visited)
	m.dirtyHi = -1
	defer func() {
		if m.dirtyHi >= m.dirtyLo {
			clear(m.visited[m.dirtyLo : m.dirtyHi+1])
		}
		m.stack = m.stack[:0]
		m.r = nil
	}()

	for s := start; s <= in.n; {
		if !sticky && !p.anchored {
			if p.firstLitLen > 0 {
				if !in.wide {
					if p.firstLitHigh {
						return false, 0, 0, true, nil
					}
					idx := strings.Index(in.s[s:], p.firstLitASCII)
					if idx < 0 {
						if err := m.tick(in.n - s); err != nil {
							return false, 0, 0, true, err
						}
						return false, 0, 0, true, nil
					}
					s += idx
					if err := m.tick(idx + int(p.firstLitLen)); err != nil {
						return false, 0, 0, true, err
					}
				} else {
					if in.n-s < int(p.firstLitLen) {
						return false, 0, 0, true, nil
					}
					var idx int
					if !p.firstLitHigh {
						idx = indexUnitsASCII(in.u[s:], p.firstLitASCII)
					} else {
						idx = indexUnits(in.u[s:], p.lits[p.firstLitOff:p.firstLitOff+p.firstLitLen])
					}
					if idx < 0 {
						if err := m.tick(in.n - s); err != nil {
							return false, 0, 0, true, err
						}
						return false, 0, 0, true, nil
					}
					s += idx
					if err := m.tick(idx + int(p.firstLitLen)); err != nil {
						return false, 0, 0, true, err
					}
				}
			} else if !in.wide && p.firstByte >= 0 {
				idx := strings.IndexByte(in.s[s:], byte(p.firstByte))
				if idx < 0 {
					if err := m.tick(in.n - s); err != nil {
						return false, 0, 0, true, err
					}
					return false, 0, 0, true, nil
				}
				s += idx
				if err := m.tick(idx + 1); err != nil {
					return false, 0, 0, true, err
				}
			} else if p.first >= 0 {
				set := &p.sets[p.first]
				from := s
				if !in.wide {
					for s < in.n && !set.hasASCII(in.s[s]) {
						s++
					}
				} else {
					for s < in.n {
						c, w := in.next(s)
						if set.has(c) {
							break
						}
						s += w
					}
				}
				if err := m.tick(s - from); err != nil {
					return false, 0, 0, true, err
				}
				if s >= in.n {
					return false, 0, 0, true, nil
				}
			}
		}
		ok, err := m.run(p, in, start, s, wantCaps)
		if err != nil {
			if err == errNatCap {
				return false, 0, 0, false, nil
			}
			return false, 0, 0, true, err
		}
		if ok {
			if err := m.tick(max(1, m.end-s)); err != nil {
				return false, 0, 0, true, err
			}
			return true, s, m.end, true, nil
		}
		if sticky || p.anchored || s >= in.n {
			return false, 0, 0, true, nil
		}
		_, w := in.next(s)
		s += w
	}
	return false, 0, 0, true, nil
}

func (m *natMachine) tick(k int) error {
	if m.budget -= k; m.budget > 0 {
		return nil
	}
	overshoot := -m.budget
	m.budget = natCheckInterval
	if err := m.r.CheckInterrupt(); err != nil {
		return err
	}
	if m.r.lazy != nil && m.r.lazy.stepMax > 0 {
		steps := int64(1)
		if overshoot > 0 {
			steps += int64(overshoot) / natCheckInterval
		}
		return m.r.chargeStepSlow(steps)
	}
	return nil
}

func (m *natMachine) push(kind int32, a, b, c int) error {
	if len(m.stack) == cap(m.stack) {
		if len(m.stack) >= natMaxStackEntries {
			return errNatCap
		}
		newCap := max(cap(m.stack)*2, 64)
		if newCap > natMaxStackEntries {
			newCap = natMaxStackEntries
		}
		if m.r.allocMax > 0 {
			if err := m.r.charge(int64(newCap) * 16); err != nil {
				return err
			}
		}
		next := make([]natJob, len(m.stack), newCap)
		copy(next, m.stack)
		m.stack = next
	}
	m.stack = append(m.stack, natJob{kind, int32(a), int32(b), int32(c)})
	return nil
}

func (m *natMachine) setCap(slot, v int) error {
	if old := m.caps[slot]; old != v {
		if err := m.push(natJobCap, slot, old, 0); err != nil {
			return err
		}
		m.caps[slot] = v
	}
	return nil
}

func (m *natMachine) visitCheck(numVisit, visitID, relPos int) bool {
	bit := relPos*numVisit + visitID
	w := bit >> 6
	mask := uint64(1) << (bit & 63)
	if m.visited[w]&mask != 0 {
		return false
	}
	m.visited[w] |= mask
	if w < m.dirtyLo {
		m.dirtyLo = w
	}
	if w > m.dirtyHi {
		m.dirtyHi = w
	}
	return true
}

func (m *natMachine) run(p *natProg, in *btInput, base, start int, wantCaps bool) (bool, error) {
	m.stack = m.stack[:0]
	insts := p.insts
	numVisit := p.numVisit
	pc, pos := 0, start
	for {
		if m.budget--; m.budget <= 0 {
			if err := m.tick(0); err != nil {
				return false, err
			}
		}
		inst := &insts[pc]
		ok := true
		if inst.visit >= 0 {
			ok = m.visitCheck(numVisit, int(inst.visit), pos-base)
		}
		if ok {
			switch inst.op {
			case natMatch:
				m.end = pos
				return true, nil
			case natUnit:
				if pos < in.n && in.unit(pos) == rune(inst.a) {
					pos++
				} else {
					ok = false
				}
				pc++
			case natLit:
				lit := p.lits[inst.a : inst.a+inst.b]
				n := len(lit)
				if pos+n > in.n {
					ok = false
				} else if !in.wide {
					seg := in.s[pos : pos+n]
					if n <= natCheckInterval {
						compared := n
						for i := range n {
							if uint16(seg[i]) != lit[i] {
								ok = false
								compared = i + 1
								break
							}
						}
						m.budget -= compared
					} else {
						for baseI := 0; baseI < n; baseI += natCheckInterval {
							endI := min(baseI+natCheckInterval, n)
							compared := endI - baseI
							for i := baseI; i < endI; i++ {
								if uint16(seg[i]) != lit[i] {
									ok = false
									compared = i - baseI + 1
									break
								}
							}
							if !ok {
								m.budget -= compared
								break
							}
							if err := m.tick(compared); err != nil {
								return false, err
							}
						}
					}
				} else {
					seg := in.u[pos : pos+n]
					if n <= natCheckInterval {
						compared := n
						for i := range n {
							if seg[i] != lit[i] {
								ok = false
								compared = i + 1
								break
							}
						}
						m.budget -= compared
					} else {
						for baseI := 0; baseI < n; baseI += natCheckInterval {
							endI := min(baseI+natCheckInterval, n)
							compared := endI - baseI
							for i := baseI; i < endI; i++ {
								if seg[i] != lit[i] {
									ok = false
									compared = i - baseI + 1
									break
								}
							}
							if !ok {
								m.budget -= compared
								break
							}
							if err := m.tick(compared); err != nil {
								return false, err
							}
						}
					}
				}
				if ok {
					pos += n
				}
				if m.budget <= 0 {
					if err := m.tick(0); err != nil {
						return false, err
					}
				}
				pc++
			case natChar:
				set := &p.sets[inst.a]
				if pos < in.n {
					if !in.wide {
						if set.hasASCII(in.s[pos]) {
							pos++
						} else {
							ok = false
						}
					} else {
						c, w := in.next(pos)
						if set.has(c) {
							pos += w
						} else {
							ok = false
						}
					}
				} else {
					ok = false
				}
				pc++
			case natCharN:
				set := &p.sets[inst.a]
				cnt := int(inst.b)
				if !in.wide {
					if pos+cnt > in.n {
						ok = false
					} else {
						seg := in.s[pos : pos+cnt]
						for i := range cnt {
							if !set.hasASCII(seg[i]) {
								ok = false
								break
							}
						}
						if ok {
							pos += cnt
						}
					}
				} else {
					cur := pos
					for range cnt {
						if cur >= in.n {
							ok = false
							break
						}
						c, w := in.next(cur)
						if !set.has(c) {
							ok = false
							break
						}
						cur += w
					}
					if ok {
						pos = cur
					}
				}
				m.budget -= cnt
				pc++
			case natStar:
				set := &p.sets[inst.a]
				v := int(inst.visit)
				minPos := pos
				cur := pos
				if !in.wide {
					for cur < in.n && set.hasASCII(in.s[cur]) {
						next := cur + 1
						if !m.visitCheck(numVisit, v, next-base) {
							break
						}
						cur = next
						if (cur-minPos)&(natCheckInterval-1) == 0 {
							if err := m.tick(natCheckInterval); err != nil {
								return false, err
							}
						}
					}
				} else {
					steps := 0
					for cur < in.n {
						c, w := in.next(cur)
						if !set.has(c) {
							break
						}
						next := cur + w
						if !m.visitCheck(numVisit, v, next-base) {
							break
						}
						cur = next
						steps++
						if steps&(natCheckInterval-1) == 0 {
							if err := m.tick(natCheckInterval); err != nil {
								return false, err
							}
						}
					}
				}
				m.budget -= (cur - minPos) & (natCheckInterval - 1)
				if cur > minPos {
					if err := m.push(natJobStar, pc, minPos, cur); err != nil {
						return false, err
					}
				}
				pos = cur
				pc++
			case natStarLazy:
				if err := m.push(natJobStarLazy, pc, pos, 0); err != nil {
					return false, err
				}
				pc++
			case natSplit:
				if err := m.push(natJobChoice, int(inst.b), pos, 0); err != nil {
					return false, err
				}
				pc = int(inst.a)
			case natJmp:
				pc = int(inst.a)
			case natSave:
				if wantCaps {
					if err := m.setCap(int(inst.a), pos); err != nil {
						return false, err
					}
				}
				pc++
			case natBegin:
				ok = pos == 0 || inst.flag && isLineTerminatorRune(in.unit(pos-1))
				pc++
			case natEnd:
				ok = pos == in.n || inst.flag && isLineTerminatorRune(in.unit(pos))
				pc++
			case natWordB, natNotWordB:
				edge := in.isWordAt(pos-1, inst.flag) != in.isWordAt(pos, inst.flag)
				ok = edge == (inst.op == natWordB)
				pc++
			}
		}
		if ok {
			continue
		}
		// Backtrack to the most recent unexplored alternative.
		for {
			if len(m.stack) == 0 {
				return false, nil
			}
			top := len(m.stack) - 1
			e := &m.stack[top]
			switch e.kind {
			case natJobChoice:
				pc, pos = int(e.a), int(e.b)
				m.stack = m.stack[:top]
			case natJobCap:
				m.caps[e.a] = int(e.b)
				m.stack = m.stack[:top]
				continue
			case natJobStar:
				cur := int(e.c)
				if !in.wide {
					cur--
				} else {
					_, w := in.prev(cur)
					cur -= w
				}
				if cur <= int(e.b) {
					cur = int(e.b)
					m.stack = m.stack[:top]
				} else {
					e.c = int32(cur)
				}
				pc, pos = int(e.a)+1, cur
			case natJobStarLazy:
				sInst := &insts[e.a]
				cur := int(e.b)
				if cur >= in.n {
					m.stack = m.stack[:top]
					continue
				}
				set := &p.sets[sInst.a]
				var next int
				if !in.wide {
					if !set.hasASCII(in.s[cur]) {
						m.stack = m.stack[:top]
						continue
					}
					next = cur + 1
				} else {
					c, w := in.next(cur)
					if !set.has(c) {
						m.stack = m.stack[:top]
						continue
					}
					next = cur + w
				}
				if !m.visitCheck(numVisit, int(sInst.visit), next-base) {
					m.stack = m.stack[:top]
					continue
				}
				e.b = int32(next)
				pc, pos = int(e.a)+1, next
			}
			break
		}
	}
}
