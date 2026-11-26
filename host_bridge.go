package moejs

import "github.com/Yachiiiiyo/moejs/engine"

// ObjectTemplate describes a fixed list of property names for fast repeated
// plain-object construction via Realm.NewObjectFrom or Runtime.NewObjectFrom.
type ObjectTemplate = engine.ObjectTemplate

// NewObjectTemplate builds a reusable ObjectTemplate for the given property
// names.
var NewObjectTemplate = engine.NewObjectTemplate

// NewUint8Array creates a native Uint8Array backed by a new fixed-length
// ArrayBuffer wrapping b without copying. A nil slice produces a valid
// 0-length Uint8Array.
func (rt *Runtime) NewUint8Array(b []byte) Value {
	rt.beginAlloc()
	o := rt.realm.NewUint8Array(b)
	_ = rt.finishOuter(nil)
	return engine.ObjectValue(o)
}

// NewObjectFrom creates a plain JavaScript object from template t populated
// with values in t's key order. Missing values default to undefined.
func (rt *Runtime) NewObjectFrom(t *ObjectTemplate, values ...Value) Value {
	rt.beginAlloc()
	o := rt.realm.NewObjectFrom(t, values...)
	_ = rt.finishOuter(nil)
	return engine.ObjectValue(o)
}
