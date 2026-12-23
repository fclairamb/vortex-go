package vortex

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"testing"

	"github.com/fclairamb/vortex-go/internal/array"
	"github.com/fclairamb/vortex-go/internal/flatbuf/fbtest"
	"github.com/fclairamb/vortex-go/internal/testutil"
)

// rowDigest is the canonical hash of row i of c.
func rowDigest(c *Column, i int) string {
	h := testutil.NewHasher()
	hashRow(h, c, i)
	return h.Sum()
}

// checkDict checks that the rows of c, and of its fields, are the ones their dictionary gives.
// It returns the number of columns that have one.
func checkDict(t *testing.T, name string, c *Column) (dicts int) {
	t.Helper()
	if c.typ.kind == Struct {
		for i := range c.typ.fields {
			dicts += checkDict(t, name, c.Field(i))
		}
	}
	codes, values, ok := c.Dict(nil)
	if !ok {
		if codes != nil || values != nil {
			t.Fatalf("%s: codes or values without a dictionary", name)
		}
		return dicts
	}
	if len(codes) != c.Len() || !values.Type().Equal(c.Type()) {
		t.Fatalf("%s: %d codes of %s for %d rows of %s", name, len(codes), values.Type(), c.Len(), c.Type())
	}
	for i, k := range codes {
		if c.Null(i) {
			if k != -1 {
				t.Fatalf("%s: row %d is null and its code is %d", name, i, k)
			}
			continue
		}
		if rowDigest(values, k) != rowDigest(c, i) {
			t.Fatalf("%s: row %d is not the value %d of its dictionary", name, i, k)
		}
	}
	return dicts + 1
}

