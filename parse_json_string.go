package moejs

import "github.com/Yachiiiiyo/moejs/engine"

// ParseJSONString is JSON.parse of s without copying s into a new string.
// Nesting deeper than 10,000 arrays and objects (engine.MaxToGoDepth) is a
// RangeError. Parsed ASCII and lazy UTF-8/JSON string values may share
// substrings of s and keep s alive until they are no longer referenced.
func (rt *Runtime) ParseJSONString(s string) (Value, error) {
	rt.beginAlloc()
	val, err := rt.realm.JSONParseGoString(s)
	if err = rt.finishOuter(err); err != nil {
		return engine.Undefined(), err
	}
	return val, nil
}
