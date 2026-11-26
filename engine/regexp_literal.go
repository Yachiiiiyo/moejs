package engine

import (
	"strings"
	"unicode/utf16"
)

// Required literal extraction and fast pre-scan for RegExp searches.
//
// Before running a full matcher (native NFA, RE2, or backtracking VM), we
// extract a literal substring that every match of the pattern must contain.
// Searching the subject for that literal first short-circuits non-matching
// subjects via SIMD strings.Index / tight uint16 loops, and when the literal
// is a required prefix of every match it also advances the search start (or
// rejects sticky mismatches in O(len(lit))).
//
// Because internal/regexpsyntax already applies case closure (the i flag and
// inline modifiers) and Unicode properties into each OpChar's Set, literal
// extraction inspects those exact resolved sets and is sound under every flag
// combination (including inline (?i:...) / (?-i:...) and u/v Kelvin/long-s
// folding).

const maxReqLitLen = 64

// reqLiteral describes required substrings extracted from a pattern AST.
// All fields are immutable and safe for concurrent use across realms.
type reqLiteral struct {
	// ascii is a required case-sensitive ASCII literal (all bytes < 0x80).
	ascii     string
	asciiPref bool

	// fold is a required ASCII literal with per-byte case-folding mask
	// (foldMask[i] is 0x20 for ASCII letters folded as {A,a}, 0x00 for exact
	// bytes). Populated when it covers more characters than ascii.
	fold          string
	foldMask      string
	foldAnchor    int  // index of an exact byte in fold (foldMask[i]==0), or -1
	foldPref      bool
	foldASCIIOnly bool // true if pattern char sets also match non-ASCII runes (e.g. U+017F/U+212A)

	// utf16 is a required exact UTF-16 code-unit literal containing at least
	// one unit >= 0x80. On an ASCII subject, len(utf16) > 0 guarantees no match
	// in O(1).
	utf16     []uint16
	utf16Pref bool
}

type litChar struct {
	unit      uint16 // exact code unit, or lowercase ASCII 'a'..'z' when fold is true
	fold      bool   // matches unit and unit-0x20
	asciiOnly bool   // underlying runeSet also has runes >= 0x80
}

type litInfo struct {
	exact  bool // every match equals prefix (== suffix == best)
	prefix []litChar
	suffix []litChar
	best   []litChar
}

type litWalker struct {
	unicode        bool
	allowASCIIOnly bool
	sawASCIIOnly   bool
	arena          []litChar
	backing        [128]litChar
}

func (w *litWalker) alloc(n int) []litChar {
	if len(w.arena)+n <= cap(w.arena) {
		start := len(w.arena)
		w.arena = w.arena[:start+n]
		return w.arena[start : start : start+n]
	}
	return make([]litChar, 0, n)
}

// extractReqLiteral returns a required literal descriptor for root, or nil if
// no useful required literal can be proved.
func extractReqLiteral(root *reNode, flags regexpFlags) *reqLiteral {
	if root == nil {
		return nil
	}
	w := litWalker{unicode: flags.unicode}
	w.arena = w.backing[:0]
	safe := w.walk(root)
	lit := buildReqLiteral(safe, false)

	// Under /iu or /iv, 'k' and 's' fold to U+212A and U+017F; also classes
	// like [a\u00e9] have a single ASCII member plus non-ASCII members. Only
	// run the ASCII-subject-only pass if Pass 1 actually saw such a character
	// and found no ASCII/fold literal.
	if w.sawASCIIOnly && (lit == nil || (lit.ascii == "" && lit.fold == "")) {
		w2 := litWalker{unicode: flags.unicode, allowASCIIOnly: true}
		w2.arena = w2.backing[:0]
		asciiPass := w2.walk(root)
		if extra := buildReqLiteral(asciiPass, true); extra != nil && (extra.ascii != "" || extra.fold != "") {
			if lit == nil {
				lit = &reqLiteral{}
			}
			// Any literal from the allowASCIIOnly pass may depend on non-ASCII
			// runes being absent from the subject, so store it in fold with
			// foldASCIIOnly=true (mask 0x00 for exact bytes, 0x20 for folded).
			if extra.fold != "" {
				lit.fold = extra.fold
				lit.foldMask = extra.foldMask
				lit.foldAnchor = extra.foldAnchor
				lit.foldPref = extra.foldPref
				lit.foldASCIIOnly = true
			} else if extra.ascii != "" {
				lit.fold = extra.ascii
				lit.foldMask = strings.Repeat("\x00", len(extra.ascii))
				lit.foldAnchor = 0
				lit.foldPref = extra.asciiPref
				lit.foldASCIIOnly = true
			}
		}
	}
	return lit
}

