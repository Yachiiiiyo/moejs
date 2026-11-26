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
// 0-length Uint8Array. A slice longer than 2 GiB - 1 bytes returns a
// RangeError; exceeding Options.MaxAllocBytes returns an *InterruptedError
// wrapping *AllocLimitError.
func (rt *Runtime) NewUint8Array(b []byte) (Value, error) {
	rt.beginAlloc()
	o, err := rt.realm.NewUint8Array(b)
	if err = rt.finishOuter(err); err != nil {
		return engine.Undefined(), err
	}
	return engine.ObjectValue(o), nil
}

// NewObjectFrom creates a plain JavaScript object from template t populated
// with values in t's key order. Missing values default to undefined.
// Exceeding Options.MaxAllocBytes returns an *InterruptedError wrapping
// *AllocLimitError.
func (rt *Runtime) NewObjectFrom(t *ObjectTemplate, values ...Value) (Value, error) {
	rt.beginAlloc()
	o, err := rt.realm.NewObjectFrom(t, values...)
	if err = rt.finishOuter(err); err != nil {
		return engine.Undefined(), err
	}
	return engine.ObjectValue(o), nil
}

// NewString converts a Go (UTF-8) string into a JavaScript string under the
// runtime's allocation budget and string-length limit. Unlike moejs.String,
// both ASCII and lazy UTF-8 strings are charged against Options.MaxAllocBytes
// and strings exceeding the JS maximum length return a RangeError.
func (rt *Runtime) NewString(s string) (Value, error) {
	rt.beginAlloc()
	str, err := rt.realm.NewString(s)
	if err = rt.finishOuter(err); err != nil {
		return engine.Undefined(), err
	}
	return engine.StringValue(str), nil
}
