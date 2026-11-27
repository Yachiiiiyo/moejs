package engine

import (
	"math"
	"strings"
	"testing"

	"github.com/Yachiiiiyo/moejs/compiler"
	"github.com/Yachiiiiyo/moejs/syntax"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func evalScriptErr(t *testing.T, r *Realm, src string) (Value, error) {
	t.Helper()
	s, err := syntax.ParseScript("audit.js", src, syntax.Options{})
	require.NoError(t, err, src)
	code, err := compiler.CompileScript(s)
	require.NoError(t, err, src)
	return r.RunScript(code)
}

// TestRopeStreamingLiveHeapAndAllocLinearity verifies Fix 1:
//   - Concat unwraps already-flattened ropes so streaming `buf += chunk; buf.indexOf("\n")`
//     retains O(N) live memory instead of O(N^2) intermediate flat buffers.
//   - Concat on an already-flattened ASCII rope charges 1x (not 2x) against MaxAllocBytes.
//   - Substring(0, n), toLowerCase, toUpperCase, trim, encodeURIComponent, encodeURI,
//     decodeURIComponent, escape, unescape, and no-match replace unwrap strRope to flat.
func TestRopeStreamingLiveHeapAndAllocLinearity(t *testing.T) {
	r := NewRealm()
	// 2,000 chunks of 100 bytes = 200 KB final string. Without unwrapping flat
	// ropes, every iteration pinned an intermediate flat buffer (~200 MB live).
	got := evalValue(t, r, `(() => {
		globalThis.buf = "";
		const chunk = "x".repeat(100);
		for (let i = 0; i < 2000; i++) {
			buf += chunk;
			buf.indexOf("\n");
		}
		return buf.length;
	})()`)
	require.Equal(t, int64(200_000), int64(got.AsNumber()))

	live := r.MeasureLive()
	assert.Less(t, live, int64(2<<20), "streaming rope live heap should stay O(N), got %d bytes", live)

	bufVal, err := r.Global.GetProp(r, r.KeyFromGoString("buf"))
	require.NoError(t, err)
	bufStr := bufVal.AsString()
	// Ensure buf is not a deep chain of flattened ropes: at most 1 rope hop.
	if bufStr.kind == strRope {
		assert.NotEqual(t, strRope, bufStr.ropeLeft().kind, "Concat should unwrap flattened left rope")
	}

	// Verify Concat on an already-flattened ASCII rope charges 1x, not 2x.
	rBudget := NewRealm()
	left := FromGoString(strings.Repeat("a", 4000))
	right := FromGoString(strings.Repeat("b", 4000))
	rope, err := rBudget.Concat(left, right)
	require.NoError(t, err)
	require.Equal(t, strRope, rope.kind)
	_ = rope.At(0) // flatten to strASCII
	require.NotNil(t, rope.flat.Load())
	require.Equal(t, strASCII, rope.flat.Load().kind)

	rBudget.SetAllocBudget(1 << 20)
	next, err := rBudget.Concat(rope, FromGoString(strings.Repeat("c", 2000)))
	require.NoError(t, err)
	require.Equal(t, strRope, next.kind)
	assert.Same(t, rope.flat.Load(), next.ropeLeft(), "Concat must reference unwrapped flat string")
	wantCost := int64(10_000) + allocStringHdr + allocRopeNode
	assert.Equal(t, wantCost, rBudget.AllocatedBytes(), "flattened ASCII rope must be charged 1x, not 2x")

	// Verify Substring(0, n) unwraps flattened strRope.
	sub := rope.Substring(0, rope.Len())
	assert.Same(t, rope.flat.Load(), sub)

	// Verify unchanged string/URI builtins return the flat *String instead of strRope.
	makeASCIIRope := func(a, b string) *String {
		s, err := r.Concat(FromGoString(a), FromGoString(b))
		require.NoError(t, err)
		require.Equal(t, strRope, s.kind)
		return s
	}

	lowIn := makeASCIIRope(strings.Repeat("a", 40), strings.Repeat("b", 40))
	lowOut, err := stringToLower(r, lowIn)
	require.NoError(t, err)
	assert.Equal(t, strASCII, lowOut.kind)
	assert.Same(t, lowIn.flat.Load(), lowOut)

	upIn := makeASCIIRope(strings.Repeat("A", 40), strings.Repeat("B", 40))
	upOut, err := stringToUpper(r, upIn)
	require.NoError(t, err)
	assert.Equal(t, strASCII, upOut.kind)
	assert.Same(t, upIn.flat.Load(), upOut)

	trimIn := makeASCIIRope(strings.Repeat("x", 40), strings.Repeat("y", 40))
	trimOut, err := trimString(r, trimIn, true, true)
	require.NoError(t, err)
	assert.Equal(t, strASCII, trimOut.kind)
	assert.Same(t, trimIn.flat.Load(), trimOut)

	trimUTF16In, err := r.Concat(FromGoString(strings.Repeat("中", 40)), FromGoString(strings.Repeat("文", 40)))
	require.NoError(t, err)
	require.Equal(t, strRope, trimUTF16In.kind)
	trimUTF16Out, err := trimString(r, trimUTF16In, true, true)
	require.NoError(t, err)
	assert.Equal(t, strUTF16, trimUTF16Out.kind)
	assert.Same(t, trimUTF16In.flat.Load(), trimUTF16Out)

	uriIn := makeASCIIRope(strings.Repeat("a", 40), strings.Repeat("b", 40))
	uriOut, err := uriEncode(r, StringValue(uriIn), &uriComponentUnescaped)
	require.NoError(t, err)
	assert.Equal(t, strASCII, uriOut.AsString().kind)
	assert.Same(t, uriIn.flat.Load(), uriOut.AsString())

	decIn := makeASCIIRope(strings.Repeat("a", 40), strings.Repeat("b", 40))
	decOut, err := uriDecode(r, StringValue(decIn), &uriNone)
	require.NoError(t, err)
	assert.Equal(t, strASCII, decOut.AsString().kind)
	assert.Same(t, decIn.flat.Load(), decOut.AsString())

	escIn := makeASCIIRope(strings.Repeat("a", 40), strings.Repeat("b", 40))
	escOut, err := globalEscape(r, Undefined(), []Value{StringValue(escIn)})
	require.NoError(t, err)
	assert.Equal(t, strASCII, escOut.AsString().kind)
	assert.Same(t, escIn.flat.Load(), escOut.AsString())

	unescIn := makeASCIIRope(strings.Repeat("a", 40), strings.Repeat("b", 40))
	unescOut, err := globalUnescape(r, Undefined(), []Value{StringValue(unescIn)})
	require.NoError(t, err)
	assert.Equal(t, strASCII, unescOut.AsString().kind)
	assert.Same(t, unescIn.flat.Load(), unescOut.AsString())

	repIn := makeASCIIRope(strings.Repeat("a", 40), strings.Repeat("b", 40))
	repOut, err := stringReplace(r, StringValue(repIn), []Value{StringValue(FromGoString("z")), StringValue(FromGoString("q"))}, false)
	require.NoError(t, err)
	assert.Equal(t, strASCII, repOut.AsString().kind)
	assert.Same(t, repIn.flat.Load(), repOut.AsString())
}

// TestJSONParseInvalidUTF8AndUTF16AllocBudget verifies Fix 2:
//   - JSONParseGoString charges for sanitizing invalid UTF-8 and matches FromGoString
//     replacement semantics byte-for-byte (each invalid byte -> one U+FFFD).
//   - jsonParser.parse charges before wtf8FromUTF16 on UTF-16 strings, UTF-16 ropes,
//     invalid-UTF-8 lazy strings, and lazy JSON strings.
func TestJSONParseInvalidUTF8AndUTF16AllocBudget(t *testing.T) {
	// 1. Huge ASCII prefix + single trailing invalid byte must hit MaxAllocBytes.
	r := NewRealm()
	r.SetAllocBudget(64 << 10)
	bigBad := `"` + strings.Repeat("a", 2<<20) + "\xff\""
	_, err := r.JSONParseGoString(bigBad)
	require.ErrorIs(t, err, ErrAllocLimit)

	// 2. Many invalid bytes expanding 3x (30 KB -> 90 KB > 64 KiB) must hit MaxAllocBytes.
	r = NewRealm()
	r.SetAllocBudget(64 << 10)
	expandBad := `"` + strings.Repeat("\xff", 30_000) + `"`
	_, err = r.JSONParseGoString(expandBad)
	require.ErrorIs(t, err, ErrAllocLimit)

	// 3. Exact U+FFFD semantics: consecutive invalid bytes produce one U+FFFD each
	// (NOT collapsed as strings.ToValidUTF8 would).
	r = NewRealm()
	v, err := r.JSONParseGoString("[\"\xed\xa0\x80\",\"a\xff\xfeb\"]")
	require.NoError(t, err)
	elems := v.AsObject().Elements()
	require.Len(t, elems, 2)
	assert.Equal(t, "\uFFFD\uFFFD\uFFFD", elems[0].AsString().GoString())
	assert.Equal(t, "a\uFFFD\uFFFDb", elems[1].AsString().GoString())

	// 4. JSON.parse on strUTF16 under tight MaxAllocBytes must charge before wtf8FromUTF16.
	r = NewRealm()
	u16 := FromGoString(`"` + strings.Repeat("中", 60_000) + `"`)
	require.Equal(t, strUTF16, u16.kind)
	r.SetAllocBudget(64 << 10)
	_, err = r.JSONParse(u16)
	require.ErrorIs(t, err, ErrAllocLimit)

	// 5. JSON.parse on UTF-16 strRope under tight MaxAllocBytes.
	r = NewRealm()
	half := FromGoString(strings.Repeat("中", 30_000))
	rope, err := r.Concat(FromGoString(`"`), half)
	require.NoError(t, err)
	rope, err = r.Concat(rope, half)
	require.NoError(t, err)
	rope, err = r.Concat(rope, FromGoString(`"`))
	require.NoError(t, err)
	require.Equal(t, strRope, rope.kind)
	r.SetAllocBudget(64 << 10)
	_, err = r.JSONParse(rope)
	require.ErrorIs(t, err, ErrAllocLimit)

	// 6. JSON.parse on invalid-UTF-8 strLazy (cannot alias text.s, flattens to strUTF16).
	r = NewRealm()
	badLazy := FromHostString(`"` + strings.Repeat("a", 60_000) + "\xff\"")
	require.Equal(t, strLazy, badLazy.kind)
	r.SetAllocBudget(64 << 10)
	_, err = r.JSONParse(badLazy)
	require.ErrorIs(t, err, ErrAllocLimit)

	// 7. JS JSON.parse SyntaxError loop on UTF-16 string must trip MaxAllocBytes.
	r = NewRealm()
	s := FromGoString(strings.Repeat("中", 20_000)) // not valid JSON, 20k uint16 -> 30k charge per call
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("badJSON"), StringValue(s)))
	r.SetAllocBudget(100_000)
	_, err = evalScriptErr(t, r, `for (let i = 0; i < 20; i++) { try { JSON.parse(badJSON); } catch (e) {} }`)
	require.ErrorIs(t, err, ErrAllocLimit)
}

