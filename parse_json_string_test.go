package moejs_test

import (
	"strings"
	"testing"
	"unsafe"

	"github.com/Yachiiiiyo/moejs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseJSONString(t *testing.T) {
	rt := moejs.NewRuntime(moejs.Options{})

	raw := `{"ascii":"hello-world-payload","utf8":"你好世界😀","escaped":"line1\nline2\u0021","nums":[1,2.5,-0,true,false,null]}`
	val, err := rt.ParseJSONString(raw)
	require.NoError(t, err)

	got, err := rt.ToGo(val)
	require.NoError(t, err)
	m := got.(map[string]any)
	assert.Equal(t, "hello-world-payload", m["ascii"])
	assert.Equal(t, "你好世界😀", m["utf8"])
	assert.Equal(t, "line1\nline2!", m["escaped"])

	// Zero-copy sharing: ASCII and plain UTF-8 substrings share raw's backing bytes.
	rawStart := uintptr(unsafe.Pointer(unsafe.StringData(raw)))
	rawEnd := rawStart + uintptr(len(raw))
	for _, key := range []string{"ascii", "utf8"} {
		s := m[key].(string)
		p := uintptr(unsafe.Pointer(unsafe.StringData(s)))
		assert.True(t, p >= rawStart && p < rawEnd, "key %q should share input string backing memory", key)
	}

	// Round-trip via AppendJSON matches ParseJSON([]byte(raw)).
	outStr, err := rt.AppendJSON(nil, val)
	require.NoError(t, err)
	valBytes, err := rt.ParseJSON([]byte(raw))
	require.NoError(t, err)
	outBytes, err := rt.AppendJSON(nil, valBytes)
	require.NoError(t, err)
	assert.Equal(t, string(outBytes), string(outStr))

	// Invalid UTF-8 bytes in Go string map to U+FFFD just like ParseJSON.
	bad := "{\"bad\":\"a\xffb\"}"
	bv, err := rt.ParseJSONString(bad)
	require.NoError(t, err)
	bm, err := rt.ToGo(bv)
	require.NoError(t, err)
	assert.Equal(t, "a\ufffdb", bm.(map[string]any)["bad"])

	// Malformed JSON (including invalid subsequent object keys) fails with SyntaxError.
	for _, invalid := range []string{`{"a":1,:{}`, `{"a":1,:{}}`, `{"a":1,2:3}`, `{`} {
		_, err := rt.ParseJSONString(invalid)
		require.Error(t, err, invalid)
		var exc *moejs.Exception
		require.ErrorAs(t, err, &exc, invalid)
		assert.Contains(t, exc.Error(), "SyntaxError", invalid)
	}

	// Deep nesting returns RangeError.
	deep := strings.Repeat("[", 10001) + strings.Repeat("]", 10001)
	_, err = rt.ParseJSONString(deep)
	require.Error(t, err)
	var exc *moejs.Exception
	require.ErrorAs(t, err, &exc)
	assert.Contains(t, exc.Error(), "RangeError")
}

func TestParseJSONStringAllocBudget(t *testing.T) {
	// Tight budget overrun must return Undefined() alongside ErrAllocLimit (never a partial value).
	rtTiny := moejs.NewRuntime(moejs.Options{MaxAllocBytes: 1})
	for _, input := range []string{`[1]`, `{"a":1}`} {
		v, err := rtTiny.ParseJSONString(input)
		require.ErrorIs(t, err, moejs.ErrAllocLimit, input)
		assert.True(t, v.IsUndefined(), "ParseJSONString(%s) must return Undefined on ErrAllocLimit", input)
		require.False(t, rtTiny.Realm().Interrupted(), input)
	}

	rt := moejs.NewRuntime(moejs.Options{MaxAllocBytes: 64 << 10})
	bigUTF8 := `{"text":"` + strings.Repeat("中", 100_000) + `"}`
	vBig, err := rt.ParseJSONString(bigUTF8)
	require.ErrorIs(t, err, moejs.ErrAllocLimit)
	assert.True(t, vBig.IsUndefined())
	require.False(t, rt.Realm().Interrupted())

	// Subsequent small call succeeds cleanly.
	v, err := rt.ParseJSONString(`{"ok":true}`)
	require.NoError(t, err)
	out, err := rt.ToGo(v)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"ok": true}, out)

	// Invalid UTF-8 in ParseJSONString and ParseJSON must not bypass MaxAllocBytes.
	bigBad := `"` + strings.Repeat("a", 2<<20) + "\xff\""
	_, err = rt.ParseJSONString(bigBad)
	require.ErrorIs(t, err, moejs.ErrAllocLimit)
	require.False(t, rt.Realm().Interrupted())

	_, err = rt.ParseJSON([]byte(bigBad))
	require.ErrorIs(t, err, moejs.ErrAllocLimit)
	require.False(t, rt.Realm().Interrupted())

	// Expansion of invalid bytes (each 1 byte -> 3-byte U+FFFD) is also charged.
	expandBad := `"` + strings.Repeat("\xff", 30_000) + `"` // 30 KB input -> 90 KB sanitized > 64 KiB
	_, err = rt.ParseJSONString(expandBad)
	require.ErrorIs(t, err, moejs.ErrAllocLimit)
	require.False(t, rt.Realm().Interrupted())
}

