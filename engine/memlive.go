package engine

import (
	"reflect"
	"unsafe"
)

// Live heap measurement and cross-call leak guard.
//
// MeasureLive walks the JavaScript object graph reachable from a realm's roots
// iteratively (explicit work stacks, zero Go recursion risk), deduplicating
// visited pointers, skipping shared frozen intrinsics, shared shapes, and
// compiled bytecode templates, and resolving WeakMap ephemeron liveness so
// values are counted only when both the WeakMap and the key are reachable.
//
// The walk is strictly read-only: it never materializes host placeholders,
// never flattens ropes, never runs getters or proxy traps, and periodically
// checks the realm's interrupt flag so a concurrent interrupt stops it cleanly.

// MeasureLive walks the live JS graph reachable from r's roots and returns a
// conservative estimate in bytes of realm-owned memory currently retained.
// It updates the realm's last measured live-bytes telemetry (Stats.LiveBytes)
// when the walk completes without interruption.
func (r *Realm) MeasureLive() int64 {
	return r.MeasureLiveWith(nil)
}

// MeasureLiveWith is MeasureLive including an optional top-level ModuleEnv
// (such as a Runtime's loaded module environment) and optional extra root
// values (such as a host's active argument stack).
func (r *Realm) MeasureLiveWith(env *ModuleEnv, extraRoots ...Value) int64 {
	live, _ := r.measureLiveWith(env, extraRoots)
	return live
}

func (r *Realm) measureLiveWith(env *ModuleEnv, extraRoots []Value) (int64, bool) {
	w := newLiveWalker(r)
	w.seed(env, extraRoots)
	w.drain()
	if !w.stop {
		r.lazyState().lastLive = w.total
	}
	return w.total, w.stop
}

// MaxLiveBytes returns the configured live heap threshold (0 if unlimited).
func (r *Realm) MaxLiveBytes() int64 {
	if r.lazy == nil {
		return 0
	}
	return r.lazy.maxLiveBytes
}

// SetMaxLiveBytes sets the live heap threshold checked by CheckLiveLimit.
// Zero or a negative value disables the limit.
func (r *Realm) SetMaxLiveBytes(n int64) {
	if n <= 0 {
		if r.lazy != nil {
			r.lazy.maxLiveBytes = 0
		}
		return
	}
	r.lazyState().maxLiveBytes = n
}

// CheckLiveLimit measures the realm's live heap when MaxLiveBytes > 0 and
// returns *LiveLimitError (matching ErrLiveLimit) if the live size exceeds the
// limit, or *InterruptedError if the walk was aborted early by a pending
// interrupt before exceeding the limit. It never returns a false-negative nil
// on a truncated walk, and does not itself interrupt the realm or panic.
func (r *Realm) CheckLiveLimit() error {
	return r.CheckLiveLimitWith(nil)
}

// CheckLiveLimitWith is CheckLiveLimit including an optional loaded ModuleEnv
// and extra root values.
func (r *Realm) CheckLiveLimitWith(env *ModuleEnv, extraRoots ...Value) error {
	limit := r.MaxLiveBytes()
	if limit <= 0 {
		return nil
	}
	for range 2 {
		live, stopped := r.measureLiveWith(env, extraRoots)
		if live > limit {
			return &LiveLimitError{Limit: limit, Live: live}
		}
		if !stopped {
			return nil
		}
		if err := r.CheckInterrupt(); err != nil {
			return err
		}
		// Interrupt cleared concurrently right after stopping the walk; retry
		// once so we do not return a false-negative nil on a truncated sum.
	}
	if err := r.CheckInterrupt(); err != nil {
		return err
	}
	return &InterruptedError{}
}

// hostContainerKey uniquely identifies a Go map or slice backing array visited
// during MeasureLive so cyclic Go containers terminate and shared DAGs are not
// exponentially over-counted.
type hostContainerKey struct {
	kind uint8
	ptr  uintptr
}

const (
	hostKindMapAny uint8 = 1 + iota
	hostKindSliceAny
	hostKindMapStr
	hostKindSliceStr
	hostKindMapStrSlice
	hostKindSliceMaps
	hostKindBytes
)

