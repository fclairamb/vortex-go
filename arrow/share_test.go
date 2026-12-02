package vortexarrow

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/memory"

	vortex "github.com/fclairamb/vortex-go"
)

// recordRows is the canonical bytes of every column of a record.
func recordRows(t testing.TB, rec arrow.RecordBatch) [][][]byte {
	t.Helper()
	out := make([][][]byte, rec.NumCols())
	for i, c := range rec.Columns() {
		out[i] = rowBytes(t, c)
	}
	return out
}

// sameRecordRows reports whether two records have the same rows.
func sameRecordRows(a, b [][][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !equalRows(a[i], b[i]) {
			return false
		}
	}
	return true
}

// TestRecordsOutliveTheReader retains every record of every fixture, in both type modes, from
// a file read through a reader and from a mapped one: the records keep their rows after the
// reader moved on, after it was released, after other scans worked in the memory of the
// scan, and after the file was closed. The checked allocator finds no leak.
func TestRecordsOutliveTheReader(t *testing.T) {
	paths := corpus(t)
	big := filepath.Join(t.TempDir(), "big.vortex")
	if err := os.WriteFile(big, bigFileBytes(t, 30000), 0o600); err != nil {
		t.Fatal(err)
	}
	paths = append(paths, big)
	for _, path := range paths {
		for _, open := range []func(string) (*vortex.File, error){vortex.OpenFile, vortex.OpenMapped} {
			for _, views := range []bool{false, true} {
				f, err := open(path)
				if err != nil {
					t.Fatal(err)
				}
				a := checked(t)
				o := ReadOptions{Allocator: a, Types: TypeOptions{ViewTypes: views}}
				r, err := NewRecordReader(context.Background(), f, o)
				if err != nil {
					t.Fatal(err)
				}
				var kept []arrow.RecordBatch
				var want [][][][]byte
				for r.Next() {
					rec := r.RecordBatch()
					rec.Retain()
					kept = append(kept, rec)
					want = append(want, recordRows(t, rec))
				}
				if err := r.Err(); err != nil {
					t.Fatalf("%s: %v", path, err)
				}
				r.Release()
				for range 2 { // scans that work in the memory the first one gave back
					releaseAll(read(t, f, ReadOptions{Types: o.Types}))
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
				for i, rec := range kept {
					if !sameRecordRows(recordRows(t, rec), want[i]) {
						t.Fatalf("%s, views %v: record %d changed after the reader moved on", path, views, i)
					}
				}
				releaseAll(kept)
			}
		}
	}
}

// bigFileBytes is the file of bigFile.
func bigFileBytes(t testing.TB, n int) []byte {
	t.Helper()
	ids := make([]int64, n)
	vals := make([]float64, n)
	for i := range n {
		ids[i], vals[i] = int64(i), float64(i)/3
	}
	s := vortex.NewSchema(vortex.Field{Name: "id", Type: vortex.Int64Type()},
		vortex.Field{Name: "v", Type: vortex.Float64Type()})
	return writeFile(t, s, vortex.Of(ids), vortex.Of(vals))
}

// TestRecordWrapsTheBatch checks that the numbers of a record are the memory of the batch,
// not a copy, for a file read through a reader and for a mapped one, and that the batch is
// released with the last buffer that wraps it.
func TestRecordWrapsTheBatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "n.vortex")
	if err := os.WriteFile(path, bigFileBytes(t, 20000), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, open := range []func(string) (*vortex.File, error){vortex.OpenFile, vortex.OpenMapped} {
		f, err := open(path)
		if err != nil {
			t.Fatal(err)
		}
		for b, err := range f.Scan(context.Background(), vortex.Query{}) {
			if err != nil {
				t.Fatal(err)
			}
			vals, err := vortex.Values[int64](b.Col(0))
			if err != nil {
				t.Fatal(err)
			}
			released := 0
			sh := newShare(func() { released++ })
			release := b.Keep()
			d, err := convert(memory.DefaultAllocator, sh, b.Col(0), arrow.PrimitiveTypes.Int64, sel{n: b.Len()})
			if err != nil {
				t.Fatal(err)
			}
			if got := d.Buffers()[1].Bytes(); &got[0] != &arrow.GetBytes(vals)[0] {
				t.Fatal("the values were copied")
			}
			sh.done() // the build
			if released != 0 {
				t.Fatal("released while an array wraps the batch")
			}
			d.Release()
			if released != 1 {
				t.Fatalf("%d releases", released)
			}
			release()
			break
		}
		// Through the reader: no buffer of the allocator for numbers without nulls.
		a := checked(t)
		r, err := NewRecordReader(context.Background(), f, ReadOptions{Allocator: a})
		if err != nil {
			t.Fatal(err)
		}
		if !r.Next() {
			t.Fatal(r.Err())
		}
		if n := a.CurrentAlloc(); n != 0 {
			t.Errorf("%d bytes allocated for a record of numbers", n)
		}
		r.Release()
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestShareDoesNotGrow(t *testing.T) {
	sh := newShare(func() {})
	for name, fn := range map[string]func(){
		"allocate":   func() { sh.Allocate(1) },
		"reallocate": func() { sh.Reallocate(2, nil) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			fn()
		}()
	}
}

// TestCopiedStringsOverflow converts strings without a batch to wrap: their copy checks the
// offsets too.
func TestCopiedStringsOverflow(t *testing.T) {
	f := openFixture(t, filepath.Join(testdata, "0.96.0/varbin.vortex"))
	defer func(old int) { maxOffset = old }(maxOffset)
	for b, err := range f.Scan(context.Background(), vortex.Query{}) {
		if err != nil {
			t.Fatal(err)
		}
		for i := range f.Schema().Fields() {
			if k := b.Col(i).Type().Kind(); k != vortex.Utf8 && k != vortex.Binary {
				continue
			}
			maxOffset = 0
			_, err := convert(checked(t), nil, b.Col(i), arrow.BinaryTypes.String, sel{n: b.Len()})
			maxOffset = 1 << 31
			if err == nil {
				t.Fatal("want an overflow")
			}
			return
		}
	}
	t.Fatal("no string column")
}
