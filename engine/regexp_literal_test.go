package engine

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReqLiteralExtraction(t *testing.T) {
	extract := func(pattern, flags string) *reqLiteral {
		t.Helper()
		fl, ok := parseRegExpFlags(flags)
		require.True(t, ok, flags)
		ast, err := parseRegExp(FromGoString(pattern).UTF16(), fl)
		require.NoError(t, err, "/%s/%s", pattern, flags)
		return extractReqLiteral(ast.Root, fl)
	}

	t.Run("exact ASCII prefix", func(t *testing.T) {
		lit := extract(`hello\d+`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "hello", lit.ascii)
		assert.True(t, lit.asciiPref)
	})

	t.Run("exact ASCII interior", func(t *testing.T) {
		lit := extract(`^\s*data:image\/[a-z]+\s*$`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "data:image/", lit.ascii)
		assert.False(t, lit.asciiPref)
	})

	t.Run("concatenation across repeats", func(t *testing.T) {
		lit := extract(`a+bc+`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "abc", lit.ascii)

		lit = extract(`(?:ab){2,}cd`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "abab", lit.ascii)
		assert.True(t, lit.asciiPref)

		lit = extract(`.*(?:ab){2,}cd`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "ababcd", lit.ascii)
		assert.False(t, lit.asciiPref)

		lit = extract(`(a+b){2,}`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "aba", lit.ascii)
	})

	t.Run("alternation common prefix and suffix", func(t *testing.T) {
		lit := extract(`foobar|foobaz`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "fooba", lit.ascii)
		assert.True(t, lit.asciiPref)

		lit = extract(`foo_end|bar_end`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "_end", lit.ascii)
		assert.False(t, lit.asciiPref)

		assert.Nil(t, extract(`foo|bar`, ""))
		assert.Nil(t, extract(`foo|`, ""))
		assert.Nil(t, extract(`(abc)*`, ""))
	})

	t.Run("case-insensitive ASCII", func(t *testing.T) {
		lit := extract(`Content-Type:\s+\w+`, "i")
		require.NotNil(t, lit)
		assert.Equal(t, "content-type:", lit.fold)
		assert.True(t, lit.foldPref)
		assert.False(t, lit.foldASCIIOnly)
		assert.GreaterOrEqual(t, lit.foldAnchor, 0)
	})

	t.Run("case-insensitive unicode Kelvin and long-s safety", func(t *testing.T) {
		// In /iu, 's' and 'k' fold outside ASCII (U+017F, U+212A), so the
		// universally-safe pass extracts "_live_" and skips 's'/'k'.
		lit := extract(`sk_live_[a-z]+`, "iu")
		require.NotNil(t, lit)
		assert.Equal(t, "_live_", lit.fold)
		assert.False(t, lit.foldASCIIOnly)

		// When the whole literal is 's'/'k', the ASCII-only fallback marks
		// foldASCIIOnly=true so UTF-16 subjects containing U+017F/U+212A are
		// never falsely rejected.
		lit = extract(`sk`, "iu")
		require.NotNil(t, lit)
		assert.Equal(t, "sk", lit.fold)
		assert.True(t, lit.foldASCIIOnly)
		_, okASCII := lit.scan(FromGoString("hello world"), 0, false)
		assert.False(t, okASCII)
		_, okUTF16 := lit.scan(FromGoString("\u017f\u212a"), 0, false)
		assert.True(t, okUTF16)
	})

	t.Run("inline modifiers", func(t *testing.T) {
		lit := extract(`(?i:foo)(?-i:BAR)`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "BAR", lit.ascii)
		assert.Equal(t, "fooBAR", lit.fold)
		assert.True(t, lit.foldPref)
		assert.Equal(t, "\x20\x20\x20\x00\x00\x00", lit.foldMask)
		_, okLower := lit.scan(FromGoString("FOObar"), 0, false)
		assert.False(t, okLower)
		_, okExact := lit.scan(FromGoString("FoOBAR"), 0, false)
		assert.True(t, okExact)
	})

	t.Run("UTF-16 and astral literals", func(t *testing.T) {
		lit := extract(`(中+)文`, "")
		require.NotNil(t, lit)
		assert.Equal(t, []uint16{'中', '文'}, lit.utf16)
		// ASCII subject short-circuits in O(1).
		_, okASCII := lit.scan(FromGoString("pure ascii string"), 0, false)
		assert.False(t, okASCII)
		_, okU16Miss := lit.scan(FromGoString("你好世界"), 0, false)
		assert.False(t, okU16Miss)
		_, okU16Hit := lit.scan(FromGoString("你好中文世界"), 0, false)
		assert.True(t, okU16Hit)

		astral := extract(`😀ok`, "u")
		require.NotNil(t, astral)
		assert.True(t, astral.utf16Pref)
		assert.Equal(t, []uint16{0xD83D, 0xDE00, 'o', 'k'}, astral.utf16)
		_, ok := astral.scan(FromGoString("abc"), 0, false)
		assert.False(t, ok)
		pos, ok := astral.scan(FromGoString("xx😀ok"), 0, false)
		assert.True(t, ok)
		assert.Equal(t, 2, pos)

		// Lone surrogate in u mode is not extracted.
		assert.Nil(t, extract(`\uD83D`, "u"))
	})

	t.Run("zero-width and backrefs", func(t *testing.T) {
		lit := extract(`a(?=b)b`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "ab", lit.ascii)

		lit = extract(`(?<=x)foo\d+`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "foo", lit.ascii)
		assert.True(t, lit.asciiPref)

		lit = extract(`(foo)\1`, "")
		require.NotNil(t, lit)
		assert.Equal(t, "foo", lit.ascii)

		assert.Nil(t, extract(`(a)|\1b`, ""))
	})

	t.Run("capped length", func(t *testing.T) {
		lit := extract(`a{200}`, "")
		require.NotNil(t, lit)
		assert.Len(t, lit.ascii, maxReqLitLen)
	})
}

