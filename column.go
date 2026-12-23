package vortex

import (
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/fclairamb/vortex-go/internal/array"
	"github.com/fclairamb/vortex-go/internal/unsafex"
	"github.com/fclairamb/vortex-go/internal/variant"
)

// Number is the set of the Go types a numeric column can be read as.
type Number interface {
	~int8 | ~int16 | ~int32 | ~int64 | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~float32 | ~float64
}

// Batch is a group of rows of the columns of a scan. It and its columns are valid for one
// iteration of the loop, or until the release of Keep.
type Batch struct {
	pool   *array.Pool // the buffers of the scan
	mapped *mapped     // the memory of a mapped file, nil otherwise
	cols   []*Column
	n      int
	kept   bool // Keep detached the batch from the scan, which no longer reuses it
	picked bool // the batch reads the picked rows of the scanner, which a Keep takes from it
}

// Keep extends the life of the memory of the batch past the loop iteration: the batch, its
// columns, the slices that Values, Bytes, Bits, Ranges, FixedBytes and Validity return for
// them, and the values that Dict returns, stay valid until release is called. The scan goes
// on: the next batch is decoded into other memory. Keep must be called during the iteration
// that returns the batch. Take the columns (Col) after Keep: a *Column taken before it still
// points at the scan's storage.
//
// release may be called from any goroutine; a second call does nothing. Until then, the
// memory of the batch is out of the scan's reuse: a consumer that keeps every batch allocates
// as much as one that copies them, without the copies. With a file of OpenMapped, the mapping
// stays until the last kept batch is released, even past Close.
func (b *Batch) Keep() (release func()) {
	hold := b.pool.Keep()
	m := b.mapped
	if m != nil {
		m.retain()
	}
	if !b.kept { // the scanner reuses its headers: the batch takes copies of them
		b.kept = true
		cols := make([]*Column, len(b.cols))
		for i, c := range b.cols {
			cols[i] = &Column{arr: c.arr.Clone(), typ: c.typ}
		}
		b.cols = cols
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			hold.Drop()
			if m != nil {
				m.end()
			}
		})
	}
}

// Len is the number of rows of the batch.
func (b *Batch) Len() int { return b.n }

// Col returns the column i of the batch, in the order the columns were asked for. It
// panics when i is out of range.
func (b *Batch) Col(i int) *Column { return b.cols[i] }

// Column is a view of the values of one column in a batch.
type Column struct {
	arr *array.Array
	typ Type
}

// Type is the logical type of the column.
func (c *Column) Type() Type { return c.typ }

// Len is the number of rows of the column: the one of the batch for a column of a batch, the
// number of elements for Elems, and the number of values for the values of Dict.
func (c *Column) Len() int { return c.arr.Len }

// checkRow panics when row i is not in the column.
func (c *Column) checkRow(i int) {
	if i < 0 || i >= c.arr.Len {
		panic(fmt.Sprintf("vortex: row %d out of range [0, %d)", i, c.arr.Len))
	}
}

// Null reports whether row i is null. It panics when i is out of range.
func (c *Column) Null(i int) bool {
	c.checkRow(i)
	return c.arr.Null(i)
}

// Bool returns the value of row i of a Bool column. It panics when the column is of
// another type, and when i is out of range.
func (c *Column) Bool(i int) bool {
	if c.arr.Type.Kind != array.Bool {
		panic(fmt.Sprintf("vortex: Bool on a column of type %s", c.typ))
	}
	c.checkRow(i)
	return c.arr.Bits.Get(i)
}

// Field returns the field i of a Struct column. It panics when the column is of another
// type, and when i is out of range.
func (c *Column) Field(i int) *Column {
	if c.arr.Type.Kind != array.Struct {
		panic(fmt.Sprintf("vortex: Field on a column of type %s", c.typ))
	}
	if i < 0 || i >= len(c.arr.Fields) {
		panic(fmt.Sprintf("vortex: field %d out of range [0, %d)", i, len(c.arr.Fields)))
	}
	return &Column{arr: c.arr.Fields[i], typ: c.typ.fields[i].Type}
}