// TestRealmNewStringAndMaxStringLength verifies Fix 3:
//   - (*Realm).NewString charges both ASCII and non-ASCII lazy strings against MaxAllocBytes.
//   - (*Realm).NewString and JSON lazy string builders enforce maxStringLength without int32 wrap.
func TestRealmNewStringAndMaxStringLength(t *testing.T) {
	// 1. Empty string returns shared emptyString and charges 0.
	r := NewRealm()
	r.SetAllocBudget(1024)
	es, err := r.NewString("")
	require.NoError(t, err)
	assert.Same(t, emptyString, es)
	assert.Zero(t, r.AllocatedBytes())

	// 2. ASCII string charging in NewString and FromGo.
	r = NewRealm()
	r.SetAllocBudget(1024)
	sAsc, err := r.NewString(strings.Repeat("a", 500))
	require.NoError(t, err)
	assert.Equal(t, strASCII, sAsc.kind)
	assert.Equal(t, allocStringHdr+500, r.AllocatedBytes())

	_, err = r.NewString(strings.Repeat("b", 600))
	require.ErrorIs(t, err, ErrAllocLimit)

	r = NewRealm()
	r.SetAllocBudget(1024)
	_, err = r.FromGo(strings.Repeat("a", 2000))
	require.ErrorIs(t, err, ErrAllocLimit)

	// 3. Non-ASCII lazy string charging in NewString.
	r = NewRealm()
	r.SetAllocBudget(2048)
	sUTF, err := r.NewString(strings.Repeat("中", 500)) // 500 units -> 1000 + 32 bytes
	require.NoError(t, err)
	assert.Equal(t, strLazy, sUTF.kind)
	assert.Nil(t, sUTF.flat.Load())
	assert.Equal(t, allocStringHdr+1000, r.AllocatedBytes())

	_, err = r.NewString(strings.Repeat("中", 600)) // +1232 > 2048
	require.ErrorIs(t, err, ErrAllocLimit)

	// 4. maxStringLength enforcement on NewString and JSON lazy/plain string builders.
	lowerMaxStringLength(t, 100)
	r = NewRealm()

	// Exact limits succeed (in UTF-16 code units).
	okAsc, err := r.NewString(strings.Repeat("a", 100))
	require.NoError(t, err)
	assert.Equal(t, 100, okAsc.Len())

	okCJK, err := r.NewString(strings.Repeat("中", 100))
	require.NoError(t, err)
	assert.Equal(t, 100, okCJK.Len())

	okEmoji, err := r.NewString(strings.Repeat("😀", 50))
	require.NoError(t, err)
	assert.Equal(t, 100, okEmoji.Len())

	// One code unit past limit returns RangeError: Invalid string length.
	for _, tc := range []struct {
		name string
		s    string
	}{
		{"ascii", strings.Repeat("a", 101)},
		{"ascii-long-path", strings.Repeat("a", 101)},
		{"cjk", strings.Repeat("中", 101)},
		{"2-byte-utf8", strings.Repeat("é", 101)},
		{"surrogate-pair", strings.Repeat("😀", 51)},
		{"ascii-with-escape-then-utf8", "a\n" + strings.Repeat("中", 99)},
	} {
		_, err := r.NewString(tc.s)
		require.Error(t, err, tc.name)
		assert.Equal(t, "RangeError: Invalid string length", errMessage(t, err), tc.name)
	}

	// JSON string literals (plain ASCII, lazyPlainWTF8, strSlow ASCII/UTF-16, and object key).
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"json-plain-ascii", `"` + strings.Repeat("a", 101) + `"`},
		{"json-lazy-utf8", `"` + strings.Repeat("中", 101) + `"`},
		{"json-lazy-2byte", `"` + strings.Repeat("é", 101) + `"`},
		{"json-escaped-ascii", `"` + strings.Repeat(`\n`, 101) + `"`},
		{"json-escaped-utf16", `"` + strings.Repeat(`\u4e2d`, 101) + `"`},
		{"json-plain-key", `{"` + strings.Repeat("k", 101) + `":1}`},
		{"json-escaped-key", `{"` + strings.Repeat(`\n`, 101) + `":1}`},
	} {
		_, err := r.JSONParseGoString(tc.raw)
		require.Error(t, err, tc.name)
		assert.Equal(t, "RangeError: Invalid string length", errMessage(t, err), tc.name)
	}

	// JSON string at exact limit succeeds across all literal paths.
	for _, raw := range []string{
		`"` + strings.Repeat("a", 100) + `"`,
		`"` + strings.Repeat("中", 100) + `"`,
		`"` + strings.Repeat(`\n`, 100) + `"`,
		`"` + strings.Repeat(`\u4e2d`, 100) + `"`,
		`{"` + strings.Repeat("k", 100) + `":1}`,
	} {
		_, err := r.JSONParseGoString(raw)
		require.NoError(t, err, raw)
	}

	// tryInitHostString rejects strings exceeding limit without int32 wrap.
	var dst String
	assert.False(t, tryInitHostString(&dst, strings.Repeat("a", 101), 100))
	assert.False(t, tryInitHostString(&dst, strings.Repeat("中", 101), 100))
	assert.True(t, tryInitHostString(&dst, strings.Repeat("中", 100), 100))
	assert.Equal(t, int32(100), dst.n)
}

