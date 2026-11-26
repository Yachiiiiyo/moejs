package engine

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func refIndexUnits(hay, ndl []uint16) int {
	if len(ndl) == 0 {
		return 0
	}
	if len(ndl) > len(hay) {
		return -1
	}
	for i := 0; i <= len(hay)-len(ndl); i++ {
		if slices.Equal(hay[i:i+len(ndl)], ndl) {
			return i
		}
	}
	return -1
}

func refLastIndexUnits(hay, ndl []uint16) int {
	if len(ndl) == 0 {
		return len(hay)
	}
	if len(ndl) > len(hay) {
		return -1
	}
	for i := len(hay) - len(ndl); i >= 0; i-- {
		if slices.Equal(hay[i:i+len(ndl)], ndl) {
			return i
		}
	}
	return -1
}

// TestStringSearchTwoWayExhaustive checks indexUnits, twoWayIndex,
// lastIndexUnits, twoWayLastIndex and their ASCII-needle counterparts against
// the naive reference over every binary pattern of lengths 1..7 and haystacks
// of lengths 0..10 (covering both periodic and non-periodic critical
// factorizations).
func TestStringSearchTwoWayExhaustive(t *testing.T) {
	const a, b uint16 = 0x4E00, 0x4E8C // '一', '二'
	bitsToUnits := func(mask, length int) []uint16 {
		u := make([]uint16, length)
		for i := range length {
			if mask&(1<<i) != 0 {
				u[i] = b
			} else {
				u[i] = a
			}
		}
		return u
	}
	for m := 1; m <= 7; m++ {
		for nMask := range 1 << m {
			ndl := bitsToUnits(nMask, m)
			for n := m; n <= 10; n++ {
				// Sample all haystacks up to n=8, and a broad stride for n=9,10.
				step := 1
				if n == 9 {
					step = 3
				} else if n == 10 {
					step = 7
				}
				for hMask := 0; hMask < 1<<n; hMask += step {
					hay := bitsToUnits(hMask, n)
					wantFwd := refIndexUnits(hay, ndl)
					if got := indexUnits(hay, ndl); got != wantFwd {
						t.Fatalf("indexUnits(%x, %x) = %d, want %d", hay, ndl, got, wantFwd)
					}
					if m >= 2 {
						if got := twoWayIndex(hay, ndl); got != wantFwd {
							t.Fatalf("twoWayIndex(%x, %x) = %d, want %d", hay, ndl, got, wantFwd)
						}
					}
					wantBwd := refLastIndexUnits(hay, ndl)
					if got := lastIndexUnits(hay, ndl); got != wantBwd {
						t.Fatalf("lastIndexUnits(%x, %x) = %d, want %d", hay, ndl, got, wantBwd)
					}
					if m >= 2 {
						if got := twoWayLastIndex(hay, ndl); got != wantBwd {
							t.Fatalf("twoWayLastIndex(%x, %x) = %d, want %d", hay, ndl, got, wantBwd)
						}
					}
				}
			}
		}
	}
}

// TestStringSearchASCIIInUTF16Exhaustive checks ASCII needles inside UTF-16
// haystacks across all binary ASCII patterns and random ternary patterns.
func TestStringSearchASCIIInUTF16Exhaustive(t *testing.T) {
	bitsToASCII := func(mask, length int) string {
		b := make([]byte, length)
		for i := range length {
			if mask&(1<<i) != 0 {
				b[i] = 'b'
			} else {
				b[i] = 'a'
			}
		}
		return string(b)
	}
	bitsToUTF16 := func(mask, length int) []uint16 {
		u := make([]uint16, length+1)
		u[0] = 0x4E2D // force non-ASCII haystack
		for i := range length {
			if mask&(1<<i) != 0 {
				u[i+1] = 'b'
			} else {
				u[i+1] = 'a'
			}
		}
		return u
	}
	for m := 1; m <= 6; m++ {
		for nMask := range 1 << m {
			ndl := bitsToASCII(nMask, m)
			ndlU := make([]uint16, m)
			for i := range m {
				ndlU[i] = uint16(ndl[i])
			}
			for n := m; n <= 9; n++ {
				step := 1
				if n == 9 {
					step = 3
				}
				for hMask := 0; hMask < 1<<n; hMask += step {
					hay := bitsToUTF16(hMask, n)
					wantFwd := refIndexUnits(hay, ndlU)
					if got := indexUnitsASCII(hay, ndl); got != wantFwd {
						t.Fatalf("indexUnitsASCII(%x, %q) = %d, want %d", hay, ndl, got, wantFwd)
					}
					if m >= 2 {
						if got := twoWayIndexASCII(hay, ndl); got != wantFwd {
							t.Fatalf("twoWayIndexASCII(%x, %q) = %d, want %d", hay, ndl, got, wantFwd)
						}
					}
					wantBwd := refLastIndexUnits(hay, ndlU)
					if got := lastIndexUnitsASCII(hay, ndl); got != wantBwd {
						t.Fatalf("lastIndexUnitsASCII(%x, %q) = %d, want %d", hay, ndl, got, wantBwd)
					}
					if m >= 2 {
						if got := twoWayLastIndexASCII(hay, ndl); got != wantBwd {
							t.Fatalf("twoWayLastIndexASCII(%x, %q) = %d, want %d", hay, ndl, got, wantBwd)
						}
					}
				}
			}
		}
	}
}

