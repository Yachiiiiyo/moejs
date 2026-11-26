package engine

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStringStructSizeInvariants pins the engine struct sizes required by the
// allocator size classes.
func TestStringStructSizeInvariants(t *testing.T) {
	assert.LessOrEqual(t, unsafe.Sizeof(String{}), uintptr(80))
	assert.Equal(t, uintptr(320), unsafe.Sizeof(Realm{}))
	assert.Equal(t, uintptr(120), unsafe.Sizeof(Shape{}))
	assert.Equal(t, uintptr(16), unsafe.Sizeof(Value{}))
	assert.Equal(t, uintptr(240), unsafe.Sizeof(funcObject{}))
	assert.Equal(t, uintptr(224), unsafe.Sizeof(nativeFuncObject{}))
}

// TestStringConcurrencyFlattenAndHash exercises concurrent Hash(), flatten(),
// and every read method on shared ropes and lazy strings across goroutines
// (verified under -race).
func TestStringConcurrencyFlattenAndHash(t *testing.T) {
	r := NewRealm()
	// Build fresh unflattened ropes and lazy strings for each round so every
	// goroutine races on the initial flatten and Hash CAS/store.
	for round := range 20 {
		ascLeft := FromGoString(strings.Repeat("a", 40))
		ascRight := FromGoString(strings.Repeat("b", 40))
		ropeASCII, err := r.Concat(ascLeft, ascRight)
		require.NoError(t, err)
		require.Equal(t, strRope, ropeASCII.kind)

		utfLeft := FromHostString(strings.Repeat("你", 40))
		utfRight := FromHostString(strings.Repeat("😀", 30))
		ropeUTF16, err := r.Concat(utfLeft, utfRight)
		require.NoError(t, err)
		require.Equal(t, strRope, ropeUTF16.kind)

		deep := FromGoString(strings.Repeat("x", 64))
		for range 200 {
			deep, err = r.Concat(deep, FromGoString("yz"))
			require.NoError(t, err)
		}

		lazyUTF8 := FromHostString("并发测试😀" + strings.Repeat("中文", 40))
		require.Equal(t, strLazy, lazyUTF8.kind)

		jv, err := r.JSONParseGoString(`"` + strings.Repeat(`a\nb\u0041`, 20) + `"`)
		require.NoError(t, err)
		lazyJSONASCII := jv.AsString()
		require.Equal(t, strLazy, lazyJSONASCII.kind)

		ju, err := r.JSONParseGoString(`"` + strings.Repeat(`中\n\ud83d\ude00`, 20) + `"`)
		require.NoError(t, err)
		lazyJSONUTF16 := ju.AsString()
		require.Equal(t, strLazy, lazyJSONUTF16.kind)

		targets := []*String{ropeASCII, ropeUTF16, deep, lazyUTF8, lazyJSONASCII, lazyJSONUTF16}
		wantGo := make([]string, len(targets))
		wantHash := make([]uint32, len(targets))
		for i, s := range targets {
			// Compute expected independently from a separate flat copy.
			clone := FromGoString(s.GoString())
			wantGo[i] = clone.GoString()
			wantHash[i] = clone.Hash()
		}

		const workers = 16
		start := make(chan struct{})
		var wg sync.WaitGroup
		flats := make([][]*String, workers)
		hashes := make([][]uint32, workers)
		for g := range workers {
			flats[g] = make([]*String, len(targets))
			hashes[g] = make([]uint32, len(targets))
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-start
				for i, s := range targets {
					switch (id + i + round) % 6 {
					case 0:
						hashes[id][i] = s.Hash()
						flats[id][i] = s.flatten()
					case 1:
						_ = s.At(0)
						_ = s.At(s.Len() - 1)
						hashes[id][i] = s.Hash()
						flats[id][i] = s.flatten()
					case 2:
						_ = s.UTF16()
						_, _ = s.ASCII()
						hashes[id][i] = s.Hash()
						flats[id][i] = s.flatten()
					case 3:
						_ = s.GoString()
						_ = s.wtf8()
						_ = s.IsWellFormed()
						hashes[id][i] = s.Hash()
						flats[id][i] = s.flatten()
					case 4:
						_ = s.Equals(targets[i])
						_ = s.Compare(FromGoString("m"))
						_ = s.Substring(1, min(5, s.Len()))
						hashes[id][i] = s.Hash()
						flats[id][i] = s.flatten()
					case 5:
						_ = s.IndexOf(FromGoString("a"), 0)
						_ = s.IsASCII()
						hashes[id][i] = s.Hash()
						flats[id][i] = s.flatten()
					}
				}
			}(g)
		}
		close(start)
		wg.Wait()

		for i, s := range targets {
			win := flats[0][i]
			require.NotNil(t, win)
			for g := range workers {
				require.Same(t, win, flats[g][i], "round %d target %d worker %d saw different flat", round, i, g)
				require.Equal(t, wantHash[i], hashes[g][i], "round %d target %d worker %d hash mismatch", round, i, g)
			}
			require.Equal(t, wantGo[i], s.GoString())
		}
	}
}