// TestJSONStringifyAndAppendJSONStringBounds verifies Fix 4:
//   - Pre-check in quote() (including quoteLazyPlainUTF16) and post-check boundOutput()
//     enforce MaxResultBytes and MaxAllocBytes on top-level and final strings.
//   - boundOutput() accounts for 2*len(sb.u) UTF-16 bytes in JSONStringify/JSON.stringify.
//   - Failures never pollute r.jsonSizeHint.
func TestJSONStringifyAndAppendJSONStringBounds(t *testing.T) {
	// 1. AppendJSON top-level lazy non-ASCII string vs MaxResultBytes.
	r := NewRealmWith(RealmOptions{MaxResultBytes: 1024})
	bigLazy := FromHostString(strings.Repeat("中", 10_000)) // 30,000 UTF-8 bytes
	out, ok, err := r.AppendJSON([]byte("pre:"), StringValue(bigLazy))
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.False(t, ok)
	assert.Equal(t, "pre:", string(out))
	assert.Zero(t, r.jsonSizeHint, "failed AppendJSON must not pollute jsonSizeHint")
	assert.Nil(t, bigLazy.flat.Load(), "rejected lazy string must not decode")

	// 2. AppendJSON final string inside object and array vs MaxResultBytes.
	obj := r.NewObject()
	require.NoError(t, obj.SetProp(r, r.KeyFromGoString("a"), StringValue(bigLazy)))
	_, ok, err = r.AppendJSON(nil, ObjectValue(obj))
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.False(t, ok)
	assert.Zero(t, r.jsonSizeHint)

	arr := r.NewArray(IntValue(1), StringValue(bigLazy))
	_, ok, err = r.AppendJSON(nil, ObjectValue(arr))
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.False(t, ok)
	assert.Zero(t, r.jsonSizeHint)

	// 3. Escaping string whose raw length fits (15+2=17 <= 20) but escaped length exceeds (32 > 20).
	r = NewRealmWith(RealmOptions{MaxResultBytes: 20})
	esc := FromGoString(strings.Repeat("\n", 15))
	_, ok, err = r.AppendJSON(nil, StringValue(esc))
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.False(t, ok)
	assert.Zero(t, r.jsonSizeHint)

	// 4. Closing brace pushing output 1 byte past MaxResultBytes (101 > 100 vs 100 <= 100).
	r = NewRealmWith(RealmOptions{MaxResultBytes: 100})
	fit := r.NewObject()
	require.NoError(t, fit.SetProp(r, r.KeyFromGoString("a"), StringValue(FromGoString(strings.Repeat("x", 92)))))
	b, ok, err := r.AppendJSON(nil, ObjectValue(fit))
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Len(t, b, 100)

	r = NewRealmWith(RealmOptions{MaxResultBytes: 100})
	over := r.NewObject()
	require.NoError(t, over.SetProp(r, r.KeyFromGoString("a"), StringValue(FromGoString(strings.Repeat("x", 93)))))
	_, ok, err = r.AppendJSON(nil, ObjectValue(over))
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.False(t, ok)
	assert.Zero(t, r.jsonSizeHint)

	// 5. JSONStringify & JSON.stringify UTF-16 2*len(sb.u) accounting:
	// 40,000 "中" chars = 40,002 UTF-16 units (< 64 KiB if counted as units!),
	// but 80,004 UTF-16 bytes (> 64 KiB budget / 50,000 result limit!).
	lazy40k := FromHostString(strings.Repeat("中", 40_000))

	r = NewRealm()
	r.SetAllocBudget(64 << 10)
	_, err = r.JSONStringify(StringValue(lazy40k))
	require.ErrorIs(t, err, ErrAllocLimit)
	assert.Zero(t, r.jsonSizeHint)
	assert.Nil(t, lazy40k.flat.Load())

	r = NewRealmWith(RealmOptions{MaxResultBytes: 50_000})
	_, err = r.JSONStringify(StringValue(lazy40k))
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.Zero(t, r.jsonSizeHint)
	assert.Nil(t, lazy40k.flat.Load())

	// Also via JS JSON.stringify (both top-level and final object property).
	r = NewRealm()
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("big"), StringValue(lazy40k)))
	r.SetAllocBudget(64 << 10)
	_, err = evalScriptErr(t, r, `JSON.stringify(big)`)
	require.ErrorIs(t, err, ErrAllocLimit)
	assert.Zero(t, r.jsonSizeHint)

	r = NewRealm()
	require.NoError(t, r.Global.SetProp(r, r.KeyFromGoString("big"), StringValue(lazy40k)))
	r.SetAllocBudget(64 << 10)
	_, err = evalScriptErr(t, r, `JSON.stringify({a: big})`)
	require.ErrorIs(t, err, ErrAllocLimit)
	assert.Zero(t, r.jsonSizeHint)

	// 6. UTF-16 rope (unflattened) in JSONStringify must also charge 2*units.
	r = NewRealm()
	uRope, err := r.Concat(FromGoString(strings.Repeat("中", 20_000)), FromGoString(strings.Repeat("文", 20_000)))
	require.NoError(t, err)
	require.Equal(t, strRope, uRope.kind)
	r.SetAllocBudget(64 << 10)
	_, err = r.JSONStringify(StringValue(uRope))
	require.ErrorIs(t, err, ErrAllocLimit)
	assert.Zero(t, r.jsonSizeHint)

	// 7. Mid-string escape expansion (6x \u0000) in AppendJSON & JSON.stringify.
	r = NewRealmWith(RealmOptions{MaxResultBytes: 32 << 10})
	nulls := FromGoString(strings.Repeat("\x00", 20_000)) // 20 KB input -> 120 KB quoted
	_, ok, err = r.AppendJSON(nil, StringValue(nulls))
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.False(t, ok)

	r = NewRealm()
	r.SetAllocBudget(64 << 10)
	_, err = r.JSONStringify(StringValue(nulls))
	require.ErrorIs(t, err, ErrAllocLimit)

	// 8. Host placeholder string & map key exceeding MaxResultBytes / MaxAllocBytes.
	r = NewRealmWith(RealmOptions{MaxResultBytes: 1024})
	hp, err := r.FromGo(map[string]any{"s": strings.Repeat("中", 2000)})
	require.NoError(t, err)
	_, ok, err = r.AppendJSON(nil, hp)
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.False(t, ok)
	assert.Zero(t, r.jsonSizeHint)

	r = NewRealmWith(RealmOptions{MaxResultBytes: 1024})
	hpKey, err := r.FromGo(map[string]any{strings.Repeat("k", 2000): 1})
	require.NoError(t, err)
	_, ok, err = r.AppendJSON(nil, hpKey)
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.False(t, ok)
	assert.Zero(t, r.jsonSizeHint)
}

