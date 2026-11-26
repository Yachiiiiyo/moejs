package engine

import (
	"errors"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRe2NeedsLimitCheck(t *testing.T) {
	skip := []string{
		``,
		`abc`,
		`[0-9A-Z_a-z]+`,
		`a\x{7b}2\x{7d}b`,
		`a\{2\}b`,
		`\p{L}+\P{Nd}*`,
		`\x{4e2d}+\x{6587}`,
		strings.Repeat("a", 900),
	}
	for _, body := range skip {
		assert.False(t, re2NeedsLimitCheck(body), "should skip limit check for len=%d %q", len(body), body[:min(len(body), 32)])
	}
	check := []string{
		`a{2}`,
		`a{1,5}`,
		`\\{2}`,
		`\x{41}{3}`,
		strings.Repeat("a", 901),
	}
	for _, body := range check {
		assert.True(t, re2NeedsLimitCheck(body), "should run limit check for len=%d %q", len(body), body[:min(len(body), 32)])
	}
}

func TestLazyRE2Compile(t *testing.T) {
	r := NewRealm()
	// Use a unique pattern so process-wide cache starts cold.
	pat := `lazy_re2_test_(\w+)_(\d+)`
	rx, err := r.NewRegExp(FromGoString(pat), FromGoString("g"))
	require.NoError(t, err)
	c := rx.RegExpData().c
	require.True(t, c.exact)
	require.NotNil(t, c.nat)
	assert.Nil(t, c.re.Load(), "main RE2 program is not compiled at NewRegExp time")

	// Normal exec, test, match, search, replace, split run natively and never
	// compile RE2.
	s := FromGoString("prefix lazy_re2_test_foo_42 mid lazy_re2_test_bar_99 end")
	m, err := r.RegExpExec(rx, s)
	require.NoError(t, err)
	assert.Equal(t, []any{"lazy_re2_test_foo_42", "foo", "42"}, jsArrayB(r, m))
	assert.Nil(t, c.re.Load(), "exec ran natively without compiling RE2")

	mv, err := regexpMatch(r, rx, rx.RegExpData(), s)
	require.NoError(t, err)
	assert.Equal(t, []any{"lazy_re2_test_foo_42", "lazy_re2_test_bar_99"}, jsArrayB(r, mv))
	assert.Nil(t, c.re.Load(), "match ran natively without compiling RE2")

	rv, err := regexpReplace(r, rx, rx.RegExpData(), s, StringValue(FromGoString("[$1:$2]")))
	require.NoError(t, err)
	assert.Equal(t, "prefix [foo:42] mid [bar:99] end", rv.AsString().GoString())
	assert.Nil(t, c.re.Load(), "replace ran natively without compiling RE2")

	// Calling program() lazily compiles and publishes c.re concurrently safely.
	var wg sync.WaitGroup
	var got [8]*regexp.Regexp
	for i := range got {
		wg.Go(func() {
			re, err := c.program()
			if err != nil {
				t.Errorf("program() failed: %v", err)
				return
			}
			got[i] = re
		})
	}
	wg.Wait()
	require.NotNil(t, c.re.Load())
	for i, re := range got {
		require.NotNil(t, re, "goroutine %d", i)
		assert.True(t, re.MatchString("lazy_re2_test_x_1"))
	}
}

func TestNatZeroUTF8Copy(t *testing.T) {
	r := NewRealm()
	cases := []struct {
		pat, flags, subj string
		want             []any
	}{
		{`(中+)文`, "", "前缀中中中文后缀", []any{"中中中文", "中中中"}},
		{`(\p{L}+)\s+(\d+)`, "u", "你好 123 世界 456", []any{"你好 123", "你好", "123"}},
		{`^[\u4e00-\u9fff]+$`, "", "中文测试", []any{"中文测试"}},
		{`(😀+)x`, "u", "前😀😀x后", []any{"😀😀x", "😀😀"}},
	}
	for _, tc := range cases {
		rx, err := r.NewRegExp(FromGoString(tc.pat), FromGoString(tc.flags))
		require.NoError(t, err, tc.pat)
		c := rx.RegExpData().c
		require.True(t, c.exact)
		require.NotNil(t, c.nat)

		s := FromGoString(tc.subj)
		require.False(t, s.IsASCII())
		m, err := r.RegExpExec(rx, s)
		require.NoError(t, err)
		require.True(t, m.IsObject(), "/%s/%s on %q", tc.pat, tc.flags, tc.subj)
		assert.Equal(t, tc.want, jsArrayB(r, m))

		// Neither a UTF-8 working copy nor an RE2 program was created.
		assert.Nil(t, r.regexps.subjects[0].s, "/%s/%s built unexpected UTF-8 working copy", tc.pat, tc.flags)
		assert.Nil(t, c.re.Load(), "/%s/%s compiled unexpected RE2 program", tc.pat, tc.flags)
	}
}

func TestNatDifferentialVsRE2(t *testing.T) {
	r := NewRealm()
	patterns := []struct{ pat, flags string }{
		{`abc`, ""},
		{`a+b`, "g"},
		{`a+?b`, "g"},
		{`a*b`, ""},
		{`a*?b`, ""},
		{`a{2,4}b`, "g"},
		{`a{2,4}?b`, "g"},
		{`a{3}`, "g"},
		{`(a|ab)(c|bcd)(d*)`, ""},
		{`(a|ab){0,3}c`, ""},
		{`(a|ab){0,3}?c`, ""},
		{`(?:ab)+c`, "g"},
		{`(?:ab)+?c`, "g"},
		{`(?:ab)*c`, "g"},
		{`(?:ab)*?c`, "g"},
		{`(\d{4})-(\d{2})(?:-(\d{2}))?`, "d"},
		{`(?<k>\w+)\s*=\s*(?<v>[^;\n]*)`, "gm"},
		{`^(?:(?<a>x)|(?<a>y))z$`, "m"},
		{`\b\w+\b`, "g"},
		{`\B\w+\B`, "g"},
		{`\bk\B|\Bk\b`, "iu"},
		{`^a|b$`, "m"},
		{`a.b`, ""},
		{`a.b`, "s"},
		{`[^a]+`, "u"},
		{`[^a]+`, ""},
		{`😀+`, "u"},
		{`\uD83D`, "u"},
		{`\uD83D`, ""},
		{`\u{F0000}`, "u"},
		{`[a-z]+`, "i"},
		{`[\p{L}--[a-z]]+`, "v"},
		{`[\q{abc|ab}x]+`, "v"},
		{``, "g"},
		{`(?:)`, "gu"},
		{`a{0}b`, ""},
		{`[]+`, ""},
		{`[]*`, ""},
		{`^foo$`, "y"},
		{`(x)?y`, "gy"},
	}
	subjects := []*String{
		FromGoString(""),
		FromGoString("a"),
		FromGoString("ab"),
		FromGoString("abcd"),
		FromGoString("aaabaaabaaaaab"),
		FromGoString("ababababc"),
		FromGoString("date 2026-11-26 and 2026-11"),
		FromGoString("k1 = v1; k2=v2\nk3 = v3\rk4=v4\u2028k5=v5"),
		FromGoString("xz\nyz\rxz\u2029yz"),
		FromGoString("foo bar_1 baz"),
		FromGoString("k ſk Kk ak"),
		FromGoString("a\nb a\rb a\u2028b axb"),
		FromGoString("a😀😀b"),
		FromGoString("abCDéΩ中文"),
		FromGoString("abcabxab"),
		FromGoString("a\U000f0000b"),
		FromUTF16([]uint16{'a', 0xD83D, 0xDE00, 0xD83D, 'b', 0xDC00, 'c'}),
		FromGoString("xyyxy"),
	}
	rope, err := r.Concat(FromGoString(strings.Repeat("ab", 40)), FromGoString("c 中文 😀😀"))
	require.NoError(t, err)
	subjects = append(subjects, rope)

	for _, p := range patterns {
		fl, ok := parseRegExpFlags(p.flags)
		require.True(t, ok, p.flags)
		c, err := r.compileRegExp(FromGoString(p.pat), fl)
		require.NoError(t, err, "/%s/%s", p.pat, p.flags)
		require.True(t, c.exact, "/%s/%s should be exact", p.pat, p.flags)
		require.NotNil(t, c.nat, "/%s/%s should compile to natProg", p.pat, p.flags)

		// Pure RE2/BT reference (no nat, no lit, no simple, no run).
		ref := &compiledRegExp{
			tr: c.tr, flags: c.flags, key: c.key, exact: c.exact,
			btCR: c.btCR, btFoldWord: c.btFoldWord,
		}

		for _, s := range subjects {
			var subNat, subRef reSubject
			r.initRegExpSubject(&subNat, s, c)
			r.initRegExpSubject(&subRef, s, ref)

			for last := 0; last <= s.Len(); last++ {
				// Sample positions for long rope to keep test fast.
				if s.Len() > 30 && last > 5 && last < s.Len()-5 && last%13 != 0 {
					continue
				}
				for _, sticky := range []bool{false, true} {
					got, err := r.regexpMatchFrom(c, s, &subNat, last, sticky)
					require.NoError(t, err)
					want, err := r.regexpMatchFrom(ref, s, &subRef, last, sticky)
					require.NoError(t, err)
					require.Equal(t, want, got, "/%s/%s on %q from %d sticky=%v", p.pat, p.flags, s.GoString(), last, sticky)
				}
			}

			gotAll, err := c.findAll(r, &subNat)
			require.NoError(t, err)
			wantAll, err := ref.findAll(r, &subRef)
			require.NoError(t, err)
			for _, m := range gotAll {
				subNat.toUnits(m)
			}
			for _, m := range wantAll {
				subRef.toUnits(m)
			}
			require.Equal(t, wantAll, gotAll, "findAll /%s/%s on %q", p.pat, p.flags, s.GoString())

			// Compare nat.test directly against matchAt(0, false) != nil.
			okTest, handled, err := c.nat.test(r, s, 0, false)
			require.NoError(t, err)
			require.True(t, handled)
			wantFirst, err := r.regexpMatchFrom(ref, s, &subRef, 0, false)
			require.NoError(t, err)
			require.Equal(t, wantFirst != nil, okTest, "test /%s/%s on %q", p.pat, p.flags, s.GoString())
		}
	}
}

func TestNatLinearTimeReDoS(t *testing.T) {
	r := NewRealm()
	cases := []struct {
		pat, flags string
		subj       string
	}{
		{`(a+)+$`, "", strings.Repeat("a", 300) + "b"},
		{`(a|aa)+$`, "", strings.Repeat("a", 300) + "b"},
		{`^([a-zA-Z]+)*$`, "", strings.Repeat("a", 300) + "!"},
		{`(a+?)+$`, "", strings.Repeat("a", 300) + "b"},
		{`.*.*.*b`, "", strings.Repeat("a", 2000)},
		{`(中+)+$`, "", strings.Repeat("中", 300) + "文"},
	}
	for _, tc := range cases {
		rx, err := r.NewRegExp(FromGoString(tc.pat), FromGoString(tc.flags))
		require.NoError(t, err, tc.pat)
		c := rx.RegExpData().c
		require.NotNil(t, c.nat, tc.pat)

		start := time.Now()
		res, err := r.RegExpExec(rx, FromGoString(tc.subj))
		elapsed := time.Since(start)
		require.NoError(t, err)
		assert.True(t, res.IsNull(), tc.pat)
		assert.Less(t, elapsed, 200*time.Millisecond, "/%s/ took %v (must be O(n*m))", tc.pat, elapsed)
		assert.Nil(t, c.re.Load(), "/%s/ ran natively without falling back to RE2", tc.pat)
	}
}

func TestNatScratchCapFallbackToRE2(t *testing.T) {
	t.Run("visited bitset cap ASCII and UTF-16", func(t *testing.T) {
		r := NewRealm()
		// ~20 visit states so 400k subject needs ~1 MB > 768 KiB visited cap.
		pat := strings.Repeat("(?:a|b)", 20) + "Z"
		rx, err := r.NewRegExp(FromGoString(pat), AtomEmpty)
		require.NoError(t, err)
		c := rx.RegExpData().c
		require.True(t, c.exact)
		require.NotNil(t, c.nat)
		require.GreaterOrEqual(t, c.nat.numVisit, 20)
		require.Nil(t, c.re.Load())

		// Small subject stays on nat (RE2 stays nil).
		small := FromGoString(strings.Repeat("ab", 10) + "Z")
		m, err := r.RegExpExec(rx, small)
		require.NoError(t, err)
		require.True(t, m.IsObject())
		assert.Nil(t, c.re.Load())

		// Huge ASCII subject exceeds 768 KiB visited cap -> falls back to lazy RE2.
		hugeASCII := FromGoString(strings.Repeat("c", 400_000) + strings.Repeat("ab", 10) + "Z")
		m, err = r.RegExpExec(rx, hugeASCII)
		require.NoError(t, err)
		require.True(t, m.IsObject())
		assert.Equal(t, "400000", propString(t, r, m, "index"))
		assert.NotNil(t, c.re.Load(), "exceeding visited cap lazily compiled RE2")

		// Huge UTF-16 subject with m-mode \r falls back to BT cleanly when nat cap exceeded.
		patM := `^` + strings.Repeat("(?:中|文)", 20) + `$`
		rxM, err := r.NewRegExp(FromGoString(patM), FromGoString("m"))
		require.NoError(t, err)
		require.NotNil(t, rxM.RegExpData().c.nat)
		hugeUTF16 := FromGoString(strings.Repeat("你", 400_000) + "\r" + strings.Repeat("中文", 10))
		m, err = r.RegExpExec(rxM, hugeUTF16)
		require.NoError(t, err)
		require.True(t, m.IsObject())
		assert.Equal(t, "400001", propString(t, r, m, "index"))
	})

	t.Run("stack cap fallback", func(t *testing.T) {
		r := NewRealm()
		// Deep alternation loop pushes one natJobChoice per iteration; 20,000
		// iterations exceed natMaxStackEntries (16,384) -> clean fallback to RE2.
		rx, err := r.NewRegExp(FromGoString(`^(?:ab|ba)+Z$`), AtomEmpty)
		require.NoError(t, err)
		c := rx.RegExpData().c
		require.NotNil(t, c.nat)
		require.Nil(t, c.re.Load())

		subj := FromGoString(strings.Repeat("ab", 20_000) + "Z")
		m, err := r.RegExpExec(rx, subj)
		require.NoError(t, err)
		require.True(t, m.IsObject())
		assert.NotNil(t, c.re.Load(), "exceeding nat stack cap fell back to lazy RE2")
	})
}

func TestNatAllocBudgetAndInterrupt(t *testing.T) {
	t.Run("MaxAllocBytes charges scratch", func(t *testing.T) {
		r := NewRealm()
		pat := strings.Repeat("(?:a|b)", 10) + "Z"
		rx, err := r.NewRegExp(FromGoString(pat), AtomEmpty)
		require.NoError(t, err)
		require.NotNil(t, rx.RegExpData().c.nat)
		// Subject requiring ~120 KiB visited bitset (> 16 KiB budget).
		subj := FromGoString(strings.Repeat("c", 100_000) + strings.Repeat("ab", 5) + "Z")

		r.SetAllocBudget(16 << 10)
		_, err = r.RegExpExec(rx, subj)
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrAllocLimit), "expected ErrAllocLimit, got %v", err)
		r.SetAllocBudget(0)
		r.ClearInterrupt()

		// ReleaseCallData drops scratch; after clearing budget, matching succeeds.
		r.ReleaseCallData()
		assert.Nil(t, r.regexps.nat)
		m, err := r.RegExpExec(rx, subj)
		require.NoError(t, err)
		assert.True(t, m.IsObject())
		assert.NotNil(t, r.regexps.nat)
		r.ReleaseCallData()
		assert.Nil(t, r.regexps.nat)
	})

	t.Run("interrupt stops native matcher", func(t *testing.T) {
		r := NewRealm()
		rx, err := r.NewRegExp(FromGoString(`^(?:a|b)+$`), AtomEmpty)
		require.NoError(t, err)
		require.NotNil(t, rx.RegExpData().c.nat)
		require.Nil(t, rx.RegExpData().c.lit)
		r.Interrupt("stop-nat")
		_, err = r.RegExpExec(rx, FromGoString(strings.Repeat("ab", 25_000)+"!"))
		var ie *InterruptedError
		require.ErrorAs(t, err, &ie)
		assert.Equal(t, "stop-nat", ie.Value)
		r.ClearInterrupt()
	})
}

