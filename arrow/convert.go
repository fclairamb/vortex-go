package vortexarrow

import (
	"fmt"
	"math"
	"sync/atomic"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/bitutil"
	"github.com/apache/arrow-go/v18/arrow/memory"

	vortex "github.com/fclairamb/vortex-go"
)

// The conversion of a column of a batch into an Arrow array. The reader keeps the batch
// (vortex.Batch.Keep): the buffers whose layout is Arrow's are wrapped, not copied, and the
// others are built in buffers of the allocator.

// share is the memory of a kept batch that the arrays of a record wrap. It counts the wrapped
// buffers, and one more for the build of the record: the last release gives the batch back.
// It is the memory.Allocator of the buffers it wraps, which call Free on their last release.
type share struct {
	release func()
	refs    atomic.Int64
}

// newShare starts the count of a kept batch, at the reference of the build.
func newShare(release func()) *share {
	sh := &share{release: release}
	sh.refs.Store(1)
	return sh
}

// wrap makes a buffer of the bytes b of the batch.
func (sh *share) wrap(b []byte) *memory.Buffer {
	sh.refs.Add(1)
	return memory.NewBufferWithAllocator(b, sh)
}

// done drops a reference.
func (sh *share) done() {
	if sh.refs.Add(-1) == 0 {
		sh.release()
	}
}

// Free is the last release of a wrapped buffer.
func (sh *share) Free([]byte) { sh.done() }

// Allocate is never called: a wrapped buffer does not grow.
func (*share) Allocate(int) []byte { panic("vortexarrow: a buffer of a batch does not grow") }

// Reallocate is never called either.
func (*share) Reallocate(int, []byte) []byte { panic("vortexarrow: a buffer of a batch does not grow") }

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

// src is the rows of a column to convert.
type src struct {
	c        *vortex.Column
	sh       *share // the batch the buffers can be wrapped from, nil to copy every one
	s        sel
	nullable bool
}

// validRows returns whether a row of the column (not a selected one) is valid, read from the
// bitmap without a call per row to the column.
func (x src) validRows() func(r int) bool {
	bits, off, ok := x.c.Validity()
	if !x.nullable || !ok {
		return func(int) bool { return true }
	}
	return func(r int) bool { return bitutil.BitIsSet(bits, off+r) }
}

// whole reports whether the rows are a range: the buffers of the column hold them in order.
func (x src) whole() bool { return x.s.idx == nil }

// bitmap is the bits of the rows of bits, which start at bit off: wrapped when they start on a
// byte, copied into a buffer of the allocator otherwise.
func (x src) bitmap(a memory.Allocator, bits []byte, off int) *memory.Buffer {
	off += x.s.off
	size := int(bitutil.BytesForBits(int64(x.s.n)))
	if x.sh != nil && off%8 == 0 {
		return x.sh.wrap(bits[off/8 : off/8+size])
	}
	buf := memory.NewResizableBuffer(a)
	buf.Resize(size)
	bitutil.CopyBitmap(bits, off, x.s.n, buf.Bytes(), 0)
	return buf
}