// TestAppendJSONHostNodeGiveUpNodesRollback verifies Fix 5:
// When hostNode gives up and falls back to materialization, r.lazy.resultUsedNodes
// is rolled back so the fallback does not double-count nodes and falsely fail with
// ErrResultTooLarge.
func TestAppendJSONHostNodeGiveUpNodesRollback(t *testing.T) {
	// Root has 1 root + 1 array + 5 ints + 1 inner map + 1 string = 9 nodes.
	// During hostNode on root, walking "a" advances resultUsedNodes to 7, then
	// "z" gives up because of the "toJSON" key. Without rollback, the subsequent
	// hostNode on materialized "a" called checkResultNodesAhead(5) against
	// 10 - 8 = 2 and falsely returned ErrResultTooLarge.
	data := map[string]any{
		"a": []any{1, 2, 3, 4, 5},
		"z": map[string]any{"toJSON": "x"},
	}

	r := NewRealmWith(RealmOptions{MaxResultNodes: 10})
	v, err := r.FromGo(data)
	require.NoError(t, err)
	out, ok, err := r.AppendJSON(nil, v)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, `{"a":[1,2,3,4,5],"z":{"toJSON":"x"}}`, string(out))
	assert.False(t, r.ResultTooLarge())

	// Also test give-up on []byte inside a host map.
	dataBytes := map[string]any{
		"a": []any{1, 2, 3, 4},
		"z": []byte{1},
	}
	r = NewRealmWith(RealmOptions{MaxResultNodes: 12})
	v, err = r.FromGo(dataBytes)
	require.NoError(t, err)
	out, ok, err = r.AppendJSON(nil, v)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, `{"a":[1,2,3,4],"z":{}}`, string(out))
	assert.False(t, r.ResultTooLarge())

	// A tighter MaxResultNodes must still reject with ErrResultTooLarge.
	rTight := NewRealmWith(RealmOptions{MaxResultNodes: 5})
	vTight, err := rTight.FromGo(data)
	require.NoError(t, err)
	_, ok, err = rTight.AppendJSON(nil, vTight)
	require.ErrorIs(t, err, ErrResultTooLarge)
	assert.False(t, ok)
	assert.True(t, rTight.ResultTooLarge())
}