// TestStringSearchRandomTernary exercises Two-Way directly and through
// handover on longer periodic/quasi-periodic ternary strings.
func TestStringSearchRandomTernary(t *testing.T) {
	rng := rand.New(rand.NewPCG(42, 99))
	alpha := []uint16{0x4E00, 0x4E8C, 0x4E09}
	for range 500 {
		n := 20 + rng.IntN(200)
		m := 2 + rng.IntN(min(40, n-1))
		hay := make([]uint16, n)
		for i := range hay {
			hay[i] = alpha[rng.IntN(len(alpha))]
		}
		var ndl []uint16
		if rng.IntN(2) == 0 {
			pos := rng.IntN(n - m + 1)
			ndl = slices.Clone(hay[pos : pos+m])
			if rng.IntN(3) == 0 {
				ndl[rng.IntN(m)] = 0x56DB // force near-miss
			}
		} else {
			ndl = make([]uint16, m)
			for i := range ndl {
				ndl[i] = alpha[rng.IntN(len(alpha))]
			}
		}
		wantFwd := refIndexUnits(hay, ndl)
		require.Equal(t, wantFwd, indexUnits(hay, ndl))
		require.Equal(t, wantFwd, twoWayIndex(hay, ndl))
		wantBwd := refLastIndexUnits(hay, ndl)
		require.Equal(t, wantBwd, lastIndexUnits(hay, ndl))
		require.Equal(t, wantBwd, twoWayLastIndex(hay, ndl))
	}
}

