package vortex

import (
	"bytes"
	"encoding/binary"

	"github.com/fclairamb/vortex-go/internal/unsafex"
)

// The statistics of a column of numbers are found on the numbers where they are, a type at a
// time: the general path reads a value through its width for every comparison.

// scanNumbers is ranger.scan for the numbers v: the rows of the smallest and of the largest
// value of the valid rows lo to hi, the first one of each (-1 when there is none), and the
// count of the NaNs, which are neither.
func scanNumbers[T unsafex.Number](v []T, nulls []bool, lo, hi int) (imin, imax, nans int) {
	imin, imax = -1, -1
	var least, most T
	for i := lo; i < hi; i++ {
		x := v[i]
		switch {
		case nulls != nil && nulls[i]:
		case x != x: //nolint:gocritic // a NaN is the one value that differs from itself
			nans++
		case imin < 0:
			imin, imax, least, most = i, i, x, x
		case x < least:
			imin, least = i, x
		case x > most:
			imax, most = i, x
		}
	}
	return imin, imax, nans
}

// scanBools is ranger.scan for booleans: it stops once it has met both.
func scanBools(v, nulls []bool, lo, hi int) (imin, imax int) {
	imin, imax = -1, -1
	for i := lo; i < hi; i++ {
		switch {
		case isNull(nulls, i):
		case imin < 0:
			imin, imax = i, i
		case v[i] != v[imin]:
			if v[i] {
				return imin, i
			}
			return i, imax
		}
	}
	return imin, imax
}

// scanBytes is ranger.scan for strings, binary and uuids: the rows of the first smallest and
// of the first largest value of the valid rows lo to hi (-1 when there is none). Most rows are
// told from both by their first 8 bytes, read as one number, or by the 8 next ones.
func scanBytes(v [][]byte, nulls []bool, lo, hi int) (imin, imax int) {
	imin, imax = -1, -1
	var least, most []byte
	var lead, last lead16 // of least and of most
	for i := lo; i < hi; i++ {
		if nulls != nil && nulls[i] {
			continue
		}
		x := v[i]
		p := prefix(x)
		if p > lead.p && p < last.p {
			continue
		}
		key := lead16{p: p}
		if len(x) > 8 {
			key.q = prefix(x[8:])
		}
		switch {
		case imin < 0:
			imin, imax, least, most, lead, last = i, i, x, x, key, key
		case key.under(lead) || key == lead && bytes.Compare(x, least) < 0:
			imin, least, lead = i, x, key
		case last.under(key) || key == last && bytes.Compare(x, most) > 0:
			imax, most, last = i, x, key
		}
	}
	return imin, imax
}

// lead16 is the first 16 bytes of a value, as two numbers (see prefix).
type lead16 struct{ p, q uint64 }

// under says whether k is under l: the value of k is then under the value of l.
func (k lead16) under(l lead16) bool { return k.p < l.p || k.p == l.p && k.q < l.q }

// prefix is the first 8 bytes of x, the first one the highest, then zeroes when x is shorter: two
// values whose prefixes differ are in the order of their prefixes.
func prefix(x []byte) uint64 {
	n := len(x)
	switch {
	case n >= 8:
		return binary.BigEndian.Uint64(x)
	case n >= 4: // two reads of 4 bytes, on some of the same bytes under 8
		return uint64(binary.BigEndian.Uint32(x))<<32 | uint64(binary.BigEndian.Uint32(x[n-4:]))<<(8*(8-n))
	case n >= 2:
		return uint64(binary.BigEndian.Uint16(x))<<48 | uint64(binary.BigEndian.Uint16(x[n-2:]))<<(8*(8-n))
	case n == 1:
		return uint64(x[0]) << 56
	}
	return 0
}

// sortedBytes reports whether no value of v is under the one before.
func sortedBytes(v [][]byte) bool {
	for i := 1; i < len(v); i++ {
		if bytes.Compare(v[i-1], v[i]) > 0 {
			return false
		}
	}
	return true
}

