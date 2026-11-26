package engine

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRegExpAuditP0LongLiteralRuns verifies that literal runs exceeding
// maxReqLitLen (64 code units) preserve distinct prefix and suffix slices
// without dropping middle characters or splitting 2-unit astral surrogate pairs.
func TestRegExpAuditP0LongLiteralRuns(t *testing.T) {
	t.Run("all four audit false-negative repros", func(t *testing.T) {
		a64 := strings.Repeat("a", 64)
		a63 := strings.Repeat("a", 63)

		cases := []struct {
			name     string
			pat      string
			flags    string
			match    string
			noMatch  string
			wantText string
		}{
			{
				name:     "case-insensitive 64a+X+(1)",
				pat:      `\d` + a64 + `X(1)`,
				flags:    "i",
				match:    "0" + a64 + "X1",
				noMatch:  "0" + a64 + "X2",
				wantText: "0" + a64 + "X1",
			},
			{
				name:     "alternation without i flag",
				pat:      `(?:\d` + a64 + `X(Y)|` + a63 + `Y)`,
				flags:    "",
				match:    "0" + a64 + "XY",
				noMatch:  "0" + a64 + "XZ",
				wantText: "0" + a64 + "XY",
			},
			{
				name:     "inline modifier (?i:a) prefix",
				pat:      `\d(?i:a)` + a63 + `X(Y)`,
				flags:    "",
				match:    "0" + a64 + "XY",
				noMatch:  "0" + a64 + "XZ",
				wantText: "0" + a64 + "XY",
			},
			{
				name:     "astral surrogate boundary at index 63",
				pat:      `\d` + a63 + `😀(1)`,
				flags:    "iu",
				match:    "0" + a63 + "😀1",
				noMatch:  "0" + a63 + "😀2",
				wantText: "0" + a63 + "😀1",
			},
			{
				name:     "astral surrogate at leading edge of suffix",
				pat:      `\d😀` + a63 + `(1)`,
				flags:    "iu",
				match:    "0😀" + a63 + "1",
				noMatch:  "0😀" + a63 + "2",
				wantText: "0😀" + a63 + "1",
			},
			{
				name:     "cross-group concatHead/concatTail astral boundary",
				pat:      `\d(?:` + a63 + `)😀(1)`,
				flags:    "iu",
				match:    "0" + a63 + "😀1",
				noMatch:  "0" + a63 + "😀2",
				wantText: "0" + a63 + "😀1",
			},
			{
				name:     "cross-group concatTail leading astral",
				pat:      `\d(?:😀)(?:` + a63 + `)(1)`,
				flags:    "iu",
				match:    "0😀" + a63 + "1",
				noMatch:  "0😀" + a63 + "2",
				wantText: "0😀" + a63 + "1",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := NewRealm()
				rx, err := r.NewRegExp(FromGoString(tc.pat), FromGoString(tc.flags))
				require.NoError(t, err)
				d := rx.RegExpData()
				require.NotNil(t, d.c.lit, "expected required literal to be extracted")

				// In /u mode, no extracted UTF-16 literal should contain an unpaired surrogate.
				if d.c.flags.unicode && len(d.c.lit.utf16) > 0 {
					u := d.c.lit.utf16
					for i := 0; i < len(u); i++ {
						if isHighSurrogate(rune(u[i])) {
							require.Less(t, i+1, len(u), "unpaired trailing high surrogate in lit.utf16")
							require.True(t, isLowSurrogate(rune(u[i+1])), "high surrogate not followed by low surrogate")
							i++
						} else {
							require.False(t, isLowSurrogate(rune(u[i])), "unpaired low surrogate in lit.utf16 at %d", i)
						}
					}
				}

				matchStr := FromGoString(tc.match)
				noMatchStr := FromGoString(tc.noMatch)

				// RegExp.prototype.test
				tv, err := regexpProtoTest(r, ObjectValue(rx), []Value{StringValue(matchStr)})
				require.NoError(t, err)
				assert.True(t, tv.AsBool(), "test() should match")

				tvNo, err := regexpProtoTest(r, ObjectValue(rx), []Value{StringValue(noMatchStr)})
				require.NoError(t, err)
				assert.False(t, tvNo.AsBool(), "test() should not match negative subject")

				// RegExp.prototype.exec
				ev, err := r.RegExpExec(rx, matchStr)
				require.NoError(t, err)
				require.True(t, ev.IsObject(), "exec() should return match array")
				assert.Equal(t, tc.wantText, jsArrayB(r, ev)[0])

				// String.prototype.search / match / replace / split
				sv, err := regexpSymSearch(r, rx, StringValue(matchStr))
				require.NoError(t, err)
				assert.Equal(t, float64(0), sv.AsNumber())

				mv, err := regexpMatch(r, rx, d, matchStr)
				require.NoError(t, err)
				require.True(t, mv.IsObject())
				assert.Equal(t, tc.wantText, jsArrayB(r, mv)[0])

				rv, err := regexpReplace(r, rx, d, matchStr, StringValue(asciiString("REPL")))
				require.NoError(t, err)
				assert.Equal(t, "REPL", rv.AsString().GoString())

				spv, err := regexpSplit(r, d, matchStr, 0xFFFFFFFF)
				require.NoError(t, err)
				assert.GreaterOrEqual(t, len(jsArrayB(r, spv)), 2)
			})
		}
	})

	t.Run("repeat exact check avoids integer overflow", func(t *testing.T) {
		// Synthetic AST node with Min == Max large enough that Min*len(prefix)
		// would overflow int if multiplied directly.
		ch := &reNode{Op: reOpChar, Set: runeSet{'a', 'a'}}
		seq := &reNode{Op: reOpSeq, Subs: []*reNode{ch, ch}}
		rep := &reNode{Op: reOpRepeat, Min: math.MaxInt/2 + 1, Max: math.MaxInt/2 + 1, Subs: []*reNode{seq}}

		w := litWalker{}
		w.arena = w.backing[:0]
		info := w.walk(rep)
		assert.False(t, info.exact, "huge repeat must not wrap to exact=true")
		assert.Len(t, info.prefix, maxReqLitLen)
		assert.Len(t, info.suffix, maxReqLitLen)
	})
}