func TestNatHasIndicesAndFlags(t *testing.T) {
	cases := []auditJSCase{
		{js: `/(?<word>\p{L}+)-(?<num>\d+)/du.exec("前缀 你好-42 后缀")`, want: `["你好-42","你好","42"]{index:3,input:"前缀 你好-42 后缀",groups:{word:"你好",num:"42"},indices:[[3,8],[3,5],[6,8]]{groups:{word:[3,5],num:[6,8]}}}`},
		{js: `/(?:^|\r)line(\d+)/gm.exec("a\rline1\rline2")`, want: `["\rline1","1"]{index:1,input:"a\rline1\rline2",groups:undefined}`},
		{js: `"a\rb\nc\u2028d\u2029e".match(/^./gm)`, want: `["a","b","c","d","e"]`},
		{js: `/(a).(b)/s.exec("a\nb")`, want: `["a\nb","a","b"]{index:0,input:"a\nb",groups:undefined}`},
		{js: `{ var r = /(\d+)/gy; r.lastIndex = 2; var m1 = r.exec("xx12345"); var m2 = r.exec("xx12345"); return [m1 && m1[1], m1 && m1.index, m2, r.lastIndex]; }`, want: `["12345",2,null,0]`},
		{js: `"\u017f\u212a".match(/\bsk\b/iu)`, want: `["ſK"]{index:0,input:"ſK",groups:undefined}`},
	}
	for _, tc := range cases {
		t.Run(tc.js, func(t *testing.T) {
			assert.Equal(t, tc.expected(), auditEvalJS(t, tc.js))
		})
	}
}

