package vortexarrow

import (
	"fmt"
	"math"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/bitutil"
	"github.com/apache/arrow-go/v18/arrow/memory"

	vortex "github.com/fclairamb/vortex-go"
)

// The copy of a column of a batch into an Arrow array. A batch is valid for one iteration of
// the scan only, so every value is copied into buffers of the allocator.

// maxOffset is the largest offset an Arrow array of 32-bit offsets (string, binary, list, map,
// the view buffers) can hold. It is a variable so that a test can lower it.
var maxOffset = math.MaxInt32

// checkOffset returns an error when total does not fit a 32-bit offset.
func checkOffset(total int) error {
	if total > maxOffset {
		return fmt.Errorf("vortexarrow: %d bytes or elements in one batch overflow the 32-bit offsets of Arrow", total)
	}
	return nil
}

// sel selects n rows of a column: the rows off to off+n-1, or the rows of idx when it is not nil.
type sel struct {
	idx    []int
	off, n int
}

func (s sel) row(j int) int {
	if s.idx != nil {
		return s.idx[j]
	}
	return s.off + j
}

// src is the rows of a column to copy.
type src struct {
	c        *vortex.Column
	s        sel
	nullable bool
}

func (x src) row(j int) int { return x.s.row(j) }

// null reports whether the j-th selected row is null. A column whose type is not nullable is
// never asked.
func (x src) null(j int) bool { return x.nullable && x.c.Null(x.row(j)) }

// owner holds the buffers and the children of an array being built: all of them are released
// when the array has taken its own references, or when the build failed.
type owner struct {
	bufs []*memory.Buffer
	kids []arrow.ArrayData
}

// alloc adds a buffer of size bytes.
func (o *owner) alloc(a memory.Allocator, size int) *memory.Buffer {
	b := memory.NewResizableBuffer(a)
	b.Resize(size)
	o.bufs = append(o.bufs, b)
	return b
}

func (o *owner) release() {
	for _, b := range o.bufs {
		if b != nil {
			b.Release()
		}
	}
	for _, k := range o.kids {
		k.Release()
	}
}

// kernel fills o with the data buffers (after the validity one) and the children of an array.
type kernel func(a memory.Allocator, x src, dt arrow.DataType, o *owner) error

var kernels = map[arrow.Type]kernel{
	arrow.INT8: prim(arrow.Int8Traits), arrow.INT16: prim(arrow.Int16Traits),
	arrow.INT32: prim(arrow.Int32Traits), arrow.INT64: prim(arrow.Int64Traits),
	arrow.UINT8: prim(arrow.Uint8Traits), arrow.UINT16: prim(arrow.Uint16Traits),
	arrow.UINT32: prim(arrow.Uint32Traits), arrow.UINT64: prim(arrow.Uint64Traits),
	arrow.FLOAT16: prim(arrow.Uint16Traits), arrow.FLOAT32: prim(arrow.Float32Traits),
	arrow.FLOAT64: prim(arrow.Float64Traits),
	arrow.DATE32:  prim(arrow.Int32Traits), arrow.DATE64: prim(arrow.Int64Traits),
	arrow.TIME32: prim(arrow.Int32Traits), arrow.TIME64: prim(arrow.Int64Traits),
	arrow.TIMESTAMP:  prim(arrow.Int64Traits),
	arrow.DECIMAL128: decimal, arrow.DECIMAL256: decimal,
	arrow.BOOL:   boolean,
	arrow.STRING: varlen, arrow.BINARY: varlen,
	arrow.STRING_VIEW: view, arrow.BINARY_VIEW: view,
	arrow.FIXED_SIZE_BINARY: fixedBinary,
}

// nested are the kernels that call convert: they are not in kernels, which would be an
// initialization cycle.
func nested(id arrow.Type) kernel {
	switch id {
	case arrow.STRUCT:
		return structKernel
	case arrow.LIST, arrow.MAP:
		return list
	default: // arrow.FIXED_SIZE_LIST
		return fixedList
	}
}

// convert copies the rows s of c into an Arrow array of type dt, which the caller owns.
func convert(a memory.Allocator, c *vortex.Column, dt arrow.DataType, s sel) (arrow.ArrayData, error) {
	x := src{c: c, s: s, nullable: c.Type().Nullable()}
	o := &owner{}
	defer o.release()
	if dt.ID() == arrow.NULL {
		return array.NewData(dt, s.n, []*memory.Buffer{nil}, nil, s.n, 0), nil
	}
	valid, nulls := x.validity(a)
	o.bufs = []*memory.Buffer{valid}
	kdt := dt
	if e, ok := dt.(arrow.ExtensionType); ok {
		kdt = e.StorageType()
	}
	kern, ok := kernels[kdt.ID()]
	if c.Type().Kind() == vortex.Variant {
		kern = variantKernel
	} else if !ok {
		kern = nested(kdt.ID())
	}
	if err := kern(a, x, kdt, o); err != nil {
		return nil, err
	}
	return array.NewData(dt, s.n, o.bufs, o.kids, nulls, 0), nil
}

