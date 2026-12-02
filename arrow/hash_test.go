package vortexarrow

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
)

// The canonical hash of docs/testing.md, section 1, on Arrow arrays: a Go port of row_bytes
// (tools/oracle/oracle.py). For each row, the validity byte and, when valid, the value.

var (
	validByte = []byte{1}
	nullByte  = []byte{0}
)

func u32(n int) []byte { return binary.LittleEndian.AppendUint32(nil, uint32(n)) }

// rowBytes returns the canonical bytes of each row of arr.
func rowBytes(t testing.TB, arr arrow.Array) [][]byte {
	t.Helper()
	n := arr.Len()
	out := make([][]byte, n)
	valid := func(i int) bool { return arr.IsValid(i) }
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	switch a := arr.(type) {
	case array.ExtensionArray:
		return rowBytes(t, a.Storage())
	case *array.Null:
		for i := range out {
			out[i] = nullByte
		}
	case *array.Boolean:
		for i := range out {
			out[i] = cat(validByte, []byte{map[bool]byte{false: 0, true: 1}[a.Value(i)]})
		}
	case *array.String, *array.Binary, *array.StringView, *array.BinaryView:
		for i := range out {
			out[i] = cat(validByte, u32(len(bytesOf(a, i))), bytesOf(a, i))
		}
	case *array.Struct:
		kids := make([][][]byte, a.NumField())
		for k := range kids {
			kids[k] = rowBytes(t, a.Field(k))
		}
		for i := range out {
			parts := [][]byte{validByte}
			for _, k := range kids {
				parts = append(parts, k[i])
			}
			out[i] = cat(parts...)
		}
	case *array.FixedSizeList:
		size := int(a.DataType().(*arrow.FixedSizeListType).Len())
		vals := array.NewSlice(a.ListValues(), int64(a.Data().Offset()*size), int64((a.Data().Offset()+n)*size))
		defer vals.Release()
		kids := rowBytes(t, vals)
		for i := range out {
			out[i] = cat(append([][]byte{validByte}, kids[i*size:(i+1)*size]...)...)
		}
	case *array.Map:
		kids := rowBytes(t, a.ListValues())
		for i := range out {
			start, end := a.ValueOffsets(i)
			out[i] = cat(append([][]byte{validByte, u32(int(end - start))}, kids[start:end]...)...)
		}
	case *array.List:
		kids := rowBytes(t, a.ListValues())
		for i := range out {
			start, end := a.ValueOffsets(i)
			out[i] = cat(append([][]byte{validByte, u32(int(end - start))}, kids[start:end]...)...)
		}
	default:
		w := fixedWidth(t, arr)
		var buf []byte // an array of no row may have no buffer
		if b := arr.Data().Buffers()[1]; b != nil {
			buf = b.Bytes()
		}
		base := arr.Data().Offset() * w
		for i := range out {
			out[i] = cat(validByte, buf[base+i*w:base+(i+1)*w])
		}
	}
	for i := range out {
		if !valid(i) {
			out[i] = nullByte
		}
	}
	return out
}

func bytesOf(a arrow.Array, i int) []byte {
	switch a := a.(type) {
	case *array.String:
		return []byte(a.Value(i))
	case *array.Binary:
		return a.Value(i)
	case *array.StringView:
		return []byte(a.Value(i))
	default:
		return a.(*array.BinaryView).Value(i)
	}
}

func fixedWidth(t testing.TB, arr arrow.Array) int {
	t.Helper()
	switch dt := arr.DataType().(type) {
	case *arrow.FixedSizeBinaryType:
		return dt.ByteWidth
	case arrow.FixedWidthDataType:
		return dt.BitWidth() / 8
	}
	t.Fatalf("canonical hash: unsupported arrow type %s", arr.DataType())
	return 0
}

// columnHash accumulates the hash and the null count of one column path over several records.
type columnHash struct {
	h     hash.Hash
	nulls int64
	rows  int64
}

func (c *columnHash) add(rows [][]byte) {
	for _, r := range rows {
		c.h.Write(r)
		c.rows++
		if r[0] == 0 {
			c.nulls++
		}
	}
}

func (c *columnHash) sum() string { return hex.EncodeToString(c.h.Sum(nil)) }

