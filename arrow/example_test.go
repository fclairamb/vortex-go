package vortexarrow_test

import (
	"bytes"
	"context"
	"fmt"
	"log"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"

	vortex "github.com/fclairamb/vortex-go"
	vortexarrow "github.com/fclairamb/vortex-go/arrow"
)

// A scan read as Arrow records, with a filter: the records hold the rows it keeps.
func ExampleNewRecordReader() {
	var buf bytes.Buffer
	w := vortex.NewWriter(&buf, vortex.NewSchema(
		vortex.Field{Name: "id", Type: vortex.Int64Type()},
		vortex.Field{Name: "name", Type: vortex.Utf8Type()},
	), vortex.WriteOptions{})
	if err := w.Write(vortex.Of([]int64{1, 2, 3, 4}), vortex.OfStrings([]string{"a", "b", "c", "d"})); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	f, err := vortex.Open(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()

	r, err := vortexarrow.NewRecordReader(context.Background(), f, vortexarrow.ReadOptions{
		Query:   vortex.Query{Filter: vortex.Col("id").Gt(int64(2))},
		Columns: []string{"name"},
	})
	if err != nil {
		log.Fatal(err)
	}
	defer r.Release()
	records := 0
	for r.Next() {
		records++
		names := r.RecordBatch().Column(0).(*array.String)
		for i := range names.Len() {
			fmt.Println(names.Value(i))
		}
	}
	if r.Err() != nil {
		log.Fatal(r.Err())
	}
	fmt.Println(records, "record")
	// Output:
	// c
	// d
	// 1 record
}

// Arrow records, built with the builders of arrow-go, written into a Vortex file and read back.
func ExampleNewWriter() {
	schema := arrow.NewSchema([]arrow.Field{
		{Name: "id", Type: arrow.PrimitiveTypes.Int64},
		{Name: "name", Type: arrow.BinaryTypes.String, Nullable: true},
	}, nil)
	b := array.NewRecordBuilder(memory.DefaultAllocator, schema)
	defer b.Release()
	b.Field(0).(*array.Int64Builder).AppendValues([]int64{1, 2, 3}, nil)
	b.Field(1).(*array.StringBuilder).AppendValues([]string{"a", "", "c"}, []bool{true, false, true})
	rec := b.NewRecordBatch()
	defer rec.Release()

	var buf bytes.Buffer
	w, err := vortexarrow.NewWriter(&buf, schema, vortex.WriteOptions{})
	if err != nil {
		log.Fatal(err)
	}
	if err := w.Write(rec); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}

	f, err := vortex.Open(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	r, err := vortexarrow.NewRecordReader(context.Background(), f, vortexarrow.ReadOptions{})
	if err != nil {
		log.Fatal(err)
	}
	defer r.Release()
	for r.Next() {
		fmt.Println(r.RecordBatch().NumRows(), "rows,", r.RecordBatch().Column(1))
	}
	if r.Err() != nil {
		log.Fatal(r.Err())
	}
	// Output:
	// 3 rows, ["a" (null) "c"]
}

// WriteRecords writes what a record reader gives, and closes the writer.
func ExampleWriteRecords() {
	schema := arrow.NewSchema([]arrow.Field{{Name: "n", Type: arrow.PrimitiveTypes.Int32}}, nil)
	b := array.NewRecordBuilder(memory.DefaultAllocator, schema)
	defer b.Release()
	b.Field(0).(*array.Int32Builder).AppendValues([]int32{7, 8}, nil)
	rec := b.NewRecordBatch()
	defer rec.Release()
	r, err := array.NewRecordReader(schema, []arrow.RecordBatch{rec})
	if err != nil {
		log.Fatal(err)
	}
	defer r.Release()

	var buf bytes.Buffer
	if err := vortexarrow.WriteRecords(&buf, r, vortex.WriteOptions{}); err != nil {
		log.Fatal(err)
	}
	f, err := vortex.Open(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	fmt.Println(f.Schema().Fields()[0].Name, f.NumRows())
	// Output:
	// n 2
}

// A filtered scan read as records goes straight into WriteRecords: the lines of the Arrow section
// of the README are the ones between the markers below (TestReadmeExample checks it).
func ExampleNewRecordReader_toWriter() {
	f := exampleFile()
	defer f.Close()
	ctx := context.Background()
	var out bytes.Buffer
	// example:begin
	r, err := vortexarrow.NewRecordReader(ctx, f, vortexarrow.ReadOptions{
		Query:   vortex.Query{Filter: vortex.Col("id").Gt(int64(2))},
		Columns: []string{"name"},
	})
	if err != nil {
		log.Fatal(err)
	}
	defer r.Release()
	// r is an array.RecordReader: it goes straight into WriteRecords.
	err = vortexarrow.WriteRecords(&out, r, vortex.WriteOptions{})
	// example:end
	if err != nil {
		log.Fatal(err)
	}
	g, err := vortex.Open(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil {
		log.Fatal(err)
	}
	defer g.Close()
	fmt.Println(g.NumRows(), "rows")
	// Output:
	// 2 rows
}

// exampleFile is a file of 4 rows: id and name.
func exampleFile() *vortex.File {
	var buf bytes.Buffer
	w := vortex.NewWriter(&buf, vortex.NewSchema(
		vortex.Field{Name: "id", Type: vortex.Int64Type()},
		vortex.Field{Name: "name", Type: vortex.Utf8Type()},
	), vortex.WriteOptions{})
	if err := w.Write(vortex.Of([]int64{1, 2, 3, 4}), vortex.OfStrings([]string{"a", "b", "c", "d"})); err != nil {
		log.Fatal(err)
	}
	if err := w.Close(); err != nil {
		log.Fatal(err)
	}
	f, err := vortex.Open(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		log.Fatal(err)
	}
	return f
}