// TestRegExpAuditP1LongLitTimeoutAndLinearUTF16 verifies that long literals
// inside natLit poll interrupts promptly (respecting RunContext deadlines) and
// that long UTF-16 literals match in O(n+m) linear time via Two-Way skipping.
func TestRegExpAuditP1LongLitTimeoutAndLinearUTF16(t *testing.T) {
	t.Run("ASCII long natLit interrupts promptly", func(t *testing.T) {
		r := NewRealm()
		pat := "[ab]" + strings.Repeat("a", 200_000) + "b"
		rx, err := r.NewRegExp(FromGoString(pat), AtomEmpty)
		require.NoError(t, err)
		require.NotNil(t, rx.RegExpData().c.nat)

		subj := FromGoString(strings.Repeat("a", 400_000))
		timer := time.AfterFunc(20*time.Millisecond, func() {
			r.Interrupt("deadline")
		})
		defer timer.Stop()

		start := time.Now()
		_, err = r.RegExpExec(rx, subj)
		elapsed := time.Since(start)
		r.ClearInterrupt()

		var ie *InterruptedError
		require.ErrorAs(t, err, &ie, "long natLit must stop on interrupt")
		assert.Equal(t, "deadline", ie.Value)
		assert.Less(t, elapsed, 100*time.Millisecond, "interrupt took %v (expected ~20ms)", elapsed)
	})

	t.Run("UTF-16 long natLit interrupts promptly", func(t *testing.T) {
		r := NewRealm()
		pat := "[中字]" + strings.Repeat("中", 80_000) + "文"
		rx, err := r.NewRegExp(FromGoString(pat), AtomEmpty)
		require.NoError(t, err)
		require.NotNil(t, rx.RegExpData().c.nat)

		subj := FromGoString(strings.Repeat("中", 160_000))
		timer := time.AfterFunc(20*time.Millisecond, func() {
			r.Interrupt("deadline-u16")
		})
		defer timer.Stop()

		start := time.Now()
		_, err = r.RegExpExec(rx, subj)
		elapsed := time.Since(start)
		r.ClearInterrupt()

		var ie *InterruptedError
		require.ErrorAs(t, err, &ie, "long UTF-16 natLit must stop on interrupt")
		assert.Equal(t, "deadline-u16", ie.Value)
		assert.Less(t, elapsed, 100*time.Millisecond, "interrupt took %v (expected ~20ms)", elapsed)
	})

	t.Run("linear UTF-16 long literal matching", func(t *testing.T) {
		r := NewRealm()
		pat := strings.Repeat("中", 30_000) + "文"
		rx, err := r.NewRegExp(FromGoString(pat), AtomEmpty)
		require.NoError(t, err)
		c := rx.RegExpData().c
		require.NotNil(t, c.nat)
		require.Equal(t, int32(30_001), c.nat.firstLitLen)

		// Pathological miss: previously 225 ms O(n*m) in nat (and 5.87s in Go RE2).
		miss := FromGoString(strings.Repeat("中", 60_000))
		start := time.Now()
		res, err := r.RegExpExec(rx, miss)
		elapsed := time.Since(start)
		require.NoError(t, err)
		assert.True(t, res.IsNull())
		assert.Less(t, elapsed, 50*time.Millisecond, "UTF-16 miss took %v (must be O(n+m))", elapsed)
		assert.Nil(t, c.re.Load(), "should stay on native matcher without RE2")

		// Positive match near end of subject.
		hit := FromGoString(strings.Repeat("中", 50_000) + "文")
		start = time.Now()
		res, err = r.RegExpExec(rx, hit)
		elapsed = time.Since(start)
		require.NoError(t, err)
		require.True(t, res.IsObject())
		assert.Equal(t, "20000", propString(t, r, res, "index"))
		assert.Less(t, elapsed, 50*time.Millisecond, "UTF-16 hit took %v (must be O(n+m))", elapsed)

		// Pure ASCII subject short-circuits in O(1) for UTF-16 literal.
		asciiMiss := FromGoString(strings.Repeat("a", 1_000_000))
		start = time.Now()
		res, err = r.RegExpExec(rx, asciiMiss)
		elapsed = time.Since(start)
		require.NoError(t, err)
		assert.True(t, res.IsNull())
		assert.Less(t, elapsed, 10*time.Millisecond)
	})

	t.Run("linear ASCII literal on UTF-16 subject and zero-width prefix soundness", func(t *testing.T) {
		r := NewRealm()
		pat := strings.Repeat("a", 30_000) + "b"
		rx, err := r.NewRegExp(FromGoString(pat), AtomEmpty)
		require.NoError(t, err)
		require.NotNil(t, rx.RegExpData().c.nat)

		u16Miss := FromGoString("中" + strings.Repeat("a", 60_000))
		start := time.Now()
		res, err := r.RegExpExec(rx, u16Miss)
		elapsed := time.Since(start)
		require.NoError(t, err)
		assert.True(t, res.IsNull())
		assert.Less(t, elapsed, 50*time.Millisecond)

		// Leading zero-width assertions before natLit still honor boundaries.
		rxM, err := r.NewRegExp(FromGoString(`^中文`), FromGoString("m"))
		require.NoError(t, err)
		res, err = r.RegExpExec(rxM, FromGoString("a中文\n中文"))
		require.NoError(t, err)
		require.True(t, res.IsObject())
		assert.Equal(t, "4", propString(t, r, res, "index"))

		rxWB, err := r.NewRegExp(FromGoString(`\bhello\b`), AtomEmpty)
		require.NoError(t, err)
		res, err = r.RegExpExec(rxWB, FromGoString("中ahello hello!"))
		require.NoError(t, err)
		require.True(t, res.IsObject())
		assert.Equal(t, "8", propString(t, r, res, "index"))
	})

	t.Run("repeat unrolling caps literal amplification", func(t *testing.T) {
		r := NewRealm()
		pat := "(?:" + strings.Repeat("a", 200) + "){1,30}"
		rx, err := r.NewRegExp(FromGoString(pat), AtomEmpty)
		require.NoError(t, err)
		assert.Nil(t, rx.RegExpData().c.nat, "repeat unrolling exceeding natMaxUnrollLits should abort compileNat")
	})
}

