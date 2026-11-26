package moejs_test

import (
	"strings"
	"testing"

	"github.com/Yachiiiiyo/moejs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAllocLimitErrorCapturesJSStack(t *testing.T) {
	src := `
function innerBomb() {
  const arr = [];
  for (let i = 0; ; i++) {
    arr.push({ idx: i, data: "abcdefgh" });
  }
}
function outerCaller() {
  return innerBomb();
}
outerCaller();
`
	s, err := moejs.CompileScript("bomb.js", src)
	require.NoError(t, err)

	rt := moejs.NewRuntime(moejs.Options{MaxAllocBytes: 256 << 10})
	_, err = rt.RunScript(s)
	require.ErrorIs(t, err, moejs.ErrAllocLimit)

	var lim *moejs.AllocLimitError
	require.ErrorAs(t, err, &lim)
	assert.Contains(t, lim.Error(), "moejs: allocation budget exceeded")
	assert.NotEmpty(t, lim.Stack)
	assert.Contains(t, lim.Stack, "innerBomb")
	assert.Contains(t, lim.Stack, "outerCaller")
	assert.Contains(t, lim.Stack, "bomb.js:5:")
	assert.Contains(t, lim.Stack, "bomb.js:9:")

	// When no JS is running (e.g. ParseJSON), Stack must be empty.
	rt2 := moejs.NewRuntime(moejs.Options{MaxAllocBytes: 4 << 10})
	bigJSON := `"` + strings.Repeat(`\u0041`, 4096) + `"`
	_, err = rt2.ParseJSON([]byte(bigJSON))
	require.ErrorIs(t, err, moejs.ErrAllocLimit)
	var lim2 *moejs.AllocLimitError
	require.ErrorAs(t, err, &lim2)
	assert.Empty(t, lim2.Stack)
}