func TestReqLiteralShortCircuitAndProtocol(t *testing.T) {
	r := NewRealm()
	// Pattern with a required literal and >natMaxUnroll so it would otherwise
	// compile RE2 and build a UTF-8 working copy if the pre-scan didn't
	// short-circuit first.
	rx, err := r.NewRegExp(FromGoString(`NEEDLE(?:x){1,70}`), FromGoString("g"))
	require.NoError(t, err)
	c := rx.RegExpData().c
	require.True(t, c.exact)
	require.Nil(t, c.nat)
	require.NotNil(t, c.lit)
	require.Nil(t, c.re.Load())

	missASCII := FromGoString(strings.Repeat("abcdefghij", 100))
	missUTF16 := FromGoString(strings.Repeat("你好世界测试文本", 100))

	// test, exec, match, search, replace, split all short-circuit without
	// compiling RE2 or converting UTF-16.
	for _, s := range []*String{missASCII, missUTF16} {
		require.NoError(t, r.setRegExpLastIndex(rx, 5))
		m, err := r.RegExpExec(rx, s)
		require.NoError(t, err)
		assert.True(t, m.IsNull())
		li, err := r.regexpLastIndex(rx)
		require.NoError(t, err)
		assert.Equal(t, int64(0), li, "global exec resets lastIndex on miss")

		mv, err := regexpMatch(r, rx, rx.RegExpData(), s)
		require.NoError(t, err)
		assert.True(t, mv.IsNull())

		sv, err := regexpSymSearch(r, rx, StringValue(s))
		require.NoError(t, err)
		assert.Equal(t, int64(-1), int64(sv.AsNumber()))

		rv, err := regexpReplace(r, rx, rx.RegExpData(), s, StringValue(asciiString("Z")))
		require.NoError(t, err)
		assert.Same(t, s, rv.AsString())

		spv, err := regexpSplit(r, rx.RegExpData(), s, 0xFFFFFFFF)
		require.NoError(t, err)
		assert.Equal(t, []any{s.GoString()}, jsArrayB(r, spv))
	}
	assert.Nil(t, c.re.Load(), "RE2 was never compiled on literal pre-scan misses")

	// Non-global test fast path also short-circuits before RE2.
	rxTest, err := r.NewRegExp(FromGoString(`NEEDLE(?:x){1,70}`), AtomEmpty)
	require.NoError(t, err)
	tv, err := regexpProtoTest(r, ObjectValue(rxTest), []Value{StringValue(missUTF16)})
	require.NoError(t, err)
	assert.False(t, tv.AsBool())
	assert.Nil(t, rxTest.RegExpData().c.re.Load())
}

