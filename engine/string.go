package engine

import (
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

// String kinds (String.kind). Immutable after construction.
const (
	strASCII uint8 = iota // p1 holds *byte (< 0x80), len n; byte index == code unit index
	strUTF16              // p1 holds *uint16, len n, at least one >= 0x80
	strRope               // p1/p2 hold left/right *String children; resolved lazily via atomic flat pointer
	strLazy               // p1 holds *byte of immutable source UTF-8/WTF-8/JSON bytes, len srcLen; decoded lazily via flat
)

// ropeThreshold is the combined length at or above which Concat builds a
// rope instead of copying.
const ropeThreshold = 64

// MaxStringLength is the maximum JavaScript string length in code units.
// Every *String satisfies Len() <= MaxStringLength, which is what lets
// Concat add two int32 lengths as an int without overflow on any platform;
// producers whose output can outgrow their inputs check
// maxStringLength before allocating and raise RangeError: Invalid string
// length (Realm.invalidStringLength).
const MaxStringLength = 1<<30 - 24

// maxStringLength is the limit the checks compare against; a variable only
// so tests can lower it and exercise every producer at small sizes.
var maxStringLength = MaxStringLength

// String is an immutable JavaScript string (a UTF-16 code unit sequence).
// Strings are shared freely across goroutines; all structural fields
// (p1, p2, n, srcLen, atom, kind, numeric, jsonPlain, lazyFlags) are
// immutable after construction. The only post-construction writes are the
// one-time atomic publication of flat (for strRope/strLazy) and hash, both
// of which are race-free and preserve the logical value.
//
// Size: 48 bytes (3 GC pointer words + 20 bytes scalar + 4 bytes padding).
type String struct {
	p1        unsafe.Pointer         // strASCII/strLazy: *byte; strUTF16: *uint16; strRope: *String (left)
	p2        unsafe.Pointer         // strRope: *String (right); nil otherwise
	flat      atomic.Pointer[String] // strRope/strLazy cached flat *String (strASCII or strUTF16)
	n         int32                  // length in UTF-16 code units
	srcLen    uint32                 // strLazy: byte length of source string; otherwise 0
	hash      uint32                 // 0 = not computed; accessed atomically
	atom      uint32                 // 0 = not interned
	kind      uint8
	// numeric marks an atom that is a canonical numeric string other than
	// an array index ("-0", "1.5", "NaN"): the keys a typed array answers
	// itself (typedArrayKey). It is set before the atom is published.
	numeric bool
	// jsonPlain marks an ASCII string known to have no byte JSON quoting
	// escapes, found by the scan that made it (a JSON.parse literal, a long
	// FromGo string): quote copies it without scanning it again.
	jsonPlain bool
	// lazyFlags holds immutable encoding and fast-path flags for strLazy.
	lazyFlags uint8
}

// asciiStr returns the Go string view of a strASCII String.
func (s *String) asciiStr() string {
	return unsafe.String((*byte)(s.p1), int(s.n))
}

// lazySrc returns the Go string source bytes of a strLazy String.
func (s *String) lazySrc() string {
	return unsafe.String((*byte)(s.p1), int(s.srcLen))
}

// utf16Slice returns the UTF-16 code-unit slice of a strUTF16 String.
func (s *String) utf16Slice() []uint16 {
	return unsafe.Slice((*uint16)(s.p1), int(s.n))
}

// ropeLeft returns the left child of a strRope String.
func (s *String) ropeLeft() *String { return (*String)(s.p1) }

// ropeRight returns the right child of a strRope String.
func (s *String) ropeRight() *String { return (*String)(s.p2) }

func makeASCIIString(g string) String {
	return String{
		p1:   unsafe.Pointer(unsafe.StringData(g)),
		n:    int32(len(g)),
		kind: strASCII,
	}
}

func makeASCIIStringPlain(g string) String {
	return String{
		p1:        unsafe.Pointer(unsafe.StringData(g)),
		n:         int32(len(g)),
		kind:      strASCII,
		jsonPlain: true,
	}
}

func makeUTF16String(u []uint16) String {
	return String{
		p1:   unsafe.Pointer(unsafe.SliceData(u)),
		n:    int32(len(u)),
		kind: strUTF16,
	}
}

func makeRopeString(left, right *String, n int32) String {
	return String{
		p1:   unsafe.Pointer(left),
		p2:   unsafe.Pointer(right),
		n:    n,
		kind: strRope,
	}
}

func makeLazyString(src string, n int32, flags uint8) String {
	return String{
		p1:        unsafe.Pointer(unsafe.StringData(src)),
		n:         n,
		srcLen:    uint32(len(src)),
		kind:      strLazy,
		lazyFlags: flags,
	}
}

// emptyString is the shared "" value.
var emptyString = &String{kind: strASCII}

// EmptyString returns the shared empty string.
func EmptyString() *String { return emptyString }

// FromGoString converts a Go (UTF-8) string. ASCII input is zero-copy;
// anything else is decoded to UTF-16 once, with invalid UTF-8 bytes becoming
// U+FFFD (Go's range semantics).
func FromGoString(s string) *String {
	if len(s) == 0 {
		return emptyString
	}
	if isASCII(s) {
		res := makeASCIIString(s)
		return &res
	}
	u := appendUTF16(make([]uint16, 0, len(s)), s)
	res := makeUTF16String(u)
	return &res
}

// appendUTF16 appends the UTF-16 encoding of the UTF-8 string s to u
// (invalid bytes become U+FFFD, as Go's range does).
func appendUTF16(u []uint16, s string) []uint16 {
	for _, r := range s {
		if r < 0x10000 {
			u = append(u, uint16(r))
			continue
		}
		hi, lo := utf16.EncodeRune(r)
		u = append(u, uint16(hi), uint16(lo))
	}
	return u
}

// FromUTF16 builds a string from code units. The slice is retained when the
// content is not ASCII, so callers must not modify it afterwards.
func FromUTF16(u []uint16) *String {
	if len(u) == 0 {
		return emptyString
	}
	for _, c := range u {
		if c >= 0x80 {
			res := makeUTF16String(u)
			return &res
		}
	}
	b := make([]byte, len(u))
	for i, c := range u {
		b[i] = byte(c)
	}
	res := makeASCIIString(bytesToString(b))
	return &res
}

// asciiString wraps a Go string already known to be ASCII.
func asciiString(s string) *String {
	if len(s) == 0 {
		return emptyString
	}
	res := makeASCIIString(s)
	return &res
}

// Len returns the length in UTF-16 code units.
func (s *String) Len() int { return int(s.n) }

// IsASCII reports whether the string is ASCII-only.
func (s *String) IsASCII() bool {
	switch s.kind {
	case strASCII:
		return true
	case strUTF16:
		return false
	case strLazy:
		return s.lazyFlags&lazyASCII != 0
	}
	return s.flatten().kind == strASCII
}

// IsInterned reports whether s is an atom.
func (s *String) IsInterned() bool { return s.atom != 0 }

// At returns the code unit at index i (0 <= i < Len).
func (s *String) At(i int) uint16 {
	switch s.kind {
	case strASCII:
		return uint16(s.asciiStr()[i])
	case strUTF16:
		return s.utf16Slice()[i]
	}
	f := s.flatten()
	if f.kind == strASCII {
		return uint16(f.asciiStr()[i])
	}
	return f.utf16Slice()[i]
}

// ASCII returns the underlying Go string and true when the string is ASCII.
func (s *String) ASCII() (string, bool) {
	switch s.kind {
	case strASCII:
		return s.asciiStr(), true
	case strUTF16:
		return "", false
	case strLazy:
		if s.lazyFlags&lazyASCII == 0 {
			return "", false
		}
	}
	f := s.flatten()
	if f.kind == strASCII {
		return f.asciiStr(), true
	}
	return "", false
}

// UTF16 returns the code units. For ASCII strings a fresh slice is built;
// for UTF-16 strings the internal slice is returned and must not be modified.
func (s *String) UTF16() []uint16 {
	f := s.flatten()
	if f.kind == strUTF16 {
		return f.utf16Slice()
	}
	str := f.asciiStr()
	u := make([]uint16, len(str))
	for i := range len(str) {
		u[i] = uint16(str[i])
	}
	return u
}

// GoString exports to a Go string. ASCII and valid UTF-8 lazy strings are
// zero-copy; UTF-16 is encoded to UTF-8 with lone surrogates replaced by
// U+FFFD.
func (s *String) GoString() string {
	if s.kind == strASCII {
		return s.asciiStr()
	}
	if s.kind == strLazy && s.lazyFlags&lazyValidUTF8 != 0 {
		return s.lazySrc()
	}
	f := s.flatten()
	if f.kind == strASCII {
		return f.asciiStr()
	}
	return utf16ToGoString(f.utf16Slice())
}

// wtf8 is GoString with lone surrogates encoded as WTF-8 three-byte
// sequences instead of U+FFFD: the source text of dynamic code, whose
// literals keep them (fromWTF8Text).
func (s *String) wtf8() string {
	if s.kind == strASCII {
		return s.asciiStr()
	}
	if s.kind == strLazy && (s.lazyFlags&lazyValidUTF8 != 0 || s.lazyFlags&lazySrcMask == lazySrcWTF8) {
		return s.lazySrc()
	}
	f := s.flatten()
	if f.kind == strASCII {
		return f.asciiStr()
	}
	return wtf8FromUTF16(f.utf16Slice())
}

func utf16ToGoString(u []uint16) string {
	var b strings.Builder
	b.Grow(len(u) + len(u)/2)
	for i := 0; i < len(u); i++ {
		c := u[i]
		if c < 0x80 {
			b.WriteByte(byte(c))
			continue
		}
		if utf16.IsSurrogate(rune(c)) {
			if c < 0xDC00 && i+1 < len(u) && u[i+1] >= 0xDC00 && u[i+1] < 0xE000 {
				b.WriteRune(utf16.DecodeRune(rune(c), rune(u[i+1])))
				i++
				continue
			}
			b.WriteRune(utf8.RuneError)
			continue
		}
		b.WriteRune(rune(c))
	}
	return b.String()
}

// flatten resolves a rope or lazy string to a flat *String (kind strASCII or
// strUTF16) and publishes it atomically on s. Flat strings return themselves.
// Concurrent readers are race-free: s's structural fields are never mutated.
func (s *String) flatten() *String {
	if s.kind < strRope {
		return s
	}
	if f := s.flat.Load(); f != nil {
		return f
	}
	return s.flattenSlow()
}

// flattenSlow materializes a strRope or strLazy and publishes the result via
// CAS so every concurrent reader observes the same flat *String. Rope
// traversal is iterative so left-deep ropes cannot exhaust the Go stack.
//
//go:noinline
func (s *String) flattenSlow() *String {
	var res *String
	if s.kind == strLazy {
		res = s.decodeLazy()
	} else {
		res = s.flattenRope()
	}
	if s.flat.CompareAndSwap(nil, res) {
		return res
	}
	return s.flat.Load()
}

func (s *String) flattenRope() *String {
	ascii := true
	stack := []*String{s}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch cur.kind {
		case strRope:
			if f := cur.flat.Load(); f != nil {
				if f.kind == strUTF16 {
					ascii = false
				}
				continue
			}
			stack = append(stack, cur.ropeRight(), cur.ropeLeft())
		case strUTF16:
			ascii = false
		case strLazy:
			if cur.lazyFlags&lazyASCII == 0 {
				ascii = false
			}
		}
	}
	if ascii {
		b := make([]byte, 0, s.n)
		stack = append(stack[:0], s)
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			switch cur.kind {
			case strRope:
				if f := cur.flat.Load(); f != nil {
					b = append(b, f.asciiStr()...)
					continue
				}
				stack = append(stack, cur.ropeRight(), cur.ropeLeft())
			case strLazy:
				b = append(b, cur.flatten().asciiStr()...)
			default:
				b = append(b, cur.asciiStr()...)
			}
		}
		res := makeASCIIString(bytesToString(b))
		return &res
	}
	u := make([]uint16, 0, s.n)
	stack = append(stack[:0], s)
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch cur.kind {
		case strRope:
			if f := cur.flat.Load(); f != nil {
				u = appendUnits(u, f)
				continue
			}
			stack = append(stack, cur.ropeRight(), cur.ropeLeft())
		case strASCII:
			str := cur.asciiStr()
			for i := range len(str) {
				u = append(u, uint16(str[i]))
			}
		case strUTF16:
			u = append(u, cur.utf16Slice()...)
		case strLazy:
			u = appendLazyUnits(u, cur)
		}
	}
	res := makeUTF16String(u)
	return &res
}