func TestLiveHeapLeakGuardModuleAndPooling(t *testing.T) {
	// Plugin with module-level cross-call leak (lives in rt.env).
	leakMod := mustModule(t, `
const leak = [];
export function handle(i) {
  leak.push("x".repeat(4096) + i);
  return leak.length;
}
`)
	rt := moejs.NewRuntime(moejs.Options{MaxLiveBytes: 64 << 10})
	require.NoError(t, rt.Load(leakMod))
	handle := mustHook(t, leakMod, "handle")

	baseLive := rt.MeasureLive()
	assert.Greater(t, baseLive, int64(0))
	assert.Less(t, baseLive, int64(64<<10))
	require.NoError(t, rt.CheckLiveLimit())

	var limitErr error
	for i := range 40 {
		_, err := rt.Call(handle, moejs.Int(int64(i)))
		require.NoError(t, err)
		rt.ReleaseCallData()
		if err := rt.CheckLiveLimit(); err != nil {
			limitErr = err
			break
		}
	}
	require.ErrorIs(t, limitErr, moejs.ErrLiveLimit)
	var le *moejs.LiveLimitError
	require.ErrorAs(t, limitErr, &le)
	assert.Equal(t, int64(64<<10), le.Limit)
	assert.Greater(t, le.Live, le.Limit)
	assert.Equal(t, le.Live, rt.Stats().LiveBytes)
	assert.False(t, rt.Realm().Interrupted())

	// Plugin with large temporary allocations but zero retained leak must stay under MaxLiveBytes.
	cleanMod := mustModule(t, `
export function handle(i) {
  let tmp = "y".repeat(256 * 1024);
  return tmp.length + i;
}
`)
	rtClean := moejs.NewRuntime(moejs.Options{MaxLiveBytes: 64 << 10})
	require.NoError(t, rtClean.Load(cleanMod))
	cleanHook := mustHook(t, cleanMod, "handle")
	for i := range 10 {
		v, err := rtClean.Call(cleanHook, moejs.Int(int64(i)))
		require.NoError(t, err)
		n, err := rtClean.ToGo(v)
		require.NoError(t, err)
		assert.Equal(t, int64(256*1024+i), n)
		rtClean.ReleaseCallData()
		require.NoError(t, rtClean.CheckLiveLimit())
	}

	// Suspended generator holding a large local buffer in its saved frame must be measured.
	genMod := mustModule(t, `
function* holder() {
  const buf = new Uint8Array(256 * 1024);
  yield 1;
  return buf.length;
}
let g;
export function start() { g = holder(); return g.next().value; }
export function finish() { const r = g.next().value; g = null; return r; }
`)
	rtGen := moejs.NewRuntime(moejs.Options{MaxLiveBytes: 64 << 10})
	require.NoError(t, rtGen.Load(genMod))
	_, err := rtGen.Call(mustHook(t, genMod, "start"))
	require.NoError(t, err)
	rtGen.ReleaseCallData()
	require.ErrorIs(t, rtGen.CheckLiveLimit(), moejs.ErrLiveLimit)
	_, err = rtGen.Call(mustHook(t, genMod, "finish"))
	require.NoError(t, err)
	rtGen.ReleaseCallData()
	require.NoError(t, rtGen.CheckLiveLimit())

	// Module-level WeakMap with ephemeral keys must NOT trigger live limit.
	wmMod := mustModule(t, `
const wm = new WeakMap();
export function handle() {
  const k = {};
  wm.set(k, new Uint8Array(256 * 1024));
  return wm.has(k);
}
`)
	rtWM := moejs.NewRuntime(moejs.Options{MaxLiveBytes: 64 << 10})
	require.NoError(t, rtWM.Load(wmMod))
	wmHook := mustHook(t, wmMod, "handle")
	for range 5 {
		_, err := rtWM.Call(wmHook)
		require.NoError(t, err)
		rtWM.ReleaseCallData()
		require.NoError(t, rtWM.CheckLiveLimit())
	}

	// Linked module graph leak (leaked array lives in imported dependency module).
	dep, err := moejs.Compile("dep.js", `
const cache = [];
export function store(s) { cache.push(s); return cache.length; }
`)
	require.NoError(t, err)
	entry, err := moejs.Compile("entry.js", `
import { store } from "./dep.js";
export function run() { return store("z".repeat(100 * 1024)); }
`)
	require.NoError(t, err)
	linked, err := moejs.Link(entry, func(_ moejs.Referrer, spec string) (*moejs.Module, error) {
		require.Equal(t, "./dep.js", spec)
		return dep, nil
	})
	require.NoError(t, err)
	rtGraph := moejs.NewRuntime(moejs.Options{MaxLiveBytes: 64 << 10})
	require.NoError(t, rtGraph.Load(linked))
	_, err = rtGraph.Call(mustHook(t, linked, "run"))
	require.NoError(t, err)
	rtGraph.ReleaseCallData()
	require.ErrorIs(t, rtGraph.CheckLiveLimit(), moejs.ErrLiveLimit)
}