func buildReqLiteral(info litInfo, allowASCIIOnly bool) *reqLiteral {
	if len(info.best) == 0 && len(info.prefix) == 0 {
		return nil
	}
	var out reqLiteral

	// 1. Exact UTF-16 literal (contains at least one unit >= 0x80, no fold).
	prefU16, prefU16OK := leadingExactUTF16(info.prefix)
	bestU16 := longestExactUTF16(info.best)
	if prefU16OK && (len(prefU16) >= 2 || len(prefU16) >= len(bestU16)) {
		out.utf16 = prefU16
		out.utf16Pref = true
	} else if len(bestU16) > 0 {
		out.utf16 = bestU16
	}

	// 2. Exact ASCII literal (all units < 0x80, no fold).
	prefASCII := leadingExactASCII(info.prefix)
	bestASCII := longestExactASCII(info.best)
	if len(prefASCII) > 0 && (len(prefASCII) >= 2 || len(prefASCII) >= len(bestASCII)) {
		out.ascii = prefASCII
		out.asciiPref = true
	} else if len(bestASCII) > 0 {
		out.ascii = bestASCII
	}

	// 3. Folded ASCII literal (all units < 0x80, exact or 2-way ASCII fold).
	prefFold, prefMask := leadingFoldASCII(info.prefix)
	bestFold, bestMask := longestFoldASCII(info.best)
	var chosenFold, chosenMask string
	var chosenPref bool
	if len(prefFold) > 0 && (len(prefFold) >= 2 || len(prefFold) >= len(bestFold)) {
		chosenFold, chosenMask, chosenPref = prefFold, prefMask, true
	} else if len(bestFold) > 0 {
		chosenFold, chosenMask = bestFold, bestMask
	}
	if len(chosenFold) > len(out.ascii) || (allowASCIIOnly && len(chosenFold) > 0) {
		out.fold = chosenFold
		out.foldMask = chosenMask
		out.foldPref = chosenPref
		out.foldAnchor = findExactAnchor(chosenMask)
		out.foldASCIIOnly = allowASCIIOnly
	}

	if out.ascii == "" && out.fold == "" && len(out.utf16) == 0 {
		return nil
	}
	return &out
}

func findExactAnchor(mask string) int {
	for i := range len(mask) {
		if mask[i] == 0 {
			return i
		}
	}
	return -1
}

func leadingExactASCII(s []litChar) string {
	n := 0
	for n < len(s) && !s[n].fold && s[n].unit < 0x80 {
		n++
	}
	if n == 0 {
		return ""
	}
	b := make([]byte, n)
	for i := range n {
		b[i] = byte(s[i].unit)
	}
	return string(b)
}

func longestExactASCII(s []litChar) string {
	bestStart, bestLen := 0, 0
	curStart := 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && !s[i].fold && s[i].unit < 0x80 {
			continue
		}
		if i-curStart > bestLen {
			bestStart, bestLen = curStart, i-curStart
		}
		curStart = i + 1
	}
	if bestLen == 0 {
		return ""
	}
	b := make([]byte, bestLen)
	for i := range bestLen {
		b[i] = byte(s[bestStart+i].unit)
	}
	return string(b)
}

func leadingFoldASCII(s []litChar) (lit, mask string) {
	n := 0
	for n < len(s) && s[n].unit < 0x80 {
		n++
	}
	if n == 0 {
		return "", ""
	}
	b := make([]byte, n)
	m := make([]byte, n)
	for i := range n {
		b[i] = byte(s[i].unit)
		if s[i].fold {
			m[i] = 0x20
		}
	}
	return string(b), string(m)
}