// Concat returns a + b, building a rope when the result is long. A result
// longer than the string length limit is RangeError: Invalid string length,
// raised before anything is allocated (`s = s + s` builds ropes without
// copying, so the limit must be enforced on the length arithmetic itself).
func (r *Realm) Concat(a, b *String) (*String, error) {
	if a.n == 0 {
		return b, nil
	}
	if b.n == 0 {
		return a, nil
	}
	if a.kind >= strRope {
		if f := a.flat.Load(); f != nil {
			a = f
		}
	}
	if b.kind >= strRope {
		if f := b.flat.Load(); f != nil {
			b = f
		}
	}
	n := int(a.n) + int(b.n) // both <= MaxStringLength: cannot overflow
	if n > maxStringLength {
		return nil, r.invalidStringLength()
	}
	// Charge the logical length before allocating. A rope is charged for the
	// bytes flatten would need (1 per ASCII unit, 2 when either side is not
	// a flat ASCII string) plus the node, so `s = s + s` hits the budget
	// while the live heap is still the nodes. flatten does not charge again.
	cost := int64(n) + allocStringHdr
	if a.kind != strASCII || b.kind != strASCII {
		cost = int64(n)*2 + allocStringHdr
	}
	if n >= ropeThreshold {
		cost += allocRopeNode
	}
	if err := r.charge(cost); err != nil {
		return nil, err
	}
	if n >= ropeThreshold {
		res := makeRopeString(a, b, int32(n))
		return &res, nil
	}
	af, bf := a.flatten(), b.flatten()
	if af.kind == strASCII && bf.kind == strASCII {
		// n < ropeThreshold <= smallASCIIMax: header and bytes share one
		// allocation.
		s, buf := newASCIIBuf(n)
		copy(buf[copy(buf, af.asciiStr()):], bf.asciiStr())
		return s, nil
	}
	u := make([]uint16, 0, n)
	u = appendUnits(u, af)
	u = appendUnits(u, bf)
	res := makeUTF16String(u)
	return &res, nil
}