func TestMaxResultNodesNodeBombs(t *testing.T) {
	// Node-bomb payload: small in JSON bytes (~6 KB), huge in node count (2001 nodes).
	rt := moejs.NewRuntime(moejs.Options{MaxResultNodes: 500})
	v, err := rt.RunScript(allocScript(t, `const e = {}; Array(2000).fill(e)`))
	require.NoError(t, err)

	_, err = rt.ToGo(v)
	require.ErrorIs(t, err, moejs.ErrResultTooLarge)

	var dst []any
	err = rt.Unmarshal(v, &dst)
	require.ErrorIs(t, err, moejs.ErrResultTooLarge)
	assert.Nil(t, dst)

	_, err = rt.AppendJSON(nil, v)
	require.ErrorIs(t, err, moejs.ErrResultTooLarge)

	var into []map[string]any
	err = rt.ToGoInto(v, &into)
	require.ErrorIs(t, err, moejs.ErrResultTooLarge)
	assert.Empty(t, into)

	// Runtime must not be interrupted and smaller exports succeed.
	assert.False(t, rt.Realm().Interrupted())
	small, err := rt.RunScript(allocScript(t, `[{a: 1}, {b: 2}]`))
	require.NoError(t, err)
	out, err := rt.ToGo(small)
	require.NoError(t, err)
	assert.Len(t, out, 2)
	b, err := rt.AppendJSON(nil, small)
	require.NoError(t, err)
	assert.Equal(t, `[{"a":1},{"b":2}]`, string(b))
	var okDst []map[string]int
	require.NoError(t, rt.Unmarshal(small, &okDst))
	assert.Len(t, okDst, 2)
	var okInto []map[string]int
	require.NoError(t, rt.ToGoInto(small, &okInto))
	assert.Len(t, okInto, 2)

	// Nested empty array bomb (600 levels deep, tiny JSON bytes).
	nested, err := rt.RunScript(allocScript(t, `let x = []; for (let i = 0; i < 600; i++) x = [x]; x`))
	require.NoError(t, err)
	_, err = rt.ToGo(nested)
	require.ErrorIs(t, err, moejs.ErrResultTooLarge)
	_, err = rt.AppendJSON(nil, nested)
	require.ErrorIs(t, err, moejs.ErrResultTooLarge)
	var nestedDst any
	require.ErrorIs(t, rt.Unmarshal(nested, &nestedDst), moejs.ErrResultTooLarge)
	require.ErrorIs(t, rt.ToGoInto(nested, &nestedDst), moejs.ErrResultTooLarge)

	// Unmodified host placeholder bomb returned straight back.
	hostSlice := make([]any, 600)
	for i := range hostSlice {
		hostSlice[i] = map[string]any{}
	}
	hv, err := rt.FromGo(hostSlice)
	require.NoError(t, err)
	_, err = rt.ToGo(hv)
	require.ErrorIs(t, err, moejs.ErrResultTooLarge)
	_, err = rt.AppendJSON(nil, hv)
	require.ErrorIs(t, err, moejs.ErrResultTooLarge)
	var hostDst []any
	require.ErrorIs(t, rt.Unmarshal(hv, &hostDst), moejs.ErrResultTooLarge)
	require.ErrorIs(t, rt.ToGoInto(hv, &hostDst), moejs.ErrResultTooLarge)
}

func TestRuntimeStats(t *testing.T) {
	rt := moejs.NewRuntime(moejs.Options{MaxAllocBytes: 512 << 10})
	s0 := rt.Stats()
	assert.Zero(t, s0.AllocatedBytes)
	assert.Zero(t, s0.LiveBytes)
	assert.Zero(t, s0.AllocLimitHits)
	assert.Zero(t, s0.Interrupts)
	assert.Zero(t, s0.PendingJobs)

	var seenPending int
	require.NoError(t, rt.SetGlobal("checkPending", moejs.NativeFunc(func(*moejs.Realm, moejs.Value, []moejs.Value) (moejs.Value, error) {
		seenPending = rt.Stats().PendingJobs
		return moejs.Undefined(), nil
	})))

	mod := mustModule(t, `
export function work(o) {
  queueMicrotask(() => {});
  queueMicrotask(() => {});
  checkPending();
  return o.x + 1;
}
export function blow() {
  const a = [];
  for (;;) a.push({});
}
`)
	require.NoError(t, rt.Load(mod))
	arg, err := rt.FromGo(map[string]any{"x": 41})
	require.NoError(t, err)
	_, err = rt.Call(mustHook(t, mod, "work"), arg)
	require.NoError(t, err)
	assert.Equal(t, 2, seenPending)

	s1 := rt.Stats()
	assert.Greater(t, s1.AllocatedBytes, int64(0))
	assert.Zero(t, s1.LiveBytes, "MeasureLive not called yet")
	assert.Zero(t, s1.AllocLimitHits)
	assert.Greater(t, s1.ICEntries, 0)
	assert.Zero(t, s1.PendingJobs)
	assert.Greater(t, s1.RegisterStackBytes, int64(0))

	live := rt.MeasureLive()
	assert.Equal(t, live, rt.Stats().LiveBytes)

	_, err = rt.Call(mustHook(t, mod, "blow"))
	require.ErrorIs(t, err, moejs.ErrAllocLimit)
	s2 := rt.Stats()
	assert.Equal(t, int64(1), s2.AllocLimitHits)
	assert.GreaterOrEqual(t, s2.Interrupts, int64(1))

	beforeInt := s2.Interrupts
	rt.Interrupt("host-stop")
	rt.ClearInterrupt()
	assert.Equal(t, beforeInt+1, rt.Stats().Interrupts)
}