// addColumn adds a column of a record under path, then, for a struct, its fields under
// path.field, where a row is null when the struct is (flatten of the oracle).
func addColumn(t testing.TB, hs map[string]*columnHash, path string, arr arrow.Array, rows [][]byte) {
	t.Helper()
	c, ok := hs[path]
	if !ok {
		c = &columnHash{h: sha256.New()}
		hs[path] = c
	}
	c.add(rows)
	st, ok := arr.(*array.Struct)
	if !ok {
		return
	}
	for k, f := range st.DataType().(*arrow.StructType).Fields() {
		kid := rowBytes(t, st.Field(k))
		for i := range kid {
			if rows[i][0] == 0 {
				kid[i] = nullByte
			}
		}
		addColumn(t, hs, path+"."+f.Name, st.Field(k), kid)
	}
}

// hashRecords hashes the records, by column path.
func hashRecords(t testing.TB, recs []arrow.RecordBatch) map[string]*columnHash {
	t.Helper()
	hs := map[string]*columnHash{}
	for _, rec := range recs {
		for i, f := range rec.Schema().Fields() {
			addColumn(t, hs, f.Name, rec.Column(i), rowBytes(t, rec.Column(i)))
		}
	}
	return hs
}

// TestRowBytes checks the port of row_bytes on arrays built by hand, against the bytes the
// oracle defines.
func TestRowBytes(t *testing.T) {
	a := memory.NewCheckedAllocator(memory.DefaultAllocator)
	defer a.AssertSize(t, 0)

	ints := array.NewInt32Builder(a)
	defer ints.Release()
	ints.AppendValues([]int32{1, 0}, []bool{true, false})
	i32 := ints.NewArray()
	defer i32.Release()
	got := rowBytes(t, i32)
	if want := [][]byte{{1, 1, 0, 0, 0}, {0}}; !equalRows(got, want) {
		t.Fatalf("int32: %v, want %v", got, want)
	}

	sb := array.NewStringBuilder(a)
	defer sb.Release()
	sb.AppendValues([]string{"ab", ""}, []bool{true, true})
	str := sb.NewArray()
	defer str.Release()
	if want := [][]byte{{1, 2, 0, 0, 0, 'a', 'b'}, {1, 0, 0, 0, 0}}; !equalRows(rowBytes(t, str), want) {
		t.Fatalf("string: %v", rowBytes(t, str))
	}

	bb := array.NewBooleanBuilder(a)
	defer bb.Release()
	bb.AppendValues([]bool{true, false}, nil)
	bo := bb.NewArray()
	defer bo.Release()
	if want := [][]byte{{1, 1}, {1, 0}}; !equalRows(rowBytes(t, bo), want) {
		t.Fatalf("bool: %v", rowBytes(t, bo))
	}

	lb := array.NewListBuilder(a, arrow.PrimitiveTypes.Int32)
	defer lb.Release()
	lb.Append(true)
	lb.ValueBuilder().(*array.Int32Builder).AppendValues([]int32{7}, nil)
	lb.AppendNull()
	list := lb.NewArray()
	defer list.Release()
	if want := [][]byte{{1, 1, 0, 0, 0, 1, 7, 0, 0, 0}, {0}}; !equalRows(rowBytes(t, list), want) {
		t.Fatalf("list: %v", rowBytes(t, list))
	}

	nb := array.NewNullBuilder(a)
	defer nb.Release()
	nb.AppendNulls(2)
	null := nb.NewArray()
	defer null.Release()
	if want := [][]byte{{0}, {0}}; !equalRows(rowBytes(t, null), want) {
		t.Fatalf("null: %v", rowBytes(t, null))
	}

	// a sliced array: the hash is of the rows of the slice
	sl := array.NewSlice(i32, 0, 1)
	defer sl.Release()
	if want := [][]byte{{1, 1, 0, 0, 0}}; !equalRows(rowBytes(t, sl), want) {
		t.Fatalf("slice: %v", rowBytes(t, sl))
	}

	hs := map[string]*columnHash{}
	rec := array.NewRecordBatch(arrow.NewSchema([]arrow.Field{{Name: "x", Type: arrow.PrimitiveTypes.Int32, Nullable: true}}, nil),
		[]arrow.Array{i32}, 2)
	defer rec.Release()
	hs = hashRecords(t, []arrow.RecordBatch{rec})
	if c := hs["x"]; c.nulls != 1 || c.rows != 2 || fmt.Sprint(len(c.sum())) != "64" {
		t.Fatalf("hashRecords: %+v", c)
	}
}

func equalRows(a, b [][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}
