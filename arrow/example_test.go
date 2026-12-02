package vortexarrow_test

import (
	"bytes"
	"context"
	"fmt"
	"log"

	"github.com/apache/arrow-go/v18/arrow/array"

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
