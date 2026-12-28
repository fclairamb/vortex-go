package vortex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// selFile is a file of 60,000 rows for the scans that keep few rows: f is what the filter
// reads (one row in a hundred is under 10), and the other columns are of the kinds a reader
// decodes some rows of (numbers, a dictionary of strings) and of the kinds it decodes whole
// (strings, a struct).
func selFile(t *testing.T, c Compression) []byte {
	t.Helper()
	const n = 60_000
	f, a, p := make([]int32, n), make([]int64, n), make([]float64, n)
	city, note := make([]string, n), make([]string, n)
	x := make([]int32, n)
	nulls := make([]bool, n)
	r, rnd := make([]float64, n), rand.New(rand.NewPCG(7, 11))
	for i := range n {
		r[i] = 1 + rnd.Float64() // vortex.alprd: the sign and the exponent are the same
		f[i] = int32(i * 7919 % 1000)
		a[i], p[i] = int64(i)*3-50_000, float64(i%9973)/100
		city[i] = []string{"paris", "lyon", "nantes", "lille"}[i%4]
		note[i] = fmt.Sprintf("note %d of the row", i*31%977)
		x[i], nulls[i] = int32(i%50), i%7 == 0
	}
	s := NewSchema(Field{"f", Int32Type()}, Field{"a", Int64Type()}, Field{"p", Float64Type()},
		Field{"city", Utf8Type()}, Field{"note", Utf8Type()}, Field{"n", Int32Type().AsNullable()},
		Field{"s", StructOf(Field{"x", Int32Type()})}, Field{"r", Float64Type()})
	var buf bytes.Buffer
	w := NewWriter(&buf, s, WriteOptions{Compression: c})
	if err := w.Write(Of(f), Of(a), Of(p), OfStrings(city), OfStrings(note), Of(x).Nulls(nulls), OfStruct(Of(x)), Of(r)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestScanKeepsFewRows checks the scans whose filter keeps few rows, where the columns that the
// filter does not read decode the rows kept only: they return what a scan of every row
// returns for these rows, with one thread and with several, compressed or not, and when the
// share of the rows kept changes from one batch to the next.
func TestScanKeepsFewRows(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(0))
	for _, comp := range []Compression{Default, None, Compact} {
		f := openBytes(t, selFile(t, comp))
		cols := []string{"a", "p", "city", "note", "n", "s", "r"}
		for name, c := range map[string]struct {
			q    Query
			keep func(f int32, a int64) bool
		}{
			"few":   {Query{Filter: Col("f").Lt(int32(10))}, func(f int32, _ int64) bool { return f < 10 }},
			"range": {Query{Filter: Col("f").Lt(int32(10)), Rows: Range{Start: 9000, End: 31_000}}, func(f int32, _ int64) bool { return f < 10 }},
			"none":  {Query{Filter: Col("f").Lt(int32(0))}, func(int32, int64) bool { return false }},
			"mixed": {Query{Filter: Or(Col("f").Lt(int32(3)), And(Col("a").Ge(int64(0)), Col("a").Lt(int64(9000))))},
				func(f int32, a int64) bool { return f < 3 || a >= 0 && a < 9000 }},
		} {
			want, err := digestOf(f, Query{Rows: c.q.Rows}, c.keep, append([]string{"f"}, cols...))
			if err != nil {
				t.Fatal(err)
			}
			for _, procs := range []int{1, 4} {
				runtime.GOMAXPROCS(procs)
				got, err := digestOf(f, c.q, nil, cols)
				if err != nil || got != want {
					t.Errorf("compression %d, %s, %d threads: other rows (%v)", comp, name, procs, err)
				}
			}
		}
	}
}

// digestOf is the rows of a scan of q, as text. With keep, the scan has the column f first,
// which is left out, and only the rows that keep accepts for their f and their a are kept.
func digestOf(f *File, q Query, keep func(f int32, a int64) bool, cols []string) (string, error) {
	var sb strings.Builder
	first := 0
	if keep != nil {
		first = 1
	}
	for b, err := range f.Scan(context.Background(), q, cols...) {
		if err != nil {
			return "", err
		}
		for i := range b.Len() {
			if keep != nil {
				fs, _ := Values[int32](b.Col(0))
				as, _ := Values[int64](b.Col(1))
				if !keep(fs[i], as[i]) {
					continue
				}
			}
			for k := first; k < len(cols); k++ {
				c := b.Col(k)
				switch {
				case c.Null(i):
					sb.WriteString("null,")
				case c.Type().Kind() == Utf8:
					fmt.Fprintf(&sb, "%s,", c.Bytes(i))
				case c.Type().Kind() == Struct:
					v, _ := Values[int32](c.Field(0))
					fmt.Fprintf(&sb, "{%d},", v[i])
				case c.Type().Kind() == Float64:
					v, _ := Values[float64](c)
					fmt.Fprintf(&sb, "%v,", v[i])
				case c.Type().Kind() == Int64:
					v, _ := Values[int64](c)
					fmt.Fprintf(&sb, "%d,", v[i])
				default:
					v, _ := Values[int32](c)
					fmt.Fprintf(&sb, "%d,", v[i])
				}
			}
			sb.WriteByte('\n')
		}
	}
	return sb.String(), nil
}

// firstFlat is the segment of the first flat layout of the data under l.
func firstFlat(f *File, l *layoutNode, values bool) uint32 {
	for len(l.segments) == 0 {
		k := 0
		if f.layoutEncodings[l.encoding] == layoutDict && !values {
			k = 1 // the codes
		}
		l = l.children[k]
	}
	return l.segments[0]
}

// TestScanKeepsFewRowsErrors breaks the segments of the columns that a filter does not read,
// one at a time: the scan that decodes the rows kept only reports them like the others.
func TestScanKeepsFewRowsErrors(t *testing.T) {
	raw, packed := selFile(t, None), selFile(t, Default)
	q := Query{Filter: Col("f").Lt(int32(10))}
	field := map[string]int{"a": 1, "p": 2, "city": 3, "s": 6}
	for name, c := range map[string]struct {
		col    string
		values bool
		spec   string // the encoding of the arrays that is read as another one
	}{
		"segment cut short":   {col: "a"},
		"another encoding":    {col: "p", spec: "vortex.alp"},
		"values of a dict":    {col: "city", values: true},
		"field of a struct":   {col: "s"},
		"codes of a dict cut": {col: "city"},
	} {
		f := openBytes(t, raw)
		if c.spec != "" { // the floats of the compressed file are read as zigzag integers
			f = openBytes(t, packed)
			f.arrayEncodings[slices.Index(f.arrayEncodings, c.spec)] = "vortex.zigzag"
		} else {
			f.segments[firstFlat(f, f.layout.children[field[c.col]], c.values)].Length -= 4
		}
		_, err := digestOf(f, q, nil, []string{c.col})
		if err == nil || !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestScanPartOfSegments checks the scans of a range of rows that is a part of the segments
// it crosses, whose rows are decoded without the others: the rows are the ones of a scan of
// the file at the same places, in the 3 compression modes, with one thread and with several.
func TestScanPartOfSegments(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(0))
	cols := []string{"f", "a", "p", "city", "note", "n", "s", "r"}
	for _, comp := range []Compression{Default, None, Compact} {
		f := openBytes(t, selFile(t, comp))
		all, err := digestOf(f, Query{}, nil, cols)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.SplitAfter(all, "\n")
		for _, r := range []Range{{Start: 100, End: 150}, {Start: 25_000, End: 29_000}, {Start: 59_990, End: 60_000}, {Start: 8191, End: 8193}} {
			for _, procs := range []int{1, 4} {
				runtime.GOMAXPROCS(procs)
				got, err := digestOf(f, Query{Rows: r}, nil, cols)
				if want := strings.Join(lines[r.Start:r.End], ""); err != nil || got != want {
					t.Errorf("compression %d, rows %d to %d, %d threads: other rows (%v)", comp, r.Start, r.End, procs, err)
				}
			}
		}
	}
}

// partReader is a file that notes the bytes it is asked for, and whose reads fail from read ok
// on when err is set.
type partReader struct {
	r    io.ReaderAt
	err  error
	mu   sync.Mutex
	n    int64 // the bytes read
	read int   // the reads
	ok   int
}

func (p *partReader) ReadAt(b []byte, off int64) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.read++; p.err != nil && p.read > p.ok {
		return 0, p.err
	}
	p.n += int64(len(b))
	return p.r.ReadAt(b, off)
}

// TestScanReadsPartOfSegments checks that a scan of few rows of a local file reads few bytes of
// its segments, that the one of a remote file reads them whole, in fewer reads, and that the
// scan says which read failed.
func TestScanReadsPartOfSegments(t *testing.T) {
	raw := selFile(t, None)
	q := Query{Rows: Range{Start: 30_000, End: 30_100}}
	cols := []string{"a", "p", "r"} // 8 bytes a row, 480,000 a segment
	f := openBytes(t, raw)
	want, err := digestOf(f, q, nil, cols)
	if err != nil {
		t.Fatal(err)
	}
	scan := func(gap int64, ok int, fail error) (*partReader, string, error) {
		p := &partReader{r: bytes.NewReader(raw), ok: ok, err: fail}
		f.r, f.gap = p, gap
		got, err := digestOf(f, q, nil, cols)
		return p, got, err
	}
	local, got, err := scan(localGap, 0, nil)
	if err != nil || got != want {
		t.Errorf("a local file: other rows (%v)", err)
	}
	remote, got, err := scan(remoteGap, 0, nil)
	if err != nil || got != want {
		t.Errorf("a remote file: other rows (%v)", err)
	}
	if local.n > 20_000 || remote.n < 1_000_000 || remote.read >= local.read {
		t.Errorf("%d bytes in %d reads of a local file, %d in %d of a remote one", local.n, local.read, remote.n, remote.read)
	}
	boom := errors.New("boom")
	for ok := range local.read {
		if _, _, err := scan(localGap, ok, boom); !errors.Is(err, boom) || errors.Is(err, ErrCorrupt) {
			t.Errorf("read %d fails: %v", ok, err)
		}
	}
}

// TestScansShareMemory checks the memory rule of docs/interface.md: a batch is valid for the
// loop iteration that reads it, so a scan that ends gives its memory back and the scans that
// follow work in what the scans before left, instead of allocating a memory of their own.
func TestScansShareMemory(t *testing.T) {
	f := openBytes(t, selFile(t, Default))
	// One batch for the whole file: everything the scan reads is in its last batch, so the
	// pools get nothing back unless the scan gives it back when the loop ends.
	scan := func(f *File) {
		for b, err := range f.scan(context.Background(), &scanOptions{batchRows: 60_000}) {
			if err != nil {
				t.Fatal(err)
			}
			_ = b.Len()
		}
	}
	// The scans that follow take the memory of the scans before: they allocate the memory of
	// the first scan once, not one per scan. The counts are read under no race detector: it
	// instruments every allocation, and the collections it triggers empty the pool of the file
	// between two scans, which these numbers then cannot tell from a memory never given back.
	var mem runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mem)
	before := mem.TotalAlloc
	for range 10 {
		scan(f)
	}
	runtime.ReadMemStats(&mem)
	grow := mem.TotalAlloc - before
	t.Logf("10 scans of one batch allocate %d KiB", grow>>10)
	if raceEnabled {
		return
	}
	// 16 MiB: the scans of this file take the memory of the scans before (about 10 MiB for the
	// 10 scans), where a scan that gives nothing back allocates the memory of a whole scan,
	// 60,000 rows of seven columns, every time.
	if grow > 16<<20 {
		t.Errorf("10 scans allocate %d KiB: the memory of the scans before is not reused", grow>>10)
	}
}