func longestFoldASCII(s []litChar) (lit, mask string) {
	bestStart, bestLen := 0, 0
	curStart := 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i].unit < 0x80 {
			continue
		}
		if i-curStart > bestLen {
			bestStart, bestLen = curStart, i-curStart
		}
		curStart = i + 1
	}
	if bestLen == 0 {
		return "", ""
	}
	b := make([]byte, bestLen)
	m := make([]byte, bestLen)
	for i := range bestLen {
		b[i] = byte(s[bestStart+i].unit)
		if s[bestStart+i].fold {
			m[i] = 0x20
		}
	}
	return string(b), string(m)
}

func leadingExactUTF16(s []litChar) ([]uint16, bool) {
	n := 0
	hasHigh := false
	for n < len(s) && !s[n].fold {
		if s[n].unit >= 0x80 {
			hasHigh = true
		}
		n++
	}
	if n == 0 || !hasHigh {
		return nil, false
	}
	out := make([]uint16, n)
	for i := range n {
		out[i] = s[i].unit
	}
	return out, true
}

func longestExactUTF16(s []litChar) []uint16 {
	bestStart, bestLen := 0, 0
	curStart := 0
	hasHigh := false
	for i := 0; i <= len(s); i++ {
		if i < len(s) && !s[i].fold {
			if s[i].unit >= 0x80 {
				hasHigh = true
			}
			continue
		}
		if hasHigh && i-curStart > bestLen {
			bestStart, bestLen = curStart, i-curStart
		}
		curStart = i + 1
		hasHigh = false
	}
	if bestLen == 0 {
		return nil
	}
	out := make([]uint16, bestLen)
	for i := range bestLen {
		out[i] = s[bestStart+i].unit
	}
	return out
}

