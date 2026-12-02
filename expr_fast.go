package vortex

import (
	"github.com/fclairamb/vortex-go/internal/array"
	"github.com/fclairamb/vortex-go/internal/unsafex"
)

// The fast path of a filter: a comparison of a column of integers or of floats with one literal
// is run on the values of the batch as they are in memory, and the terms of an And one after
// the other, each on the rows that the ones before it keep.

// intRange is the values an integer comparison keeps: the ones from lo to hi (included), or
// the ones outside when out is set. lo and hi are the bits of integers of the type of the
// column, sign-extended to 64 bits when it is signed.
type intRange struct {
	lo, hi uint64
	out    bool
}

// rangeOf is the range of the values v of type p for which "v op c" holds, op being a
// comparison: Eq, Ne, Lt, Le, Gt or Ge.
func rangeOf(p array.PType, op exprOp, c *lit) intRange {
	bits := 8 * p.Width()
	lowest, highest := uint64(0), ^uint64(0)>>(64-bits)
	if p.Signed() {
		highest >>= 1
		lowest = ^highest // the sign-extended minimum
	}
	all, none := intRange{lo: lowest, hi: highest}, intRange{lo: lowest, hi: highest, out: true}
	if !fits(c, bits, p.Signed()) { // the literal is under every value, or over
		if op == opNe || op != opEq && (op == opLt || op == opLe) != c.neg {
			return all
		}
		return none
	}
	v := c.mag
	if c.neg {
		v = -v
	}
	switch op {
	case opEq:
		return intRange{lo: v, hi: v}
	case opNe:
		return intRange{lo: v, hi: v, out: true}
	case opLt:
		if v == lowest {
			return none
		}
		return intRange{lo: lowest, hi: v - 1}
	case opLe:
		return intRange{lo: lowest, hi: v}
	case opGt:
		if v == highest {
			return none
		}
		return intRange{lo: v + 1, hi: highest}
	}
	return intRange{lo: v, hi: highest}
}

// selectRows returns, in sel, which is empty, the rows of the first rows of the batch for which
// the filter is true.
func (n *node) selectRows(rows int, sel []int) []int {
	if n.op == opAnd && len(n.kids) > 0 {
		sel = n.kids[0].selectRows(rows, sel)
		for _, k := range n.kids[1:] {
			sel = k.refine(sel)
		}
		return sel
	}
	if out, ok := n.selectFast(sel[:rows], nil); ok {
		return out
	}
	for i := range rows {
		if n.eval(i) == triTrue {
			sel = append(sel, i)
		}
	}
	return sel
}

// refine keeps the rows of sel for which the filter is true, in sel.
func (n *node) refine(sel []int) []int {
	if n.op == opAnd {
		for _, k := range n.kids {
			sel = k.refine(sel)
		}
		return sel
	}
	if out, ok := n.selectFast(sel, sel); ok {
		return out
	}
	kept := sel[:0]
	for _, i := range sel {
		if n.eval(i) == triTrue {
			kept = append(kept, i)
		}
	}
	return kept
}

// selectFast writes in sel the rows for which the filter is true, among the rows in when it
// is not nil and among the first len(sel) rows of the batch when it is, when the filter is one
// it has a fast path for: it is not ok otherwise. in may be sel itself.
func (n *node) selectFast(sel, in []int) ([]int, bool) {
	l := n.leaf
	if l == nil || len(l.lits) != 1 || l.op == opIsNull {
		return nil, false
	}
	a := l.chain[len(l.chain)-1]
	if a.Type.Kind != array.Prim {
		return nil, false
	}
	op := l.op
	if op == opIn { // an Eq is kept as an In of one literal: IsNull has none, a real In has more
		op = opEq
	}
	switch p := a.Type.PType; {
	case l.kind == valInt:
		sel = sel[:selectInts(sel, in, a, rangeOf(p, op, &l.lits[0]))]
	case l.kind == valFloat && p == array.F32:
		sel = sel[:selectFloats(sel, in, unsafex.Slice[float32](a.Data), op, l.lits[0].f)]
	case l.kind == valFloat && p == array.F64:
		sel = sel[:selectFloats(sel, in, unsafex.Slice[float64](a.Data), op, l.lits[0].f)]
	default:
		return nil, false
	}
	// A null row, or a row of a null parent, compares to nothing.
	for _, c := range l.chain {
		if c.Validity == nil {
			continue
		}
		kept := sel[:0]
		for _, i := range sel {
			if c.Validity.Get(i) {
				kept = append(kept, i)
			}
		}
		sel = kept
	}
	return sel, true
}