// TestLazyUTF8HostString checks every zero-decode fast path and spec-compliant
// operation on FromHostString and host container lazy strings.
func TestLazyUTF8HostString(t *testing.T) {
	r := NewRealm()

	// 1. Valid UTF-8 plain non-ASCII string: zero-decode on Len, IsASCII,
	// GoString, ToGo, wtf8, IsWellFormed, AppendJSON, JSON.stringify, Equals.
	src := "你好世界😀" + strings.Repeat("性能测试", 32)
	s := FromHostString(src)
	require.Equal(t, strLazy, s.kind)
	require.Nil(t, s.flat.Load(), "not decoded on construction")

	wantUTF16 := FromGoString(src)
	assert.Equal(t, wantUTF16.Len(), s.Len())
	assert.False(t, s.IsASCII())
	assert.True(t, s.IsWellFormed())
	assert.Nil(t, s.flat.Load(), "Len/IsASCII/IsWellFormed decode nothing")

	gs := s.GoString()
	assert.Equal(t, src, gs)
	assert.True(t, sameGoString(src, gs), "GoString returns source zero-copy")
	assert.True(t, sameGoString(src, s.wtf8()), "wtf8 returns source zero-copy")
	assert.Nil(t, s.flat.Load(), "GoString/wtf8 decode nothing")

	exported := r.ToGo(StringValue(s)).(string)
	assert.True(t, sameGoString(src, exported), "ToGo returns source zero-copy")
	assert.Nil(t, s.flat.Load(), "ToGo decodes nothing")

	// AppendJSON and JSON.stringify on JSON-plain lazy string decode nothing on s.
	out, ok, err := r.AppendJSON(nil, StringValue(s))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, `"`+src+`"`, string(out))
	assert.Nil(t, s.flat.Load(), "AppendJSON decodes nothing")

	jsOut, err := r.JSONStringify(StringValue(s))
	require.NoError(t, err)
	assert.Equal(t, `"`+src+`"`, jsOut.GoString())
	assert.Nil(t, s.flat.Load(), "JSON.stringify decodes nothing on plain lazy string")

	// Two lazy strings sharing the same source (or equal valid UTF-8) compare
	// equal without decoding.
	s2 := FromHostString(src)
	sClone := FromHostString(strings.Clone(src))
	sDiff := FromHostString("不同" + src[6:])
	assert.True(t, s.Equals(s2))
	assert.True(t, s.Equals(sClone))
	assert.False(t, s.Equals(sDiff))
	assert.True(t, s.EqualsGoString(src))
	assert.False(t, s.EqualsGoString("other"))
	assert.Equal(t, 0, s.Compare(s2))
	assert.Equal(t, 0, s.Compare(sClone))
	assert.Nil(t, s.flat.Load(), "Equals/Compare on same/valid UTF-8 decode nothing")
	assert.Nil(t, s2.flat.Load())
	assert.Nil(t, sClone.flat.Load())

	// Concat into a rope keeps lazy operands undecoded.
	rope, err := r.Concat(s, s2)
	require.NoError(t, err)
	require.Equal(t, strRope, rope.kind)
	assert.Equal(t, s.Len()*2, rope.Len())
	assert.Nil(t, s.flat.Load(), "Concat rope decodes nothing")

	// First JS character read decodes once via CAS.
	assert.Equal(t, wantUTF16.At(0), s.At(0))
	firstFlat := s.flat.Load()
	require.NotNil(t, firstFlat, "At decodes lazy string")
	assert.Equal(t, strUTF16, firstFlat.kind)
	assert.Equal(t, wantUTF16.At(4), s.At(4)) // high surrogate of 😀
	assert.Equal(t, wantUTF16.At(5), s.At(5)) // low surrogate of 😀
	assert.Same(t, firstFlat, s.flat.Load(), "decoded at most once")
	assert.Equal(t, wantUTF16.UTF16(), s.UTF16())
	_, isAsc := s.ASCII()
	assert.False(t, isAsc)
	assert.Equal(t, wantUTF16.Hash(), s.Hash())
	assert.True(t, s.Substring(4, 6).Equals(FromGoString("😀")))

	// 2. Valid UTF-8 with JSON escape characters: AppendJSON quotes without decoding.
	escSrc := "你好\n\"世界\"\\tab\t"
	esc := FromHostString(escSrc)
	require.Equal(t, strLazy, esc.kind)
	out, ok, err = r.AppendJSON(nil, StringValue(esc))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, `"你好\n\"世界\"\\tab\t"`, string(out))
	assert.Nil(t, esc.flat.Load(), "AppendJSON quotes valid UTF-8 without decoding")
	assert.True(t, sameGoString(escSrc, esc.GoString()))

	// 3. Invalid UTF-8: replaces bad bytes with U+FFFD, stays spec-compliant.
	badSrc := "a\xffb\xed\xa0\x80c"
	bad := FromHostString(badSrc)
	badWant := FromGoString(badSrc)
	require.Equal(t, strLazy, bad.kind)
	assert.Equal(t, badWant.Len(), bad.Len())
	assert.True(t, bad.IsWellFormed())
	assert.False(t, bad.IsASCII())
	assert.Nil(t, bad.flat.Load())
	assert.Equal(t, badWant.GoString(), bad.GoString())
	assert.Equal(t, badWant.UTF16(), bad.UTF16())
	assert.True(t, bad.Equals(badWant))
	assert.False(t, bad.EqualsGoString(badSrc))
	assert.True(t, bad.EqualsGoString(badWant.GoString()))

	// 4. >= 64 KiB ASCII strings get strASCII with jsonPlain set accurately.
	bigPlain := strings.Repeat("QUJD+/==", (jsonPlainMin/8)+1)
	bp := FromHostString(bigPlain)
	assert.Equal(t, strASCII, bp.kind)
	assert.True(t, bp.jsonPlain)
	assert.True(t, sameGoString(bigPlain, bp.GoString()))

	bigEsc := bigPlain[:100] + "\n" + bigPlain[101:]
	be := FromHostString(bigEsc)
	assert.Equal(t, strASCII, be.kind)
	assert.False(t, be.jsonPlain)

	bigUTF8 := strings.Repeat("中文abc", (jsonPlainMin/9)+1)
	bu := FromHostString(bigUTF8)
	assert.Equal(t, strLazy, bu.kind)
	assert.Nil(t, bu.flat.Load())
	assert.Equal(t, FromGoString(bigUTF8).Len(), bu.Len())
	assert.True(t, sameGoString(bigUTF8, bu.GoString()))
	assert.Nil(t, bu.flat.Load())
}