func (w *litWalker) walk(n *reNode) litInfo {
	switch n.Op {
	case reOpEmpty, reOpBegin, reOpEnd, reOpWordB, reOpNotWordB, reOpLook:
		// Zero-width constructs consume no characters, so concatenating around
		// them preserves adjacent literals. Lookarounds are not descended into
		// (lookbehind can inspect before match start, negative must not match).
		return litInfo{exact: true}
	case reOpBackref:
		return litInfo{}
	case reOpChar:
		c1, c2, cnt := w.charSetLit(n.Set)
		if cnt == 0 {
			return litInfo{}
		}
		cs := w.alloc(cnt)
		cs = append(cs, c1)
		if cnt == 2 {
			cs = append(cs, c2)
		}
		return litInfo{exact: true, prefix: cs, suffix: cs, best: cs}
	case reOpCapture:
		return w.walk(n.Subs[0])
	case reOpSeq:
		res := litInfo{exact: true}
		for i := 0; i < len(n.Subs); i++ {
			child := n.Subs[i]
			// Fast-path consecutive exact OpChar children without per-char
			// intermediate slice allocations.
			if child.Op == reOpChar {
				c1, c2, cnt := w.charSetLit(child.Set)
				if cnt == 0 {
					res.exact = false
					res.suffix = nil
					continue
				}
				// Collect a contiguous run of literal OpChar nodes.
				run := w.alloc(min(len(n.Subs)-i+1, maxReqLitLen))
				run = append(run, c1)
				if cnt == 2 {
					run = append(run, c2)
				}
				runExact := true
				var tailBuf [maxReqLitLen]litChar
				tailPos := 0
				for i+1 < len(n.Subs) && n.Subs[i+1].Op == reOpChar {
					nc1, nc2, ncnt := w.charSetLit(n.Subs[i+1].Set)
					if ncnt == 0 {
						break
					}
					i++
					if runExact {
						if len(run)+ncnt <= maxReqLitLen {
							run = append(run, nc1)
							if ncnt == 2 {
								run = append(run, nc2)
							}
							continue
						}
						// Run exceeded maxReqLitLen: freeze run as prefix
						// (without splitting a 2-unit astral surrogate pair)
						// and track the true trailing maxReqLitLen units in
						// tailBuf for suffix.
						runExact = false
						copy(tailBuf[:], run)
						tailPos = len(run) % maxReqLitLen
					}
					tailBuf[tailPos] = nc1
					tailPos = (tailPos + 1) % maxReqLitLen
					if ncnt == 2 {
						tailBuf[tailPos] = nc2
						tailPos = (tailPos + 1) % maxReqLitLen
					}
				}
				var sub litInfo
				if runExact {
					sub = litInfo{exact: true, prefix: run, suffix: run, best: run}
				} else {
					suffix := w.alloc(maxReqLitLen)
					suffix = append(suffix, tailBuf[tailPos:]...)
					suffix = append(suffix, tailBuf[:tailPos]...)
					if w.unicode && len(suffix) > 0 && isLowSurrogate(rune(suffix[0].unit)) {
						suffix = suffix[1:]
					}
					sub = litInfo{exact: false, prefix: run, suffix: suffix, best: pickBestLit(run, suffix)}
				}
				res = w.combineSeq(res, sub)
				continue
			}
			sub := w.walk(child)
			res = w.combineSeq(res, sub)
		}
		return res
	case reOpRepeat:
		if n.Max == 0 {
			return litInfo{exact: true}
		}
		if n.Min == 0 {
			return litInfo{}
		}
		sub := w.walk(n.Subs[0])
		if sub.exact {
			if len(sub.prefix) == 0 {
				return litInfo{exact: true}
			}
			k := min(n.Min, maxReqLitLen/len(sub.prefix))
			if k == 0 {
				rep := sub.prefix[:maxReqLitLen]
				return litInfo{prefix: rep, suffix: sub.suffix, best: rep}
			}
			rep := w.alloc(k * len(sub.prefix))
			for range k {
				rep = append(rep, sub.prefix...)
			}
			exact := n.Min == n.Max && k == n.Min
			return litInfo{exact: exact, prefix: rep, suffix: rep, best: rep}
		}
		best := sub.best
		if n.Min >= 2 && len(sub.suffix) > 0 && len(sub.prefix) > 0 {
			bridge := w.concatHead(sub.suffix, sub.prefix)
			best = pickBestLit(best, bridge)
		}
		return litInfo{prefix: sub.prefix, suffix: sub.suffix, best: best}
	case reOpAlt:
		if len(n.Subs) == 0 {
			return litInfo{exact: true}
		}
		first := w.walk(n.Subs[0])
		pref := w.alloc(len(first.prefix))
		pref = append(pref, first.prefix...)
		suff := w.alloc(len(first.suffix))
		suff = append(suff, first.suffix...)
		allExact := first.exact
		exactLen := len(first.prefix)
		for _, child := range n.Subs[1:] {
			sub := w.walk(child)
			allExact = allExact && sub.exact && len(sub.prefix) == exactLen
			pref = commonLitPrefix(pref, sub.prefix)
			suff = w.commonSuffix(suff, sub.suffix)
			if len(pref) == 0 && len(suff) == 0 {
				return litInfo{}
			}
		}
		exact := allExact && len(pref) == exactLen
		return litInfo{
			exact:  exact,
			prefix: pref,
			suffix: suff,
			best:   pickBestLit(pref, suff),
		}
	}
	return litInfo{}
}

func (w *litWalker) combineSeq(res, sub litInfo) litInfo {
	var bridge []litChar
	if !res.exact && !sub.exact && len(res.suffix) > 0 && len(sub.prefix) > 0 {
		bridge = w.concatHead(res.suffix, sub.prefix)
	}
	if res.exact {
		if len(res.prefix)+len(sub.prefix) <= maxReqLitLen {
			res.prefix = w.concatHead(res.prefix, sub.prefix)
		} else {
			res.prefix = w.concatHead(res.prefix, sub.prefix)
			res.exact = false
		}
	}
	if sub.exact {
		if res.exact && len(res.suffix)+len(sub.suffix) <= maxReqLitLen {
			res.suffix = res.prefix
		} else {
			res.suffix = w.concatTail(res.suffix, sub.suffix)
		}
	} else {
		res.suffix = sub.suffix
	}
	res.exact = res.exact && sub.exact
	res.best = pickBestLit(res.best, sub.best, bridge, res.prefix, res.suffix)
	return res
}

