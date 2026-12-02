package vortex

import (
	"encoding/binary"
	"math"
	"slices"
	"testing"

	"github.com/fclairamb/vortex-go/internal/array"
)

// intColumn is an array of integers of type p: the low bytes of vals.
func intColumn(p array.PType, vals []int64) *array.Array {
	w := p.Width()
	a := &array.Array{Type: array.DType{Kind: array.Prim, PType: p}, Len: len(vals), Data: make([]byte, 8*len(vals))[:w*len(vals)]}
	var b [8]byte
	for i, v := range vals {
		binary.LittleEndian.PutUint64(b[:], uint64(v))
		copy(a.Data[i*w:], b[:w])
	}
	return a
}

// TestSelectFast checks the fast path of a filter against the row by row one: every integer
// type, every comparison, literals at the ends of the type, inside it and outside it.
func TestSelectFast(t *testing.T) {
	ops := map[string]func(Ref, any) Expr{"Eq": Ref.Eq, "Ne": Ref.Ne, "Lt": Ref.Lt, "Le": Ref.Le, "Gt": Ref.Gt, "Ge": Ref.Ge}
	types := []struct {
		typ      Type
		p        array.PType
		min, max int64
	}{
		{Int8Type(), array.I8, math.MinInt8, math.MaxInt8},
		{Int16Type(), array.I16, math.MinInt16, math.MaxInt16},
		{Int32Type(), array.I32, math.MinInt32, math.MaxInt32},
		{Int64Type(), array.I64, math.MinInt64, math.MaxInt64},
		{Uint8Type(), array.U8, 0, math.MaxUint8},
		{Uint16Type(), array.U16, 0, math.MaxUint16},
		{Uint32Type(), array.U32, 0, math.MaxUint32},
		{Uint64Type(), array.U64, 0, math.MaxInt64},
	}
	for _, c := range types {
		root := Type{kind: Struct, fields: []Field{{Name: "x", Type: c.typ.AsNullable()}}}
		vals := []int64{c.min, c.min + 1, 3, 4, 5, c.max - 1, c.max, 4}
		col := intColumn(c.p, vals)
		lits := []any{c.min, c.min + 1, int64(4), c.max - 1, c.max}
		if c.p == array.U64 {
			vals = append(vals, -1) // the largest value
			col = intColumn(c.p, vals)
			lits = append(lits, uint64(math.MaxUint64))
		}
		for name, mk := range ops {
			all := lits
			if name != "Eq" && name != "Ne" { // out of the range of the type: under it, and over it
				all = append(slices.Clone(lits), int64(-200), int64(-70000), int64(math.MinInt64), uint64(math.MaxUint64), int64(300), int64(70000), int64(1)<<40)
			}
			for _, lit := range all {
				n, err := mk(Col("x"), lit).compile(root, make([]bool, 1))
				if err != nil {
					continue // a literal that does not fit the type
				}
				for _, valid := range []*array.Bitmap{nil, {Bytes: []byte{0b10110101, 0b1}}} {
					col.Validity = valid
					n.bind([]*array.Array{col})
					var want []int
					for i := range vals {
						if n.eval(i) == triTrue {
							want = append(want, i)
						}
					}
					got, ok := n.selectFast(make([]int, len(vals)), nil)
					if !ok || !slices.Equal(got, want) {
						t.Errorf("%s %s %v (nulls: %v): rows %v, %v, want %v", c.typ, name, lit, valid != nil, got, ok, want)
					}
					// Among some rows only, in place.
					some := []int{0, 2, 3, 6, 7}
					want = slices.DeleteFunc(want, func(i int) bool { return !slices.Contains(some, i) })
					if got, ok = n.selectFast(some, some); !ok || !slices.Equal(got, want) {
						t.Errorf("%s %s %v (nulls: %v): rows %v, %v of some, want %v", c.typ, name, lit, valid != nil, got, ok, want)
					}
				}
			}
		}
	}
}

