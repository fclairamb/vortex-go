package vortexarrow

import (
	"errors"
	"fmt"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/encoded"

	vortex "github.com/fclairamb/vortex-go"
)

// The conversion of an Arrow column into a vortex.Data. The values are views of the Arrow buffers
// where the layouts agree (numbers, and the bytes of strings and binaries), and are copied into
// scratch buffers, reused from one Write to the next, where they do not: booleans, offsets,
// decimals, null masks, and every column read through a dictionary, run ends, or list ranges.

// pool hands out slices that stay valid until reset: the scratch buffers of one Write.
type pool[T any] struct {
	bufs [][]T
	used int
}

// get returns a zeroed slice of n values.
func (p *pool[T]) get(n int) []T {
	if p.used == len(p.bufs) {
		p.bufs = append(p.bufs, nil)
	}
	b := p.bufs[p.used]
	if cap(b) < n {
		b = make([]T, n)
	} else {
		b = b[:n]
		clear(b)
	}
	p.bufs[p.used] = b
	p.used++
	return b
}

func (p *pool[T]) reset() { p.used = 0 }

// converter holds the scratch buffers of a Writer.
type converter struct {
	bools pool[bool]
	ints  pool[int]
	bytes pool[[]byte]
	decs  pool[vortex.Decimal]
}

func (c *converter) reset() {
	c.bools.reset()
	c.ints.reset()
	c.bytes.reset()
	c.decs.reset()
}

// wsel selects the n rows of an array to convert: the rows off to off+n-1, or the rows of rows
// when it is not nil, as indexes into the array (a dictionary, run ends and list ranges give
// them).
type wsel struct {
	rows []int
	// null marks rows that are null on top of the nulls of the array (a null index of a
	// dictionary), nil for none.
	null []bool
	// hidden marks rows under a null ancestor: their values are never read, and a null there is
	// not an error in a non-nullable field.
	hidden []bool
	off, n int
}

func (s *wsel) at(j int) int {
	if s.rows != nil {
		return s.rows[j]
	}
	return s.off + j
}

// data converts the rows s of arr, the column path, into the Data of a field that is nullable or
// not.
func (c *converter) data(path string, arr arrow.Array, nullable bool, s *wsel) (vortex.Data, error) {
	switch a := arr.(type) {
	case *array.Null:
		return vortex.OfNulls(s.n), nil
	case *array.Dictionary:
		return c.dictionary(path, a, nullable, s)
	case *array.RunEndEncoded:
		return c.runEnds(path, a, nullable, s)
	case array.ExtensionArray:
		if a.DataType().(arrow.ExtensionType).ExtensionName() == variantName {
			return c.variant(path, a, nullable, s)
		}
		return c.data(path, a.Storage(), nullable, s)
	}
	nl, skip, err := c.masks(path, arr, nullable, s)
	if err != nil {
		return vortex.Data{}, err
	}
	d, err := c.values(path, arr, s, skip)
	if err != nil {
		return vortex.Data{}, err
	}
	if nl != nil {
		d = d.Nulls(nl)
	}
	return d, nil
}

// masks returns the null mask of the rows to give to the Data (nil when there is no null or the
// field is not nullable) and the rows whose value must not be read: the nulls and the hidden
// rows. A null in a non-nullable field is an error, unless the row is hidden.
func (c *converter) masks(path string, arr arrow.Array, nullable bool, s *wsel) (nl, skip []bool, err error) {
	if s.null == nil && arr.NullN() == 0 {
		return nil, s.hidden, nil
	}
	nl = c.bools.get(s.n)
	any := false
	for j := range nl {
		if (s.null != nil && s.null[j]) || arr.IsNull(s.at(j)) {
			nl[j] = true
			any = true
			if !nullable && (s.hidden == nil || !s.hidden[j]) {
				return nil, nil, fmt.Errorf("vortexarrow: field %q: null at row %d of a non-nullable field", path, j)
			}
		}
	}
	skip = nl
	if s.hidden != nil {
		skip = c.bools.get(s.n)
		for j := range skip {
			skip[j] = nl[j] || s.hidden[j]
		}
	}
	if !any || !nullable { // a null under a null ancestor, in a non-nullable field: nothing to say
		nl = nil
	}
	return nl, skip, nil
}