// Bytes returns the bytes of row i of a Utf8, Binary or UUID column: a view, valid until the
// next batch. It panics when the column is of another type, and when i is out of range.
func (c *Column) Bytes(i int) []byte {
	k := c.typ.kind
	if k != Utf8 && k != Binary && k != UUID {
		panic(fmt.Sprintf("vortex: Bytes on a column of type %s", c.typ))
	}
	c.checkRow(i)
	if k == UUID {
		return c.arr.Elems.Data[i*uuidSize : (i+1)*uuidSize : (i+1)*uuidSize]
	}
	return c.arr.Data[c.arr.Starts[i]:c.arr.Ends[i]:c.arr.Ends[i]]
}

// uuidSize is the number of bytes of a UUID.
const uuidSize = 16

// Validity returns the validity of the column as a bitmap, least significant bit first: row i
// is valid when bit off+i of bits is set. ok is false, and bits nil, when every row is valid.
// The bitmap is a view, valid like the batch, except for a column of the Null type, whose rows
// are all null: bits is then a bitmap of zeros, allocated.
func (c *Column) Validity() (bits []byte, off int, ok bool) {
	a := c.arr
	if a.Type.Kind == array.Null {
		return make([]byte, (a.Len+7)/8), 0, true
	}
	if a.Validity == nil {
		return nil, 0, false
	}
	return a.Validity.Bytes, a.Validity.Off, true
}

// Bits returns the values of a Bool column as a bitmap, least significant bit first: row i is
// true when bit off+i of bits is set. The value of a null row is unspecified. The bitmap is a
// view, valid like the batch. It panics when the column is of another type.
func (c *Column) Bits() (bits []byte, off int) {
	if c.arr.Type.Kind != array.Bool {
		panic(fmt.Sprintf("vortex: Bits on a column of type %s", c.typ))
	}
	return c.arr.Bits.Bytes, c.arr.Bits.Off
}

// Ranges returns the bytes of a Utf8 or Binary column and, for each row, the range of them that
// holds it: row i is data[starts[i]:ends[i]]. Ranges may overlap and come in any order, and the
// range of a null row is unspecified. The three slices are views, valid like the batch. It
// panics when the column is of another type.
func (c *Column) Ranges() (data []byte, starts, ends []int) {
	if k := c.typ.kind; k != Utf8 && k != Binary {
		panic(fmt.Sprintf("vortex: Ranges on a column of type %s", c.typ))
	}
	return c.arr.Data, c.arr.Starts[:c.arr.Len], c.arr.Ends[:c.arr.Len]
}

// Dict returns the dictionary the rows of the batch were read from: row i is the row codes[i] of
// values, and codes[i] is -1 when row i is null. A caller that groups or compares the rows can
// then work once per value, and on integers for the rows. ok is false when the file does not
// store these rows in a dictionary layout: the choice is the writer's, and it can change from
// one batch to the next. The other accessors work either way.
//
// The codes are written in buf, which is grown when it is too small (nil is fine), and are the
// caller's to keep. values is a view, valid like the batch. Batches that share a dictionary
// return the same pointer, so what was computed for each value holds while values does not
// change; a column may have several dictionaries, one after the other. The values may hold a
// value twice, a null, and values that no row of the batch has.
func (c *Column) Dict(buf []int) (codes []int, values *Column, ok bool) {
	d := c.arr.Dict
	if d == nil {
		return nil, nil, false
	}
	v := d.View(func(a *array.Array) any { return &Column{arr: a, typ: c.typ} })
	return c.arr.DictCodes(buf), v.(*Column), true
}

// FixedBytes returns the values of a Decimal or a UUID column, width bytes each: row i is
// data[i*width:(i+1)*width]. A decimal is the unscaled value in little-endian two's complement,
// at the width the file stores it at (1, 2, 4, 8, 16 or 32 bytes); a UUID is its 16 bytes. The
// value of a null row is unspecified. data is a view, valid like the batch. It panics when the
// column is of another type.
func (c *Column) FixedBytes() (data []byte, width int) {
	switch c.typ.kind {
	case KindDecimal:
		return c.arr.Data[:c.arr.Len*c.arr.Width], c.arr.Width
	case UUID:
		return c.arr.Elems.Data[:c.arr.Len*uuidSize], uuidSize
	}
	panic(fmt.Sprintf("vortex: FixedBytes on a column of type %s", c.typ))
}