// TestRegExpAuditP2AnchoredO1AndMultiline verifies that non-sticky ^-anchored
// patterns reject non-matching multi-MB subjects in O(1) without scanning the
// whole string, while multiline /^/m and inline (?m:^) still match subsequent lines.
func TestRegExpAuditP2AnchoredO1AndMultiline(t *testing.T) {
	t.Run("non-sticky start-anchored O(1) on multi-MB subject", func(t *testing.T) {
		r := NewRealm()
		big := FromGoString(strings.Repeat("x", 5_000_000))

		patterns := []struct {
			pat   string
			flags string
		}{
			{`^[0-9]\b`, ""},
			{`^foo(?:a|b)`, ""},
			{`^foo123(?:a|b)`, "i"},
			{`^foo|^bar`, ""},
			{`(?-m:^foo(?:a|b))`, "m"},
		}
		for _, tc := range patterns {
			rx, err := r.NewRegExp(FromGoString(tc.pat), FromGoString(tc.flags))
			require.NoError(t, err, tc.pat)
			assert.True(t, rx.RegExpData().c.anchoredStart, "/%s/%s should be anchoredStart", tc.pat, tc.flags)

			start := time.Now()
			for range 50 {
				m, err := r.RegExpExec(rx, big)
				require.NoError(t, err)
				assert.True(t, m.IsNull())

				tv, err := regexpProtoTest(r, ObjectValue(rx), []Value{StringValue(big)})
				require.NoError(t, err)
				assert.False(t, tv.AsBool())
			}
			elapsed := time.Since(start)
			assert.Less(t, elapsed, 50*time.Millisecond, "50x /%s/%s on 5MB took %v (must be O(1))", tc.pat, tc.flags, elapsed)
		}

		// Global anchored pattern with lastIndex > 0 short-circuits in O(1) and resets lastIndex.
		rxG, err := r.NewRegExp(FromGoString(`^foo(?:a|b)`), FromGoString("g"))
		require.NoError(t, err)
		bigMatch := FromGoString("fooa" + strings.Repeat("x", 5_000_000))
		start := time.Now()
		for range 50 {
			require.NoError(t, r.setRegExpLastIndex(rxG, 1))
			m, err := r.RegExpExec(rxG, bigMatch)
			require.NoError(t, err)
			assert.True(t, m.IsNull())
		}
		elapsed := time.Since(start)
		li, err := r.regexpLastIndex(rxG)
		require.NoError(t, err)
		assert.Equal(t, int64(0), li)
		assert.Less(t, elapsed, 50*time.Millisecond)

		// match / replace / split on 5MB also short-circuit in O(1).
		d := rxG.RegExpData()
		start = time.Now()
		mv, err := regexpMatch(r, rxG, d, big)
		require.NoError(t, err)
		assert.True(t, mv.IsNull())
		rv, err := regexpReplace(r, rxG, d, big, StringValue(asciiString("Z")))
		require.NoError(t, err)
		assert.Same(t, big, rv.AsString())
		spv, err := regexpSplit(r, d, big, 0xFFFFFFFF)
		require.NoError(t, err)
		assert.Len(t, jsArrayB(r, spv), 1)
		assert.Less(t, time.Since(start), 20*time.Millisecond)
	})

	t.Run("multiline ^ still matches subsequent lines", func(t *testing.T) {
		r := NewRealm()
		cases := []struct {
			pat       string
			flags     string
			subj      string
			wantIndex string
		}{
			{`^foo(?:a|b)`, "m", "xxxx\nfooa", "5"},
			{`^foo(?:a|b)`, "m", "xxxx\rfoob", "5"},
			{`^foo(?:a|b)`, "m", "xxxx\u2028fooa", "5"},
			{`^foo(?:a|b)`, "m", "xxxx\u2029foob", "5"},
			{`^[0-9]\b`, "m", "xxxx\n7!", "5"},
			{`(?m:^foo(?:a|b))`, "", "xxxx\nfooa", "5"},
			{`^foo|bar`, "", "xxxbar", "3"},
		}
		for _, tc := range cases {
			rx, err := r.NewRegExp(FromGoString(tc.pat), FromGoString(tc.flags))
			require.NoError(t, err)
			assert.False(t, rx.RegExpData().c.anchoredStart, "/%s/%s must NOT be anchoredStart", tc.pat, tc.flags)

			s := FromGoString(tc.subj)
			tv, err := regexpProtoTest(r, ObjectValue(rx), []Value{StringValue(s)})
			require.NoError(t, err)
			assert.True(t, tv.AsBool(), "/%s/%s test on %q", tc.pat, tc.flags, tc.subj)

			m, err := r.RegExpExec(rx, s)
			require.NoError(t, err)
			require.True(t, m.IsObject(), "/%s/%s exec on %q", tc.pat, tc.flags, tc.subj)
			assert.Equal(t, tc.wantIndex, propString(t, r, m, "index"))
		}
	})

	t.Run("anchored /u surrogate-pair lastIndex semantics preserved", func(t *testing.T) {
		r := NewRealm()
		rx, err := r.NewRegExp(FromGoString(`^😀`), FromGoString("gu"))
		require.NoError(t, err)
		require.True(t, rx.RegExpData().c.anchoredStart)
		require.NoError(t, r.setRegExpLastIndex(rx, 1))
		m, err := r.RegExpExec(rx, FromGoString("😀"))
		require.NoError(t, err)
		require.True(t, m.IsObject(), "lastIndex=1 inside surrogate pair at 0 must still match ^😀")
		assert.Equal(t, "1", propString(t, r, m, "index"))
	})
}