func appendUnits(u []uint16, s *String) []uint16 {
	if s.kind == strASCII {
		str := s.asciiStr()
		for i := range len(str) {
			u = append(u, uint16(str[i]))
		}
		return u
	}
	return append(u, s.utf16Slice()...)
}

// Substring returns the code units in [start, end). Bounds must be valid.
func (s *String) Substring(start, end int) *String {
	if start <= 0 && end >= int(s.n) {
		if s.kind == strRope {
			if f := s.flat.Load(); f != nil {
				return f
			}
		}
		return s
	}
	if start >= end {
		return emptyString
	}
	f := s.flatten()
	if f.kind == strASCII {
		res := makeASCIIString(f.asciiStr()[start:end])
		return &res
	}
	return FromUTF16(f.utf16Slice()[start:end])
}

// Hash returns the cached content hash (never 0). Safe for concurrent reads.
func (s *String) Hash() uint32 {
	if h := atomic.LoadUint32(&s.hash); h != 0 {
		return h
	}
	f := s.flatten()
	if f != s {
		if fh := atomic.LoadUint32(&f.hash); fh != 0 {
			atomic.StoreUint32(&s.hash, fh)
			return fh
		}
	}
	h := uint32(2166136261)
	if f.kind == strASCII {
		str := f.asciiStr()
		for i := range len(str) {
			h = (h ^ uint32(str[i])) * 16777619
		}
	} else {
		for _, c := range f.utf16Slice() {
			h = (h ^ uint32(c)) * 16777619
		}
	}
	if h == 0 {
		h = 1
	}
	if f != s {
		atomic.StoreUint32(&f.hash, h)
	}
	atomic.StoreUint32(&s.hash, h)
	return h
}