func isSkipped(skip []bool, j int) bool { return skip != nil && skip[j] }

// values converts the rows of arr, whose nulls are known: the rows of skip are not read.
func (c *converter) values(path string, arr arrow.Array, s *wsel, skip []bool) (vortex.Data, error) {
	switch a := arr.(type) {
	case *array.Boolean:
		out := c.bools.get(s.n)
		for j := range out {
			out[j] = !isSkipped(skip, j) && a.Value(s.at(j))
		}
		return vortex.OfBools(out), nil
	case *array.String, *array.LargeString, *array.StringView, *array.Binary, *array.LargeBinary,
		*array.BinaryView, *array.FixedSizeBinary:
		return c.byteValues(arr, s, skip), nil
	case *array.Decimal32, *array.Decimal64, *array.Decimal128, *array.Decimal256:
		return c.decimals(arr, s, skip), nil
	case *array.Struct:
		return c.structure(path, a, s, skip)
	case *array.FixedSizeList:
		return c.fixedList(path, a, s, skip)
	case *array.Map:
		return c.mapList(path, a, s, skip)
	case array.ListLike:
		return c.list(path, a, s, skip)
	}
	// the numbers, the dates, the times and the timestamps: the last case, the schema is valid
	return numbers(arr, s, skip), nil
}

// numbers gives the values of a fixed-width column as the integer or float of its width.
func numbers(arr arrow.Array, s *wsel, skip []bool) vortex.Data {
	switch arr.DataType().ID() {
	case arrow.INT8:
		return numeric(arr, s, skip, arrow.Int8Traits.CastFromBytes)
	case arrow.INT16:
		return numeric(arr, s, skip, arrow.Int16Traits.CastFromBytes)
	case arrow.INT32, arrow.DATE32, arrow.TIME32:
		return numeric(arr, s, skip, arrow.Int32Traits.CastFromBytes)
	case arrow.INT64, arrow.DATE64, arrow.TIME64, arrow.TIMESTAMP:
		return numeric(arr, s, skip, arrow.Int64Traits.CastFromBytes)
	case arrow.UINT8:
		return numeric(arr, s, skip, arrow.Uint8Traits.CastFromBytes)
	case arrow.UINT16, arrow.FLOAT16:
		return numeric(arr, s, skip, arrow.Uint16Traits.CastFromBytes)
	case arrow.UINT32:
		return numeric(arr, s, skip, arrow.Uint32Traits.CastFromBytes)
	case arrow.UINT64:
		return numeric(arr, s, skip, arrow.Uint64Traits.CastFromBytes)
	case arrow.FLOAT32:
		return numeric(arr, s, skip, arrow.Float32Traits.CastFromBytes)
	default: // arrow.FLOAT64
		return numeric(arr, s, skip, arrow.Float64Traits.CastFromBytes)
	}
}

// numeric is a view of the values buffer when the rows are consecutive, else a gathered copy.
func numeric[T vortex.Number](arr arrow.Array, s *wsel, skip []bool, cast func([]byte) []T) vortex.Data {
	d := arr.Data()
	var vals []T
	if b := d.Buffers()[1]; b != nil {
		vals = cast(b.Bytes())[d.Offset() : d.Offset()+d.Len()]
	}
	if s.rows == nil {
		return vortex.Of(vals[s.off : s.off+s.n])
	}
	out := make([]T, s.n)
	for j, p := range s.rows {
		if !isSkipped(skip, j) {
			out[j] = vals[p]
		}
	}
	return vortex.Of(out)
}