func TestReqLiteralSoundnessDifferential(t *testing.T) {
	r := NewRealm()
	patterns := []struct{ pat, flags string }{
		{`hello\d+`, ""},
		{`hello\d+`, "g"},
		{`hello\d+`, "y"},
		{`Content-Type:\s+\w+`, "i"},
		{`sk_live_[a-z]+`, "iu"},
		{`sk`, "iu"},
		{`(?i:foo)(?-i:BAR)`, ""},
		{`(中+)文`, "g"},
		{`😀ok`, "gu"},
		{`(?<=x)foo\d+`, "g"},
		{`(foo)\1`, "g"},
		{`foobar|foobaz`, "gi"},
		{`a+bc+`, "g"},
		{`^prefix_\w+$`, "m"},
	}
	subjects := []*String{
		FromGoString(""),
		FromGoString("hello123 world hello456"),
		FromGoString("no match here at all"),
		FromGoString("content-type: text\nContent-Type: json"),
		FromGoString("SK_LIVE_abc \u017f\u212a_live_xyz \u017f\u212a"),
		FromGoString("FOObar FoOBAR foobar"),
		FromGoString("你好中中文测试中文本"),
		FromGoString("xx😀ok yy😀ok"),
		FromGoString("afoo1 xfoo2 yfoo3 xfoo44"),
		FromGoString("foofoo bar foofoo"),
		FromGoString("FOOBAR foobaz fooqux"),
		FromGoString("aaabccc ab c aabcc"),
		FromGoString("x\rprefix_1\nprefix_2\u2028prefix_3"),
	}
	// Include a rope subject as well.
	rope, err := r.Concat(FromGoString(strings.Repeat("你好", 40)), FromGoString("中中文 hello99 Content-Type: ok"))
	require.NoError(t, err)
	subjects = append(subjects, rope)

	for _, p := range patterns {
		fl, ok := parseRegExpFlags(p.flags)
		require.True(t, ok)
		c, err := r.compileRegExp(FromGoString(p.pat), fl)
		require.NoError(t, err, "/%s/%s", p.pat, p.flags)
		require.NotNil(t, c.lit, "expected literal for /%s/%s", p.pat, p.flags)

		// Copy without lit for reference comparison.
		noLit := &compiledRegExp{
			tr: c.tr, flags: c.flags, key: c.key, exact: c.exact,
			btCR: c.btCR, btFoldWord: c.btFoldWord, nat: c.nat,
		}
		if bp := c.bt.Load(); bp != nil {
			noLit.bt.Store(bp)
		}

		for _, s := range subjects {
			var sub1, sub2 reSubject
			r.initRegExpSubject(&sub1, s, c)
			r.initRegExpSubject(&sub2, s, noLit)
			for _, sticky := range []bool{false, true} {
				for _, pos := range []int{0, min(1, s.Len()), s.Len() / 2, s.Len()} {
					got, err := r.regexpMatchFrom(c, s, &sub1, pos, sticky)
					require.NoError(t, err)
					want, err := r.regexpMatchFrom(noLit, s, &sub2, pos, sticky)
					require.NoError(t, err)
					assert.Equal(t, want, got, "/%s/%s on %q from %d sticky=%v", p.pat, p.flags, s.GoString(), pos, sticky)
				}
			}
			gotAll, err := c.findAll(r, &sub1)
			require.NoError(t, err)
			wantAll, err := noLit.findAll(r, &sub2)
			require.NoError(t, err)
			for _, m := range gotAll {
				sub1.toUnits(m)
			}
			for _, m := range wantAll {
				sub2.toUnits(m)
			}
			assert.Equal(t, wantAll, gotAll, "findAll /%s/%s on %q", p.pat, p.flags, s.GoString())
		}
	}
}