// Equals reports code-unit equality.
func (s *String) Equals(t *String) bool {
	if s == t {
		return true
	}
	if s.n != t.n {
		return false
	}
	if sh, th := atomic.LoadUint32(&s.hash), atomic.LoadUint32(&t.hash); sh != 0 && th != 0 && sh != th {
		return false
	}
	if s.kind == strLazy {
		if t.kind == strLazy {
			if s.lazyFlags&lazySrcMask == t.lazyFlags&lazySrcMask && sameGoString(s.lazySrc(), t.lazySrc()) {
				return true
			}
			if s.lazyFlags&t.lazyFlags&lazyValidUTF8 != 0 {
				return s.lazySrc() == t.lazySrc()
			}
		} else if t.kind == strASCII && s.lazyFlags&lazyASCII == 0 {
			return false
		}
	} else if t.kind == strLazy && s.kind == strASCII && t.lazyFlags&lazyASCII == 0 {
		return false
	}
	sf, tf := s.flatten(), t.flatten()
	if sf.kind != tf.kind {
		return false // utf16 strings always contain a unit >= 0x80
	}
	if sf.kind == strASCII {
		return sf.asciiStr() == tf.asciiStr()
	}
	return slices.Equal(sf.utf16Slice(), tf.utf16Slice())
}