type liveWalker struct {
	r     *Realm
	total int64
	work  int
	stop  bool

	// Deduplication sets.
	seenObj     map[*Object]struct{}
	seenEnv     map[*Env]struct{}
	seenStr     map[*String]struct{}
	seenBuf     map[*arrayBuffer]struct{}
	seenShape   map[*Shape]struct{}
	seenBigInt  map[*BigInt]struct{}
	seenSym     map[*Symbol]struct{}
	seenColl    map[*collTable]struct{}
	seenAcc     map[*Accessor]struct{}
	seenReact   map[*promiseReaction]struct{}
	seenCombine map[*combineState]struct{}
	seenMod     map[*moduleInstance]struct{}
	seenDyn     map[*dynRoot]struct{}
	seenHost    map[hostContainerKey]int // map -> 0; slice -> max length already walked

	// Explicit iterative work stacks (zero Go recursion).
	objStack   []*Object
	envStack   []*Env
	strStack   []*String
	shapeStack []*Shape
	hostStack  []any

	// Ephemeron tracking for WeakMap: values stored on reachable keys wait in
	// pendingWeak until their owning WeakMap is also reached.
	liveWeakMaps map[*weakColl]struct{}
	pendingWeak  map[*weakColl][]Value
}

func newLiveWalker(r *Realm) *liveWalker {
	return &liveWalker{
		r:         r,
		seenObj:   make(map[*Object]struct{}, 32),
		seenEnv:   make(map[*Env]struct{}, 8),
		seenStr:   make(map[*String]struct{}, 32),
		seenBuf:   make(map[*arrayBuffer]struct{}, 4),
		seenShape: make(map[*Shape]struct{}, 16),
	}
}

func (w *liveWalker) tick() bool {
	w.work++
	if w.work&4095 == 0 && w.r.interruptFlag.Load() != 0 {
		w.stop = true
		return false
	}
	return true
}

func (w *liveWalker) seed(env *ModuleEnv, extraRoots []Value) {
	r := w.r

	// Interpreter register stack and frame table buffers.
	st := &r.interp
	w.total += int64(cap(st.stack)) * allocValue
	w.total += int64(cap(st.frames)) * int64(unsafe.Sizeof(frameInfo{}))
	sp := min(st.sp, len(st.stack))
	for i := range sp {
		w.markValue(st.stack[i])
	}
	nf := min(st.nframes, len(st.frames))
	for i := range nf {
		w.markObj(st.frames[i].fn)
	}

	// Global object, active newTarget, loaded module env, and extra host roots.
	w.markObj(r.Global)
	w.markObj(r.newTarget)
	if env != nil {
		w.markEnv(env.Env)
	}
	for _, v := range extraRoots {
		w.markValue(v)
	}

	// Realm-local root shapes (shared shapes are filtered out by markShape).
	w.markShape(r.plainRoot)
	w.markShape(r.nullProtoRoot)
	w.markShape(r.arrayRoot)
	w.markShape(r.funcShape)
	for _, sh := range r.rootShapes {
		w.markShape(sh)
	}

	// RegExp last match subject (if retained).
	if r.regexps != nil {
		w.markStr(r.regexps.lastS)
	}

	// Lazy realm state roots.
	if lz := r.lazy; lz != nil {
		if lex := lz.lex; lex != nil {
			w.total += 48 + int64(len(lex.index))*32 + int64(cap(lex.slots))*allocValue + int64(cap(lex.consts))
			for _, v := range lex.slots {
				w.markValue(v)
			}
		}
		if j := lz.jobs; j != nil {
			w.total += 64 + int64(cap(j.kept))*allocValue + int64(cap(j.queue))*int64(unsafe.Sizeof(job{}))
			for _, v := range j.kept {
				w.markValue(v)
			}
			for i := j.head; i < len(j.queue); i++ {
				jb := &j.queue[i]
				w.markObj(jb.fn)
				w.markObj(jb.promise)
				w.markValue(jb.arg)
				w.markReaction(jb.reaction)
			}
		}
		if len(lz.templates) > 0 {
			w.total += int64(cap(lz.templates)) * 8
			for _, o := range lz.templates {
				w.markObj(o)
			}
		}
		if len(lz.joins) > 0 {
			w.total += int64(cap(lz.joins)) * 8
			for _, o := range lz.joins {
				w.markObj(o)
			}
		}
		if st := lz.statics; st != nil {
			w.total += 48 + int64(cap(st.m))*8
			w.markStr(st.s)
		}
		if mm := lz.modules; mm != nil {
			for _, m := range mm.instances {
				w.markModuleInstance(m)
			}
			if len(mm.refs) > 0 {
				w.total += int64(len(mm.refs)) * 32
				for _, ref := range mm.refs {
					if ref != nil {
						w.markObj(ref.meta)
					}
				}
			}
		}
		if ds := lz.dyn; ds != nil {
			w.total += 96 + int64(cap(ds.held))*8
			for k, d := range ds.evals {
				w.total += 64 + int64(len(k.src))
				w.markDynRoot(d)
			}
			for k, d := range ds.funcs {
				w.total += 80 + int64(len(k.params)) + int64(len(k.body))
				w.markDynRoot(d)
			}
			for _, d := range ds.held {
				w.markDynRoot(d)
			}
		}
		w.markShape(lz.argumentsShape)
		w.markShape(lz.mappedShape)
	}
}