// Decimal returns the unscaled value of row i of a Decimal column, whatever its precision
// and the width it is stored at. It panics when the column is of another type, and when i
// is out of range.
func (c *Column) Decimal(i int) Decimal {
	if c.typ.kind != KindDecimal {
		panic(fmt.Sprintf("vortex: Decimal on a column of type %s", c.typ))
	}
	c.checkRow(i)
	w := c.arr.Width
	return decimalFromLE(c.arr.Data[i*w : (i+1)*w])
}

// Elems returns the elements of a List, FixedSizeList or Map column, all the rows' together.
// For a map, they are structs of two fields, the key and the value. List gives the range of
// a row. It panics when the column is of another type.
func (c *Column) Elems() *Column {
	switch c.typ.kind {
	case List, FixedSizeList:
		return &Column{arr: c.arr.Elems, typ: *c.typ.elem}
	case Map:
		entry := Type{kind: Struct, fields: []Field{{Name: "key", Type: *c.typ.elem}, {Name: "value", Type: *c.typ.value}}}
		return &Column{arr: c.arr.Elems, typ: entry}
	}
	panic(fmt.Sprintf("vortex: Elems on a column of type %s", c.typ))
}

// List returns the range of Elems that holds row i of a List, FixedSizeList or Map column:
// the elements from start to end, end excluded. Ranges of different rows may overlap. It
// panics when the column is of another type, and when i is out of range.
func (c *Column) List(i int) (start, end int) {
	switch c.typ.kind {
	case List, Map:
		c.checkRow(i)
		return c.arr.Starts[i], c.arr.Ends[i]
	case FixedSizeList:
		c.checkRow(i)
		return i * c.typ.Size(), (i + 1) * c.typ.Size()
	}
	panic(fmt.Sprintf("vortex: List on a column of type %s", c.typ))
}

// VariantDecimal is a decimal inside a Variant value. A Variant carries the scale of each
// decimal, which Decimal does not: the value is Value divided by 10 to the power Scale.
type VariantDecimal struct {
	Value Decimal
	Scale int
}

// String prints the decimal, like Decimal.Text with the scale of the value.
func (d VariantDecimal) String() string { return d.Value.Text(d.Scale) }

// variantDecimal builds the VariantDecimal of unscaled little-endian bytes.
func variantDecimal(unscaled []byte, scale int) any {
	return VariantDecimal{Value: decimalFromLE(unscaled), Scale: scale}
}

// Variant decodes row i of a Variant column, a null row being nil. The value is nil, a bool, an
// int64, a float64, a string, a []byte, a time.Time (a date, a time of day on 1970-01-01, or a
// timestamp, in UTC), a VariantDecimal, a []any or a map[string]any. Every call allocates: the
// result is a copy, valid after the batch. An error means the value of the file is damaged. It
// panics when the column is not a Variant, and when i is out of range.
func (c *Column) Variant(i int) (any, error) {
	if c.typ.kind != Variant {
		panic(fmt.Sprintf("vortex: Variant on a column of type %s", c.typ))
	}
	c.checkRow(i)
	return c.arr.VariantValue(i, variantDecimal)
}