// validity returns the validity bitmap of the rows, nil when there is no null, and the null count.
func (x src) validity(a memory.Allocator) (*memory.Buffer, int) {
	var buf *memory.Buffer
	nulls := 0
	if !x.nullable {
		return nil, 0
	}
	if x.s.idx == nil { // a range of rows: the bitmap is copied as a block
		bits, off, ok := x.c.Validity()
		if !ok {
			return nil, 0
		}
		off += x.s.off
		if nulls = x.s.n - bitutil.CountSetBits(bits, off, x.s.n); nulls == 0 {
			return nil, 0
		}
		buf = memory.NewResizableBuffer(a)
		buf.Resize(int(bitutil.BytesForBits(int64(x.s.n))))
		bitutil.CopyBitmap(bits, off, x.s.n, buf.Bytes(), 0)
		return buf, nulls
	}
	for j := range x.s.n {
		if !x.c.Null(x.row(j)) {
			continue
		}
		if buf == nil {
			buf = memory.NewResizableBuffer(a)
			buf.Resize(int(bitutil.BytesForBits(int64(x.s.n))))
			memory.Set(buf.Bytes(), 0xff)
		}
		bitutil.ClearBit(buf.Bytes(), j)
		nulls++
	}
	return buf, nulls
}

// traits is what the numeric traits of arrow-go offer.
type traits[T vortex.Number] interface {
	BytesRequired(n int) int
	CastFromBytes(b []byte) []T
}

// prim copies a numeric column as its storage type T.
func prim[T vortex.Number](tr traits[T]) kernel {
	return func(a memory.Allocator, x src, _ arrow.DataType, o *owner) error {
		vals, err := vortex.Values[T](x.c)
		if err != nil {
			return err
		}
		out := tr.CastFromBytes(o.alloc(a, tr.BytesRequired(x.s.n)).Bytes())
		if x.s.idx == nil {
			copy(out, vals[x.s.off:x.s.off+x.s.n])
			return nil
		}
		for j, r := range x.s.idx {
			out[j] = vals[r]
		}
		return nil
	}
}

// decimal copies the two (decimal128) or four (decimal256) words of each value.
func decimal(a memory.Allocator, x src, dt arrow.DataType, o *owner) error {
	w := dt.(arrow.DecimalType).BitWidth() / 64
	if data, width := x.c.FixedBytes(); width == 8*w && x.s.idx == nil { // stored as Arrow stores it
		copy(o.alloc(a, width*x.s.n).Bytes(), data[x.s.off*width:(x.s.off+x.s.n)*width])
		return nil
	}
	out := arrow.Uint64Traits.CastFromBytes(o.alloc(a, 8*w*x.s.n).Bytes())
	for j := range x.s.n {
		if x.null(j) {
			continue
		}
		words := x.c.Decimal(x.row(j)).Words()
		copy(out[j*w:(j+1)*w], words[:w])
	}
	return nil
}

func boolean(a memory.Allocator, x src, _ arrow.DataType, o *owner) error {
	out := o.alloc(a, int(bitutil.BytesForBits(int64(x.s.n)))).Bytes()
	if x.s.idx == nil { // the value of a null row is unspecified in Arrow too
		bits, off := x.c.Bits()
		bitutil.CopyBitmap(bits, off+x.s.off, x.s.n, out, 0)
		return nil
	}
	memory.Set(out, 0)
	for j := range x.s.n {
		if !x.null(j) && x.c.Bool(x.row(j)) {
			bitutil.SetBit(out, j)
		}
	}
	return nil
}

// varlen copies a utf8 or binary column: 32-bit offsets, then the bytes.
func varlen(a memory.Allocator, x src, _ arrow.DataType, o *owner) error {
	data, starts, ends := x.c.Ranges()
	offs := arrow.Int32Traits.CastFromBytes(o.alloc(a, 4*(x.s.n+1)).Bytes())
	total := 0
	for j := range x.s.n {
		offs[j] = int32(total)
		if r := x.row(j); !x.null(j) {
			total += ends[r] - starts[r]
		}
	}
	if err := checkOffset(total); err != nil {
		return err
	}
	offs[x.s.n] = int32(total)
	out := o.alloc(a, total).Bytes()
	for j := range x.s.n {
		if r := x.row(j); !x.null(j) {
			copy(out[offs[j]:], data[starts[r]:ends[r]])
		}
	}
	return nil
}

// inlineMax is the size up to which a view holds its bytes itself.
const inlineMax = 12

// view copies a utf8 or binary column as views: the values over 12 bytes go to one buffer.
func view(a memory.Allocator, x src, _ arrow.DataType, o *owner) error {
	long := 0
	for j := range x.s.n {
		if !x.null(j) {
			if n := len(x.c.Bytes(x.row(j))); n > inlineMax {
				long += n
			}
		}
	}
	if err := checkOffset(long); err != nil {
		return err
	}
	views := arrow.ViewHeaderTraits.CastFromBytes(o.alloc(a, arrow.ViewHeaderTraits.BytesRequired(x.s.n)).Bytes())
	var data []byte
	if long > 0 {
		data = o.alloc(a, long).Bytes()
	}
	pos := 0
	for j := range x.s.n {
		views[j] = arrow.ViewHeader{}
		if x.null(j) {
			continue
		}
		b := x.c.Bytes(x.row(j))
		views[j].SetBytes(b)
		if len(b) > inlineMax {
			copy(data[pos:], b)
			views[j].SetIndexOffset(0, int32(pos))
			pos += len(b)
		}
	}
	return nil
}

