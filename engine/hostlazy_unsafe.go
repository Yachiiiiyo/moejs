package engine

import "unsafe"

// The host sentinel is the first field of hostHeap, so a placeholder's shape
// pointer is its heap.
var _ [0]struct{} = [unsafe.Offsetof(hostHeap{}.sentinel)]struct{}{}

// hostHeapOf returns the heap whose sentinel s is; s must be a host sentinel.
func hostHeapOf(s *Shape) *hostHeap { return (*hostHeap)(unsafe.Pointer(s)) }

// boxedSlice is the data word of a Go slice held in an interface: the
// address of its boxed header. With the slice's type (a hostSlice* kind) it
// is the interface again, in half the space.
type boxedSlice struct{ p unsafe.Pointer }

func boxedSliceOf(v any) boxedSlice { return boxedSlice{(*[2]unsafe.Pointer)(unsafe.Pointer(&v))[1]} }

// slotPtr returns b as a *Value pointer to store in Object.slotPtr with
// slotLen == 0 and slotCap == 0. Nothing dereferences slotPtr when
// slotCap == 0, and the collector keeps the boxed header alive through it
// like any other pointer to the start of an allocation.
func (b boxedSlice) slotPtr() *Value { return (*Value)(b.p) }

// boxedSliceIn returns the boxed slice an array node's slotPtr holds. Objects
// JavaScript gave a named property have slotCap > 0, and ones it emptied again
// by turning the array into a dictionary have slotPtr == nil; neither holds one.
func boxedSliceIn(o *Object) (boxedSlice, bool) {
	return boxedSlice{unsafe.Pointer(o.slotPtr)}, o.slotPtr != nil && o.slotCap == 0
}

// hostSliceTypes are the type words of the host slice kinds.
var hostSliceTypes = [...]unsafe.Pointer{
	hostSliceAny:    typeWord([]any(nil)),
	hostSliceString: typeWord([]string(nil)),
	hostSliceMaps:   typeWord([]map[string]any(nil)),
}

func typeWord(v any) unsafe.Pointer { return (*[2]unsafe.Pointer)(unsafe.Pointer(&v))[0] }

// slice returns the interface b was taken from; kind is its hostSlice* type.
func (b boxedSlice) slice(kind uint8) (v any) {
	e := (*[2]unsafe.Pointer)(unsafe.Pointer(&v))
	e[0], e[1] = hostSliceTypes[kind], b.p
	return v
}

// sameEface reports whether a and b hold the same dynamic type and data word:
// the same map, or the same boxed slice header.
func sameEface(a, b any) bool {
	pa := (*[2]unsafe.Pointer)(unsafe.Pointer(&a))
	pb := (*[2]unsafe.Pointer)(unsafe.Pointer(&b))
	return pa[0] == pb[0] && pa[1] == pb[1]
}

// sameGoString reports whether a and b are the same Go string: the same
// length at the same address.
func sameGoString(a, b string) bool {
	return len(a) == len(b) && unsafe.StringData(a) == unsafe.StringData(b)
}