func (w *liveWalker) drain() {
	for !w.stop {
		switch {
		case len(w.objStack) > 0:
			n := len(w.objStack) - 1
			o := w.objStack[n]
			w.objStack[n] = nil
			w.objStack = w.objStack[:n]
			w.visitObj(o)
		case len(w.envStack) > 0:
			n := len(w.envStack) - 1
			e := w.envStack[n]
			w.envStack[n] = nil
			w.envStack = w.envStack[:n]
			w.visitEnv(e)
		case len(w.strStack) > 0:
			n := len(w.strStack) - 1
			s := w.strStack[n]
			w.strStack[n] = nil
			w.strStack = w.strStack[:n]
			w.visitStr(s)
		case len(w.shapeStack) > 0:
			n := len(w.shapeStack) - 1
			sh := w.shapeStack[n]
			w.shapeStack[n] = nil
			w.shapeStack = w.shapeStack[:n]
			w.visitShape(sh)
		case len(w.hostStack) > 0:
			n := len(w.hostStack) - 1
			hv := w.hostStack[n]
			w.hostStack[n] = nil
			w.hostStack = w.hostStack[:n]
			w.visitHost(hv)
		default:
			return
		}
	}
}

func (w *liveWalker) markObj(o *Object) {
	if o == nil || o.flags&flagShared != 0 {
		return
	}
	if _, seen := w.seenObj[o]; seen {
		return
	}
	w.seenObj[o] = struct{}{}
	w.objStack = append(w.objStack, o)
}

func (w *liveWalker) markEnv(e *Env) {
	if e == nil {
		return
	}
	if _, seen := w.seenEnv[e]; seen {
		return
	}
	w.seenEnv[e] = struct{}{}
	w.envStack = append(w.envStack, e)
}

func (w *liveWalker) markStr(s *String) {
	if s == nil || s == emptyString || isStaticAtom(s) {
		return
	}
	if _, seen := w.seenStr[s]; seen {
		return
	}
	w.seenStr[s] = struct{}{}
	w.strStack = append(w.strStack, s)
}

func (w *liveWalker) markShape(sh *Shape) {
	if sh == nil || sh.shared {
		return
	}
	if _, seen := w.seenShape[sh]; seen {
		return
	}
	w.seenShape[sh] = struct{}{}
	w.shapeStack = append(w.shapeStack, sh)
}

func (w *liveWalker) markBuffer(ab *arrayBuffer) {
	if ab == nil {
		return
	}
	if _, seen := w.seenBuf[ab]; seen {
		return
	}
	w.seenBuf[ab] = struct{}{}
	w.total += allocBufferBase
	if !ab.detached {
		w.total += int64(cap(ab.data))
	}
}

func (w *liveWalker) markBigInt(b *BigInt) {
	if b == nil {
		return
	}
	if w.seenBigInt == nil {
		w.seenBigInt = make(map[*BigInt]struct{}, 4)
	}
	if _, seen := w.seenBigInt[b]; seen {
		return
	}
	w.seenBigInt[b] = struct{}{}
	w.total += allocBigIntBase + int64(len(b.v.Bits()))*allocBigIntWord
}