// TestRegExpAuditP2InitRE2SubjectAllocBudget verifies that initRE2Subject
// enforces MaxAllocBytes before allocating multi-MB UTF-8 working copies and
// index maps (both on nat scratch-cap fallback and direct RE2 paths).
func TestRegExpAuditP2InitRE2SubjectAllocBudget(t *testing.T) {
	t.Run("nat scratch-cap fallback enforces MaxAllocBytes in exec and test", func(t *testing.T) {
		r := NewRealm()
		pat := strings.Repeat("(?:中|文)", 20)
		rx, err := r.NewRegExp(FromGoString(pat), AtomEmpty)
		require.NoError(t, err)
		require.NotNil(t, rx.RegExpData().c.nat)

		subj := FromGoString(strings.Repeat("你", 400_000))

		// exec under tight 64 KiB budget must fail with ErrAllocLimit.
		r.SetAllocBudget(64 << 10)
		_, err = r.RegExpExec(rx, subj)
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrAllocLimit), "expected ErrAllocLimit, got %v", err)
		assert.Greater(t, r.AllocatedBytes(), int64(64<<10))
		r.SetAllocBudget(0)
		r.ClearInterrupt()

		// test fast path under tight 64 KiB budget must also fail with ErrAllocLimit.
		r.SetAllocBudget(64 << 10)
		_, err = regexpProtoTest(r, ObjectValue(rx), []Value{StringValue(subj)})
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrAllocLimit), "expected ErrAllocLimit in test(), got %v", err)
		r.SetAllocBudget(0)
		r.ClearInterrupt()

		// Generous 16 MiB budget succeeds and charges actual working-copy bytes (~7.9 MB).
		r.SetAllocBudget(16 << 20)
		res, err := r.RegExpExec(rx, subj)
		require.NoError(t, err)
		assert.True(t, res.IsNull())
		chargedFirst := r.AllocatedBytes()
		assert.Greater(t, chargedFirst, int64(400_000*10), "should charge text + u2b + b2u bytes")

		// Second call hits the cached reSubject and charges no additional working-copy bytes.
		r.SetAllocBudget(16 << 20)
		res, err = r.RegExpExec(rx, subj)
		require.NoError(t, err)
		assert.True(t, res.IsNull())
		assert.Less(t, r.AllocatedBytes(), int64(1024), "cached working copy should not re-charge")
		r.SetAllocBudget(0)
	})

	t.Run("direct RE2 path enforces MaxAllocBytes across all protocol operations", func(t *testing.T) {
		r := NewRealm()
		// Exceeds natMaxUnroll so c.nat == nil && c.exact == true.
		pat := `(?:中|文){1,70}`
		rx, err := r.NewRegExp(FromGoString(pat), FromGoString("g"))
		require.NoError(t, err)
		require.True(t, rx.RegExpData().c.exact)
		require.Nil(t, rx.RegExpData().c.nat)

		subj := FromGoString(strings.Repeat("你", 200_000))

		checkBudget := func(name string, fn func() error) {
			t.Helper()
			r.ReleaseCallData()
			r.SetAllocBudget(32 << 10)
			err := fn()
			r.SetAllocBudget(0)
			r.ClearInterrupt()
			require.Error(t, err, "%s must fail under tight budget", name)
			assert.True(t, errors.Is(err, ErrAllocLimit), "%s expected ErrAllocLimit, got %v", name, err)
		}

		checkBudget("exec", func() error {
			_, err := r.RegExpExec(rx, subj)
			return err
		})
		checkBudget("test", func() error {
			_, err := regexpProtoTest(r, ObjectValue(rx), []Value{StringValue(subj)})
			return err
		})
		checkBudget("match", func() error {
			_, err := regexpMatch(r, rx, rx.RegExpData(), subj)
			return err
		})
		checkBudget("search", func() error {
			_, err := regexpSymSearch(r, rx, StringValue(subj))
			return err
		})
		checkBudget("replace", func() error {
			_, err := regexpReplace(r, rx, rx.RegExpData(), subj, StringValue(asciiString("x")))
			return err
		})
		checkBudget("split", func() error {
			_, err := regexpSplit(r, rx.RegExpData(), subj, 0xFFFFFFFF)
			return err
		})
	})
}