// EqualsGoString compares against an ASCII/UTF-8 Go string. Invalid UTF-8 in g
// never matches, and lone surrogates in s never match U+FFFD in g.
func (s *String) EqualsGoString(g string) bool {
	if s.kind == strASCII {
		return s.asciiStr() == g
	}
	if s.kind == strLazy && s.lazyFlags&lazyValidUTF8 != 0 {
		return s.lazySrc() == g
	}
	f := s.flatten()
	if f.kind == strASCII {
		return f.asciiStr() == g
	}
	u, i := f.utf16Slice(), 0
	for j := 0; j < len(g); {
		c := g[j]
		if c < 0x80 {
			if i >= len(u) || u[i] != uint16(c) {
				return false
			}
			i++
			j++
			continue
		}
		rn, w := utf8.DecodeRuneInString(g[j:])
		if rn == utf8.RuneError && w == 1 {
			return false
		}
		j += w
		if rn < 0x10000 {
			if i >= len(u) || u[i] != uint16(rn) {
				return false
			}
			i++
			continue
		}
		hi, lo := utf16.EncodeRune(rn)
		if i+1 >= len(u) || u[i] != uint16(hi) || u[i+1] != uint16(lo) {
			return false
		}
		i += 2
	}
	return i == len(u)
}

// Compare orders by code units: -1, 0 or 1.
func (s *String) Compare(t *String) int {
	if s == t {
		return 0
	}
	if s.kind == strLazy && t.kind == strLazy {
		if s.lazyFlags&lazySrcMask == t.lazyFlags&lazySrcMask && sameGoString(s.lazySrc(), t.lazySrc()) {
			return 0
		}
		if s.lazyFlags&t.lazyFlags&lazyValidUTF8 != 0 && s.lazySrc() == t.lazySrc() {
			return 0
		}
	}
	sf, tf := s.flatten(), t.flatten()
	if sf.kind == strASCII && tf.kind == strASCII {
		return strings.Compare(sf.asciiStr(), tf.asciiStr())
	}
	n := min(int(sf.n), int(tf.n))
	for i := range n {
		a, b := sf.At(i), tf.At(i)
		if a != b {
			if a < b {
				return -1
			}
			return 1
		}
	}
	switch {
	case sf.n < tf.n:
		return -1
	case sf.n > tf.n:
		return 1
	}
	return 0
}

// IndexOf returns the first index >= from at which sub occurs, or -1.
func (s *String) IndexOf(sub *String, from int) int {
	if from < 0 {
		from = 0
	}
	if int(sub.n) == 0 {
		return min(from, int(s.n))
	}
	if from > int(s.n)-int(sub.n) {
		return -1
	}
	sf, subf := s.flatten(), sub.flatten()
	if sf.kind == strASCII && subf.kind == strASCII {
		i := strings.Index(sf.asciiStr()[from:], subf.asciiStr())
		if i < 0 {
			return -1
		}
		return from + i
	}
	if sf.kind == strASCII && subf.kind == strUTF16 {
		return -1
	}
	var i int
	if subf.kind == strASCII {
		i = indexUnitsASCII(sf.utf16Slice()[from:], subf.asciiStr())
	} else {
		i = indexUnits(sf.utf16Slice()[from:], subf.utf16Slice())
	}
	if i < 0 {
		return -1
	}
	return from + i
}

// String implements fmt.Stringer for debugging.
func (s *String) String() string { return s.GoString() }

// IsWellFormed reports whether the string has no lone surrogates.
func (s *String) IsWellFormed() bool {
	if s.kind == strASCII {
		return true
	}
	if s.kind == strLazy {
		if s.lazyFlags&lazyASCII != 0 || s.lazyFlags&lazyValidUTF8 != 0 || s.lazyFlags&lazySrcMask == lazySrcUTF8 {
			return true
		}
		if s.lazyFlags&lazySrcMask == lazySrcWTF8 {
			return false
		}
	}
	f := s.flatten()
	if f.kind == strASCII {
		return true
	}
	u := f.utf16Slice()
	for i := 0; i < len(u); i++ {
		c := u[i]
		if c < 0xD800 || c >= 0xE000 {
			continue
		}
		if c >= 0xDC00 || i+1 >= len(u) || u[i+1] < 0xDC00 || u[i+1] >= 0xE000 {
			return false
		}
		i++
	}
	return true
}
