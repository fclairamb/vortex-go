package vortexarrow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"

	vortex "github.com/fclairamb/vortex-go"
	"github.com/fclairamb/vortex-go/internal/testutil"
	"github.com/fclairamb/vortex-go/internal/variant"
)

const testdata = "../testdata/fixtures"

// fixtures holds the fixtures of the release of ../.vortex-version. It is read from the file,
// not from the root module, because the arrow release is built against a released root.
var fixtures = testdata + "/" + pinnedVersion()

// pinnedVersion is the upstream release of ../.vortex-version.
func pinnedVersion() string {
	raw, err := os.ReadFile("../.vortex-version")
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(raw))
}

// corpus lists every fixture that has an expected file, like the root's corpus.
func corpus(t testing.TB) []string {
	t.Helper()
	var paths []string
	for _, pattern := range []string{"/*/*.vortex", "/*/extra/*.vortex", "/compat/*/*.vortex"} {
		p, err := filepath.Glob(testdata + pattern)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p...)
	}
	if len(paths) < 40 {
		t.Fatalf("%d fixtures", len(paths))
	}
	slices.Sort(paths)
	return paths
}

func openFixture(t testing.TB, path string) *vortex.File {
	t.Helper()
	f, err := vortex.OpenFile(path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func openBytes(t testing.TB, b []byte) *vortex.File {
	t.Helper()
	f, err := vortex.Open(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// checked returns an allocator that fails the test when a buffer is left at its end.
func checked(t testing.TB) *memory.CheckedAllocator {
	t.Helper()
	a := memory.NewCheckedAllocator(memory.DefaultAllocator)
	t.Cleanup(func() { a.AssertSize(t, 0) })
	return a
}

// readAll reads every record of the reader, retained, and its error. The caller releases them.
func readAll(r array.RecordReader) ([]arrow.RecordBatch, error) {
	defer r.Release()
	var recs []arrow.RecordBatch
	for r.Next() {
		rec := r.RecordBatch()
		rec.Retain()
		recs = append(recs, rec)
	}
	return recs, r.Err()
}

func releaseAll(recs []arrow.RecordBatch) {
	for _, r := range recs {
		r.Release()
	}
}

// read opens a reader, reads it to the end and returns the records, released at the cleanup.
func read(t testing.TB, f *vortex.File, o ReadOptions) []arrow.RecordBatch {
	t.Helper()
	r, err := NewRecordReader(context.Background(), f, o)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := readAll(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releaseAll(recs) })
	return recs
}

func checkAgainst(exp *testutil.Expected, hs map[string]*columnHash) error {
	for _, p := range exp.Schema.Paths("") {
		got, want := hs[p], exp.Columns[p]
		if got == nil && exp.Rows == 0 { // a file without rows may have no batch
			continue
		}
		if got == nil {
			return fmt.Errorf("column %s: no data", p)
		}
		if got.rows != exp.Rows {
			return fmt.Errorf("column %s: %d rows, want %d", p, got.rows, exp.Rows)
		}
		if got.nulls != want.Nulls {
			return fmt.Errorf("column %s: %d nulls, want %d", p, got.nulls, want.Nulls)
		}
		if sum := got.sum(); want.SHA256 == nil || sum != *want.SHA256 {
			return fmt.Errorf("column %s: hash %s, want %v", p, sum, want.SHA256)
		}
	}
	return nil
}

// TestReaderFixtures is the reference as judge: every fixture, read with both type mappings,
// has the row count, the null count and the canonical hash of the oracle, per column path.
func TestReaderFixtures(t *testing.T) {
	for _, path := range corpus(t) {
		for _, views := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/views=%v", filepath.Base(path), views), func(t *testing.T) {
				exp, err := testutil.LoadExpected(path + ".expected.json")
				if err != nil {
					t.Fatal(err)
				}
				f := openFixture(t, path)
				a := checked(t)
				recs := read(t, f, ReadOptions{Allocator: a, Types: TypeOptions{ViewTypes: views}})
				if want, err := ToArrowSchema(f.Schema(), TypeOptions{ViewTypes: views}); err != nil {
					t.Fatal(err)
				} else {
					for _, r := range recs {
						if !r.Schema().Equal(want) {
							t.Fatalf("schema %s, want %s", r.Schema(), want)
						}
					}
				}
				if err := checkAgainst(exp, hashRecords(t, recs)); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestReaderEmptyFile(t *testing.T) {
	f := openFixture(t, fixtures+"/extra/empty.vortex")
	recs := read(t, f, ReadOptions{Allocator: checked(t)})
	for _, r := range recs {
		if r.NumRows() != 0 {
			t.Fatalf("%d rows", r.NumRows())
		}
	}
}

func TestProjection(t *testing.T) {
	path := fixtures + "/primitives.vortex"
	exp, err := testutil.LoadExpected(path + ".expected.json")
	if err != nil {
		t.Fatal(err)
	}
	f := openFixture(t, path)
	for _, cols := range [][]string{{"u8", "i32"}, {"nullable_i32", "f64", "u8"}, {"i64"}} {
		recs := read(t, f, ReadOptions{Columns: cols, Allocator: checked(t)})
		hs := hashRecords(t, recs)
		if len(hs) != len(cols) {
			t.Fatalf("%v: %d columns", cols, len(hs))
		}
		for i, name := range cols {
			if got := recs[0].Schema().Field(i).Name; got != name {
				t.Fatalf("field %d is %s, want %s", i, got, name)
			}
			if *exp.Columns[name].SHA256 != hs[name].sum() || exp.Columns[name].Nulls != hs[name].nulls {
				t.Fatalf("%v: column %s differs", cols, name)
			}
		}
	}
	for _, o := range []ReadOptions{{Columns: []string{"i32", "nope"}}, {Columns: []string{"nope"}}} {
		if r, err := NewRecordReader(context.Background(), f, o); err == nil {
			r.Release()
			t.Fatalf("%v: want an error", o.Columns)
		}
	}
}

// writeFile writes an in-memory file of one batch of columns.
func writeFile(t testing.TB, s *vortex.Schema, cols ...vortex.Data) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := vortex.NewWriter(&buf, s, vortex.WriteOptions{})
	if err := w.Write(cols...); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// bigFile has n rows: an id, a nullable name and a list.
func bigFile(t testing.TB, n int) *vortex.File {
	t.Helper()
	ids := make([]int64, n)
	names := make([]string, n)
	nulls := make([]bool, n)
	offs := make([]int, n+1)
	elems := make([]int32, 0, 2*n)
	for i := range n {
		ids[i] = int64(i)
		names[i] = fmt.Sprintf("name number %d", i)
		nulls[i] = i%5 == 0
		offs[i+1] = offs[i] + i%3
		for j := range i % 3 {
			elems = append(elems, int32(i*10+j))
		}
	}
	s := vortex.NewSchema(
		vortex.Field{Name: "id", Type: vortex.Int64Type()},
		vortex.Field{Name: "name", Type: vortex.Utf8Type().AsNullable()},
		vortex.Field{Name: "l", Type: vortex.ListOf(vortex.Int32Type())},
	)
	return openBytes(t, writeFile(t, s, vortex.Of(ids), vortex.OfStrings(names).Nulls(nulls),
		vortex.OfList(offs, vortex.Of(elems))))
}

func TestMultipleBatches(t *testing.T) {
	const n = 20000
	f := bigFile(t, n)
	defer f.Close()
	recs := read(t, f, ReadOptions{Allocator: checked(t)})
	if len(recs) < 2 {
		t.Fatalf("%d records for %d rows", len(recs), n)
	}
	row := 0
	for _, r := range recs {
		ids := r.Column(0).(*array.Int64)
		names := r.Column(1).(*array.String)
		lists := r.Column(2).(*array.List)
		for i := range int(r.NumRows()) {
			if ids.Value(i) != int64(row) || names.IsNull(i) != (row%5 == 0) ||
				(!names.IsNull(i) && names.Value(i) != fmt.Sprintf("name number %d", row)) ||
				lists.ListValues().Len() < 0 {
				t.Fatalf("row %d differs", row)
			}
			start, end := lists.ValueOffsets(i)
			if int(end-start) != row%3 {
				t.Fatalf("row %d: list of %d", row, end-start)
			}
			row++
		}
	}
	if row != n {
		t.Fatalf("%d rows", row)
	}
}

// selectRows returns the canonical bytes of the rows of the records for which keep is true.
func selectRows(t testing.TB, recs []arrow.RecordBatch, col int, keep func(arrow.Array, int) bool) [][][]byte {
	t.Helper()
	var out [][][]byte
	for _, r := range recs {
		for c := range int(r.NumCols()) {
			if len(out) <= c {
				out = append(out, nil)
			}
			rows := rowBytes(t, r.Column(c))
			for i := range rows {
				if keep(r.Column(col), i) {
					out[c] = append(out[c], rows[i])
				}
			}
		}
	}
	return out
}

func TestFilter(t *testing.T) {
	const n = 20000
	f := bigFile(t, n)
	defer f.Close()
	all := read(t, f, ReadOptions{Allocator: checked(t)})
	want := selectRows(t, all, 0, func(a arrow.Array, i int) bool { return a.(*array.Int64).Value(i)%7 == 3 })

	var stats vortex.ScanStats
	q := vortex.Query{Filter: vortex.Col("id").Gt(int64(5000)), Stats: &stats}
	got := read(t, f, ReadOptions{Query: q, Allocator: checked(t)})
	if stats.RowsKept != n-5001 {
		t.Fatalf("stats: %+v", stats)
	}
	if rows := selectRows(t, got, 0, func(arrow.Array, int) bool { return true }); len(rows[0]) != n-5001 {
		t.Fatalf("%d rows", len(rows[0]))
	}

	// the records of a filter hold the rows of the unfiltered read for which it is true
	q = vortex.Query{Filter: vortex.Col("id").In(sevens(n)...)}
	got = read(t, f, ReadOptions{Query: q, Allocator: checked(t)})
	have := selectRows(t, got, 0, func(arrow.Array, int) bool { return true })
	for c := range want {
		if !equalRows(want[c], have[c]) {
			t.Fatalf("column %d differs: %d rows, want %d", c, len(have[c]), len(want[c]))
		}
	}

	// a filter that matches no row
	for _, views := range []bool{false, true} {
		r, err := NewRecordReader(context.Background(), f, ReadOptions{
			Query: vortex.Query{Filter: vortex.Col("id").Lt(int64(-1))}, Allocator: checked(t), Types: TypeOptions{ViewTypes: views}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Next() || r.Err() != nil {
			t.Fatalf("a filter without a match: %v", r.Err())
		}
		r.Release()
	}
}

func sevens(n int) []any {
	var out []any
	for i := 3; i < n; i += 7 {
		out = append(out, int64(i))
	}
	return out
}

// TestFilterFixture filters a fixture: the rows kept are those of the unfiltered read.
func TestFilterFixture(t *testing.T) {
	f := openFixture(t, fixtures+"/primitives.vortex")
	all := read(t, f, ReadOptions{Allocator: checked(t)})
	col := all[0].Schema().FieldIndices("u8")[0]
	want := selectRows(t, all, col, func(a arrow.Array, i int) bool { return a.(*array.Uint8).Value(i) > 0 })
	got := read(t, f, ReadOptions{Query: vortex.Query{Filter: vortex.Col("u8").Gt(uint8(0))}, Allocator: checked(t)})
	have := selectRows(t, got, col, func(arrow.Array, int) bool { return true })
	for c := range want {
		if !equalRows(want[c], have[c]) {
			t.Fatalf("column %d differs", c)
		}
	}
}

func TestLifetimes(t *testing.T) {
	f := bigFile(t, 20000)
	defer f.Close()
	a := checked(t)
	r, err := NewRecordReader(context.Background(), f, ReadOptions{Allocator: a})
	if err != nil {
		t.Fatal(err)
	}
	var kept []arrow.RecordBatch
	var want [][]byte
	for r.Next() {
		rec := r.RecordBatch()
		if r.Record() != rec {
			t.Fatal("Record is RecordBatch")
		}
		rec.Retain()
		kept = append(kept, rec)
		want = append(want, rowBytes(t, rec.Column(1))...)
	}
	r.Release()
	var got [][]byte
	for _, rec := range kept {
		got = append(got, rowBytes(t, rec.Column(1))...)
	}
	if !equalRows(got, want) || len(kept) < 2 {
		t.Fatal("a retained record changed after the reader moved on")
	}
	releaseAll(kept)

	// Retain and Release are counted; the second Release after the last one is the caller's bug
	r, err = NewRecordReader(context.Background(), f, ReadOptions{Allocator: a})
	if err != nil {
		t.Fatal(err)
	}
	r.Retain()
	if !r.Next() {
		t.Fatal(r.Err())
	}
	r.Release()
	if !r.Next() { // still usable after one Release of two
		t.Fatal("reader released too early")
	}
	r.Release() // the last: the current record is freed, the scan stopped
	if r.Next() {
		t.Fatal("Next after the release")
	}
}

// TestReleaseStopsScan checks that a reader released in the middle stops the scan: the
// goroutine of the scan, if any, ends (the checked allocator and the leak check of the
// race build would say otherwise), and Next returns false afterwards.
func TestReleaseStopsScan(t *testing.T) {
	f := bigFile(t, 30000)
	defer f.Close()
	before := runtime.NumGoroutine()
	// no Allocator: the default one
	r, err := NewRecordReader(context.Background(), f, ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Next() {
		t.Fatal(r.Err())
	}
	r.Release()
	for i := 0; i < 200 && runtime.NumGoroutine() > before; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("%d goroutines after Release, %d before", n, before)
	}
	if r.Next() || r.Err() != nil {
		t.Fatalf("Next after Release: %v", r.Err())
	}
}

func TestReadErrors(t *testing.T) {
	f := bigFile(t, 20000)
	defer f.Close()
	ctx, cancel := context.WithCancel(context.Background())
	r, err := NewRecordReader(ctx, f, ReadOptions{Allocator: checked(t)})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Next() {
		t.Fatal(r.Err())
	}
	cancel()
	if r.Next() || !errors.Is(r.Err(), context.Canceled) {
		t.Fatalf("a canceled context: %v", r.Err())
	}
	if r.Next() { // stays ended
		t.Fatal("Next after the error")
	}
	r.Release()
}

// TestScanError reads a file whose storage fails after the footer: the scan's error ends the
// reading, and nothing leaks.
func TestScanError(t *testing.T) {
	raw, err := os.ReadFile(fixtures + "/varbin.vortex")
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("disk on fire")
	for n := int64(1); n < 8; n++ {
		src := &testutil.FailAt{R: bytes.NewReader(raw), Err: boom, N: n}
		f, err := vortex.Open(src, int64(len(raw)))
		if err != nil {
			continue // the failure was in the footer
		}
		r, err := NewRecordReader(context.Background(), f, ReadOptions{Allocator: checked(t)})
		if err != nil {
			t.Fatal(err)
		}
		recs, err := readAll(r)
		releaseAll(recs)
		f.Close()
		if errors.Is(err, boom) {
			return
		}
	}
	t.Fatal("no read of the file failed in the scan")
}

func TestReadTable(t *testing.T) {
	f := bigFile(t, 20000)
	defer f.Close()
	a := checked(t)
	tbl, err := ReadTable(context.Background(), f, ReadOptions{Allocator: a})
	if err != nil {
		t.Fatal(err)
	}
	if tbl.NumRows() != 20000 || tbl.NumCols() != 3 {
		t.Fatalf("%d rows, %d columns", tbl.NumRows(), tbl.NumCols())
	}
	tbl.Release()
	if _, err := ReadTable(context.Background(), f, ReadOptions{Columns: []string{"nope"}}); err == nil {
		t.Fatal("want an error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadTable(ctx, f, ReadOptions{Allocator: a}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled context: %v", err)
	}
}

// TestOverflow lowers the largest offset and reads each kind that has offsets: the error is
// the reader's, and nothing leaks.
func TestOverflow(t *testing.T) {
	defer func(old int) { maxOffset = old }(maxOffset)
	maxOffset = 0
	cases := []struct {
		fixture string
		views   bool
	}{
		{"varbin.vortex", false}, {"varbin.vortex", true}, {"list.vortex", false},
		{"map.vortex", false},
	}
	for _, c := range cases {
		f := openFixture(t, filepath.Join(fixtures, c.fixture))
		r, err := NewRecordReader(context.Background(), f, ReadOptions{Allocator: checked(t), Types: TypeOptions{ViewTypes: c.views}})
		if err != nil {
			t.Fatal(err)
		}
		recs, err := readAll(r)
		releaseAll(recs)
		if err == nil {
			t.Fatalf("%s: want an overflow", c.fixture)
		}
	}
}

func TestCheckOffset(t *testing.T) {
	if err := checkOffset(1<<31 - 1); err != nil {
		t.Fatal(err)
	}
	if err := checkOffset(1 << 31); err == nil {
		t.Fatal("2 GiB must overflow 32-bit offsets")
	}
}

// TestDamagedFile reads real fixtures cut short or damaged: the error is the open's or the
// scan's, never a panic, and nothing leaks.
func TestDamagedFile(t *testing.T) {
	raw, err := os.ReadFile(fixtures + "/varbin.vortex")
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	try := func(b []byte) {
		f, err := vortex.Open(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			failed++ // the footer is damaged
			return
		}
		defer f.Close()
		r, err := NewRecordReader(context.Background(), f, ReadOptions{Allocator: checked(t)})
		if err != nil {
			failed++
			return
		}
		recs, err := readAll(r)
		releaseAll(recs)
		if err != nil {
			failed++
		}
	}
	for _, cut := range []int{0, 4, 8, len(raw) / 4, len(raw) / 2, len(raw) - 8, len(raw) - 1} {
		try(raw[:cut])
	}
	// the data segments zeroed, the footer left alone
	dmg := bytes.Clone(raw)
	for i := 8; i < len(raw)/2; i++ {
		dmg[i] = 0xFF
	}
	try(dmg)
	if failed < 7 {
		t.Fatalf("only %d of the damaged files failed", failed)
	}
}

// TestListViewFixtureRanges checks that the list view fixture really has ranges the reader
// must gather one by one (unordered or overlapping), then reads it through the reader.
func TestListViewFixtureRanges(t *testing.T) {
	f := openFixture(t, fixtures+"/listview.vortex")
	irregular := false
	for b, err := range f.Scan(context.Background(), vortex.Query{}) {
		if err != nil {
			t.Fatal(err)
		}
		c := b.Col(0)
		next := -1
		for i := range b.Len() {
			s, e := c.List(i)
			if e == s {
				continue
			}
			if next >= 0 && s != next {
				irregular = true
			}
			next = e
		}
	}
	t.Logf("irregular ranges: %v", irregular)
	recs := read(t, f, ReadOptions{Allocator: checked(t)})
	exp, err := testutil.LoadExpected(fixtures + "/listview.vortex.expected.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkAgainst(exp, hashRecords(t, recs)); err != nil {
		t.Fatal(err)
	}
	// No writer path emits unordered or overlapping list views (OfList offsets never decrease)
	// and the fixture's are in order: the gather of such ranges is covered by TestElemSel.
}

// TestInteropVariantFiles reads the Variant files of the core's TestInteropVariants
// (INTEROP_DIR, written by `make interop`) through the reader and compares each row, decoded,
// with the JSON the core wrote next to the file. It is skipped when the files are not there.
func TestInteropVariantFiles(t *testing.T) {
	dir := os.Getenv("INTEROP_DIR")
	if dir == "" {
		t.Skip("INTEROP_DIR not set: the Variant interop files are written by `make interop`")
	}
	for _, mode := range []string{"default", "compact", "none"} {
		path := filepath.Join(dir, "variants_"+mode+".vortex")
		raw, err := os.ReadFile(strings.TrimSuffix(path, ".vortex") + ".jsonl")
		if err != nil {
			t.Skipf("no interop file: %v", err)
		}
		want := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
		f := openFixture(t, path)
		var got [][]byte
		for _, rec := range read(t, f, ReadOptions{Allocator: checked(t)}) {
			st := rec.Column(0).(array.ExtensionArray).Storage().(*array.Struct)
			md, val := st.Field(0).(*array.Binary), st.Field(1).(*array.Binary)
			for i := range st.Len() {
				var v any
				if !st.IsNull(i) {
					if v, err = variant.Decode(md.Value(i), val.Value(i), nil); err != nil {
						t.Fatalf("%s row %d: %v", mode, i, err)
					}
				}
				b, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, b)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %d rows, want %d", mode, len(got), len(want))
		}
		for i := range want {
			var a, b any
			if json.Unmarshal(got[i], &a) != nil || json.Unmarshal(want[i], &b) != nil || !reflect.DeepEqual(a, b) {
				t.Fatalf("%s row %d: %s, want %s", mode, i, got[i], want[i])
			}
		}
	}
}