// TestLazyJSONStrings verifies lazy decoding for JSON string literals with
// escapes or non-ASCII bytes, including lone surrogates and ASCII escapes.
func TestLazyJSONStrings(t *testing.T) {
	r := NewRealm()

	// Non-ASCII plain literal from JSONParseGoString shares source and stays lazy.
	raw := `{"msg":"你好世界😀测试","esc_ascii":"hello\n\u0041world","esc_u16":"你好\n\ud83d\ude00","lone":"\ud800"}`
	v, err := r.JSONParseGoString(raw)
	require.NoError(t, err)
	o := v.AsObject()

	get := func(k string) *String {
		val, err := o.GetProp(r, r.KeyFromGoString(k))
		require.NoError(t, err)
		return val.AsString()
	}

	// Non-ASCII plain literal
	msg := get("msg")
	require.Equal(t, strLazy, msg.kind)
	require.Nil(t, msg.flat.Load())
	assert.Equal(t, 8, msg.Len()) // 6 BMP + 2 for 😀
	assert.False(t, msg.IsASCII())
	assert.True(t, msg.IsWellFormed())
	assert.Equal(t, "你好世界😀测试", msg.GoString())
	assert.Nil(t, msg.flat.Load(), "GoString does not decode plain UTF-8 JSON literal")
	buf, ok, err := r.AppendJSON(nil, StringValue(msg))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, `"你好世界😀测试"`, string(buf))
	assert.Nil(t, msg.flat.Load(), "AppendJSON does not decode plain UTF-8 JSON literal")
	assert.Equal(t, uint16('你'), msg.At(0))
	require.NotNil(t, msg.flat.Load())

	// ASCII-only escaped JSON literal
	ea := get("esc_ascii")
	require.Equal(t, strLazy, ea.kind)
	require.Nil(t, ea.flat.Load())
	assert.Equal(t, 12, ea.Len())
	assert.True(t, ea.IsASCII())
	assert.True(t, ea.IsWellFormed())
	assert.Nil(t, ea.flat.Load(), "Len/IsASCII/IsWellFormed decode nothing")
	astr, ok := ea.ASCII()
	require.True(t, ok)
	assert.Equal(t, "hello\nAworld", astr)
	require.NotNil(t, ea.flat.Load())
	assert.Equal(t, strASCII, ea.flat.Load().kind)
	assert.True(t, ea.Equals(FromGoString("hello\nAworld")))
	assert.Equal(t, FromGoString("hello\nAworld").Hash(), ea.Hash())

	// Non-ASCII escaped JSON literal
	eu := get("esc_u16")
	require.Equal(t, strLazy, eu.kind)
	require.Nil(t, eu.flat.Load())
	assert.Equal(t, 5, eu.Len()) // 你 好 \n hi lo
	assert.False(t, eu.IsASCII())
	assert.Nil(t, eu.flat.Load())
	assert.Equal(t, "你好\n😀", eu.GoString())
	assert.True(t, eu.IsWellFormed())
	assert.Equal(t, FromGoString("你好\n😀").Hash(), eu.Hash())

	// Lone surrogate escape
	lone := get("lone")
	require.Equal(t, strLazy, lone.kind)
	require.Nil(t, lone.flat.Load())
	assert.Equal(t, 1, lone.Len())
	assert.False(t, lone.IsASCII())
	assert.False(t, lone.IsWellFormed())
	assert.Equal(t, []uint16{0xD800}, lone.UTF16())
	assert.Equal(t, "\uFFFD", lone.GoString())
	buf, ok, err = r.AppendJSON(nil, StringValue(lone))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, `"\ud800"`, string(buf))

	// Lone surrogate in raw UTF-16 JSON.parse input (lazySrcWTF8)
	loneText := FromUTF16([]uint16{'"', 'x', 0xDC00, '"'})
	lv, err := r.JSONParse(loneText)
	require.NoError(t, err)
	ls := lv.AsString()
	require.Equal(t, strLazy, ls.kind)
	assert.Equal(t, 2, ls.Len())
	assert.False(t, ls.IsASCII())
	assert.False(t, ls.IsWellFormed())
	assert.Nil(t, ls.flat.Load())
	assert.Equal(t, []uint16{'x', 0xDC00}, ls.UTF16())
}