// TestSelectFastDeclines lists the filters that have no fast path.
func TestSelectFastDeclines(t *testing.T) {
	root := Type{kind: Struct, fields: []Field{
		{Name: "x", Type: Int32Type()}, {Name: "h", Type: Float16Type()}, {Name: "b", Type: BoolType()},
	}}
	ints := intColumn(array.I32, []int64{1, 2})
	halves := &array.Array{Type: array.DType{Kind: array.Prim, PType: array.F16}, Len: 2, Data: make([]byte, 4)}
	bools := &array.Array{Type: array.DType{Kind: array.Bool}, Len: 2, Bits: array.Bitmap{Bytes: []byte{1}}}
	for name, e := range map[string]Expr{
		"And":    And(Col("x").Lt(2), Col("x").Gt(0)),
		"In":     Col("x").In(1, 2),
		"IsNull": Col("x").IsNull(),
		"half":   Col("h").Lt(1.5),
		"bool":   Col("b").Eq(true),
		"keep":   {},
	} {
		n, err := e.compile(root, make([]bool, 3))
		if err != nil {
			t.Fatal(name, err)
		}
		n.bind([]*array.Array{ints, halves, bools})
		if sel, ok := n.selectFast(make([]int, 2), nil); ok || len(sel) != 0 {
			t.Errorf("%s has a fast path: %v", name, sel)
		}
	}
	// An array that is not one of numbers is left to the row by row path.
	n, err := Col("x").Lt(2).compile(root, make([]bool, 3))
	if err != nil {
		t.Fatal(err)
	}
	n.bind([]*array.Array{{Type: array.DType{Kind: array.Ext}, Len: 2}, halves, bools})
	if _, ok := n.selectFast(make([]int, 2), nil); ok {
		t.Error("an extension array has a fast path")
	}
}

// floatColumn is an array of floats of type p.
func floatColumn(p array.PType, vals []float64) *array.Array {
	a := &array.Array{Type: array.DType{Kind: array.Prim, PType: p}, Len: len(vals)}
	for _, v := range vals {
		if p == array.F32 {
			a.Data = binary.LittleEndian.AppendUint32(a.Data, math.Float32bits(float32(v)))
		} else {
			a.Data = binary.LittleEndian.AppendUint64(a.Data, math.Float64bits(v))
		}
	}
	return a
}

// TestSelectFastFloats checks the fast path of a comparison of floats against the row by row
// one: both widths, every comparison, the infinities and NaN, as values and as literals.
func TestSelectFastFloats(t *testing.T) {
	ops := map[string]func(Ref, any) Expr{
		"Eq": Ref.Eq, "Ne": Ref.Ne, "Lt": Ref.Lt, "Le": Ref.Le, "Gt": Ref.Gt, "Ge": Ref.Ge,
		"In": func(r Ref, v any) Expr { return r.In(v) },
	}
	vals := []float64{math.Inf(-1), -1.5, math.Copysign(0, -1), 0, 1.5, 2, math.Inf(1), math.NaN(), 1.5}
	for _, c := range []struct {
		typ Type
		p   array.PType
	}{{Float32Type(), array.F32}, {Float64Type(), array.F64}} {
		root := Type{kind: Struct, fields: []Field{{Name: "x", Type: c.typ.AsNullable()}}}
		col := floatColumn(c.p, vals)
		for name, mk := range ops {
			for _, lit := range []any{math.Inf(-1), -1.5, 0.0, 1.5, 1.75, 2, math.Inf(1), math.NaN()} {
				n, err := mk(Col("x"), lit).compile(root, make([]bool, 1))
				if err != nil {
					t.Fatal(name, lit, err)
				}
				for _, valid := range []*array.Bitmap{nil, {Bytes: []byte{0b10110101, 0b1}}} {
					col.Validity = valid
					n.bind([]*array.Array{col})
					var want []int
					for i := range vals {
						if n.eval(i) == triTrue {
							want = append(want, i)
						}
					}
					got, ok := n.selectFast(make([]int, len(vals)), nil)
					if !ok || !slices.Equal(got, want) {
						t.Errorf("%s %s %v (nulls: %v): rows %v, %v, want %v", c.typ, name, lit, valid != nil, got, ok, want)
					}
					some := []int{0, 2, 4, 7, 8}
					want = slices.DeleteFunc(want, func(i int) bool { return !slices.Contains(some, i) })
					if got, ok = n.selectFast(some, some); !ok || !slices.Equal(got, want) {
						t.Errorf("%s %s %v (nulls: %v): rows %v, %v of some, want %v", c.typ, name, lit, valid != nil, got, ok, want)
					}
				}
			}
		}
	}
}