func (w *litWalker) charSetLit(set runeSet) (c1, c2 litChar, cnt int) {
	if len(set) == 0 {
		return litChar{}, litChar{}, 0
	}
	if r, ok := set.Single(); ok {
		if r < 0x80 {
			return litChar{unit: uint16(r)}, litChar{}, 1
		}
		if r <= 0xFFFF {
			if w.unicode && isSurrogateUnit(r) {
				return litChar{}, litChar{}, 0
			}
			return litChar{unit: uint16(r)}, litChar{}, 1
		}
		if w.unicode {
			r1, r2 := utf16.EncodeRune(r)
			return litChar{unit: uint16(r1)}, litChar{unit: uint16(r2)}, 2
		}
		return litChar{}, litChar{}, 0
	}
	// Check ASCII subset: either 1 ASCII char (only when allowASCIIOnly) or
	// an ASCII case-folded letter pair {C, c}.
	var ascii [3]rune
	n := 0
	for i := 0; i < len(set) && set[i] < 0x80; i += 2 {
		hi := min(set[i+1], 0x7F)
		for c := set[i]; c <= hi; c++ {
			if n < len(ascii) {
				ascii[n] = c
			}
			n++
			if n > 2 {
				return litChar{}, litChar{}, 0
			}
		}
	}
	hasHigh := set[len(set)-1] >= 0x80
	if hasHigh && !w.allowASCIIOnly {
		if n == 1 || (n == 2 && ascii[0] >= 'A' && ascii[0] <= 'Z' && ascii[1] == ascii[0]+32) {
			w.sawASCIIOnly = true
		}
		return litChar{}, litChar{}, 0
	}
	if n == 1 && w.allowASCIIOnly {
		return litChar{unit: uint16(ascii[0]), asciiOnly: hasHigh}, litChar{}, 1
	}
	if n == 2 && ascii[0] >= 'A' && ascii[0] <= 'Z' && ascii[1] == ascii[0]+32 {
		return litChar{unit: uint16(ascii[1]), fold: true, asciiOnly: hasHigh}, litChar{}, 1
	}
	return litChar{}, litChar{}, 0
}

func mergeLitChar(a, b litChar) (litChar, bool) {
	if a == b {
		return a, true
	}
	// Allow merging 'A'/'a' into folded 'a'.
	if a.unit < 0x80 && b.unit < 0x80 {
		al := a.unit | 0x20
		bl := b.unit | 0x20
		if al == bl && al >= 'a' && al <= 'z' {
			return litChar{unit: al, fold: true, asciiOnly: a.asciiOnly || b.asciiOnly}, true
		}
	}
	return litChar{}, false
}

func commonLitPrefix(a, b []litChar) []litChar {
	n := min(len(a), len(b))
	out := a[:0]
	for i := range n {
		m, ok := mergeLitChar(a[i], b[i])
		if !ok {
			break
		}
		out = append(out, m)
	}
	return out
}

func (w *litWalker) commonSuffix(a, b []litChar) []litChar {
	n := min(len(a), len(b))
	k := 0
	for k < n {
		if _, ok := mergeLitChar(a[len(a)-1-k], b[len(b)-1-k]); !ok {
			break
		}
		k++
	}
	if k == 0 {
		return nil
	}
	out := w.alloc(k)
	for i := range k {
		m, _ := mergeLitChar(a[len(a)-k+i], b[len(b)-k+i])
		out = append(out, m)
	}
	return out
}

func (w *litWalker) concatHead(a, b []litChar) []litChar {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 || len(a) >= maxReqLitLen {
		return a[:min(len(a), maxReqLitLen)]
	}
	truncated := len(a)+len(b) > maxReqLitLen
	n := min(len(a)+len(b), maxReqLitLen)
	out := w.alloc(n)
	out = append(out, a...)
	out = append(out, b[:n-len(a)]...)
	if truncated && w.unicode && len(out) > 0 && isHighSurrogate(rune(out[len(out)-1].unit)) {
		out = out[:len(out)-1]
	}
	return out
}

