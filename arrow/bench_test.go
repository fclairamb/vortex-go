package vortexarrow_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	vortex "github.com/fclairamb/vortex-go"
	vortexarrow "github.com/fclairamb/vortex-go/arrow"
)

// benchOpen opens the file the root benchmarks generate (make bench in the root, same
// VORTEX_BENCH_ROWS), and skips when it is absent: go test ./... stays offline and fast.
func benchOpen(b *testing.B) *vortex.File {
	b.Helper()
	rows := 10_000_000
	if v, err := strconv.Atoi(os.Getenv("VORTEX_BENCH_ROWS")); err == nil && v > 0 {
		rows = v
	}
	path := filepath.Join("..", ".cache", "bench", fmt.Sprintf("gen16-%d.vortex", rows))
	if _, err := os.Stat(path); err != nil {
		b.Skipf("%s is absent: run the root benchmarks first (go test -run '^$' -bench Scan3of16 -benchtime 1x .)", path)
	}
	f, err := vortex.OpenFile(path)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { f.Close() })
	return f
}

// benchCases are the projections of bench/cases.json for the generated file.
var benchCases = []struct {
	name  string
	query vortex.Query
	cols  []string
}{
	{"full", vortex.Query{}, nil},
	{"3of16", vortex.Query{}, []string{"id", "price", "city"}},
	{"filter", vortex.Query{Filter: vortex.Col("user").Lt(1000)}, []string{"id", "user", "price"}},
}

// BenchmarkColumnScan is the baseline: File.Scan, every value touched through the column API.
func BenchmarkColumnScan(b *testing.B) {
	f := benchOpen(b)
	for _, c := range benchCases {
		ncols := len(c.cols)
		if ncols == 0 {
			ncols = len(f.Schema().Fields())
		}
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			ctx := context.Background()
			for b.Loop() {
				var sum uint64
				for batch, err := range f.Scan(ctx, c.query, c.cols...) {
					if err != nil {
						b.Fatal(err)
					}
					for i := range ncols {
						sum += touch(b, batch.Col(i), batch.Len())
					}
				}
				sink = sum
			}
		})
	}
}

// BenchmarkRecordReader is the adapter: NewRecordReader on the same scans, each record
// released, and one value of every column read so that nothing is optimized away. The
// "-views" cases read the strings as string_view (TypeOptions.ViewTypes).
func BenchmarkRecordReader(b *testing.B) {
	f := benchOpen(b)
	for _, views := range []bool{false, true} {
		for _, c := range benchCases {
			name := c.name
			if views {
				name += "-views"
			}
			o := vortexarrow.ReadOptions{Query: c.query, Columns: c.cols, Types: vortexarrow.TypeOptions{ViewTypes: views}}
			benchRecordReader(b, f, name, o)
		}
	}
}

// benchRecordReader reads every record of the scan of o, each released.
func benchRecordReader(b *testing.B, f *vortex.File, name string, o vortexarrow.ReadOptions) { //nolint:gocritic // by value, like NewRecordReader
	b.Helper()
	b.Run(name, func(b *testing.B) {
		b.ReportAllocs()
		ctx := context.Background()
		for b.Loop() {
			r, err := vortexarrow.NewRecordReader(ctx, f, o)
			if err != nil {
				b.Fatal(err)
			}
			var rows int64
			for r.Next() {
				rows += r.RecordBatch().NumRows()
			}
			if err := r.Err(); err != nil {
				b.Fatal(err)
			}
			r.Release()
			sink = uint64(rows)
		}
	})
}

// sink keeps the results of the loops alive.
var sink uint64

// touch reads every value of a column and returns a number that depends on them.
func touch(b *testing.B, c *vortex.Column, n int) uint64 {
	b.Helper()
	var sum uint64
	switch c.Type().Kind() {
	case vortex.Utf8, vortex.Binary:
		for i := range n {
			sum += uint64(len(c.Bytes(i)))
		}
	case vortex.Bool:
		for i := range n {
			if c.Bool(i) {
				sum++
			}
		}
	case vortex.Int32:
		sum += sumValues[int32](b, c)
	case vortex.Int64:
		sum += sumValues[int64](b, c)
	case vortex.Int16:
		sum += sumValues[int16](b, c)
	case vortex.Uint8:
		sum += sumValues[uint8](b, c)
	case vortex.Uint64:
		sum += sumValues[uint64](b, c)
	case vortex.Float32:
		sum += sumValues[float32](b, c)
	case vortex.Float64:
		sum += sumValues[float64](b, c)
	}
	return sum
}

func sumValues[T vortex.Number](b *testing.B, c *vortex.Column) uint64 {
	b.Helper()
	v, err := vortex.Values[T](c)
	if err != nil {
		b.Fatal(err)
	}
	var sum T
	for _, x := range v {
		sum += x
	}
	return uint64(sum)
}