// fixedBinary copies a uuid column: 16 bytes a value.
func fixedBinary(a memory.Allocator, x src, dt arrow.DataType, o *owner) error {
	w := dt.(*arrow.FixedSizeBinaryType).ByteWidth
	out := o.alloc(a, w*x.s.n).Bytes()
	if x.s.idx == nil {
		data, _ := x.c.FixedBytes()
		copy(out, data[x.s.off*w:(x.s.off+x.s.n)*w])
		return nil
	}
	for j := range x.s.n {
		if !x.null(j) {
			copy(out[j*w:(j+1)*w], x.c.Bytes(x.row(j)))
		}
	}
	return nil
}

func structKernel(a memory.Allocator, x src, dt arrow.DataType, o *owner) error {
	for k, f := range dt.(*arrow.StructType).Fields() {
		child, err := convert(a, x.c.Field(k), f.Type, x.s)
		if err != nil {
			return err
		}
		o.kids = append(o.kids, child)
	}
	return nil
}

// variantRows is what the variant kernel reads: a Variant column.
type variantRows interface {
	VariantBytes(i int) (metadata, value []byte, err error)
}

func variantKernel(a memory.Allocator, x src, _ arrow.DataType, o *owner) error {
	return variantInto(a, x.c, x.s, o)
}

// variantInto builds the metadata and value binaries of the rows s of a Variant column. A null
// row is an empty value, under the validity of the struct.
func variantInto(a memory.Allocator, v variantRows, s sel, o *owner) error {
	mb := array.NewBinaryBuilder(a, arrow.BinaryTypes.Binary)
	defer mb.Release()
	vb := array.NewBinaryBuilder(a, arrow.BinaryTypes.Binary)
	defer vb.Release()
	total := 0
	for j := range s.n {
		md, val, err := v.VariantBytes(s.row(j))
		if err != nil {
			return err
		}
		total += len(md) + len(val)
		if err := checkOffset(total); err != nil {
			return err
		}
		mb.Append(append([]byte{}, md...))
		vb.Append(append([]byte{}, val...))
	}
	for _, b := range []*array.BinaryBuilder{mb, vb} {
		arr := b.NewArray()
		d := arr.Data()
		d.Retain()
		arr.Release()
		o.kids = append(o.kids, d)
	}
	return nil
}

// ranges returns, for each selected row of a list column, where its elements are in Elems and
// how many they are. A null list has none; a fixed-size list has size of them, null or not.
func ranges(x src, size int) (starts, lens []int, total int) {
	starts, lens = make([]int, x.s.n), make([]int, x.s.n)
	for j := range x.s.n {
		start, end := x.c.List(x.row(j))
		starts[j], lens[j] = start, end-start
		if size > 0 {
			lens[j] = size
		} else if x.null(j) {
			lens[j] = 0
		}
		total += lens[j]
	}
	return starts, lens, total
}

// elemSel selects the elements of the rows, in row order. Ranges that follow each other are
// one block; overlapping or unordered ones (a list view) are gathered one by one.
func elemSel(starts, lens []int, total int) sel {
	next, first := -1, 0
	for j, l := range lens {
		if l == 0 {
			continue
		}
		if next < 0 {
			first = starts[j]
		} else if starts[j] != next {
			idx := make([]int, 0, total)
			for r, n := range lens {
				for e := range n {
					idx = append(idx, starts[r]+e)
				}
			}
			return sel{n: total, idx: idx}
		}
		next = starts[j] + l
	}
	return sel{off: first, n: total}
}

// list copies a list or a map column: 32-bit offsets and the gathered elements.
func list(a memory.Allocator, x src, dt arrow.DataType, o *owner) error {
	starts, lens, total := ranges(x, 0)
	if err := checkOffset(total); err != nil {
		return err
	}
	offs := arrow.Int32Traits.CastFromBytes(o.alloc(a, 4*(x.s.n+1)).Bytes())
	sum := 0
	for j, l := range lens {
		offs[j] = int32(sum)
		sum += l
	}
	offs[x.s.n] = int32(sum)
	return elems(a, x, dt, elemSel(starts, lens, total), o)
}

// fixedList copies a fixed-size list column.
func fixedList(a memory.Allocator, x src, dt arrow.DataType, o *owner) error {
	starts, lens, total := ranges(x, int(dt.(*arrow.FixedSizeListType).Len()))
	return elems(a, x, dt, elemSel(starts, lens, total), o)
}

func elems(a memory.Allocator, x src, dt arrow.DataType, s sel, o *owner) error {
	child, err := convert(a, x.c.Elems(), dt.(arrow.ListLikeType).Elem(), s)
	if err != nil {
		return err
	}
	o.kids = append(o.kids, child)
	return nil
}