func (w *liveWalker) markSym(sym *Symbol) {
	if sym == nil || sym.wellKnown {
		return
	}
	if w.seenSym == nil {
		w.seenSym = make(map[*Symbol]struct{}, 4)
	}
	if _, seen := w.seenSym[sym]; seen {
		return
	}
	w.seenSym[sym] = struct{}{}
	w.total += 40
	w.markStr(sym.description)
	if sym.weak != nil {
		w.visitWeakSide(sym.weak)
	}
}

func (w *liveWalker) markAccessor(a *Accessor) {
	if a == nil {
		return
	}
	if w.seenAcc == nil {
		w.seenAcc = make(map[*Accessor]struct{}, 4)
	}
	if _, seen := w.seenAcc[a]; seen {
		return
	}
	w.seenAcc[a] = struct{}{}
	w.total += 16
	w.markObj(a.Get)
	w.markObj(a.Set)
}

func (w *liveWalker) markKey(k PropertyKey) {
	switch {
	case k.IsString():
		w.markStr(k.String())
	case k.IsSymbol():
		w.markSym(k.Symbol())
	case k.IsPrivate():
		if p := k.v.asPrivate(); p != nil {
			w.markStr(p.desc)
		}
	}
}

func (w *liveWalker) markValue(v Value) {
	switch {
	case v.IsObject():
		w.markObj(v.AsObject())
	case v.IsString():
		w.markStr(v.AsString())
	case v.IsBigInt():
		w.markBigInt(v.AsBigInt())
	case v.IsSymbol():
		w.markSym(v.AsSymbol())
	case v.isAccessor():
		w.markAccessor(v.asAccessor())
	case v.isImportRef():
		if slot := v.importTarget(); slot != nil {
			w.markValue(*slot)
		}
	case v.isPrivate():
		if p := v.asPrivate(); p != nil {
			w.markStr(p.desc)
		}
	}
}

func (w *liveWalker) markDynRoot(d *dynRoot) {
	if d == nil {
		return
	}
	if w.seenDyn == nil {
		w.seenDyn = make(map[*dynRoot]struct{}, 4)
	}
	if _, seen := w.seenDyn[d]; seen {
		return
	}
	w.seenDyn[d] = struct{}{}
	w.total += 160 + int64(cap(d.bound))*16 + int64(cap(d.fds))*8
	if d.code != nil {
		w.total += int64(len(d.code.Code)) * 4
	}
	if d.ref != nil {
		w.markObj(d.ref.meta)
	}
	// Walk the realm-private funcMeta tree iteratively (holds constants, keys,
	// names, and tagged-template objects).
	stack := []*funcMeta{&d.funcMeta}
	for len(stack) > 0 {
		if !w.tick() {
			return
		}
		n := len(stack) - 1
		m := stack[n]
		stack = stack[:n]
		w.total += 96 + int64(cap(m.consts))*allocValue + int64(cap(m.keys))*allocValue + int64(cap(m.names))*8
		w.markStr(m.name)
		for _, v := range m.consts {
			w.markValue(v)
		}
		for _, k := range m.keys {
			w.markKey(k)
		}
		for _, s := range m.names {
			w.markStr(s)
		}
		for _, ch := range m.children {
			if ch != nil {
				stack = append(stack, ch)
			}
		}
	}
	for _, fd := range d.fds {
		if fd != nil {
			w.visitFuncData(fd)
		}
	}
}

func (w *liveWalker) visitFuncData(x *FunctionData) {
	w.markEnv(x.env)
	w.markValue(x.thisValue)
	w.markStr(x.name)
	// Compiled bytecode templates (x.code, x.meta) are shared/static and skipped.
	switch d := x.data.(type) {
	case *boundFunc:
		w.markObj(d.target)
		w.total += int64(cap(d.args)) * allocValue
		for _, a := range d.args {
			w.markValue(a)
		}
	case *Object:
		w.markObj(d)
	case *proxyData:
		w.markObj(d.target)
		w.markObj(d.handler)
	case *resolvingFns:
		w.markObj(d.promise)
	case *capabilityExecutor:
		w.markValue(d.resolve)
		w.markValue(d.reject)
	case *finallyData:
		w.markObj(d.onFinally)
		w.markObj(d.c)
	case *Value:
		w.markValue(*d)
	case *combineElement:
		w.markCombineState(d.state)
	}
}