// bytesAt returns the reader of the bytes of a string, a binary or a fixed-size binary array: the
// slices point into its buffers.
func bytesAt(arr arrow.Array) func(int) []byte {
	var data []byte // the values buffer, the offsets of a string are into it
	if bufs := arr.Data().Buffers(); len(bufs) > 2 && bufs[2] != nil {
		data = bufs[2].Bytes()
	}
	switch a := arr.(type) {
	case *array.String:
		return func(i int) []byte { o := a.ValueOffset(i); return data[o : o+a.ValueLen(i)] }
	case *array.LargeString:
		return func(i int) []byte { o := int(a.ValueOffset(i)); return data[o : o+a.ValueLen(i)] }
	case *array.StringView:
		return func(i int) []byte {
			h := a.ValueHeader(i)
			if h.IsInline() {
				return h.InlineBytes()
			}
			buf := arr.Data().Buffers()[2+h.BufferIndex()].Bytes()
			return buf[h.BufferOffset() : h.BufferOffset()+int32(h.Len())]
		}
	case *array.Binary:
		return a.Value
	case *array.LargeBinary:
		return a.Value
	case *array.BinaryView:
		return a.Value
	default: // *array.FixedSizeBinary
		return arr.(*array.FixedSizeBinary).Value
	}
}

func (c *converter) byteValues(arr arrow.Array, s *wsel, skip []bool) vortex.Data {
	get := bytesAt(arr)
	out := c.bytes.get(s.n)
	for j := range out {
		if !isSkipped(skip, j) {
			out[j] = get(s.at(j))
		}
	}
	return vortex.OfBytes(out)
}

func (c *converter) decimals(arr arrow.Array, s *wsel, skip []bool) vortex.Data {
	out := c.decs.get(s.n)
	for j := range out {
		if isSkipped(skip, j) {
			continue
		}
		p := s.at(j)
		switch a := arr.(type) {
		case *array.Decimal32:
			out[j] = vortex.DecimalFromInt64(int64(a.Value(p)))
		case *array.Decimal64:
			out[j] = vortex.DecimalFromInt64(int64(a.Value(p)))
		case *array.Decimal128:
			v := a.Value(p)
			sign := uint64(v.HighBits() >> 63)
			out[j] = vortex.DecimalFromWords([4]uint64{v.LowBits(), uint64(v.HighBits()), sign, sign})
		default: // *array.Decimal256
			out[j] = vortex.DecimalFromWords(arr.(*array.Decimal256).Value(p).Array())
		}
	}
	return vortex.OfDecimals(out)
}

func (c *converter) structure(path string, a *array.Struct, s *wsel, skip []bool) (vortex.Data, error) {
	st := a.DataType().(*arrow.StructType)
	kids := make([]vortex.Data, a.NumField())
	for k, f := range st.Fields() {
		d, err := c.data(path+"."+f.Name, a.Field(k), f.Nullable, &wsel{rows: s.rows, off: s.off, n: s.n, hidden: skip})
		if err != nil {
			return vortex.Data{}, err
		}
		kids[k] = d
	}
	return vortex.OfStruct(kids...), nil
}

// fixedList gives the regular offsets of the rows and their elements, which a null row keeps.
func (c *converter) fixedList(path string, a *array.FixedSizeList, s *wsel, skip []bool) (vortex.Data, error) {
	dt := a.DataType().(*arrow.FixedSizeListType)
	size := int(dt.Len())
	offs := c.ints.get(s.n + 1)
	for j := range offs {
		offs[j] = j * size
	}
	first := a.Data().Offset()
	child := &wsel{off: (first + s.off) * size, n: s.n * size}
	if s.rows != nil || skip != nil {
		child = &wsel{rows: c.ints.get(s.n * size), n: s.n * size}
		if skip != nil {
			child.hidden = c.bools.get(s.n * size)
		}
		for j := range s.n {
			for k := range size {
				child.rows[j*size+k] = (first+s.at(j))*size + k
				if skip != nil {
					child.hidden[j*size+k] = skip[j]
				}
			}
		}
	}
	elems, err := c.data(path+"."+dt.ElemField().Name, a.ListValues(), dt.ElemField().Nullable, child)
	return vortex.OfList(offs, elems), err
}