// TestLazyStringAllocBudget verifies that lazy strings charge their decoded
// storage upfront when r.allocMax > 0 so they never bypass MaxAllocBytes.
func TestLazyStringAllocBudget(t *testing.T) {
	// 1. Direct FromGo of a huge non-ASCII string.
	r := NewRealm()
	r.SetAllocBudget(64 << 10)
	bigUTF8 := strings.Repeat("中", 100_000) // 100k UTF-16 units = 200 KB decoded
	_, err := r.FromGo(bigUTF8)
	require.ErrorIs(t, err, ErrAllocLimit)

	// 2. Host container materialization with huge non-ASCII string.
	r = NewRealm()
	r.SetAllocBudget(64 << 10)
	obj, err := r.FromGo(map[string]any{"text": bigUTF8})
	require.NoError(t, err) // placeholder not materialized yet
	_, _ = obj.AsObject().GetProp(r, r.KeyFromGoString("text"))
	err = r.FinishOutermost(nil)
	require.ErrorIs(t, err, ErrAllocLimit)

	// 3. JSONParseGoString with huge non-ASCII plain literal.
	r = NewRealm()
	r.SetAllocBudget(64 << 10)
	_, err = r.JSONParseGoString(`"` + bigUTF8 + `"`)
	require.ErrorIs(t, err, ErrAllocLimit)

	// 4. JSONParseGoString with huge escaped ASCII literal.
	r = NewRealm()
	r.SetAllocBudget(64 << 10)
	bigEsc := `"` + strings.Repeat(`\n`, 100_000) + `"`
	_, err = r.JSONParseGoString(bigEsc)
	require.ErrorIs(t, err, ErrAllocLimit)

	// 5. Within budget succeeds and records accurate AllocatedBytes.
	r = NewRealm()
	r.SetAllocBudget(1 << 20)
	v, err := r.JSONParseGoString(`"` + strings.Repeat("中", 10_000) + `"`)
	require.NoError(t, err)
	assert.Equal(t, strLazy, v.AsString().kind)
	assert.Nil(t, v.AsString().flat.Load())
	assert.GreaterOrEqual(t, r.AllocatedBytes(), int64(20_000))
}