func (w *liveWalker) markModuleInstance(m *moduleInstance) {
	if m == nil {
		return
	}
	if w.seenMod == nil {
		w.seenMod = make(map[*moduleInstance]struct{}, 4)
	}
	if _, seen := w.seenMod[m]; seen {
		return
	}
	w.seenMod[m] = struct{}{}
	w.total += 128
	w.markObj(m.fn)
	w.markEnv(m.env)
	w.markValue(m.ns)
	w.markObj(m.capability)
	w.markObj(m.body)
}

func (w *liveWalker) markGenFrame(g *genFrame) {
	if g == nil {
		return
	}
	w.total += allocFrameBase + int64(cap(g.regs))*allocValue
	w.markObj(g.fn)
	w.markEnv(g.env)
	w.markValue(g.this)
	w.markValue(g.out)
	for _, v := range g.regs {
		w.markValue(v)
	}
}

func (w *liveWalker) markReaction(re *promiseReaction) {
	if re == nil {
		return
	}
	if w.seenReact == nil {
		w.seenReact = make(map[*promiseReaction]struct{}, 8)
	}
	for cur := re; cur != nil; cur = cur.next {
		if _, seen := w.seenReact[cur]; seen {
			break
		}
		if !w.tick() {
			return
		}
		w.seenReact[cur] = struct{}{}
		w.total += 64
		w.markObj(cur.cap.promise)
		w.markObj(cur.cap.resolve)
		w.markObj(cur.cap.reject)
		w.markObj(cur.onFulfilled)
		w.markObj(cur.onRejected)
		switch rx := cur.reactor.(type) {
		case *asyncFunction:
			w.markObj(&rx.obj)
		case *asyncGenerator:
			w.markObj(&rx.obj)
		case *moduleInstance:
			w.markModuleInstance(rx)
		case *fromAsync:
			w.total += 128
			w.markObj(rx.promise)
			w.markObj(rx.mapper)
			w.markValue(rx.thisArg)
			w.markObj(rx.a)
			w.markValue(rx.it)
			w.markValue(rx.next)
			w.markObj(rx.arrayLike)
		case *dynamicImport:
			w.total += 128
			w.markObj(rx.promise)
			w.markStr(rx.specifier)
		case *asyncFromSyncStep:
			w.total += 64
			w.markObj(rx.promise)
			if rx.sync != nil {
				w.markValue(rx.sync.it)
				w.markValue(rx.sync.next)
			}
		}
	}
}

func (w *liveWalker) markCombineState(cs *combineState) {
	if cs == nil {
		return
	}
	if w.seenCombine == nil {
		w.seenCombine = make(map[*combineState]struct{}, 4)
	}
	if _, seen := w.seenCombine[cs]; seen {
		return
	}
	w.seenCombine[cs] = struct{}{}
	w.total += 64 + int64(cap(cs.values))*allocValue
	w.markObj(cs.cap.promise)
	w.markObj(cs.cap.resolve)
	w.markObj(cs.cap.reject)
	for _, v := range cs.values {
		w.markValue(v)
	}
}

func (w *liveWalker) markCollTable(t *collTable) {
	if t == nil {
		return
	}
	if w.seenColl == nil {
		w.seenColl = make(map[*collTable]struct{}, 8)
	}
	for cur := t; cur != nil; cur = cur.next {
		if _, seen := w.seenColl[cur]; seen {
			break
		}
		if !w.tick() {
			return
		}
		w.seenColl[cur] = struct{}{}
		w.total += 64 + int64(cap(cur.entries))*int64(unsafe.Sizeof(collEntry{})) +
			int64(cap(cur.buckets))*4 + int64(cap(cur.removed))*4
		for i := range cur.entries {
			e := &cur.entries[i]
			if !e.key.IsHole() {
				w.markValue(e.key)
				w.markValue(e.value)
			}
		}
	}
}

