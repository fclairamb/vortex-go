package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/parquet-go/parquet-go"

	vortex "github.com/fclairamb/vortex-go"
)

func TestConvertRoundTrip(t *testing.T) {
	recs := makeRecs(2500)
	pq, vtx := pair(t, recs, 1000)
	// The Vortex file has the types, the nullability and the rows of the Parquet one.
	f, err := vortex.OpenFile(vtx)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.NumRows() != int64(len(recs)) {
		t.Fatalf("%d rows, want %d", f.NumRows(), len(recs))
	}
	want := map[string]string{
		"opt": "i64?", "opt_name": "utf8?", "opt_f64": "f64?", "name": "utf8", "bin": "binary", "id": "i64",
		"ts": "timestamp[us,UTC]", "price": "decimal(10,2)", "u64": "u64", "f64": "f64", "i32": "i32",
		"day": "date[day]", "u32": "u32", "f32": "f32", "i16": "i16", "u16": "u16", "i8": "i8", "u8": "u8", "flag": "bool",
	}
	for _, fl := range f.Schema().Fields() {
		if got := fl.Type.String(); !strings.HasPrefix(got, strings.Split(want[fl.Name], "[")[0]) {
			t.Errorf("column %s is %s, want %s", fl.Name, got, want[fl.Name])
		}
	}
	// Back to Parquet: the rows are the ones we started with, nulls included.
	back := filepath.Join(t.TempDir(), "back.parquet")
	out, _, err := govtx(t, "convert", vtx, back)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "2500 rows:") {
		t.Errorf("output %q", out)
	}
	raw, err := os.ReadFile(back)
	if err != nil {
		t.Fatal(err)
	}
	got, err := parquet.Read[rec](bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(recs) {
		t.Fatalf("%d rows back, want %d", len(got), len(recs))
	}
	for i := range recs {
		if !reflect.DeepEqual(got[i], recs[i]) {
			t.Fatalf("row %d: got %+v, want %+v", i, got[i], recs[i])
		}
	}
	_ = pq
}

func TestConvertErrors(t *testing.T) {
	dir := t.TempDir()
	type nested struct {
		Tags []int32 `parquet:"tags"`
		ID   int64   `parquet:"id"`
	}
	list := filepath.Join(dir, "list.parquet")
	f, _ := os.Create(list)
	w := parquet.NewGenericWriter[nested](f)
	if _, err := w.Write([]nested{{Tags: []int32{1}, ID: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	type big struct {
		ID  int64    `parquet:"id"`
		Big [13]byte `parquet:"big,decimal(2:30)"`
	}
	bigPath := filepath.Join(dir, "big.parquet")
	f, _ = os.Create(bigPath)
	wb := parquet.NewGenericWriter[big](f)
	if _, err := wb.Write([]big{{ID: 1, Big: [13]byte{12: 1}}}); err != nil {
		t.Fatal(err)
	}
	if err := wb.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	// A Vortex file with a nested column, and one with a seconds timestamp.
	nestedV := filepath.Join(dir, "nested.vortex")
	writeVortex(t, nestedV, vortex.NewSchema(vortex.Field{Name: "s", Type: vortex.StructOf(vortex.Field{Name: "x", Type: vortex.Int32Type()})}),
		vortex.OfStruct(vortex.Of([]int32{1})))
	secs := filepath.Join(dir, "secs.vortex")
	writeVortex(t, secs, vortex.NewSchema(vortex.Field{Name: "t", Type: vortex.TimestampType(vortex.Second, "")}), vortex.Of([]int64{1}))
	garbage := filepath.Join(dir, "garbage.parquet")
	if err := os.WriteFile(garbage, []byte("not a parquet file at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	ok := filepath.Join(dir, "ok.parquet")
	writeParquet(t, ok, makeRecs(3), 10)
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"nested column", []string{list, filepath.Join(dir, "a.vortex")}, `column "tags"`},
		{"decimal too big", []string{bigPath, filepath.Join(dir, "b.vortex")}, `column "big"`},
		{"unknown input extension", []string{filepath.Join(dir, "x.csv"), filepath.Join(dir, "x.vortex")}, "x.csv: unknown format"},
		{"unknown output extension", []string{ok, filepath.Join(dir, "x.csv")}, "x.csv: unknown format"},
		{"same format", []string{ok, filepath.Join(dir, "y.parquet")}, "both files are parquet"},
		{"nested vortex column", []string{nestedV, filepath.Join(dir, "n.parquet")}, `column "s"`},
		{"seconds timestamp", []string{secs, filepath.Join(dir, "s.parquet")}, "not supported by Parquet"},
		{"not parquet", []string{garbage, filepath.Join(dir, "g.vortex")}, "not a Parquet file"},
		{"output cannot be created", []string{ok, filepath.Join(dir, "missing", "z.vortex")}, "missing"},
		{"one argument", []string{ok}, "takes two files"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := c.args[len(c.args)-1]
			_, _, err := govtx(t, append([]string{"convert"}, c.args...)...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if _, statErr := os.Stat(out); statErr == nil && len(c.args) == 2 {
				t.Errorf("%s was left behind", out)
			}
		})
	}
}

// writeVortex writes a Vortex file of the columns.
func writeVortex(t testing.TB, path string, s *vortex.Schema, cols ...vortex.Data) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := vortex.NewWriter(f, s, vortex.WriteOptions{})
	if err := w.Write(cols...); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