// TestStringSearchSurrogatesAndEdges verifies surrogate pairs, lone
// surrogates, edge start indices, empty needles, ropes, and lazy strings
// across indexOf, lastIndexOf, and includes.
func TestStringSearchSurrogatesAndEdges(t *testing.T) {
	// Surrogate pair '😀' = [0xD83D, 0xDE00]
	s := FromHostString("a😀b😀c")
	assert.Equal(t, 7, s.Len())
	assert.Equal(t, 1, s.IndexOf(FromHostString("😀"), 0))
	assert.Equal(t, 4, s.IndexOf(FromHostString("😀"), 2))
	assert.Equal(t, -1, s.IndexOf(FromHostString("😀"), 5))
	assert.Equal(t, 4, lastIndexOfString(s, FromHostString("😀"), 7))
	assert.Equal(t, 1, lastIndexOfString(s, FromHostString("😀"), 3))
	assert.Equal(t, 1, lastIndexOfString(s, FromHostString("😀"), 1))
	assert.Equal(t, -1, lastIndexOfString(s, FromHostString("😀"), 0))

	// Lone surrogates match individual halves of surrogate pairs by UTF-16 code unit.
	hi := FromUTF16([]uint16{0xD83D})
	lo := FromUTF16([]uint16{0xDE00})
	assert.Equal(t, 1, s.IndexOf(hi, 0))
	assert.Equal(t, 2, s.IndexOf(lo, 0))
	assert.Equal(t, 4, lastIndexOfString(s, hi, 7))
	assert.Equal(t, 5, lastIndexOfString(s, lo, 7))

	// Empty needle and edge indices.
	assert.Equal(t, 0, s.IndexOf(emptyString, -5))
	assert.Equal(t, 3, s.IndexOf(emptyString, 3))
	assert.Equal(t, 7, s.IndexOf(emptyString, 99))
	assert.Equal(t, 7, lastIndexOfString(s, emptyString, 99))
	assert.Equal(t, 3, lastIndexOfString(s, emptyString, 3))
	assert.Equal(t, 0, lastIndexOfString(s, emptyString, 0))
	assert.Equal(t, -1, lastIndexOfString(s, emptyString, -1))
	assert.Equal(t, 0, emptyString.IndexOf(emptyString, 0))
	assert.Equal(t, 0, lastIndexOfString(emptyString, emptyString, 0))
	assert.Equal(t, -1, emptyString.IndexOf(FromHostString("中"), 0))
	assert.Equal(t, -1, lastIndexOfString(emptyString, FromHostString("中"), 0))

	// UTF-16 needle in ASCII haystack is always -1.
	asc := FromGoString("hello world")
	assert.Equal(t, -1, asc.IndexOf(FromHostString("中"), 0))
	assert.Equal(t, -1, lastIndexOfString(asc, FromHostString("中"), 11))

	// ASCII needle in UTF-16 haystack.
	mixed := FromHostString("中文abc中文abc")
	assert.Equal(t, 2, mixed.IndexOf(FromGoString("abc"), 0))
	assert.Equal(t, 7, mixed.IndexOf(FromGoString("abc"), 3))
	assert.Equal(t, 7, lastIndexOfString(mixed, FromGoString("abc"), 10))
	assert.Equal(t, 2, lastIndexOfString(mixed, FromGoString("abc"), 6))

	// Via JavaScript String.prototype.{indexOf, lastIndexOf, includes}.
	f := evalModule(t, `
export function check() {
	const s = "a😀b😀c";
	return [
		s.indexOf("😀"),
		s.indexOf("😀", 2),
		s.indexOf("\uD83D"),
		s.indexOf("\uDE00", 3),
		s.lastIndexOf("😀"),
		s.lastIndexOf("😀", 3),
		s.lastIndexOf("\uDE00"),
		s.includes("😀b"),
		s.includes("😀c", 5),
		s.indexOf("", 100),
		s.lastIndexOf("", 100),
		s.lastIndexOf("", -5),
		"abc".lastIndexOf("中"),
	];
}
`)
	assert.Equal(t, []any{
		int64(1), int64(4), int64(1), int64(5),
		int64(4), int64(1), int64(5),
		true, false,
		int64(7), int64(7), int64(0),
		int64(-1),
	}, f.call("check"))
}

// TestStringSearchPathologicalLinear verifies that worst-case O(n*m) inputs
// complete in linear time (milliseconds) for indexOf, lastIndexOf, and
// includes on both UTF-16 and ASCII-in-UTF-16 needles.
func TestStringSearchPathologicalLinear(t *testing.T) {
	f := evalModule(t, `
export function run() {
	const h = "一".repeat(50000);
	const n1 = "一".repeat(25000) + "二";
	const n2 = "二" + "一".repeat(25000);
	const n3 = "一".repeat(12500) + "二" + "一".repeat(12500);
	const p = "一二".repeat(25000);
	const np = "一二".repeat(12500) + "三";
	const ha = "中" + "a".repeat(50000);
	const na = "a".repeat(12500) + "b" + "a".repeat(12500);
	return [
		h.indexOf(n1),
		h.includes(n1),
		h.lastIndexOf(n2),
		h.indexOf(n3),
		h.lastIndexOf(n3),
		(h + "二").indexOf(n1),
		("二" + h).lastIndexOf(n2),
		p.indexOf(np),
		p.lastIndexOf("三" + "一二".repeat(12500)),
		ha.indexOf(na),
		ha.lastIndexOf(na),
	];
}
`)
	start := time.Now()
	got := f.call("run")
	elapsed := time.Since(start)
	t.Logf("pathological UTF-16 search suite completed in %v", elapsed)
	require.Equal(t, []any{
		int64(-1), false, int64(-1), int64(-1), int64(-1),
		int64(25000), int64(0),
		int64(-1), int64(-1),
		int64(-1), int64(-1),
	}, got)
	// Quadratic O(n*m) takes seconds for just one of these; linear takes ~ms.
	assert.Less(t, elapsed, 2*time.Second)

	// Direct Go-level sanity check with tighter bound on a single worst case.
	h := FromGoString(strings.Repeat("一", 50000))
	ndl := FromGoString(strings.Repeat("一", 12500) + "二" + strings.Repeat("一", 12500))
	t0 := time.Now()
	assert.Equal(t, -1, h.IndexOf(ndl, 0))
	assert.Equal(t, -1, lastIndexOfString(h, ndl, h.Len()))
	assert.Less(t, time.Since(t0), 500*time.Millisecond)
}