// selectFloats writes in sel the rows of vals that compare as op to c, among the rows in, or
// among the first len(sel) ones when in is nil. It returns their number. A NaN is different
// from everything, and neither under nor over anything.
func selectFloats[T float32 | float64](sel, in []int, vals []T, op exprOp, c float64) int {
	k := 0
	if in != nil {
		for _, i := range in {
			sel[k] = i
			if holdsFloat(op, float64(vals[i]), c) {
				k++
			}
		}
		return k
	}
	for i, v := range vals[:len(sel)] {
		sel[k] = i
		if holdsFloat(op, float64(v), c) {
			k++
		}
	}
	return k
}

// holdsFloat is whether the float v compares as op to c.
func holdsFloat(op exprOp, v, c float64) bool {
	switch op {
	case opEq:
		return v == c
	case opNe:
		return v != c
	case opLt:
		return v < c
	case opLe:
		return v <= c
	case opGt:
		return v > c
	}
	return v >= c
}

// selectInts writes in sel the rows of a, an array of integers, that are in the range r, among
// the rows in, or among the first len(sel) ones when in is nil. It returns their number.
func selectInts(sel, in []int, a *array.Array, r intRange) int {
	switch a.Type.PType {
	case array.I8:
		return selectRange[int8, uint8](sel, in, unsafex.Slice[int8](a.Data), int8(r.lo), int8(r.hi), r.out)
	case array.I16:
		return selectRange[int16, uint16](sel, in, unsafex.Slice[int16](a.Data), int16(r.lo), int16(r.hi), r.out)
	case array.I32:
		return selectRange[int32, uint32](sel, in, unsafex.Slice[int32](a.Data), int32(r.lo), int32(r.hi), r.out)
	case array.I64:
		return selectRange[int64, uint64](sel, in, unsafex.Slice[int64](a.Data), int64(r.lo), int64(r.hi), r.out)
	case array.U8:
		return selectRange[uint8, uint8](sel, in, a.Data, uint8(r.lo), uint8(r.hi), r.out)
	case array.U16:
		return selectRange[uint16, uint16](sel, in, unsafex.Slice[uint16](a.Data), uint16(r.lo), uint16(r.hi), r.out)
	case array.U32:
		return selectRange[uint32, uint32](sel, in, unsafex.Slice[uint32](a.Data), uint32(r.lo), uint32(r.hi), r.out)
	}
	return selectRange[uint64, uint64](sel, in, unsafex.Slice[uint64](a.Data), r.lo, r.hi, r.out)
}

// selectRange writes in sel the rows of vals that are from lo to hi, or outside when out is
// set, among the rows in, or among the first len(sel) ones when in is nil. It returns their
// number. lo is at most hi: a value is in the range when it minus lo, as the unsigned integer U
// of its width, is at most hi minus lo, which is one comparison.
func selectRange[T unsafex.Integer, U unsafex.Unsigned](sel, in []int, vals []T, lo, hi T, out bool) int {
	k, span := 0, U(hi-lo)
	if in != nil {
		for _, i := range in {
			sel[k] = i
			if (U(vals[i]-lo) > span) == out {
				k++
			}
		}
		return k
	}
	vals = vals[:len(sel)]
	if out {
		for i, v := range vals {
			sel[k] = i
			if U(v-lo) > span {
				k++
			}
		}
		return k
	}
	for i, v := range vals {
		sel[k] = i
		if U(v-lo) <= span {
			k++
		}
	}
	return k
}