// ranges gives the offsets of the rows and the selection of their elements.
func (c *converter) ranges(a array.ListLike, s *wsel, skip []bool) (offs []int, elems *wsel) {
	offs = c.ints.get(s.n + 1)
	plain := true
	switch a.(type) {
	case *array.ListView, *array.LargeListView:
		plain = false
	}
	if plain && s.rows == nil && skip == nil {
		// the offsets of a list never decrease: the elements are consecutive
		if s.n == 0 {
			return offs, &wsel{}
		}
		first, _ := a.ValueOffsets(s.off)
		for j := range s.n {
			start, _ := a.ValueOffsets(s.off + j)
			offs[j] = int(start - first)
		}
		_, last := a.ValueOffsets(s.off + s.n - 1)
		offs[s.n] = int(last - first)
		return offs, &wsel{off: int(first), n: offs[s.n]}
	}
	// the rows of a list view may overlap or come in any order, and a null row may have any
	// range: the elements are gathered
	var rows []int
	for j := range s.n {
		if !isSkipped(skip, j) {
			start, end := a.ValueOffsets(s.at(j))
			for e := start; e < end; e++ {
				rows = append(rows, int(e))
			}
		}
		offs[j+1] = len(rows)
	}
	return offs, &wsel{rows: rows, n: len(rows)}
}

func (c *converter) list(path string, a array.ListLike, s *wsel, skip []bool) (vortex.Data, error) {
	dt := a.DataType().(arrow.ListLikeType)
	offs, elems := c.ranges(a, s, skip)
	d, err := c.data(path+"."+dt.ElemField().Name, a.ListValues(), dt.ElemField().Nullable, elems)
	return vortex.OfList(offs, d), err
}

func (c *converter) mapList(path string, a *array.Map, s *wsel, skip []bool) (vortex.Data, error) {
	dt := a.DataType().(*arrow.MapType)
	offs, elems := c.ranges(a, s, skip)
	// arrow-go refuses a map with a null key: the keys of a map are valid, and are read as such
	keys, keyErr := c.data(path+".key", a.Keys(), false, elems)
	items, err := c.data(path+".value", a.Items(), dt.ItemField().Nullable, elems)
	return vortex.OfList(offs, vortex.OfStruct(keys, items)), errors.Join(keyErr, err)
}

// dictionary reads the values through the indices.
func (c *converter) dictionary(path string, a *array.Dictionary, nullable bool, s *wsel) (vortex.Data, error) {
	rows := c.ints.get(s.n)
	null := c.bools.get(s.n)
	for j := range rows {
		p := s.at(j)
		null[j] = (s.null != nil && s.null[j]) || a.IsNull(p)
		if !null[j] && (s.hidden == nil || !s.hidden[j]) {
			rows[j] = a.GetValueIndex(p)
		}
	}
	return c.data(path, a.Dictionary(), nullable, &wsel{rows: rows, n: s.n, null: null, hidden: s.hidden})
}

// runEnds reads the values through the run they are in.
func (c *converter) runEnds(path string, a *array.RunEndEncoded, nullable bool, s *wsel) (vortex.Data, error) {
	rows := c.ints.get(s.n)
	for j := range rows {
		if s.hidden == nil || !s.hidden[j] {
			rows[j] = encoded.FindPhysicalIndex(a.Data(), a.Data().Offset()+s.at(j))
		}
	}
	return c.data(path, a.Values(), nullable, &wsel{rows: rows, n: s.n, null: s.null, hidden: s.hidden})
}

// variant gives the metadata and the value of each row of a variant: both nil for a null row.
func (c *converter) variant(path string, a array.ExtensionArray, nullable bool, s *wsel) (vortex.Data, error) {
	st := a.Storage().(*array.Struct)
	_, skip, err := c.masks(path, st, nullable, s)
	if err != nil {
		return vortex.Data{}, err
	}
	dt := st.DataType().(*arrow.StructType)
	var parts [2][][]byte
	for k, name := range []string{"metadata", "value"} {
		i, _ := dt.FieldIdx(name)
		f := st.Field(i)
		get := bytesAt(f)
		parts[k] = c.bytes.get(s.n)
		for j := range parts[k] {
			if p := s.at(j); !isSkipped(skip, j) && f.IsValid(p) {
				parts[k][j] = get(p)
			}
		}
	}
	return vortex.OfVariantBytes(parts[0], parts[1]), nil
}