// --- benchmarks --------------------------------------------------------------

var benchCompilePatterns = []string{
	`^data:image\/[a-z0-9.+-]+;base64,[A-Za-z0-9+/]+={0,2}$`,
	`^\s*(\w+)\s*=\s*(.*?)\s*$`,
	`(?<year>\d{4})-(?<month>\d{2})-(?<day>\d{2})`,
	`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`,
	`https?:\/\/[^\s/$.?#].[^\s]*`,
	`Content-Type:\s*([a-z0-9/+.-]+)`,
	`(中+)文(\d+)`,
	`(?:foo|bar|baz)_[0-9a-f]+`,
}

// BenchmarkRegExpCompileUncached compares the new lazy-RE2 uncached compile
// path against the legacy eager syntax.Parse + regexp.Compile path.
func BenchmarkRegExpCompileUncached(b *testing.B) {
	keys := make([]regexpCacheKey, len(benchCompilePatterns))
	units := make([][]uint16, len(benchCompilePatterns))
	for i, p := range benchCompilePatterns {
		s := FromGoString(p)
		keys[i] = regexpKey(s, regexpFlags{})
		units[i] = s.UTF16()
	}

	b.Run("lazy_new", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			k := i % len(benchCompilePatterns)
			c, err := compilePattern(keys[k], units[k], regexpFlags{})
			if err != nil || c == nil {
				b.Fatal(err)
			}
			i++
		}
	})

	b.Run("eager_re2_baseline", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			k := i % len(benchCompilePatterns)
			ast, err := parseRegExp(units[k], regexpFlags{})
			if err != nil {
				b.Fatal(err)
			}
			tr, err := emitRE2(ast, regexpFlags{}, len(units[k]))
			if err != nil {
				b.Fatal(err)
			}
			if _, err := syntax.Parse(variantOpenLargest+tr.body+`)`, syntax.Perl); err != nil {
				b.Fatal(err)
			}
			if _, err := regexp.Compile(tr.body); err != nil {
				b.Fatal(err)
			}
			i++
		}
	})
}