// sortedNumbers reports whether no value of v is under the one before. v has no NaN.
func sortedNumbers[T unsafex.Number](v []T) bool {
	for i := 1; i < len(v); i++ {
		if v[i-1] > v[i] {
			return false
		}
	}
	return true
}

// numberKey names a type of numbers read where they are: its class and its width.
func numberKey(class statClass, width int) int { return int(class)<<4 | width }

// typedNumbers runs a function on the numbers of the buffer, by their type. It is not ok for a
// column that is not one of numbers read where they are: a half float, a decimal, a string.
func typedNumbers[R any](r *ranger, b *body,
	f8 func([]int8) R, f16 func([]int16) R, f32 func([]int32) R, f64 func([]int64) R,
	u8 func([]uint8) R, u16 func([]uint16) R, u32 func([]uint32) R, u64 func([]uint64) R,
	g32 func([]float32) R, g64 func([]float64) R,
) (out R, ok bool) {
	class := r.class
	if class == scDec {
		class = scInt // a decimal of the buffer is its two's complement, of its width
	}
	switch numberKey(class, r.width) {
	case numberKey(scInt, 1):
		return f8(unsafex.Slice[int8](b.raw)), true
	case numberKey(scInt, 2):
		return f16(unsafex.Slice[int16](b.raw)), true
	case numberKey(scInt, 4):
		return f32(unsafex.Slice[int32](b.raw)), true
	case numberKey(scInt, 8):
		return f64(unsafex.Slice[int64](b.raw)), true
	case numberKey(scUint, 1):
		return u8(b.raw), true
	case numberKey(scUint, 2):
		return u16(unsafex.Slice[uint16](b.raw)), true
	case numberKey(scUint, 4):
		return u32(unsafex.Slice[uint32](b.raw)), true
	case numberKey(scUint, 8):
		return u64(unsafex.Slice[uint64](b.raw)), true
	case numberKey(scFloat, 4):
		return g32(unsafex.Slice[float32](b.raw)), true
	case numberKey(scFloat, 8):
		return g64(unsafex.Slice[float64](b.raw)), true
	}
	return out, false
}

// extremes is what scan returns.
type extremes struct{ imin, imax, nans int }

func scanOf[T unsafex.Number](nulls []bool, lo, hi int) func([]T) extremes {
	return func(v []T) extremes {
		imin, imax, nans := scanNumbers(v, nulls, lo, hi)
		return extremes{imin, imax, nans}
	}
}

// scanFast is scan for a column of numbers read where they are. It is not ok for the others.
func (r *ranger) scanFast(b *body, lo, hi int) (extremes, bool) {
	n := b.nulls
	return typedNumbers(r, b,
		scanOf[int8](n, lo, hi), scanOf[int16](n, lo, hi), scanOf[int32](n, lo, hi), scanOf[int64](n, lo, hi),
		scanOf[uint8](n, lo, hi), scanOf[uint16](n, lo, hi), scanOf[uint32](n, lo, hi), scanOf[uint64](n, lo, hi),
		scanOf[float32](n, lo, hi), scanOf[float64](n, lo, hi))
}

// sortedFast reports whether the n rows of a column of numbers without a null or a NaN are
// sorted. It is not ok for a column that is not one of numbers read where they are, or of
// bytes.
func (r *ranger) sortedFast(b *body) (sorted, ok bool) {
	if r.class == scBytes || r.class == scUUID {
		return sortedBytes(b.bins[:b.n]), true
	}
	return typedNumbers(r, b,
		sortedNumbers[int8], sortedNumbers[int16], sortedNumbers[int32], sortedNumbers[int64],
		sortedNumbers[uint8], sortedNumbers[uint16], sortedNumbers[uint32], sortedNumbers[uint64],
		sortedNumbers[float32], sortedNumbers[float64])
}