// block is the bytes of the rows of a column of w bytes a row: wrapped, or copied.
func (x src) block(a memory.Allocator, data []byte, w int, o *owner) {
	data = data[x.s.off*w : (x.s.off+x.s.n)*w]
	if x.sh != nil {
		o.bufs = append(o.bufs, x.sh.wrap(data))
		return
	}
	copy(o.alloc(a, len(data)).Bytes(), data)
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

// convert makes the rows s of c an Arrow array of type dt, which the caller owns. The buffers
// of the batch are wrapped when sh is set, copied otherwise.
func convert(a memory.Allocator, sh *share, c *vortex.Column, dt arrow.DataType, s sel) (arrow.ArrayData, error) {
	x := src{c: c, sh: sh, s: s, nullable: c.Type().Nullable()}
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
	if x.whole() { // the bitmap as a block
		bits, off, ok := x.c.Validity()
		if !ok {
			return nil, 0
		}
		if nulls = x.s.n - bitutil.CountSetBits(bits, off+x.s.off, x.s.n); nulls == 0 {
			return nil, 0
		}
		return x.bitmap(a, bits, off), nulls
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
		if x.whole() {
			x.block(a, arrow.GetBytes(vals), tr.BytesRequired(1), o)
			return nil
		}
		out := tr.CastFromBytes(o.alloc(a, tr.BytesRequired(x.s.n)).Bytes())
		for j, r := range x.s.idx {
			out[j] = vals[r]
		}
		return nil
	}
}

// decimal copies the two (decimal128) or four (decimal256) words of each value.
func decimal(a memory.Allocator, x src, dt arrow.DataType, o *owner) error {
	w := dt.(arrow.DecimalType).BitWidth() / 64
	if data, width := x.c.FixedBytes(); width == 8*w && x.whole() { // stored as Arrow stores it
		x.block(a, data, width, o)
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
	if x.whole() { // the value of a null row is unspecified in Arrow too
		bits, off := x.c.Bits()
		o.bufs = append(o.bufs, x.bitmap(a, bits, off))
		return nil
	}
	out := o.alloc(a, int(bitutil.BytesForBits(int64(x.s.n)))).Bytes()
	memory.Set(out, 0)
	for j := range x.s.n {
		if !x.null(j) && x.c.Bool(x.row(j)) {
			bitutil.SetBit(out, j)
		}
	}
	return nil
}

// varlen makes a utf8 or binary column: 32-bit offsets, then the bytes. When the ranges of the
// rows follow each other, the bytes are wrapped and the offsets are the starts; otherwise the
// bytes of the valid rows are copied.
func varlen(a memory.Allocator, x src, _ arrow.DataType, o *owner) error {
	data, starts, ends := x.c.Ranges()
	offs := arrow.Int32Traits.CastFromBytes(o.alloc(a, 4*(x.s.n+1)).Bytes())
	if x.sh != nil && x.whole() && x.s.n > 0 {
		if base, end, ok := contiguous(starts[x.s.off:x.s.off+x.s.n], ends[x.s.off:x.s.off+x.s.n]); ok {
			if err := checkOffset(end - base); err != nil {
				return err
			}
			for j, st := range starts[x.s.off : x.s.off+x.s.n] {
				offs[j] = int32(st - base)
			}
			offs[x.s.n] = int32(end - base)
			o.bufs = append(o.bufs, x.sh.wrap(data[base:end]))
			return nil
		}
	}
	valid := x.validRows()
	total := 0
	for j := range x.s.n {
		offs[j] = int32(total)
		if r := x.row(j); valid(r) {
			total += ends[r] - starts[r]
		}
	}
	if err := checkOffset(total); err != nil {
		return err
	}
	offs[x.s.n] = int32(total)
	out := o.alloc(a, total).Bytes()
	for j := range x.s.n {
		if r := x.row(j); valid(r) {
			copy(out[offs[j]:], data[starts[r]:ends[r]])
		}
	}
	return nil
}

// contiguous reports whether each range starts where the one before ends, and gives the start
// of the first and the end of the last.
func contiguous(starts, ends []int) (base, end int, ok bool) {
	for j, st := range starts {
		if ends[j] < st || j > 0 && st != ends[j-1] {
			return 0, 0, false
		}
	}
	return starts[0], ends[len(ends)-1], true
}

// inlineMax is the size up to which a view holds its bytes itself.
const inlineMax = 12

// view makes a utf8 or binary column as views: the values over 12 bytes are in one buffer,
// the bytes of the batch themselves when they can be wrapped, a copy of them otherwise.
func view(a memory.Allocator, x src, _ arrow.DataType, o *owner) error {
	data, starts, ends := x.c.Ranges()
	views := arrow.ViewHeaderTraits.CastFromBytes(o.alloc(a, arrow.ViewHeaderTraits.BytesRequired(x.s.n)).Bytes())
	if x.sh != nil && len(data) <= maxOffset { // a view points anywhere in its buffer
		for j := range x.s.n {
			views[j] = arrow.ViewHeader{}
			if r := x.row(j); !x.null(j) {
				views[j].SetBytes(data[starts[r]:ends[r]])
				if ends[r]-starts[r] > inlineMax {
					views[j].SetIndexOffset(0, int32(starts[r]))
				}
			}
		}
		o.bufs = append(o.bufs, x.sh.wrap(data))
		return nil
	}
	long := 0
	for j := range x.s.n {
		if r := x.row(j); !x.null(j) && ends[r]-starts[r] > inlineMax {
			long += ends[r] - starts[r]
		}
	}
	if err := checkOffset(long); err != nil {
		return err
	}
	var out []byte
	if long > 0 {
		out = o.alloc(a, long).Bytes()
	}
	pos := 0
	for j := range x.s.n {
		views[j] = arrow.ViewHeader{}
		if x.null(j) {
			continue
		}
		r := x.row(j)
		b := data[starts[r]:ends[r]]
		views[j].SetBytes(b)
		if len(b) > inlineMax {
			copy(out[pos:], b)
			views[j].SetIndexOffset(0, int32(pos))
			pos += len(b)
		}
	}
	return nil
}

// fixedBinary copies a uuid column: 16 bytes a value.
func fixedBinary(a memory.Allocator, x src, dt arrow.DataType, o *owner) error {
	w := dt.(*arrow.FixedSizeBinaryType).ByteWidth
	if x.whole() {
		data, _ := x.c.FixedBytes()
		x.block(a, data, w, o)
		return nil
	}
	out := o.alloc(a, w*x.s.n).Bytes()
	for j := range x.s.n {
		if !x.null(j) {
			copy(out[j*w:(j+1)*w], x.c.Bytes(x.row(j)))
		}
	}
	return nil
}

func structKernel(a memory.Allocator, x src, dt arrow.DataType, o *owner) error {
	for k, f := range dt.(*arrow.StructType).Fields() {
		child, err := convert(a, x.sh, x.c.Field(k), f.Type, x.s)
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
	child, err := convert(a, x.sh, x.c.Elems(), dt.(arrow.ListLikeType).Elem(), s)
	if err != nil {
		return err
	}
	o.kids = append(o.kids, child)
	return nil
}