// TestJSONParseInvalidSubsequentObjectKey is a regression test ensuring
// malformed keys after the first (or nth) object property always fail with a
// SyntaxError rather than coercing or misreporting.
func TestJSONParseInvalidSubsequentObjectKey(t *testing.T) {
	r := NewRealm()
	var wide strings.Builder
	wide.WriteString("{")
	for i := range 70 {
		fmt.Fprintf(&wide, `"k%d":%d,`, i, i)
	}
	wide.WriteString(":{}}")

	cases := []string{
		`{"a":1,:{}}`,
		`{"a":1,{}:2}`,
		`{"a":1,[]:2}`,
		`{"a":1,2:3}`,
		`{"a":1,b:2}`,
		`{"a":1,true:2}`,
		`{"a":1,false:2}`,
		`{"a":1,null:2}`,
		`{"a":1,,}`,
		`{"a":1,}`,
		`{"a":1,"b":2,:{}}`,
		`{"a":1,"b":2,"c":3,:{}}`,
		`{"x":{"a":1,:{}}}`,
		`{"a":1, "b":2, unquoted:3}`,
		wide.String(),
	}
	for _, tc := range cases {
		name := tc
		if len(name) > 32 {
			name = name[:32] + "..."
		}
		t.Run(name, func(t *testing.T) {
			_, err := callMethodErr(r, ObjectValue(r.JSON), "parse", str(tc))
			assertErrorKind(t, err, KindSyntaxError, "Unexpected token")

			_, err = r.JSONParse(FromGoString(tc))
			assertErrorKind(t, err, KindSyntaxError, "Unexpected token")

			_, err = r.JSONParseGoString(tc)
			assertErrorKind(t, err, KindSyntaxError, "Unexpected token")
		})
	}
}