// TestEqualsGoStringLoneSurrogates verifies Fix 6:
// Lone surrogates in UTF-16 / lazy strings never equal "\uFFFD", invalid UTF-8
// Go strings never match, valid UTF-8 / astral pairs still match, and comparing
// flat UTF-16 strings allocates nothing.
func TestEqualsGoStringLoneSurrogates(t *testing.T) {
	r := NewRealm()

	// Lone surrogates must NOT equal "\uFFFD".
	assert.False(t, FromUTF16([]uint16{0xD800}).EqualsGoString("\uFFFD"))
	assert.False(t, FromUTF16([]uint16{0xDC00}).EqualsGoString("\uFFFD"))
	assert.False(t, FromUTF16([]uint16{'a', 0xD800, 'b'}).EqualsGoString("a\uFFFDb"))
	assert.False(t, FromUTF16([]uint16{0xDE00, 0xD83D}).EqualsGoString("\uFFFD\uFFFD"))
	assert.False(t, FromUTF16([]uint16{0xD83D, 0xDE00, 0xD800}).EqualsGoString("😀\uFFFD"))
	assert.False(t, FromUTF16([]uint16{0xD800}).EqualsGoString("\xed\xa0\x80"))

	// Lazy WTF-8 lone surrogate (from JSON.parse of raw UTF-16).
	lv, err := r.JSONParse(FromUTF16([]uint16{'"', 0xD800, '"'}))
	require.NoError(t, err)
	require.Equal(t, strLazy, lv.AsString().kind)
	assert.False(t, lv.AsString().EqualsGoString("\uFFFD"))

	// Lazy JSON escaped lone surrogate.
	jv, err := r.JSONParseGoString(`"\ud800"`)
	require.NoError(t, err)
	require.Equal(t, strLazy, jv.AsString().kind)
	assert.False(t, jv.AsString().EqualsGoString("\uFFFD"))

	// True U+FFFD matches "\uFFFD", but NOT invalid UTF-8 "\xff".
	fffd := FromUTF16([]uint16{0xFFFD})
	assert.True(t, fffd.EqualsGoString("\uFFFD"))
	assert.False(t, fffd.EqualsGoString("\xff"))

	// Valid BMP and astral pairs match accurately.
	pair := FromUTF16([]uint16{'a', 0xD83D, 0xDE00, 0x4E2D, 'z'})
	assert.True(t, pair.EqualsGoString("a😀中z"))
	assert.False(t, pair.EqualsGoString("a😀中"))
	assert.False(t, pair.EqualsGoString("a😀中zz"))
	assert.False(t, pair.EqualsGoString("a😀中\xff"))

	// Zero heap allocations on already-flat UTF-16 EqualsGoString.
	lone := FromUTF16([]uint16{0xD800})
	allocs := testing.AllocsPerRun(50, func() {
		if !pair.EqualsGoString("a😀中z") {
			panic("expected match")
		}
		if lone.EqualsGoString("\uFFFD") {
			panic("unexpected match")
		}
	})
	assert.Zero(t, allocs)
}