// TestSelectRows checks the rows a filter keeps of a batch against the row by row truth: the
// terms of an And are run one after the other, with a fast path or without one.
func TestSelectRows(t *testing.T) {
	root := Type{kind: Struct, fields: []Field{{Name: "x", Type: Int32Type().AsNullable()}, {Name: "f", Type: Float64Type()}}}
	ints := intColumn(array.I32, []int64{1, 2, 3, 4, 5, 6, 7, 8})
	ints.Validity = &array.Bitmap{Bytes: []byte{0b11011111}}
	floats := floatColumn(array.F64, []float64{8, 7, 6, 5, 4, 3, 2, math.NaN()})
	x, f := Col("x"), Col("f")
	for name, e := range map[string]Expr{
		"leaf":          x.Lt(4),
		"slow leaf":     x.In(1, 3, 5),
		"and of one":    And(x.Lt(4)),
		"and":           And(x.Gt(1), f.Gt(2.5)),
		"and of slow":   And(x.In(1, 3, 5, 6), x.In(3, 5, 6, 7)),
		"fast and slow": And(x.Ge(2), x.In(1, 3, 6, 7), f.Lt(6.5)),
		"slow and fast": And(x.IsNull(), f.Lt(6.5)),
		"nested":        And(And(x.Ge(2), f.Le(7)), And(x.Le(7), Or(x.Eq(3), f.Eq(4))), And()),
		"or":            Or(x.Lt(2), f.Lt(3)),
		"not":           Not(x.Lt(4)),
		"empty and":     And(),
		"none":          And(x.Lt(3), x.Gt(5)),
	} {
		n, err := e.compile(root, make([]bool, 2))
		if err != nil {
			t.Fatal(name, err)
		}
		n.bind([]*array.Array{ints, floats})
		for _, rows := range []int{8, 5, 0} {
			var want []int
			for i := range rows {
				if n.eval(i) == triTrue {
					want = append(want, i)
				}
			}
			if got := n.selectRows(rows, make([]int, 0, 8)); !slices.Equal(got, want) {
				t.Errorf("%s, %d rows: rows %v, want %v", name, rows, got, want)
			}
		}
	}
}

// TestSelectFastNullParent checks that a row of a null struct is not kept.
func TestSelectFastNullParent(t *testing.T) {
	inner := Type{kind: Struct, nullable: true, fields: []Field{{Name: "x", Type: Int32Type()}}}
	root := Type{kind: Struct, fields: []Field{{Name: "s", Type: inner}}}
	n, err := Col("s", "x").Ge(2).compile(root, make([]bool, 1))
	if err != nil {
		t.Fatal(err)
	}
	parent := &array.Array{Type: arrayType(inner), Len: 4, Fields: []*array.Array{intColumn(array.I32, []int64{1, 2, 3, 4})},
		Validity: &array.Bitmap{Bytes: []byte{0b1011}}}
	n.bind([]*array.Array{parent})
	if got, ok := n.selectFast(make([]int, 4), nil); !ok || !slices.Equal(got, []int{1, 3}) {
		t.Errorf("rows %v, %v, want [1 3]", got, ok)
	}
}
