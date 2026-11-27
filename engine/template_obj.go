package engine

import (
	"sync/atomic"
	"weak"
)

// Additional co-allocated object+slots containers for medium-sized templates
// so NewObjectFrom stays a single allocation up to 16 properties.
type object12 struct {
	Object
	buf [12]Value
}

type object16 struct {
	Object
	buf [16]Value
}

// templateLocal weakly caches the final shape for one mutable realm's plainRoot
// so a global ObjectTemplate never pins discarded realms in memory.
type templateLocal struct {
	root  weak.Pointer[Shape]
	shape weak.Pointer[Shape]
}

// ObjectTemplate describes a fixed list of property names for fast repeated
// plain-object construction via Realm.NewObjectFrom. Templates are immutable
// after creation and safe for concurrent use across multiple realms and
// goroutines.
type ObjectTemplate struct {
	keys        []PropertyKey
	sharedShape atomic.Pointer[Shape]
	localShape  atomic.Pointer[templateLocal]
	slow        bool // true when > maxShapeProps, duplicate keys, or any array-index key
}

// NewObjectTemplate builds a reusable template for creating ordinary objects
// (prototype Object.prototype) whose own data properties are keys in order,
// each writable, enumerable and configurable.
func NewObjectTemplate(keys ...string) *ObjectTemplate {
	if len(keys) == 0 {
		return &ObjectTemplate{}
	}
	pks := make([]PropertyKey, len(keys))
	slow := len(keys) > maxShapeProps
	var seen map[PropertyKey]struct{}
	if !slow && len(keys) > 8 {
		seen = make(map[PropertyKey]struct{}, len(keys))
	}
	for i, k := range keys {
		pk := InternKey(k)
		pks[i] = pk
		if slow {
			continue
		}
		if pk.IsIndex() {
			slow = true
			continue
		}
		if seen != nil {
			if _, dup := seen[pk]; dup {
				slow = true
				continue
			}
			seen[pk] = struct{}{}
		} else {
			for j := range i {
				if pks[j] == pk {
					slow = true
					break
				}
			}
		}
	}
	if !slow {
		addCodeKeys(pks)
	}
	return &ObjectTemplate{keys: pks, slow: slow}
}

// Len returns the number of keys in the template.
func (t *ObjectTemplate) Len() int {
	if t == nil {
		return 0
	}
	return len(t.keys)
}

// resolveShape builds the template's shape chain on r.plainRoot and caches it
// appropriately for shared or mutable realms.
func (t *ObjectTemplate) resolveShape(r *Realm) *Shape {
	s := r.plainRoot.addChain(r, t.keys, attrDefault)
	if s.shared {
		t.sharedShape.Store(s)
	} else if !r.plainRoot.shared {
		t.localShape.Store(&templateLocal{
			root:  weak.Make(r.plainRoot),
			shape: weak.Make(s),
		})
	}
	return s
}

// NewObjectFrom creates an ordinary object (prototype Object.prototype) from
// template t populated with values in t's key order. If fewer values than keys
// are supplied, the remaining properties are set to undefined; extra values
// beyond len(t.keys) are ignored. When an allocation budget is active, the
// object and its slots are charged and a budget overrun or pending interrupt
// returns nil and the error without producing a truncated object.
func (r *Realm) NewObjectFrom(t *ObjectTemplate, values ...Value) (*Object, error) {
	if t == nil || len(t.keys) == 0 {
		if err := r.charge(allocObjectBase); err != nil {
			return nil, err
		}
		return &Object{shape: r.plainRoot, proto: r.plainRoot.proto, class: ClassObject, flags: flagExtensible}, nil
	}
	if t.slow {
		return r.newObjectFromSlow(t, values)
	}
	n := len(t.keys)
	if err := r.charge(allocObjectBase + int64(n)*allocValue); err != nil {
		return nil, err
	}
	var shape *Shape
	if r.plainRoot.shared {
		if s := t.sharedShape.Load(); s != nil && s.proto == r.ObjectPrototype {
			shape = s
		}
	} else {
		if c := t.localShape.Load(); c != nil && c.root.Value() == r.plainRoot {
			shape = c.shape.Value()
		}
	}
	if shape == nil {
		shape = t.resolveShape(r)
	}
	var o *Object
	var slots []Value
	switch {
	case n <= 2:
		x := &object2{}
		o, slots = &x.Object, x.buf[:n:2]
	case n <= 4:
		x := &object4{}
		o, slots = &x.Object, x.buf[:n:4]
	case n <= 6:
		x := &object6{}
		o, slots = &x.Object, x.buf[:n:6]
	case n <= smallObjectMax:
		x := &object8{}
		o, slots = &x.Object, x.buf[:n:smallObjectMax]
	case n <= 12:
		x := &object12{}
		o, slots = &x.Object, x.buf[:n:12]
	case n <= 16:
		x := &object16{}
		o, slots = &x.Object, x.buf[:n:16]
	default:
		slots = make([]Value, n)
		o = &Object{}
	}
	o.shape = shape
	o.proto = shape.proto
	o.class = ClassObject
	o.flags = flagExtensible
	o.setSlots(slots)
	m := min(len(values), n)
	copy(slots[:m], values[:m])
	if m < n {
		u := Undefined()
		for i := m; i < n; i++ {
			slots[i] = u
		}
	}
	return o, nil
}

func (r *Realm) newObjectFromSlow(t *ObjectTemplate, values []Value) (*Object, error) {
	if err := r.CheckInterrupt(); err != nil {
		return nil, err
	}
	if err := r.charge(allocObjectBase); err != nil {
		return nil, err
	}
	o := &Object{shape: r.plainRoot, proto: r.plainRoot.proto, class: ClassObject, flags: flagExtensible}
	u := Undefined()
	for i, pk := range t.keys {
		v := u
		if i < len(values) {
			v = values[i]
		}
		if _, ok := o.getOwnCell(pk); ok {
			o.replaceProp(r, pk, propCell{value: v, attrs: attrDefault})
		} else {
			o.addProp(r, pk, propCell{value: v, attrs: attrDefault})
		}
		if err := r.CheckInterrupt(); err != nil {
			return nil, err
		}
	}
	return o, nil
}