func BenchmarkRegExpMatchASCII(b *testing.B) {
	r := NewRealm()
	hitSubj := FromGoString(strings.Repeat("lorem ipsum dolor sit amet ", 40) + "user_42@example.com trailing")
	missSubj := FromGoString(strings.Repeat("lorem ipsum dolor sit amet ", 80))

	cases := []struct {
		name  string
		pat   string
		flags string
		subj  *String
	}{
		{"email_hit", `\b([A-Za-z0-9._%+-]+)@([A-Za-z0-9.-]+\.[A-Za-z]{2,})\b`, "", hitSubj},
		{"email_miss_lit", `\b([A-Za-z0-9._%+-]+)@([A-Za-z0-9.-]+\.[A-Za-z]{2,})\b`, "", missSubj},
		{"header_icase_miss", `Content-Type:\s*([a-z0-9/+.-]+)`, "i", missSubj},
		{"global_words", `\b[a-z]{5,}\b`, "g", hitSubj},
	}
	for _, tc := range cases {
		fl, _ := parseRegExpFlags(tc.flags)
		c, err := r.compileRegExp(FromGoString(tc.pat), fl)
		if err != nil {
			b.Fatal(err)
		}
		ref := &compiledRegExp{tr: c.tr, flags: c.flags, key: c.key, exact: c.exact, btCR: c.btCR, btFoldWord: c.btFoldWord}
		if _, err := ref.program(); err != nil {
			b.Fatal(err)
		}

		b.Run(tc.name+"/nat+lit", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var sub reSubject
				r.initRegExpSubject(&sub, tc.subj, c)
				if tc.flags == "g" {
					if _, err := c.findAll(r, &sub); err != nil {
						b.Fatal(err)
					}
				} else {
					if _, err := c.matchAt(r, &sub, 0, false); err != nil {
						b.Fatal(err)
					}
				}
			}
		})

		b.Run(tc.name+"/re2_only", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var sub reSubject
				r.initRegExpSubject(&sub, tc.subj, ref)
				if tc.flags == "g" {
					if _, err := ref.findAll(r, &sub); err != nil {
						b.Fatal(err)
					}
				} else {
					if _, err := ref.matchAt(r, &sub, 0, false); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

func BenchmarkRegExpMatchUTF16(b *testing.B) {
	r := NewRealm()
	// Allocate fresh UTF-16 strings per size so RE2 working-copy conversion
	// cost on uncached subjects is faithfully reflected.
	makeSubj := func(hit bool, i int) *String {
		s := strings.Repeat("请根据用户描述生成高清图片内容", 20) + strconv.Itoa(i)
		if hit {
			s += "中文标签:12345结束"
		}
		return FromGoString(s)
	}
	fl := regexpFlags{}
	c, err := r.compileRegExp(FromGoString(`中文标签:(\d+)`), fl)
	if err != nil {
		b.Fatal(err)
	}
	ref := &compiledRegExp{tr: c.tr, flags: c.flags, key: c.key, exact: c.exact}
	if _, err := ref.program(); err != nil {
		b.Fatal(err)
	}

	for _, hit := range []bool{true, false} {
		label := "miss"
		if hit {
			label = "hit"
		}
		subjs := make([]*String, 8)
		for i := range subjs {
			subjs[i] = makeSubj(hit, i)
		}

		b.Run(label+"/nat+lit", func(b *testing.B) {
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				s := subjs[i&7]
				i++
				var sub reSubject
				r.initRegExpSubject(&sub, s, c)
				if _, err := c.matchAt(r, &sub, 0, false); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(label+"/re2_only", func(b *testing.B) {
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				s := subjs[i&7]
				i++
				var sub reSubject
				r.initRegExpSubject(&sub, s, ref)
				if _, err := ref.matchAt(r, &sub, 0, false); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