// TestIndexOfFromOverflow verifies Fix 7:
// Huge `from` values near math.MaxInt must not overflow `from + int(sub.n)`
// or panic on slice bounds.
func TestIndexOfFromOverflow(t *testing.T) {
	r := NewRealm()
	asc := FromGoString("hello world")
	u16 := FromGoString("你好世界😀")
	lazy := FromHostString("你好世界😀测试")
	rope, err := r.Concat(FromGoString(strings.Repeat("a", 40)), FromGoString(strings.Repeat("b", 40)))
	require.NoError(t, err)

	needles := []*String{FromGoString("a"), FromGoString("llo"), FromGoString("世界"), FromGoString("😀")}
	haystacks := []*String{asc, u16, lazy, rope, emptyString}

	for _, hay := range haystacks {
		for _, ndl := range needles {
			for _, from := range []int{math.MaxInt, math.MaxInt - 1, math.MaxInt - ndl.Len() + 1, math.MaxInt - ndl.Len()} {
				assert.Equal(t, -1, hay.IndexOf(ndl, from), "hay=%q ndl=%q from=%d", hay.GoString(), ndl.GoString(), from)
				assert.False(t, hasSubstringAt(hay, ndl, from))
			}
		}
		// Empty needle clamps to s.Len() for huge `from`, and 0 for math.MinInt.
		assert.Equal(t, hay.Len(), hay.IndexOf(emptyString, math.MaxInt))
		assert.Equal(t, 0, hay.IndexOf(emptyString, math.MinInt))
	}
	assert.Equal(t, 2, asc.IndexOf(FromGoString("llo"), math.MinInt))
}