func TestMaxCallDepthAndStackGrowthBudget(t *testing.T) {
	recMod := mustModule(t, `
export function rec(n) {
  if (n <= 0) return 0;
  return 1 + rec(n - 1);
}
`)
	// Lower cap (30).
	rtLow := moejs.NewRuntime(moejs.Options{MaxCallDepth: 30})
	require.NoError(t, rtLow.Load(recMod))
	recHook := mustHook(t, recMod, "rec")

	v, err := rtLow.Call(recHook, moejs.Int(20))
	require.NoError(t, err)
	got, err := rtLow.ToGo(v)
	require.NoError(t, err)
	assert.Equal(t, int64(20), got)

	_, err = rtLow.Call(recHook, moejs.Int(40))
	require.ErrorContains(t, err, "Maximum call stack size exceeded")

	// Higher cap (800 > default 512).
	rtHigh := moejs.NewRuntime(moejs.Options{MaxCallDepth: 800})
	require.NoError(t, rtHigh.Load(recMod))
	v, err = rtHigh.Call(recHook, moejs.Int(650))
	require.NoError(t, err)
	got, err = rtHigh.ToGo(v)
	require.NoError(t, err)
	assert.Equal(t, int64(650), got)

	_, err = rtHigh.Call(recHook, moejs.Int(850))
	require.ErrorContains(t, err, "Maximum call stack size exceeded")

	// Deep recursion with many locals must charge register stack growth cleanly
	// against MaxAllocBytes instead of panicking or overflowing budget.
	var sb strings.Builder
	sb.WriteString("export function deepLocals(n) {\n")
	for i := range 64 {
		sb.WriteString("  let local_")
		sb.WriteByte(byte('a' + i/26))
		sb.WriteByte(byte('a' + i%26))
		sb.WriteString(" = n;\n")
	}
	sb.WriteString("  if (n <= 0) return local_aa;\n  return deepLocals(n - 1) + local_aa;\n}\n")
	heavyMod := mustModule(t, sb.String())

	rtBudget := moejs.NewRuntime(moejs.Options{
		MaxCallDepth:  2000,
		MaxAllocBytes: 64 << 10,
	})
	require.NoError(t, rtBudget.Load(heavyMod))
	_, err = rtBudget.Call(mustHook(t, heavyMod, "deepLocals"), moejs.Int(1500))
	require.ErrorIs(t, err, moejs.ErrAllocLimit)
	var lim *moejs.AllocLimitError
	require.ErrorAs(t, err, &lim)
	assert.Contains(t, lim.Stack, "deepLocals")
	assert.False(t, rtBudget.Realm().Interrupted())

	// Deep recursion with a very small budget also stops cleanly when frames/stack grow.
	rtTiny := moejs.NewRuntime(moejs.Options{
		MaxCallDepth:  2000,
		MaxAllocBytes: 12 << 10,
	})
	require.NoError(t, rtTiny.Load(recMod))
	_, err = rtTiny.Call(recHook, moejs.Int(1500))
	require.ErrorIs(t, err, moejs.ErrAllocLimit)
	assert.False(t, rtTiny.Realm().Interrupted())
}