func (w *litWalker) concatTail(a, b []litChar) []litChar {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	if len(b) >= maxReqLitLen {
		return b[len(b)-maxReqLitLen:]
	}
	truncated := len(a)+len(b) > maxReqLitLen
	needA := min(len(a), maxReqLitLen-len(b))
	out := w.alloc(needA + len(b))
	out = append(out, a[len(a)-needA:]...)
	out = append(out, b...)
	if truncated && w.unicode && len(out) > 0 && isLowSurrogate(rune(out[0].unit)) {
		out = out[1:]
	}
	return out
}

// litScore ranks literal quality: longer exact literals beat shorter ones, and
// exact chars beat folded chars of equal length.
func litScore(s []litChar) int {
	if len(s) == 0 {
		return 0
	}
	score := len(s) * 2
	for _, c := range s {
		if !c.fold {
			score++
		}
	}
	return score
}

func pickBestLit(candidates ...[]litChar) []litChar {
	var best []litChar
	bestScore := 0
	for _, c := range candidates {
		if sc := litScore(c); sc > bestScore {
			best, bestScore = c, sc
		}
	}
	return best
}

// scan checks whether s[from:] can contain a match of the pattern (from is a
// code-unit index). It returns (nextPos, ok): if ok is false, no match exists
// starting at or after from (or at from when sticky). If ok is true, no match
// can start before nextPos (>= from).
func (l *reqLiteral) scan(s *String, from int, sticky bool) (nextPos int, ok bool) {
	nextPos = from
	if hay, isASCII := s.ASCII(); isASCII {
		if len(l.utf16) > 0 {
			return 0, false
		}
		if sticky {
			// Check O(1) anchored prefixes before any O(n) interior scan.
			if l.ascii != "" && l.asciiPref && !strings.HasPrefix(hay[nextPos:], l.ascii) {
				return 0, false
			}
			if l.fold != "" && l.foldPref && !hasFoldPrefixASCII(hay[nextPos:], l.fold, l.foldMask) {
				return 0, false
			}
			if l.ascii != "" && !l.asciiPref && strings.Index(hay[nextPos:], l.ascii) < 0 {
				return 0, false
			}
			if l.fold != "" && !l.foldPref && indexFoldASCII(hay[nextPos:], l.fold, l.foldMask, l.foldAnchor) < 0 {
				return 0, false
			}
			return nextPos, true
		}
		if l.ascii != "" {
			idx := strings.Index(hay[nextPos:], l.ascii)
			if idx < 0 {
				return 0, false
			}
			if l.asciiPref {
				nextPos += idx
			}
		}
		if l.fold != "" {
			idx := indexFoldASCII(hay[nextPos:], l.fold, l.foldMask, l.foldAnchor)
			if idx < 0 {
				return 0, false
			}
			if l.foldPref {
				nextPos += idx
			}
		}
		return nextPos, true
	}

	u := s.UTF16()
	if sticky {
		// Check O(1) anchored prefixes before any O(n) interior scan.
		if len(l.utf16) > 0 && l.utf16Pref && !hasPrefixUTF16(u[nextPos:], l.utf16) {
			return 0, false
		}
		if l.ascii != "" && l.asciiPref && !hasASCIIPrefixUTF16(u[nextPos:], l.ascii) {
			return 0, false
		}
		if l.fold != "" && !l.foldASCIIOnly && l.foldPref && !hasFoldPrefixUTF16(u[nextPos:], l.fold, l.foldMask) {
			return 0, false
		}
		if len(l.utf16) > 0 && !l.utf16Pref && indexUTF16(u[nextPos:], l.utf16) < 0 {
			return 0, false
		}
		if l.ascii != "" && !l.asciiPref && indexASCIIInUTF16(u[nextPos:], l.ascii) < 0 {
			return 0, false
		}
		if l.fold != "" && !l.foldASCIIOnly && !l.foldPref && indexFoldInUTF16(u[nextPos:], l.fold, l.foldMask) < 0 {
			return 0, false
		}
		return nextPos, true
	}
	if len(l.utf16) > 0 {
		idx := indexUTF16(u[nextPos:], l.utf16)
		if idx < 0 {
			return 0, false
		}
		if l.utf16Pref {
			nextPos += idx
		}
	}
	if l.ascii != "" {
		idx := indexASCIIInUTF16(u[nextPos:], l.ascii)
		if idx < 0 {
			return 0, false
		}
		if l.asciiPref {
			nextPos += idx
		}
	}
	if l.fold != "" && !l.foldASCIIOnly {
		idx := indexFoldInUTF16(u[nextPos:], l.fold, l.foldMask)
		if idx < 0 {
			return 0, false
		}
		if l.foldPref {
			nextPos += idx
		}
	}
	return nextPos, true
}