// visitWeakSide handles WeakMap/WeakSet entries attached to a reachable key.
// For a WeakMap whose *weakColl is already live, the value is marked right
// away; otherwise it waits in pendingWeak until that WeakMap is reached.
func (w *liveWalker) visitWeakSide(ws *weakSide) {
	w.total += 24 + int64(cap(ws.entries))*int64(unsafe.Sizeof(weakEntry{}))
	for i := range ws.entries {
		owner := ws.entries[i].owner.Value()
		if owner == nil {
			continue
		}
		val := ws.entries[i].value
		if _, live := w.liveWeakMaps[owner]; live {
			w.total += allocMapEntry
			w.markValue(val)
			continue
		}
		if w.pendingWeak == nil {
			w.pendingWeak = make(map[*weakColl][]Value, 4)
		}
		w.pendingWeak[owner] = append(w.pendingWeak[owner], val)
	}
}

func (w *liveWalker) visitDict(d *dictProps) {
	w.total += int64(unsafe.Sizeof(dictProps{})) + int64(len(d.index))*32 + int64(cap(d.entries))*int64(unsafe.Sizeof(dictEntry{})) + int64(len(d.sparse))*40
	for i := range d.entries {
		e := &d.entries[i]
		if e.live {
			w.markKey(e.key)
			w.markValue(e.cell.value)
		}
	}
	for _, c := range d.sparse {
		w.markValue(c.value)
	}
	if d.weak != nil {
		w.visitWeakSide(d.weak)
	}
	w.markShape(d.root)
}

func (w *liveWalker) visitObj(o *Object) {
	if !w.tick() {
		return
	}
	switch o.class {
	case ClassFunction:
		w.total += int64(unsafe.Sizeof(funcObject{}))
	case ClassArray:
		w.total += int64(unsafe.Sizeof(arrayObject{}))
	default:
		w.total += int64(unsafe.Sizeof(Object{}))
	}
	if o.extra&extraHasExt != 0 {
		w.total += int64(unsafe.Sizeof(objExt{}))
	}
	w.markShape(o.shape)
	w.markObj(o.proto)

	// Host nodes retain their underlying Go container (via o.rawInternal() on maps,
	// or o.slotPtr with slotCap == 0 on arrays before a named property is added).
	// Measure the retained Go container without materializing o. Unmaterialized
	// placeholders can still carry a dictProps (e.g., WeakMap side tables or a
	// prototype root shape), so visit it before returning.
	if o.flags&flagHostNode != 0 {
		if src := o.hostSrc(); src != nil {
			w.hostStack = append(w.hostStack, src)
		}
		if o.flags&flagHasLazy != 0 && o.shape != nil && o.shape.key == hostSentinelKey {
			if d := o.dictPtr(); d != nil {
				w.visitDict(d)
			}
			return
		}
	}

	if o.slotCap > 0 {
		w.total += int64(o.slotCap) * allocValue
		for _, v := range o.slotsSlice() {
			w.markValue(v)
		}
	}
	if elems := o.elementsSlice(); cap(elems) > 0 {
		w.total += int64(cap(elems)) * allocValue
		for _, v := range elems {
			w.markValue(v)
		}
	}
	if d := o.dictPtr(); d != nil {
		w.visitDict(d)
	}

	switch x := o.rawInternal().(type) {
	case nil, *ArrayData, *DateData, *Realm, *pendingCompile, *lazyKeys, *textDecoder:
		// Co-allocated or non-retaining internal payloads.
	case *FunctionData:
		w.visitFuncData(x)
	case *String:
		w.markStr(x)
	case *primitiveWrapper:
		w.markValue(x.value)
	case *Symbol:
		w.markSym(x)
	case *BigInt:
		w.markBigInt(x)
	case *ErrorData:
		w.markValue(x.stack)
		w.total += int64(cap(x.frames)) * int64(unsafe.Sizeof(StackFrame{}))
		for i := range x.frames {
			w.markObj(x.frames[i].Fn)
			w.markObj(x.frames[i].Recv)
		}
	case *RegExpData:
		w.markStr(x.source)
		w.markStr(x.flags)
	case *collection:
		w.markCollTable(x.t)
	case *collIterData:
		w.markCollTable(x.cur.t)
	case *weakColl:
		if o.class == ClassWeakMap {
			if w.liveWeakMaps == nil {
				w.liveWeakMaps = make(map[*weakColl]struct{}, 4)
			}
			w.liveWeakMaps[x] = struct{}{}
			if len(x.strong) > 0 {
				w.total += int64(len(x.strong)) * allocMapEntry
				for k, v := range x.strong {
					w.markValue(k)
					w.markValue(v)
				}
			}
			if pending := w.pendingWeak[x]; len(pending) > 0 {
				delete(w.pendingWeak, x)
				for _, v := range pending {
					w.total += allocMapEntry
					w.markValue(v)
				}
			}
		} else if len(x.strong) > 0 {
			w.total += int64(len(x.strong)) * 32
		}
	case *weakRefData:
		// Weak reference: does not strongly keep target alive (targets kept for
		// the current job live in r.lazy.jobs.kept, which seed already walks).
	case *arrayBuffer:
		w.markBuffer(x)
	case *typedArray:
		w.markObj(x.view.buf)
		w.markBuffer(x.view.data)
	case *dataView:
		w.markObj(x.buf)
		w.markBuffer(x.data)
	case *promiseData:
		w.markValue(x.result)
		if x.last != nil {
			w.markReaction(x.last.next)
		}
	case *genFrame:
		w.markGenFrame(x)
	case *asyncGenerator:
		w.markGenFrame(&x.g)
		w.total += int64(cap(x.queue)) * int64(unsafe.Sizeof(asyncGenRequest{}))
		for i := range x.queue {
			w.markValue(x.queue[i].value)
			w.markValue(x.queue[i].mode)
			w.markObj(x.queue[i].promise)
		}
	case *asyncFunction:
		w.markGenFrame(&x.g)
		w.markObj(x.promise)
	case *proxyData:
		w.markObj(x.target)
		w.markObj(x.handler)
	case *moduleNamespace:
		w.total += int64(cap(x.cells)) * 8
		for _, cell := range x.cells {
			if cell != nil {
				w.markValue(*cell)
			}
		}
	case *IteratorData:
		w.markValue(x.Target)
	case *regexpStringIter:
		w.markObj(x.matcher)
		w.markStr(x.s)
	case *asyncFromSyncIter:
		w.markValue(x.it)
		w.markValue(x.next)
	case *argumentsMap:
		w.markEnv(x.env)
		w.total += int64(cap(x.slots)) * 4
	case *lazyProps:
		w.total += int64(len(x.pending)) * 48
	}
}