// VariantBytes returns the Parquet Variant encoding of row i of a Variant column: its metadata
// and its value, both nil for a null row. When the column stores the row unshredded the bytes
// are a view, valid until the next batch; when it is shredded they are re-encoded, a copy. An
// error means the value of the file is damaged. It panics when the column is not a Variant,
// and when i is out of range.
func (c *Column) VariantBytes(i int) (metadata, value []byte, err error) {
	if c.typ.kind != Variant {
		panic(fmt.Sprintf("vortex: VariantBytes on a column of type %s", c.typ))
	}
	c.checkRow(i)
	if c.arr.Null(i) {
		return nil, nil, nil
	}
	if m, v, ok := c.arr.VariantRaw(i); ok {
		return m, v, nil
	}
	x, err := c.arr.VariantValue(i, variantDecimal)
	if err != nil {
		return nil, nil, err
	}
	enc := variant.Encoder{Decimal: variantDecimalOf}
	m, v, err := enc.Encode(x)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	return slices.Clone(m), slices.Clone(v), nil
}

var ptypeOfGo = map[reflect.Kind]array.PType{
	reflect.Int8: array.I8, reflect.Int16: array.I16, reflect.Int32: array.I32, reflect.Int64: array.I64,
	reflect.Uint8: array.U8, reflect.Uint16: array.U16, reflect.Uint32: array.U32, reflect.Uint64: array.U64,
	reflect.Float32: array.F32, reflect.Float64: array.F64,
}

// Values returns the values of a numeric column as a slice of T, null rows included (their
// value is unspecified: check Null). It returns an error, naming both types, when the column
// is not a T. A f16 column is read as float32, or as uint16 for its 16 bits (the float16 of
// Arrow); int16 is refused. The slice is a view, valid for the iteration, except for the
// float32 of a f16 column, which is a copy.
func Values[T Number](c *Column) ([]T, error) {
	if c.arr.Skipped != nil {
		return nil, c.arr.Skipped
	}
	want := ptypeOfGo[reflect.TypeFor[T]().Kind()]
	have := c.arr.Type
	if have.Kind == array.Decimal && want == array.I64 && c.typ.precision <= maxInt64Digits {
		return decimalValues[T](c)
	}
	f16Read := have.PType == array.F16 && (want == array.F32 || want == array.U16)
	if have.Kind != array.Prim || (have.PType != want && !f16Read) {
		return nil, fmt.Errorf("vortex: Values[%s] on a column of type %s", reflect.TypeFor[T](), c.typ)
	}
	if have.PType == array.F16 && want == array.F32 {
		return unsafex.Slice[T](halves(c.arr.Data)), nil
	}
	return unsafex.Slice[T](c.arr.Data), nil
}

// halves widens little-endian half floats into little-endian float32 values.
func halves(b []byte) []byte {
	out := make([]byte, 2*len(b))
	for i := 0; i < len(b); i += 2 {
		f := half(uint32(b[i]) | uint32(b[i+1])<<8)
		out[2*i], out[2*i+1], out[2*i+2], out[2*i+3] = byte(f), byte(f>>8), byte(f>>16), byte(f>>24)
	}
	return out
}

// half converts the bits of a binary16 into the bits of the binary32 of the same value.
func half(h uint32) uint32 {
	sign, exp, mant := (h&0x8000)<<16, (h>>10)&0x1f, h&0x3ff
	switch {
	case exp == 0x1f: // infinity, NaN
		return sign | 0x7f800000 | mant<<13
	case exp != 0:
		return sign | (exp+112)<<23 | mant<<13
	case mant == 0:
		return sign
	}
	e := uint32(113)
	for mant&0x400 == 0 { // a subnormal: normalize it
		mant <<= 1
		e--
	}
	return sign | e<<23 | (mant&0x3ff)<<13
}

// maxInt64Digits is the greatest precision whose values all fit in an int64.
const maxInt64Digits = 18

// decimalValues reads a decimal column of precision 18 or less as int64, whatever the width
// it is stored at.
func decimalValues[T Number](c *Column) ([]T, error) {
	w := c.arr.Width
	if w == 8 {
		return unsafex.Slice[T](c.arr.Data), nil
	}
	out := make([]T, c.arr.Len)
	for i := range out {
		d := decimalFromLE(c.arr.Data[i*w : (i+1)*w])
		v, ok := d.Int64()
		if !ok {
			return nil, fmt.Errorf("%w: decimal value at row %d does not fit in an int64", ErrCorrupt, i)
		}
		out[i] = T(v)
	}
	return out, nil
}