// TestDictRows checks the dictionaries of the fixtures and of a file of ours against the rows,
// which the tests of the fixtures check against the reference: every row, a range, and the rows
// a filter keeps, few of them (decoded alone) and many (picked).
func TestDictRows(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("testdata", "fixtures", "*", "*.vortex"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"0.*/extra", "compat/*"} {
		more, err := filepath.Glob(filepath.Join("testdata", "fixtures", dir, "*.vortex"))
		if err != nil || len(more) == 0 {
			t.Fatalf("no fixture in %s: %v", dir, err)
		}
		paths = append(paths, more...)
	}
	for _, comp := range []Compression{Default, None, Compact} {
		paths = append(paths, writeSelFile(t, comp))
	}
	found := map[string]int{}
	for _, p := range paths {
		f, err := OpenFile(p)
		if err != nil {
			t.Fatal(err)
		}
		queries := map[string]Query{"all": {}, "range": {Rows: Range{Start: 3, End: 5000}}}
		if fixtureName(p) == "sel" {
			queries["few"] = Query{Filter: Col("f").Lt(int32(10))}
			queries["many"] = Query{Filter: Col("f").Lt(int32(500))}
		}
		for name, q := range queries {
			for b, err := range f.scan(context.Background(), &scanOptions{batchRows: 1000, q: q}) {
				if err != nil {
					t.Fatal(p, err)
				}
				for i := range b.cols {
					found[fixtureName(p)+" "+name] += checkDict(t, p+" "+name, b.Col(i))
				}
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"sel all", "sel range", "sel few", "sel many", "dict_u32 all", "default_mixed all"} {
		if found[name] == 0 {
			t.Errorf("%s: no dictionary seen", name)
		}
	}
}

// dictFile is a file of one column of strings, read back.
func dictFile(t testing.TB, ty Type, d Data) *File {
	t.Helper()
	f, _ := writeFile(t, NewSchema(Field{"s", ty}), []Data{d})
	return f
}

// TestDictIdentity checks that the pointer of the values changes when the dictionary does, and
// only then, and that a null value of the dictionary gives the code -1.
func TestDictIdentity(t *testing.T) {
	lowered(t, &rowBlock, 100)
	lowered(t, &maxDictLen, 50)
	s, _ := strCase(1000, func(i int) (string, bool) { return fmt.Sprintf("value-%d", i/10), i%50 == 7 })
	f := dictFile(t, Utf8Type().AsNullable(), s)
	var dicts []*Column
	nulls, row := 0, 0
	var buf []int
	for b, err := range f.scan(context.Background(), &scanOptions{batchRows: 20}) {
		if err != nil {
			t.Fatal(err)
		}
		codes, values, ok := b.Col(0).Dict(buf)
		if !ok {
			t.Fatalf("no dictionary at row %d", row)
		}
		if buf != nil && &codes[0] != &buf[0] {
			t.Fatal("the buffer of the caller is large enough and not used")
		}
		buf = codes
		if n := len(dicts); n == 0 || dicts[n-1] != values {
			dicts = append(dicts, values)
		}
		for _, k := range codes {
			if k < 0 {
				nulls++
			} else if got, want := string(values.Bytes(k)), fmt.Sprintf("value-%d", row/10); got != want {
				t.Fatalf("row %d is %q, want %q", row, got, want)
			}
			row++
		}
	}
	// 100 values and a null: 49 values in each full dictionary, with the null.
	if len(dicts) != 3 || nulls != 20 || row != 1000 {
		t.Fatalf("%d dictionaries, %d nulls, %d rows", len(dicts), nulls, row)
	}
}

// TestDictWidths reads codes of every width, the ones of a dictionary that no writer cuts at
// 65,536 values included.
func TestDictWidths(t *testing.T) {
	dtype := structType(false, []string{"a"}, prim(7, false))
	for ptype, width := range []int{1, 2, 4, 8} {
		kids := []fbtest.Tab{layoutTab(lFlat, 3, []uint32{0}), layoutTab(lFlat, 4, []uint32{1})}
		f, err := open(buildFile(dtype, layoutTab(lStruct, 4, nil, metaLayout(lDict, 4, []byte{0x08, byte(ptype)}, kids...)),
			primSeg(8, 10, 20, 30), primSeg(width, 2, 0, 1, 1)))
		if err != nil {
			t.Fatal(err)
		}
		for b, err := range f.Scan(context.Background(), Query{}) {
			if err != nil {
				t.Fatal(err)
			}
			codes, values, ok := b.Col(0).Dict(nil)
			if !ok {
				t.Fatalf("no dictionary with codes of %d bytes", width)
			}
			equal(t, codes, []int{2, 0, 1, 1})
			equal(t, mustValues[int64](t, values), []int64{10, 20, 30})
		}
	}
}

// TestDictKept reads the dictionaries of kept batches once the scan is over, while other scans
// work in the memory it gave back, and from several goroutines (see make race).
func TestDictKept(t *testing.T) {
	f, err := OpenFile(writeSelFile(t, Default))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, q := range []Query{{}, {Filter: Col("f").Lt(int32(10))}, {Filter: Col("f").Lt(int32(500))}} {
		kept := keepAll(t, f, q, 1000)
		for range f.scan(context.Background(), &scanOptions{batchRows: 700, q: q}) {
		}
		dicts := make(chan int)
		for _, k := range kept {
			go func() {
				n := 0
				for i := range k.b.cols {
					n += checkDict(t, "kept", k.b.Col(i))
				}
				k.release()
				dicts <- n
			}()
		}
		total := 0
		for range kept {
			total += <-dicts
		}
		if total == 0 {
			t.Error("no dictionary in the kept batches")
		}
	}
}

// TestDictAllocs checks that a batch costs no allocation to a caller that gives its buffer back.
func TestDictAllocs(t *testing.T) {
	s, _ := strCase(20_000, func(i int) (string, bool) { return fmt.Sprintf("value-%d", i%100), false })
	f := dictFile(t, Utf8Type(), s)
	for b, err := range f.Scan(context.Background(), Query{}) {
		if err != nil {
			t.Fatal(err)
		}
		c := b.Col(0)
		buf, _, ok := c.Dict(nil)
		if !ok {
			t.Fatal("no dictionary")
		}
		if n := testing.AllocsPerRun(10, func() { buf, _, _ = c.Dict(buf) }); n != 0 {
			t.Errorf("%v allocations", n)
		}
	}
}

// TestDictSkipped checks that rows that were not decoded have no dictionary.
func TestDictSkipped(t *testing.T) {
	d := &dict{t: aUtf8, ptype: array.U8, vals: &array.Dict{Values: strArray(false, "a"), Width: 1}}
	a, err := d.rowsOf(&array.Array{Len: 2, Skipped: io.EOF})
	if err != nil || a.Skipped != io.EOF || a.Dict != nil {
		t.Fatalf("%+v, %v", a, err)
	}
}

// BenchmarkGroupBy counts the rows of each of the 1,000 values of a column of strings, from the
// strings and from the dictionary.
func BenchmarkGroupBy(b *testing.B) {
	rows := make([]string, 1_000_000)
	for i := range rows {
		x := i * 7919 % 1000
		rows[i] = fmt.Sprintf("customer-%x-%08d", x*7919%104729, x)
	}
	var file bytes.Buffer
	w := NewWriter(&file, NewSchema(Field{"s", Utf8Type()}), WriteOptions{})
	if err := w.Write(OfStrings(rows)); err != nil {
		b.Fatal(err)
	}
	if err := w.Close(); err != nil {
		b.Fatal(err)
	}
	f, err := Open(bytes.NewReader(file.Bytes()), int64(file.Len()))
	if err != nil {
		b.Fatal(err)
	}
	// groups are the values seen, and their rows.
	type groups struct {
		ids    map[string]int
		counts []int
	}
	id := func(g *groups, v []byte) int {
		k, ok := g.ids[string(v)]
		if !ok {
			k = len(g.counts)
			g.ids[string(v)] = k
			g.counts = append(g.counts, 0)
		}
		return k
	}
	run := func(b *testing.B, count func(c *Column, g *groups)) {
		b.ReportAllocs()
		for b.Loop() {
			g := groups{ids: map[string]int{}}
			for batch, err := range f.Scan(context.Background(), Query{}) {
				if err != nil {
					b.Fatal(err)
				}
				count(batch.Col(0), &g)
			}
			if len(g.counts) != 1000 || g.counts[g.ids[rows[0]]] != 1000 {
				b.Fatalf("%d groups", len(g.counts))
			}
		}
	}
	b.Run("strings", func(b *testing.B) {
		run(b, func(c *Column, g *groups) {
			data, starts, ends := c.Ranges()
			for i, s := range starts {
				g.counts[id(g, data[s:ends[i]])]++
			}
		})
	})
	b.Run("dict", func(b *testing.B) {
		var codes, group []int // group is the group of each value of last
		var last *Column
		run(b, func(c *Column, g *groups) {
			var values *Column
			var ok bool
			if codes, values, ok = c.Dict(codes); !ok {
				b.Fatal("no dictionary")
			}
			if values != last {
				last, group = values, group[:0]
				for k := range values.Len() {
					group = append(group, id(g, values.Bytes(k)))
				}
			}
			for _, k := range codes {
				g.counts[group[k]]++
			}
		})
	})
}