func (w *liveWalker) visitEnv(e *Env) {
	if !w.tick() {
		return
	}
	w.total += allocEnvBase + int64(cap(e.slots))*allocValue
	w.markEnv(e.parent)
	for _, v := range e.slots {
		w.markValue(v)
	}
}

func (w *liveWalker) visitStr(s *String) {
	if !w.tick() {
		return
	}
	switch s.kind {
	case strASCII:
		w.total += int64(unsafe.Sizeof(String{})) + int64(s.n)
	case strUTF16:
		w.total += int64(unsafe.Sizeof(String{})) + int64(s.n)*2
	case strRope:
		w.total += int64(unsafe.Sizeof(String{}))
		w.markStr(s.ropeLeft())
		w.markStr(s.ropeRight())
		if flat := s.flat.Load(); flat != nil {
			w.markStr(flat)
		}
	case strLazy:
		w.total += int64(unsafe.Sizeof(String{})) + int64(s.srcLen)
		if flat := s.flat.Load(); flat != nil {
			w.markStr(flat)
		}
	default:
		w.total += int64(unsafe.Sizeof(String{})) + int64(s.n)
	}
}

func (w *liveWalker) visitShape(sh *Shape) {
	if !w.tick() {
		return
	}
	w.total += int64(unsafe.Sizeof(Shape{})) +
		int64(cap(sh.transSmall))*int64(unsafe.Sizeof(transition{})) +
		int64(len(sh.transMap))*48 +
		int64(len(sh.table))*32 +
		int64(cap(sh.props))*int64(unsafe.Sizeof(shapeProp{}))
	w.markKey(sh.key)
	w.markShape(sh.parent)
	for i := range sh.transSmall {
		w.markKey(sh.transSmall[i].key)
		w.markShape(sh.transSmall[i].shape)
	}
	for k, child := range sh.transMap {
		w.markKey(k.key)
		w.markShape(child)
	}
}