func TestAppendJSONTopLevelAndFinalStringLimits(t *testing.T) {
	// MaxResultBytes must catch a top-level or final large string (lazy or ASCII).
	rt := moejs.NewRuntime(moejs.Options{MaxResultBytes: 1024})
	bigUTF8 := moejs.String(strings.Repeat("中", 10_000))
	_, err := rt.AppendJSON(nil, bigUTF8)
	require.ErrorIs(t, err, moejs.ErrResultTooLarge)

	bigObj, err := rt.FromGo(map[string]any{"a": strings.Repeat("x", 2000)})
	require.NoError(t, err)
	_, err = rt.AppendJSON(nil, bigObj)
	require.ErrorIs(t, err, moejs.ErrResultTooLarge)

	// MaxAllocBytes must catch top-level lazy UTF-8 stringify and AppendJSON.
	rtAlloc := moejs.NewRuntime(moejs.Options{MaxAllocBytes: 64 << 10})
	hugeUTF8 := moejs.String(strings.Repeat("中", 50_000)) // 150 KB UTF-8 / 100 KB UTF-16
	_, err = rtAlloc.AppendJSON(nil, hugeUTF8)
	require.ErrorIs(t, err, moejs.ErrAllocLimit)
	require.False(t, rtAlloc.Realm().Interrupted())

	// MaxResultNodes rollback on hostNode give-up must not cause false ErrResultTooLarge.
	rtNodes := moejs.NewRuntime(moejs.Options{MaxResultNodes: 10})
	hostVal, err := rtNodes.FromGo(map[string]any{
		"a": []any{1, 2, 3, 4, 5},
		"z": map[string]any{"toJSON": "x"},
	})
	require.NoError(t, err)
	got, err := rtNodes.AppendJSON(nil, hostVal)
	require.NoError(t, err)
	assert.Equal(t, `{"a":[1,2,3,4,5],"z":{"toJSON":"x"}}`, string(got))

	// A tighter node limit must still enforce ErrResultTooLarge.
	rtNodesTight := moejs.NewRuntime(moejs.Options{MaxResultNodes: 5})
	hostVal2, err := rtNodesTight.FromGo(map[string]any{
		"a": []any{1, 2, 3, 4, 5},
		"z": map[string]any{"toJSON": "x"},
	})
	require.NoError(t, err)
	_, err = rtNodesTight.AppendJSON(nil, hostVal2)
	require.ErrorIs(t, err, moejs.ErrResultTooLarge)
}

func TestMoEJSStringLazyPassThrough(t *testing.T) {
	mod, err := moejs.Compile("lazy.js", `
export function passthrough(s) {
	return { len: s.length, same: s === s, text: s };
}
export function search(s, ndl) {
	return [s.indexOf(ndl), s.lastIndexOf(ndl), s.includes(ndl)];
}
`)
	require.NoError(t, err)
	rt := moejs.NewRuntime(moejs.Options{})
	require.NoError(t, rt.Load(mod))

	hPass, err := mod.Hook("passthrough")
	require.NoError(t, err)
	hSearch, err := mod.Hook("search")
	require.NoError(t, err)

	big := strings.Repeat("你好世界😀", 20_000) // > 64 KiB UTF-8
	v := moejs.String(big)
	res, err := rt.Call(hPass, v)
	require.NoError(t, err)
	out, err := rt.ToGo(res)
	require.NoError(t, err)
	m := out.(map[string]any)
	assert.Equal(t, int64(20_000*6), m["len"])
	assert.Equal(t, true, m["same"])
	gotText := m["text"].(string)
	assert.Equal(t, big, gotText)
	assert.Equal(t, unsafe.StringData(big), unsafe.StringData(gotText), "valid UTF-8 round-trips zero-copy")

	// AppendJSON on the returned object matches exactly.
	jsonOut, err := rt.AppendJSON(nil, res)
	require.NoError(t, err)
	assert.Equal(t, `{"len":120000,"same":true,"text":"`+big+`"}`, string(jsonOut))

	// Searching triggers decoding cleanly and returns exact indices.
	sr, err := rt.Call(hSearch, v, moejs.String("😀你好"))
	require.NoError(t, err)
	sOut, err := rt.ToGo(sr)
	require.NoError(t, err)
	assert.Equal(t, []any{int64(4), int64(19_999*6 - 2), true}, sOut)
}
