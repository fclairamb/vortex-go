package array

import (
	"sync"
	"testing"
)

// same reports whether two slices start at the same element.
func same[T any](a, b []T) bool { return len(a) > 0 && len(b) > 0 && &a[0] == &b[0] }

func TestHoldKeepsWhatWasHandedOut(t *testing.T) {
	p := new(Pool)
	a := p.NewArena()
	b, v, small := a.Bytes(3000, false), a.Ints(3000, false), a.Bytes(8, false)
	k := p.Keep()
	p.Retire(a)
	p.Recycle()
	if len(a.bytes)+len(a.ints)+len(a.smallBytes) != 0 {
		t.Fatal("a parked arena goes on empty")
	}
	if b2, v2, s2 := a.Bytes(3000, false), a.Ints(3000, false), a.Bytes(8, false); same(b, b2) || same(v, v2) || same(small, s2) {
		t.Fatal("a buffer a Hold covers was handed out again")
	}
	// Handed out after the Keep: not covered, given back at once.
	after := p.NewArena()
	c := after.Bytes(5000, false)
	after.Release()
	if c2 := after.Bytes(5000, false); !same(c, c2) {
		t.Fatal("a buffer handed out after the Keep is not covered")
	}
	k.Drop()
	if b3 := p.NewArena().Bytes(3000, false); !same(b, b3) {
		t.Fatal("the buffers go back to the pool on Drop")
	}
	if v3 := p.NewArena().Ints(3000, false); !same(v, v3) {
		t.Fatal("the ints go back to the pool on Drop")
	}
}

func TestHoldsDroppedInAnyOrder(t *testing.T) {
	p := new(Pool)
	a := p.NewArena()
	b := a.Bytes(3000, false)
	old, recent := p.Keep(), p.Keep()
	a.Release() // parked on the newest Hold
	recent.Drop()
	if b2 := p.NewArena().Bytes(3000, false); same(b, b2) {
		t.Fatal("the older Hold still covers the buffer")
	}
	old.Drop()
	if b3 := p.NewArena().Bytes(3000, false); !same(b, b3) {
		t.Fatal("no Hold covers the buffer any more")
	}
	// An arena stamped between two Keeps is covered by the second one only.
	first := p.Keep()
	a2 := p.NewArena()
	b4 := a2.Bytes(4000, false)
	second := p.Keep()
	first.Drop()
	a2.Release()
	if same(b4, p.NewArena().Bytes(4000, false)) {
		t.Fatal("the second Hold covers the buffer")
	}
	second.Drop()
	if p.holds.live.Load() != 0 || len(p.holds.list) != 0 {
		t.Fatal("every Hold is gone")
	}
}

func TestHoldNilPool(t *testing.T) {
	var p *Pool
	if p.Stamp() != 0 || p.Park(0, func() { t.Fatal("given") }) {
		t.Fatal("a nil pool parks nothing")
	}
	if new(Pool).Park(0, func() {}) {
		t.Fatal("no Hold, nothing parked")
	}
}

func TestHoldConcurrentDrops(t *testing.T) {
	p := new(Pool)
	var wg sync.WaitGroup
	for range 8 {
		a := p.NewArena()
		a.Bytes(1000, false)
		k := p.Keep()
		a.Release()
		wg.Go(k.Drop)
	}
	wg.Wait()
	if p.holds.live.Load() != 0 {
		t.Fatal("every Hold is gone")
	}
}

func TestClone(t *testing.T) {
	if (*Array)(nil).Clone() != nil {
		t.Fatal("the clone of nil is nil")
	}
	data := []byte{1, 2, 3}
	leaf := &Array{Type: DType{Kind: Prim, PType: U8}, Len: 3, Data: data, Validity: &Bitmap{Bytes: []byte{5}}}
	a := &Array{Type: DType{Kind: Struct}, Len: 3, Fields: []*Array{leaf}, Elems: leaf,
		Var: &VariantData{Metadata: leaf, Parts: []*Array{leaf}}}
	c := a.Clone()
	if c == a || c.Fields[0] == leaf || c.Elems == leaf || c.Var == a.Var || c.Var.Metadata == leaf ||
		c.Var.Parts[0] == leaf || c.Fields[0].Validity == leaf.Validity || c.Var.Value != nil {
		t.Fatal("every header is copied")
	}
	if !same(c.Fields[0].Data, data) || c.Fields[0].Validity.Bytes[0] != 5 {
		t.Fatal("the buffers are shared")
	}
	leaf.Len, leaf.Validity.Off = 99, 3
	if c.Fields[0].Len != 3 || c.Fields[0].Validity.Off != 0 {
		t.Fatal("a change of the headers does not reach the clone")
	}
}