func hasFoldPrefixASCII(hay, needle, mask string) bool {
	if len(hay) < len(needle) {
		return false
	}
	for i := range len(needle) {
		if hay[i]|mask[i] != needle[i] {
			return false
		}
	}
	return true
}

func indexFoldASCII(hay, needle, mask string, anchor int) int {
	n := len(needle)
	if n == 0 {
		return 0
	}
	if len(hay) < n {
		return -1
	}
	limit := len(hay) - n
	if anchor >= 0 {
		ch := needle[anchor]
		for i := 0; i <= limit; {
			k := strings.IndexByte(hay[i+anchor:limit+anchor+1], ch)
			if k < 0 {
				return -1
			}
			i += k
			if hasFoldPrefixASCII(hay[i:], needle, mask) {
				return i
			}
			i++
		}
		return -1
	}
	c0, m0 := needle[0], mask[0]
	cLast, mLast := needle[n-1], mask[n-1]
	for i := 0; i <= limit; i++ {
		if hay[i]|m0 != c0 || hay[i+n-1]|mLast != cLast {
			continue
		}
		match := true
		for j := 1; j < n-1; j++ {
			if hay[i+j]|mask[j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func hasPrefixUTF16(u, needle []uint16) bool {
	if len(u) < len(needle) {
		return false
	}
	for i, c := range needle {
		if u[i] != c {
			return false
		}
	}
	return true
}

func indexUTF16(u, needle []uint16) int {
	if len(needle) == 0 {
		return 0
	}
	if len(u) < len(needle) {
		return -1
	}
	return indexUnits(u, needle)
}

func hasASCIIPrefixUTF16(u []uint16, needle string) bool {
	if len(u) < len(needle) {
		return false
	}
	for i := range len(needle) {
		if u[i] != uint16(needle[i]) {
			return false
		}
	}
	return true
}

func indexASCIIInUTF16(u []uint16, needle string) int {
	if len(needle) == 0 {
		return 0
	}
	if len(u) < len(needle) {
		return -1
	}
	return indexUnitsASCII(u, needle)
}

func hasFoldPrefixUTF16(u []uint16, needle, mask string) bool {
	if len(u) < len(needle) {
		return false
	}
	for i := range len(needle) {
		if u[i]|uint16(mask[i]) != uint16(needle[i]) {
			return false
		}
	}
	return true
}

func indexFoldInUTF16(u []uint16, needle, mask string) int {
	n := len(needle)
	if n == 0 {
		return 0
	}
	if len(u) < n {
		return -1
	}
	c0, m0 := uint16(needle[0]), uint16(mask[0])
	if n == 1 {
		for i, c := range u {
			if c|m0 == c0 {
				return i
			}
		}
		return -1
	}
	cLast, mLast := uint16(needle[n-1]), uint16(mask[n-1])
	limit := len(u) - n
	for i := 0; i <= limit; i++ {
		if u[i]|m0 != c0 || u[i+n-1]|mLast != cLast {
			continue
		}
		match := true
		for j := 1; j < n-1; j++ {
			if u[i+j]|uint16(mask[j]) != uint16(needle[j]) {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
