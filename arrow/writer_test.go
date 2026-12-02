package vortexarrow

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"

	vortex "github.com/fclairamb/vortex-go"
	"github.com/fclairamb/vortex-go/internal/testutil"
)

// writeArrow writes the records through the adapter and returns the file.
func writeArrow(t testing.TB, s *arrow.Schema, recs []arrow.RecordBatch, o vortex.WriteOptions) []byte {
	t.Helper()
	r, err := array.NewRecordReader(s, recs)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Release()
	var buf bytes.Buffer
	if err := WriteRecords(&buf, r, o); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// roundTrip writes the records, reads the file back and returns the records read.
func roundTrip(t testing.TB, s *arrow.Schema, recs []arrow.RecordBatch, o vortex.WriteOptions) []arrow.RecordBatch {
	t.Helper()
	f := openBytes(t, writeArrow(t, s, recs, o))
	t.Cleanup(func() { f.Close() })
	return read(t, f, ReadOptions{Allocator: checked(t)})
}

var compressions = map[string]vortex.Compression{"default": vortex.Default, "none": vortex.None}

// TestWriterFixtures is the reference as judge: every fixture, read with the reader, written
// through the adapter and read again, has the hashes of the fixture's expected file.
func TestWriterFixtures(t *testing.T) {
	for _, path := range corpus(t) {
		for name, c := range compressions {
			t.Run(filepath.Base(path)+"/"+name, func(t *testing.T) {
				exp, err := testutil.LoadExpected(path + ".expected.json")
				if err != nil {
					t.Fatal(err)
				}
				f := openFixture(t, path)
				src := read(t, f, ReadOptions{})
				s, err := ToArrowSchema(f.Schema(), TypeOptions{})
				if err != nil {
					t.Fatal(err)
				}
				got := roundTrip(t, s, src, vortex.WriteOptions{Compression: c})
				if err := checkAgainst(exp, hashRecords(t, got)); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// hasStruct tells whether arrow-go compares the children of a null struct row in the type: they
// are not the same after a round trip (null in the source, a default value in the file), which
// the canonical hash ignores, and array.Equal does not.
func hasStruct(dt arrow.DataType) bool {
	switch dt := dt.(type) {
	case *arrow.StructType, arrow.ExtensionType:
		return true
	case arrow.NestedType:
		return slices.ContainsFunc(dt.Fields(), func(f arrow.Field) bool { return hasStruct(f.Type) })
	}
	return false
}

// sameTable fails the test when the records hold different rows, whatever their split: the
// canonical hash of every column, and array.Equal of those without a struct.
func sameTable(t testing.TB, s *arrow.Schema, want, got []arrow.RecordBatch) {
	t.Helper()
	wt := array.NewTableFromRecords(s, want)
	defer wt.Release()
	gt := array.NewTableFromRecords(s, got)
	defer gt.Release()
	if wt.NumRows() != gt.NumRows() {
		t.Fatalf("%d rows, want %d", gt.NumRows(), wt.NumRows())
	}
	for i, f := range s.Fields() {
		if !hasStruct(f.Type) && !array.ChunkedEqual(wt.Column(i).Data(), gt.Column(i).Data()) {
			t.Fatalf("column %s differs", f.Name)
		}
	}
	wh, gh := hashRecords(t, want), hashRecords(t, got)
	for p, h := range wh {
		if h.rows == 0 { // a file of no row has no batch
			continue
		}
		if gh[p] == nil || gh[p].sum() != h.sum() || gh[p].nulls != h.nulls || gh[p].rows != h.rows {
			t.Fatalf("column %s: the hash differs", p)
		}
	}
}

func TestWriterRoundTrip(t *testing.T) {
	s := mappingSchema()
	for _, rows := range []int{0, 1, 2, 100, 8193, 20_000} {
		for name, c := range compressions {
			t.Run(fmt.Sprintf("%d/%s", rows, name), func(t *testing.T) {
				a := checked(t)
				g := newGen(uint64(rows)+1, a)
				// the rows come in records of different sizes
				var src []arrow.RecordBatch
				for left := rows; left > 0 || len(src) == 0; {
					n := min(left, 1+g.r.IntN(9000))
					src = append(src, g.record(s, n))
					left -= n
				}
				defer releaseAll(src)
				got := roundTrip(t, s, src, vortex.WriteOptions{Compression: c})
				sameTable(t, s, src, got)
			})
		}
	}
}

// TestWriterSliced writes the arrays of every kind, sliced at a non-zero offset.
func TestWriterSliced(t *testing.T) {
	s := mappingSchema()
	a := checked(t)
	rec := newGen(7, a).record(s, 300)
	defer rec.Release()
	cols := make([]arrow.Array, rec.NumCols())
	for i := range cols {
		cols[i] = array.NewSlice(rec.Column(i), 37, 211)
	}
	sliced := array.NewRecordBatch(s, cols, 174)
	for _, c := range cols {
		c.Release()
	}
	defer sliced.Release()
	got := roundTrip(t, s, []arrow.RecordBatch{sliced}, vortex.WriteOptions{})
	sameTable(t, s, []arrow.RecordBatch{sliced}, got)
}

// logical writes the column as a one-column record and returns the column read back.
func logical(t *testing.T, name string, col arrow.Array, nullable bool) arrow.Array {
	t.Helper()
	s := arrow.NewSchema([]arrow.Field{{Name: name, Type: col.DataType(), Nullable: nullable}}, nil)
	rec := array.NewRecordBatch(s, []arrow.Array{col}, int64(col.Len()))
	defer rec.Release()
	got := roundTrip(t, s, []arrow.RecordBatch{rec}, vortex.WriteOptions{})
	if len(got) == 0 {
		t.Fatal("no record")
	}
	c := got[0].Column(0)
	if len(got) > 1 {
		t.Fatalf("%d records", len(got))
	}
	return c
}

// expectJSON compares an array with the JSON of its values, which is how the layouts are checked
// against their logical values.
func expectJSON(t *testing.T, got arrow.Array, want string) {
	t.Helper()
	b, err := got.(interface{ MarshalJSON() ([]byte, error) }).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(b), "\n", "") != want {
		t.Fatalf("got %s, want %s", b, want)
	}
}

func TestWriterLayouts(t *testing.T) {
	a := checked(t)
	long := "a string that is longer than twelve bytes"

	t.Run("large_utf8", func(t *testing.T) {
		b := array.NewLargeStringBuilder(a)
		defer b.Release()
		b.AppendValues([]string{"x", "", long}, nil)
		b.AppendNull()
		arr := b.NewArray()
		defer arr.Release()
		expectJSON(t, logical(t, "c", arr, true), fmt.Sprintf(`["x","",%q,null]`, long))
	})
	t.Run("string_view", func(t *testing.T) {
		b := array.NewStringViewBuilder(a)
		defer b.Release()
		b.AppendValues([]string{"x", "", long, "twelve bytes", "thirteen byte"}, nil)
		b.AppendNull()
		arr := b.NewArray()
		defer arr.Release()
		expectJSON(t, logical(t, "c", arr, true), fmt.Sprintf(`["x","",%q,"twelve bytes","thirteen byte",null]`, long))
		sl := array.NewSlice(arr, 2, 5)
		defer sl.Release()
		expectJSON(t, logical(t, "c", sl, true), fmt.Sprintf(`[%q,"twelve bytes","thirteen byte"]`, long))
	})
	t.Run("binary_views", func(t *testing.T) {
		bv := array.NewBinaryViewBuilder(a)
		defer bv.Release()
		bv.Append([]byte("ab"))
		bv.Append([]byte(long))
		arr := bv.NewArray()
		defer arr.Release()
		expectJSON(t, logical(t, "c", arr, false), `["YWI=","`+b64(long)+`"]`)
		lb := array.NewBinaryBuilder(a, arrow.BinaryTypes.LargeBinary)
		defer lb.Release()
		lb.Append([]byte("ab"))
		lb.AppendNull()
		arr2 := lb.NewArray()
		defer arr2.Release()
		expectJSON(t, logical(t, "c", arr2, true), `["YWI=",null]`)
	})
	t.Run("large_list", func(t *testing.T) {
		b := array.NewLargeListBuilder(a, arrow.PrimitiveTypes.Int32)
		defer b.Release()
		v := b.ValueBuilder().(*array.Int32Builder)
		b.Append(true)
		v.AppendValues([]int32{1, 2}, nil)
		b.AppendNull()
		b.Append(true)
		b.Append(true)
		v.AppendValues([]int32{3}, nil)
		arr := b.NewArray()
		defer arr.Release()
		expectJSON(t, logical(t, "c", arr, true), `[[1,2],null,[],[3]]`)
	})
	t.Run("list_view", func(t *testing.T) {
		// rows [30, 31], [10, 11, 12], null, [], [11, 12], [30, 31]: overlapping and unordered
		vals := array.NewInt32Builder(a)
		defer vals.Release()
		for i := range 40 {
			vals.Append(int32(i))
		}
		values := vals.NewArray()
		defer values.Release()
		for _, large := range []bool{false, true} {
			var arr arrow.Array
			if large {
				arr = listView(a, arrow.LargeListViewOf(arrow.PrimitiveTypes.Int32), values,
					[]int64{30, 10, 99, 0, 11, 30}, []int64{2, 3, 5, 0, 2, 2}, []bool{true, true, false, true, true, true})
			} else {
				arr = listView(a, arrow.ListViewOf(arrow.PrimitiveTypes.Int32), values,
					[]int32{30, 10, 99, 0, 11, 30}, []int32{2, 3, 5, 0, 2, 2}, []bool{true, true, false, true, true, true})
			}
			expectJSON(t, logical(t, "c", arr, true), `[[30,31],[10,11,12],null,[],[11,12],[30,31]]`)
			sl := array.NewSlice(arr, 1, 5)
			expectJSON(t, logical(t, "c", sl, true), `[[10,11,12],null,[],[11,12]]`)
			sl.Release()
			arr.Release()
		}
	})
	t.Run("dictionary", func(t *testing.T) {
		db := array.NewDictionaryBuilder(a, &arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int8, ValueType: arrow.BinaryTypes.String})
		defer db.Release()
		sb := db.(*array.BinaryDictionaryBuilder)
		for _, s := range []string{"b", "a", "b", "c", "a"} {
			must(t, sb.AppendString(s))
		}
		sb.AppendNull()
		arr := sb.NewArray()
		defer arr.Release()
		expectJSON(t, logical(t, "c", arr, true), `["b","a","b","c","a",null]`)
		sl := array.NewSlice(arr, 2, 6)
		defer sl.Release()
		expectJSON(t, logical(t, "c", sl, true), `["b","c","a",null]`)
		if sl.DataType().ID() != arrow.DICTIONARY {
			t.Fatal("not a dictionary")
		}
	})
	t.Run("dictionary_values_null", func(t *testing.T) {
		// null dictionary value, and an empty dictionary under null indices
		vb := array.NewInt64Builder(a)
		defer vb.Release()
		vb.AppendValues([]int64{5, 0, 7}, []bool{true, false, true})
		dict := vb.NewArray()
		defer dict.Release()
		ib := array.NewInt8Builder(a)
		defer ib.Release()
		ib.AppendValues([]int8{2, 1, 0, 0}, []bool{true, true, true, false})
		idx := ib.NewArray()
		defer idx.Release()
		arr := array.NewDictionaryArray(&arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int8, ValueType: arrow.PrimitiveTypes.Int64}, idx, dict)
		defer arr.Release()
		expectJSON(t, logical(t, "c", arr, true), `[7,null,5,null]`)

		empty := array.NewInt64Builder(a)
		defer empty.Release()
		ed := empty.NewArray()
		defer ed.Release()
		nb := array.NewInt8Builder(a)
		defer nb.Release()
		nb.AppendNulls(3)
		ni := nb.NewArray()
		defer ni.Release()
		arr2 := array.NewDictionaryArray(&arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int8, ValueType: arrow.PrimitiveTypes.Int64}, ni, ed)
		defer arr2.Release()
		expectJSON(t, logical(t, "c", arr2, true), `[null,null,null]`)
	})
	t.Run("run_end_encoded", func(t *testing.T) {
		ends := array.NewInt32Builder(a)
		defer ends.Release()
		ends.AppendValues([]int32{2, 5, 6}, nil)
		re := ends.NewArray()
		defer re.Release()
		vb := array.NewInt64Builder(a)
		defer vb.Release()
		vb.AppendValues([]int64{10, 0, 30}, []bool{true, false, true})
		vals := vb.NewArray()
		defer vals.Release()
		arr := array.NewRunEndEncodedArray(re, vals, 6, 0)
		defer arr.Release()
		expectJSON(t, logical(t, "c", arr, true), `[10,10,null,null,null,30]`)
		sl := array.NewSlice(arr, 1, 5)
		defer sl.Release()
		expectJSON(t, logical(t, "c", sl, true), `[10,null,null,null]`)
	})
	t.Run("run_end_encoded_list", func(t *testing.T) {
		// run ends of another width, over nested values, inside a struct
		ends := array.NewInt16Builder(a)
		defer ends.Release()
		ends.AppendValues([]int16{1, 3}, nil)
		re := ends.NewArray()
		defer re.Release()
		lb := array.NewListBuilder(a, arrow.BinaryTypes.String)
		defer lb.Release()
		lb.Append(true)
		lb.ValueBuilder().(*array.StringBuilder).AppendValues([]string{"p", "q"}, nil)
		lb.Append(true)
		vals := lb.NewArray()
		defer vals.Release()
		ree := array.NewRunEndEncodedArray(re, vals, 3, 0)
		defer ree.Release()
		expectJSON(t, logical(t, "c", ree, false), `[["p","q"],[],[]]`)
	})
	t.Run("decimal32_64", func(t *testing.T) {
		b32 := array.NewDecimal32Builder(a, &arrow.Decimal32Type{Precision: 9, Scale: 2})
		defer b32.Release()
		b32.Append(decimal32(-12345))
		b32.AppendNull()
		b32.Append(decimal32(7))
		arr := b32.NewArray()
		defer arr.Release()
		got := logical(t, "c", arr, true)
		if got.DataType().ID() != arrow.DECIMAL128 {
			t.Fatal(got.DataType())
		}
		expectJSON(t, got, `["-123.45",null,"0.07"]`)
		b64 := array.NewDecimal64Builder(a, &arrow.Decimal64Type{Precision: 18, Scale: 0})
		defer b64.Release()
		b64.Append(decimal64(-9_000_000_000_000_000))
		b64.Append(decimal64(1))
		arr64 := b64.NewArray()
		defer arr64.Release()
		expectJSON(t, logical(t, "c", arr64, false), `["-9000000000000000","1"]`)
	})
	t.Run("null_under_null_parent", func(t *testing.T) {
		// a non-nullable child of a struct and of a fixed-size list: a null is allowed by
		// Arrow in the child of a null parent, and is not an error
		dt := arrow.StructOf(
			arrow.Field{Name: "x", Type: arrow.PrimitiveTypes.Int32},
			arrow.Field{Name: "l", Type: arrow.FixedSizeListOfField(2, arrow.Field{Name: "item", Type: arrow.PrimitiveTypes.Int8})})
		b := array.NewStructBuilder(a, dt)
		defer b.Release()
		b.Append(true)
		b.FieldBuilder(0).(*array.Int32Builder).Append(4)
		fl := b.FieldBuilder(1).(*array.FixedSizeListBuilder)
		fl.Append(true)
		fl.ValueBuilder().(*array.Int8Builder).AppendValues([]int8{1, 2}, nil)
		b.AppendNull() // the children get a null each
		arr := b.NewArray()
		defer arr.Release()
		expectJSON(t, logical(t, "c", arr, true), `[{"l":[1,2],"x":4},null]`)
	})
}

func b64(s string) string {
	var sb strings.Builder
	sb.WriteString(encodeBase64([]byte(s)))
	return sb.String()
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// failAt is an io.Writer that fails at its n-th call.
type failAt struct {
	n, calls int
	buf      bytes.Buffer
}

var errWrite = errors.New("disk full")

func (f *failAt) Write(p []byte) (int, error) {
	f.calls++
	if f.calls == f.n {
		return 0, errWrite
	}
	return f.buf.Write(p)
}

func TestWriterErrors(t *testing.T) {
	a := checked(t)
	s := arrow.NewSchema([]arrow.Field{
		{Name: "id", Type: arrow.PrimitiveTypes.Int64},
		{Name: "tags", Type: arrow.ListOf(arrow.BinaryTypes.String), Nullable: true},
	}, nil)
	good := newGen(1, a).record(s, 10)
	defer good.Release()

	t.Run("schema_differs", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			s    *arrow.Schema
			want string
		}{
			{"type", arrow.NewSchema([]arrow.Field{{Name: "id", Type: arrow.PrimitiveTypes.Int32}, s.Field(1)}, nil), `field "id"`},
			{"name", arrow.NewSchema([]arrow.Field{s.Field(0), {Name: "labels", Type: s.Field(1).Type, Nullable: true}}, nil), `field "labels"`},
			{"nullable", arrow.NewSchema([]arrow.Field{{Name: "id", Type: arrow.PrimitiveTypes.Int64, Nullable: true}, s.Field(1)}, nil), `field "id"`},
			{"count", arrow.NewSchema([]arrow.Field{s.Field(0)}, nil), `1 fields`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w, err := NewWriter(new(bytes.Buffer), s, vortex.WriteOptions{})
				must(t, err)
				rec := newGen(2, a).record(tc.s, 10)
				defer rec.Release()
				err = w.Write(rec)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("%v, want %s", err, tc.want)
				}
				// the writer is closed for writing
				if err2 := w.Write(good); err2 != err {
					t.Fatalf("second write: %v", err2)
				}
				if err2 := w.Close(); err2 != err {
					t.Fatalf("close: %v", err2)
				}
			})
		}
	})
	t.Run("metadata_ignored", func(t *testing.T) {
		md := arrow.NewMetadata([]string{"pandas"}, []string{"{}"})
		withMD := arrow.NewSchema(s.Fields(), &md)
		w, err := NewWriter(new(bytes.Buffer), s, vortex.WriteOptions{})
		must(t, err)
		rec := array.NewRecordBatch(withMD, []arrow.Array{good.Column(0), good.Column(1)}, 10)
		defer rec.Release()
		must(t, w.Write(rec))
		must(t, w.Close())
	})
	t.Run("null_in_non_nullable", func(t *testing.T) {
		ib := array.NewInt64Builder(a)
		defer ib.Release()
		ib.AppendValues([]int64{1, 2, 3}, []bool{true, true, false})
		ids := ib.NewArray()
		defer ids.Release()
		tb := array.NewListBuilder(a, arrow.BinaryTypes.String)
		defer tb.Release()
		tb.AppendNulls(3)
		tags := tb.NewArray()
		defer tags.Release()
		rec := array.NewRecordBatch(s, []arrow.Array{ids, tags}, 3)
		defer rec.Release()
		w, err := NewWriter(new(bytes.Buffer), s, vortex.WriteOptions{})
		must(t, err)
		err = w.Write(rec)
		if err == nil || !strings.Contains(err.Error(), `field "id"`) || !strings.Contains(err.Error(), "row 2") {
			t.Fatalf("%v", err)
		}
		if w.Close() != err {
			t.Fatal("close")
		}
	})
	t.Run("null_in_nested_non_nullable", func(t *testing.T) {
		// the list holds a non-nullable string: a null in a visible row is an error
		dt := arrow.ListOfField(arrow.Field{Name: "item", Type: arrow.BinaryTypes.String})
		ns := arrow.NewSchema([]arrow.Field{{Name: "l", Type: dt}}, nil)
		lb := array.NewBuilder(a, dt).(*array.ListBuilder)
		defer lb.Release()
		lb.Append(true)
		lb.ValueBuilder().(*array.StringBuilder).AppendValues([]string{"a", ""}, []bool{true, false})
		arr := lb.NewArray()
		defer arr.Release()
		rec := array.NewRecordBatch(ns, []arrow.Array{arr}, 1)
		defer rec.Release()
		w, err := NewWriter(new(bytes.Buffer), ns, vortex.WriteOptions{})
		must(t, err)
		if err := w.Write(rec); err == nil || !strings.Contains(err.Error(), `field "l.item"`) || !strings.Contains(err.Error(), "row 1") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("null_in_non_nullable_kinds", func(t *testing.T) {
		item := arrow.Field{Name: "item", Type: arrow.PrimitiveTypes.Int8}
		built := func(dt arrow.DataType, fill func(b array.Builder)) func() arrow.Array {
			return func() arrow.Array {
				b := array.NewBuilder(a, dt)
				defer b.Release()
				fill(b)
				return b.NewArray()
			}
		}
		for _, tc := range []struct {
			name, want string
			dt         arrow.DataType
			make       func() arrow.Array
		}{
			{"struct", `field "c.b"`, arrow.StructOf(arrow.Field{Name: "b", Type: arrow.PrimitiveTypes.Int8}),
				built(arrow.StructOf(arrow.Field{Name: "b", Type: arrow.PrimitiveTypes.Int8}), func(b array.Builder) {
					b.(*array.StructBuilder).Append(true)
					b.(*array.StructBuilder).FieldBuilder(0).AppendNull()
				})},
			{"fixed_size_list", `field "c.item"`, arrow.FixedSizeListOfField(1, item),
				built(arrow.FixedSizeListOfField(1, item), func(b array.Builder) {
					b.(*array.FixedSizeListBuilder).Append(true)
					b.(*array.FixedSizeListBuilder).ValueBuilder().AppendNull()
				})},
			{"variant", `field "c"`, VariantType(), built(VariantType(), func(b array.Builder) { b.AppendNull() })},
		} {
			t.Run(tc.name, func(t *testing.T) {
				arr := tc.make()
				defer arr.Release()
				ns := arrow.NewSchema([]arrow.Field{{Name: "c", Type: tc.dt}}, nil)
				rec := array.NewRecordBatch(ns, []arrow.Array{arr}, 1)
				defer rec.Release()
				w, err := NewWriter(new(bytes.Buffer), ns, vortex.WriteOptions{})
				must(t, err)
				if err := w.Write(rec); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("%v, want %s", err, tc.want)
				}
			})
		}
	})
	t.Run("no_equivalent", func(t *testing.T) {
		for _, f := range []arrow.Field{
			{Name: "d", Type: arrow.FixedWidthTypes.Duration_ms},
			{Name: "x", Type: &foreign{arrow.ExtensionBase{Storage: &arrow.FixedSizeBinaryType{ByteWidth: 16}}, "acme.thing"}},
			{Name: "n", Type: arrow.StructOf(arrow.Field{Name: "d", Type: arrow.FixedWidthTypes.Duration_s})},
		} {
			_, err := NewWriter(new(bytes.Buffer), arrow.NewSchema([]arrow.Field{f}, nil), vortex.WriteOptions{})
			if !errors.Is(err, errors.ErrUnsupported) || !strings.Contains(err.Error(), f.Name) {
				t.Fatalf("%s: %v", f.Name, err)
			}
		}
	})
	t.Run("after_close", func(t *testing.T) {
		w, err := NewWriter(new(bytes.Buffer), s, vortex.WriteOptions{})
		must(t, err)
		must(t, w.Write(good))
		must(t, w.SetMetadata("k", []byte("v")))
		must(t, w.Close())
		must(t, w.Close())
		if err := w.Write(good); !errors.Is(err, vortex.ErrWriterClosed) {
			t.Fatalf("%v", err)
		}
		if err := w.SetMetadata("k", nil); !errors.Is(err, vortex.ErrWriterClosed) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("metadata", func(t *testing.T) {
		var buf bytes.Buffer
		w, err := NewWriter(&buf, s, vortex.WriteOptions{Metadata: map[string][]byte{"a": []byte("1")}})
		must(t, err)
		must(t, w.Write(good))
		must(t, w.SetMetadata("b", []byte("2")))
		must(t, w.Close())
		f := openBytes(t, buf.Bytes())
		defer f.Close()
		if v, ok, _ := f.Metadata("b"); !ok || string(v) != "2" {
			t.Fatal("metadata b")
		}
		if v, ok, _ := f.Metadata("a"); !ok || string(v) != "1" {
			t.Fatal("metadata a")
		}
	})
	t.Run("reader_error", func(t *testing.T) {
		bad := errors.New("source failed")
		r := &failingReader{RecordReader: mustReader(t, s, good), err: bad}
		if err := WriteRecords(new(bytes.Buffer), r, vortex.WriteOptions{}); !errors.Is(err, bad) {
			t.Fatalf("%v", err)
		}
		_ = r
	})
	t.Run("unsupported_schema", func(t *testing.T) {
		r := mustReader(t, arrow.NewSchema([]arrow.Field{{Name: "d", Type: arrow.FixedWidthTypes.Duration_ms}}, nil))
		if err := WriteRecords(new(bytes.Buffer), r, vortex.WriteOptions{}); err == nil {
			t.Fatal("no error")
		}
	})
	t.Run("record_error", func(t *testing.T) {
		other := arrow.NewSchema([]arrow.Field{s.Field(0)}, nil)
		rec := array.NewRecordBatch(other, []arrow.Array{good.Column(0)}, 10)
		defer rec.Release()
		r := mustReader(t, other, rec)
		if err := WriteRecords(new(bytes.Buffer), r, vortex.WriteOptions{}); err != nil {
			t.Fatal(err)
		}
		r2, err := array.NewRecordReader(s, nil)
		must(t, err)
		defer r2.Release()
		bogus := &swapReader{RecordReader: r2, rec: rec}
		if err := WriteRecords(new(bytes.Buffer), bogus, vortex.WriteOptions{}); err == nil {
			t.Fatal("no error")
		}
	})
}

func mustReader(t testing.TB, s *arrow.Schema, recs ...arrow.RecordBatch) array.RecordReader {
	t.Helper()
	r, err := array.NewRecordReader(s, recs)
	must(t, err)
	t.Cleanup(r.Release)
	return r
}

// failingReader is a reader whose Err is set once it is read.
type failingReader struct {
	array.RecordReader
	err error
}

func (r *failingReader) Err() error { return r.err }

// swapReader gives a record whose schema is not its own.
type swapReader struct {
	array.RecordReader
	rec  arrow.RecordBatch
	done bool
}

func (r *swapReader) Next() bool                     { d := r.done; r.done = true; return !d }
func (r *swapReader) RecordBatch() arrow.RecordBatch { return r.rec }

// TestWriterFault fails the io.Writer at every call in turn, as the root's write fault test.
func TestWriterFault(t *testing.T) {
	a := checked(t)
	var fields []arrow.Field // a few columns of every shape
	for _, f := range mapping(true) {
		switch f.Name {
		case "i64", "utf8", "list", "map", "deep", "variant", "dec128":
			fields = append(fields, f)
		}
	}
	s := arrow.NewSchema(fields, nil)
	g := newGen(3, a)
	recs := []arrow.RecordBatch{g.record(s, 1200), g.record(s, 100)}
	defer releaseAll(recs)
	opts := vortex.WriteOptions{Buffer: 1 << 10}
	probe := &failAt{}
	r := mustReader(t, s, recs...)
	must(t, WriteRecords(probe, r, opts))
	if probe.calls < 3 {
		t.Fatalf("only %d writes", probe.calls)
	}
	for n := 1; n <= probe.calls; n++ {
		fw := &failAt{n: n}
		r := mustReader(t, s, recs...)
		err := WriteRecords(fw, r, opts)
		if !errors.Is(err, errWrite) {
			t.Fatalf("fail at %d of %d: %v", n, probe.calls, err)
		}
	}
	// the writer is closed for writing after the failure, and Close says why
	fw := &failAt{n: 1}
	w, err := NewWriter(fw, s, opts)
	must(t, err)
	var werr error
	for _, rec := range recs {
		if werr = w.Write(rec); werr != nil {
			break
		}
	}
	cerr := w.Close()
	if werr == nil && cerr == nil {
		t.Fatal("no error")
	}
	if err := w.Write(recs[0]); err == nil {
		t.Fatal("write after the failure")
	}
}

// TestWriterScratchReuse writes records of different shapes through one writer: the scratch
// buffers, reused, hold nothing of the previous record.
func TestWriterScratchReuse(t *testing.T) {
	a := checked(t)
	s := mappingSchema()
	g := newGen(11, a)
	var src []arrow.RecordBatch
	for _, n := range []int{500, 3, 0, 120, 1, 700} {
		src = append(src, g.record(s, n))
	}
	defer releaseAll(src)
	sameTable(t, s, src, roundTrip(t, s, src, vortex.WriteOptions{}))
}

// TestWriterAllocator checks that the writer releases what it materialized: it is given arrays
// of a checked allocator, and the check at the cleanup finds nothing left.
func TestWriterAllocator(t *testing.T) {
	a := checked(t)
	s := mappingSchema()
	rec := newGen(5, a).record(s, 1000)
	defer rec.Release()
	r := mustReader(t, s, rec)
	var buf bytes.Buffer
	must(t, WriteRecords(&buf, r, vortex.WriteOptions{}))
	if buf.Len() == 0 {
		t.Fatal("empty file")
	}
}
