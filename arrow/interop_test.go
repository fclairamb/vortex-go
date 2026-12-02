//go:build interop

package vortexarrow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"

	vortex "github.com/fclairamb/vortex-go"
)

// writeInterop writes the records through the adapter into dir/name.vortex, with the canonical
// hashes of the logical records (not of what was written) in dir/name.hashes.json: `make
// interop` has the reference reader open the file and compare.
func writeInterop(t *testing.T, dir, name string, s *arrow.Schema, written, logical []arrow.RecordBatch, o vortex.WriteOptions) {
	t.Helper()
	file := writeArrow(t, s, written, o)
	rows := 0
	for _, r := range logical {
		rows += int(r.NumRows())
	}
	hashes := map[string]map[string]any{}
	for p, h := range hashRecords(t, logical) {
		hashes[p] = map[string]any{"nulls": h.nulls, "sha256": h.sum()}
	}
	out, err := json.MarshalIndent(map[string]any{"rows": rows, "columns": hashes}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".vortex"), file, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".hashes.json"), out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func interopDir(t *testing.T) string {
	if dir := os.Getenv("INTEROP_DIR"); dir != "" {
		return dir
	}
	return t.TempDir()
}

// withoutVariants is the schema of the mapping without its variants, whose canonical hash is the
// one of their decoded values (tools/variantjson reads them).
func withoutVariants(s *arrow.Schema) (*arrow.Schema, []int) {
	var fields []arrow.Field
	var keep []int
	for i, f := range s.Fields() {
		if !strings.HasPrefix(f.Name, "variant") {
			fields = append(fields, f)
			keep = append(keep, i)
		}
	}
	return arrow.NewSchema(fields, nil), keep
}

// TestInteropArrow writes a record of every type of the mapping, in records of different sizes
// and sliced, with both compressions.
func TestInteropArrow(t *testing.T) {
	dir := interopDir(t)
	full := mappingSchema()
	s, keep := withoutVariants(full)
	a := memory.DefaultAllocator
	g := newGen(42, a)
	var recs, sliced []arrow.RecordBatch
	for _, n := range []int{1000, 1, 9000, 300} {
		rec := g.record(full, n)
		cols := make([]arrow.Array, len(keep))
		slcols := make([]arrow.Array, len(keep))
		for i, k := range keep {
			cols[i] = rec.Column(k)
			slcols[i] = array.NewSlice(rec.Column(k), int64(n/3), int64(n))
		}
		recs = append(recs, array.NewRecordBatch(s, cols, int64(n)))
		sliced = append(sliced, array.NewRecordBatch(s, slcols, int64(n-n/3)))
	}
	writeInterop(t, dir, "arrow_types_default", s, recs, recs, vortex.WriteOptions{})
	writeInterop(t, dir, "arrow_types_none", s, recs, recs, vortex.WriteOptions{Compression: vortex.None})
	writeInterop(t, dir, "arrow_types_sliced", s, sliced, sliced, vortex.WriteOptions{})
}

// TestInteropArrowLayouts writes the layouts a Vortex file has no equivalent of, with the hash of
// the values they stand for.
func TestInteropArrowLayouts(t *testing.T) {
	dir := interopDir(t)
	a := memory.DefaultAllocator
	long := "a string that is longer than twelve bytes"
	words := []string{"b", "a", long, "", "b", "c", long, "a"}

	// the same eight rows, in the Arrow layout and in the one Vortex has
	lu := array.NewLargeStringBuilder(a)
	sv := array.NewStringViewBuilder(a)
	su := array.NewStringBuilder(a)
	db := array.NewDictionaryBuilder(a, &arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int8, ValueType: arrow.BinaryTypes.String}).(*array.BinaryDictionaryBuilder)
	for i, w := range words {
		for _, b := range []array.StringLikeBuilder{lu, sv, su} {
			if i == 3 {
				b.AppendNull()
			} else {
				b.Append(w)
			}
		}
		if i == 3 {
			db.AppendNull()
		} else if err := db.AppendString(w); err != nil {
			t.Fatal(err)
		}
	}
	ends := array.NewInt32Builder(a)
	ends.AppendValues([]int32{3, 4, 8}, nil)
	runVals := array.NewInt64Builder(a)
	runVals.AppendValues([]int64{10, 0, 30}, []bool{true, false, true})
	ree := array.NewRunEndEncodedArray(ends.NewArray(), runVals.NewArray(), 8, 0)
	plain := array.NewInt64Builder(a)
	plain.AppendValues([]int64{10, 10, 10, 0, 30, 30, 30, 30}, []bool{true, true, true, false, true, true, true, true})

	// lists: [30,31] [10,11,12] null [] [11,12] [30,31], from a view whose ranges overlap
	vals := array.NewInt32Builder(a)
	for i := range 40 {
		vals.Append(int32(i))
	}
	values := vals.NewArray()
	view := listView(a, arrow.ListViewOf(arrow.PrimitiveTypes.Int32), values,
		[]int32{30, 10, 99, 0, 11, 30}, []int32{2, 3, 5, 0, 2, 2}, []bool{true, true, false, true, true, true})
	lb := array.NewListBuilder(a, arrow.PrimitiveTypes.Int32)
	for _, l := range [][]int32{{30, 31}, {10, 11, 12}, nil, {}, {11, 12}, {30, 31}} {
		if l == nil {
			lb.AppendNull()
			continue
		}
		lb.Append(true)
		lb.ValueBuilder().(*array.Int32Builder).AppendValues(l, nil)
	}
	var written, logical []arrow.RecordBatch
	mk := func(names []string, types []arrow.DataType, cols []arrow.Array) arrow.RecordBatch {
		fs := make([]arrow.Field, len(names))
		for i := range fs {
			fs[i] = arrow.Field{Name: names[i], Type: types[i], Nullable: true}
		}
		return array.NewRecordBatch(arrow.NewSchema(fs, nil), cols, int64(cols[0].Len()))
	}
	lArr, sArr, uArr, dArr := lu.NewArray(), sv.NewArray(), su.NewArray(), db.NewArray()
	rArr, pArr, vArr, l2Arr := ree, plain.NewArray(), view, lb.NewArray()
	names := []string{"large_utf8", "string_view", "dictionary", "ree"}
	written = append(written, mk(names,
		[]arrow.DataType{lArr.DataType(), sArr.DataType(), dArr.DataType(), rArr.DataType()},
		[]arrow.Array{lArr, sArr, dArr, rArr}))
	logical = append(logical, mk(names,
		[]arrow.DataType{uArr.DataType(), uArr.DataType(), uArr.DataType(), pArr.DataType()},
		[]arrow.Array{uArr, uArr, uArr, pArr}))
	writeInterop(t, dir, "arrow_layouts", written[0].Schema(), written, logical, vortex.WriteOptions{})

	// the list view has six rows
	lv := mk([]string{"list_view"}, []arrow.DataType{vArr.DataType()}, []arrow.Array{vArr})
	ll := mk([]string{"list_view"}, []arrow.DataType{l2Arr.DataType()}, []arrow.Array{l2Arr})
	writeInterop(t, dir, "arrow_layouts_lists", lv.Schema(), []arrow.RecordBatch{lv}, []arrow.RecordBatch{ll}, vortex.WriteOptions{})
}