// markHostMap records a Go map pointer in seenHost and reports true on first
// visit (false when nil or already visited).
func (w *liveWalker) markHostMap(kind uint8, hv any) bool {
	p := reflect.ValueOf(hv).Pointer()
	if p == 0 {
		return false
	}
	if w.seenHost == nil {
		w.seenHost = make(map[hostContainerKey]int, 8)
	}
	k := hostContainerKey{kind: kind, ptr: p}
	if _, seen := w.seenHost[k]; seen {
		return false
	}
	w.seenHost[k] = 0
	return true
}

// markHostSlice records a Go slice backing-array pointer in seenHost. It
// returns the element index to start walking from, whether this is the first
// visit (so capacity should be charged), and whether any work remains.
func (w *liveWalker) markHostSlice(kind uint8, ptr uintptr, length int) (start int, first bool, ok bool) {
	if ptr == 0 {
		return 0, false, false
	}
	if w.seenHost == nil {
		w.seenHost = make(map[hostContainerKey]int, 8)
	}
	k := hostContainerKey{kind: kind, ptr: ptr}
	if prev, seen := w.seenHost[k]; seen {
		if length <= prev {
			return 0, false, false
		}
		w.seenHost[k] = length
		return prev, false, true
	}
	w.seenHost[k] = length
	return 0, true, true
}

func (w *liveWalker) visitHost(hv any) {
	if hv == nil || !w.tick() {
		return
	}
	switch x := hv.(type) {
	case string:
		w.total += allocStringHdr + int64(len(x))
	case map[string]any:
		if x == nil || !w.markHostMap(hostKindMapAny, hv) {
			return
		}
		w.total += 48 + int64(len(x))*48
		for k, v := range x {
			w.total += int64(len(k))
			if v != nil {
				w.hostStack = append(w.hostStack, v)
			}
		}
	case []any:
		if cap(x) == 0 {
			return
		}
		start, first, ok := w.markHostSlice(hostKindSliceAny, uintptr(unsafe.Pointer(unsafe.SliceData(x))), len(x))
		if !ok {
			return
		}
		if first {
			w.total += 24 + int64(cap(x))*16
		}
		for i := start; i < len(x); i++ {
			if x[i] != nil {
				w.hostStack = append(w.hostStack, x[i])
			}
		}
	case map[string]string:
		if x == nil || !w.markHostMap(hostKindMapStr, hv) {
			return
		}
		w.total += 48 + int64(len(x))*48
		for k, v := range x {
			w.total += int64(len(k)) + int64(len(v))
		}
	case []string:
		if cap(x) == 0 {
			return
		}
		start, first, ok := w.markHostSlice(hostKindSliceStr, uintptr(unsafe.Pointer(unsafe.SliceData(x))), len(x))
		if !ok {
			return
		}
		if first {
			w.total += 24 + int64(cap(x))*16
		}
		for i := start; i < len(x); i++ {
			w.total += int64(len(x[i]))
		}
	case map[string][]string:
		if x == nil || !w.markHostMap(hostKindMapStrSlice, hv) {
			return
		}
		w.total += 48 + int64(len(x))*48
		for k, list := range x {
			w.total += int64(len(k))
			if cap(list) > 0 {
				w.hostStack = append(w.hostStack, list)
			}
		}
	case []map[string]any:
		if cap(x) == 0 {
			return
		}
		start, first, ok := w.markHostSlice(hostKindSliceMaps, uintptr(unsafe.Pointer(unsafe.SliceData(x))), len(x))
		if !ok {
			return
		}
		if first {
			w.total += 24 + int64(cap(x))*8
		}
		for i := start; i < len(x); i++ {
			if x[i] != nil {
				w.hostStack = append(w.hostStack, x[i])
			}
		}
	case []byte:
		if cap(x) == 0 {
			return
		}
		if _, first, ok := w.markHostSlice(hostKindBytes, uintptr(unsafe.Pointer(unsafe.SliceData(x))), len(x)); ok && first {
			w.total += allocBufferBase + int64(cap(x))
		}
	case Value:
		w.markValue(x)
	case *Object:
		w.markObj(x)
	case *String:
		w.markStr(x)
	}
}
