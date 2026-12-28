package vortex

import (
	"bytes"
	"math"
	"math/big"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/fclairamb/vortex-go/internal/compress"
)

// TestScanFast checks the statistics found on the numbers where they are against the general
// comparison of two rows: every type of number, with nulls, NaNs and the two zeros.
func TestScanFast(t *testing.T) {
	nan, negZero := math.NaN(), math.Copysign(0, -1)
	nulls := []bool{true, false, false, true, false, false, false, false, false, false}
	cases := []struct {
		t Type
		d Data
	}{
		{Int8Type(), Of([]int8{3, -128, 127, 0, -128, 127, 5, 5, -1, 2})},
		{Int16Type(), Of([]int16{3, -32768, 32767, 0, -32768, 32767, 5, 5, -1, 2})},
		{Int32Type(), Of([]int32{3, math.MinInt32, math.MaxInt32, 0, math.MinInt32, math.MaxInt32, 5, 5, -1, 2})},
		{Int64Type(), Of([]int64{3, math.MinInt64, math.MaxInt64, 0, math.MinInt64, math.MaxInt64, 5, 5, -1, 2})},
		{Uint8Type(), Of([]uint8{3, 0, 255, 9, 0, 255, 5, 5, 1, 2})},
		{Uint16Type(), Of([]uint16{3, 0, 65535, 9, 0, 65535, 5, 5, 1, 2})},
		{Uint32Type(), Of([]uint32{3, 0, math.MaxUint32, 9, 0, math.MaxUint32, 5, 5, 1, 2})},
		{Uint64Type(), Of([]uint64{3, 0, math.MaxUint64, 9, 0, math.MaxUint64, 5, 5, 1, 2})},
		{Float32Type(), Of([]float32{3, float32(negZero), 0, float32(nan), 0, float32(negZero), 5, float32(nan), -1, 2})},
		{Float64Type(), Of([]float64{3, negZero, 0, nan, 0, negZero, 5, nan, -1, 2})},
		{TimestampType(Microsecond, ""), Of([]int64{3, -9, 7, 0, -9, 7, 5, 5, -1, 2})},
	}
	for _, c := range cases {
		for _, withNulls := range []bool{false, true} {
			b := *c.d.body
			if withNulls {
				b.nulls = nulls
			}
			r := newRanger(c.t)
			for _, span := range [][2]int{{0, 10}, {1, 3}, {3, 4}, {0, 1}, {6, 8}, {4, 4}} {
				lo, hi := span[0], span[1]
				wmin, wmax, wnans := -1, -1, 0
				for i := lo; i < hi; i++ {
					switch {
					case isNull(b.nulls, i):
					case r.class == scFloat && math.IsNaN(rawFloat(b.raw, r.width, i)):
						wnans++
					case wmin < 0:
						wmin, wmax = i, i
					default:
						if r.order(&b, i, wmin) < 0 {
							wmin = i
						}
						if r.order(&b, i, wmax) > 0 {
							wmax = i
						}
					}
				}
				if imin, imax, nans := r.scan(&b, lo, hi); imin != wmin || imax != wmax || nans != wnans {
					t.Errorf("%s, nulls %v, rows %d to %d: min %d, max %d, %d NaNs, want %d, %d, %d",
						c.t, withNulls, lo, hi, imin, imax, nans, wmin, wmax, wnans)
				}
			}
		}
		// Sorted, or not, without a null or a NaN.
		r := newRanger(c.t)
		got, ok := r.sortedFast(c.d.body)
		if !ok || got {
			t.Errorf("%s: sorted %v, %v", c.t, got, ok)
		}
		one := *c.d.body
		one.raw, one.n = one.raw[:r.width], 1
		if got, ok := r.sortedFast(&one); !ok || !got {
			t.Errorf("%s: one row is not sorted", c.t)
		}
	}
	// Decimals of at most 8 bytes are compared as signed integers of their width.
	decs := []Decimal{DecimalFromInt64(4), DecimalFromInt64(-7), DecimalFromInt64(9), DecimalFromInt64(-7), DecimalFromInt64(9)}
	for _, n := range [][]bool{nil, {false, true, false, false, true}} {
		wantMin, wantMax := 1, 2
		if n != nil {
			wantMin = 3
		}
		r := newRanger(DecimalOf(12, 2))
		raw := appendDecimals(nil, decs, r.width)
		if imin, imax, nans := r.scan(&body{kind: dDec, raw: raw, nulls: n, n: 5}, 0, 5); imin != wantMin || imax != wantMax || nans != 0 {
			t.Errorf("decimals, nulls %v: min %d, max %d, %d NaNs", n != nil, imin, imax, nans)
		}
	}
	// A column that is not one of numbers read where they are has no fast path.
	for _, ty := range []Type{Float16Type(), Utf8Type(), BoolType(), DecimalOf(20, 1)} {
		r := newRanger(ty)
		if _, ok := r.scanFast(newBody(ty), 0, 0); ok {
			t.Errorf("%s has a fast path", ty)
		}
	}
}

// TestQueueOfChunks writes one column that fills many chunks in one Write, and others that
// fill few: the chunks wait together, more than one for a column, and the file is the same
// bytes with one thread and with eight, with a short queue and with a long one.
func TestQueueOfChunks(t *testing.T) {
	lowered(t, &chunkBytes, 20_000)
	lowered(t, &rowBlock, 512)
	s, cols := wideColumns(40_000, "random")
	var first []byte
	rows := ""
	for _, procs := range []int{1, 8} {
		for _, queue := range []int{1, 16, 1000} {
			lowered(t, &minQueue, queue)
			old := runtime.GOMAXPROCS(procs)
			got := writeWith(t, Default, s, cols, 40_000)
			runtime.GOMAXPROCS(old)
			f := openBytes(t, got)
			sum, err := digest(f, &scanOptions{batchRows: 1000})
			if err != nil || f.NumRows() != 40_000 {
				t.Fatalf("%d rows, %v", f.NumRows(), err)
			}
			if rows == "" {
				rows = sum
			} else if sum != rows {
				t.Fatalf("%d threads, a queue of %d: other rows", procs, queue)
			}
			if queue == 16 && procs == 1 {
				first = got
			} else if queue == 16 && !bytes.Equal(got, first) {
				t.Fatal("the file depends on the number of threads")
			}
		}
	}
}

// TestChunksWaitForTheNextWrite feeds a writer a block of rows at a time, as a RowWriter does: a
// chunk that is full at the end of a Write waits for the ones of the next Writes, and they are
// compressed together when writeQueue of them wait, not one at a time, each alone on its core.
// The rows are the ones of a file written in one Write.
func TestChunksWaitForTheNextWrite(t *testing.T) {
	lowered(t, &chunkBytes, 20_000)
	lowered(t, &rowBlock, 512)
	const rows = 40_000
	s, cols := wideColumns(rows, "random")
	var buf bytes.Buffer
	w := NewWriter(&buf, s, WriteOptions{})
	most, drains := 0, 0
	part := make([]Data, len(cols))
	for lo := 0; lo < rows; lo += rowBlock {
		for i, f := range s.Fields() {
			part[i] = sliceOf(cols[i], f.Type, lo, min(rows, lo+rowBlock))
		}
		before := len(w.queue)
		if err := w.Write(part...); err != nil {
			t.Fatal(err)
		}
		if n := len(w.queue); n >= writeQueue {
			t.Fatalf("%d chunks wait at the end of a Write", n)
		} else if n > 0 && w.queue[n-1].cost != chunkBytes {
			t.Fatalf("a full chunk costs %d, want %d whatever the bytes of its rows", w.queue[n-1].cost, chunkBytes)
		} else if n < before {
			drains++
		}
		most = max(most, len(w.queue))
	}
	if most == 0 || drains == 0 {
		t.Fatalf("at most %d chunks waited from a Write to the next, and they were compressed %d times", most, drains)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := digest(openBytes(t, buf.Bytes()), &scanOptions{batchRows: 1000})
	if err != nil {
		t.Fatal(err)
	}
	want, err := digest(openBytes(t, writeWith(t, Default, s, cols, rows)), &scanOptions{batchRows: 1000})
	if err != nil || got != want {
		t.Fatalf("other rows than the ones of one Write (%v)", err)
	}
}

// TestCostliestChunkFirst: the chunks of a drain are compressed from the largest to the smallest,
// the first of two equal ones first. TestQueueOfChunks checks that the file does not depend on it.
func TestCostliestChunkFirst(t *testing.T) {
	var q []*waiting
	for _, cost := range []int{3, 9, 1, 9, 4} {
		q = append(q, &waiting{cost: cost})
	}
	want := []*waiting{q[1], q[3], q[4], q[0], q[2]}
	if got := costliestFirst(slices.Clone(q)); !slices.Equal(got, want) {
		t.Fatal("the chunks are not sorted by their cost")
	}
}

// TestUUIDsAreCompressedWhileTheyWait: the bytes of a chunk of uuids are compressed with the
// chunks that wait, on every core, not when the chunk is written, one column after the other.
// A null is 16 zeros whatever the buffer held, and random uuids stay as they are.
func TestUUIDsAreCompressedWhileTheyWait(t *testing.T) {
	const rows = 4096
	rng := newRand(7)
	runs, random, nulls := make([][]byte, rows), make([][]byte, rows), make([]bool, rows)
	for i := range runs {
		runs[i] = bytes.Repeat([]byte{byte(i / 1024)}, 16)
		random[i] = make([]byte, 16)
		for j := range random[i] {
			random[i][j] = byte(rng.Uint32())
		}
		nulls[i] = i%100 == 3
	}
	ty := UUIDType().AsNullable()
	q := &waiting{c: newColumn(ty, false), rowBuffer: newBuffer(ty), comp: compress.New(compress.Default),
		uuids: bytes.Repeat([]byte{0xff}, 16*rows)}
	for _, tc := range []struct {
		name  string
		vals  [][]byte
		plain bool
	}{{"runs", runs, false}, {"random", random, true}} {
		resetBody(q.buf)
		d := OfBytes(tc.vals).Nulls(nulls)
		appendRows(q.buf, d.body, ty, 0, rows, &q.arena)
		compressWaiting(q)
		if (q.node == nil) != tc.plain {
			t.Errorf("%s: the bytes are plain: %v", tc.name, q.node == nil)
		}
		for i, v := range tc.vals {
			want := v
			if nulls[i] {
				want = make([]byte, 16)
			}
			if got := q.uuids[16*i : 16*i+16]; !bytes.Equal(got, want) {
				t.Fatalf("%s: row %d is %x, want %x", tc.name, i, got, want)
			}
		}
	}
	// and the file is the one of a writer that compresses each chunk as it writes it: None for
	// the queue, the same rows read back
	s := NewSchema(Field{"u", ty})
	for _, vals := range [][][]byte{runs, random} {
		d := OfBytes(vals).Nulls(nulls)
		want, err := readBack(openBytes(t, writeWith(t, None, s, []Data{d}, rows)), ty)
		if err != nil {
			t.Fatal(err)
		}
		got, err := readBack(openBytes(t, writeWith(t, Default, s, []Data{d}, rows)), ty)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("other rows than the ones written plain (%v)", err)
		}
	}
}

// TestWriteBuffer checks WriteOptions.Buffer: under the size of a chunk, a column never has
// more than one chunk that waits, and a larger one lets several wait. The rows are the same.
func TestWriteBuffer(t *testing.T) {
	lowered(t, &chunkBytes, 20_000)
	lowered(t, &rowBlock, 512)
	s, cols := wideColumns(40_000, "random")
	rows := ""
	for _, c := range []struct{ buffer, slots int }{{0, 2}, {1, 1}, {1 << 30, 2}} {
		var buf bytes.Buffer
		w := NewWriter(&buf, s, WriteOptions{Buffer: c.buffer})
		if err := w.Write(cols...); err != nil {
			t.Fatal(err)
		}
		most := 0
		for _, k := range w.root.kids {
			most = max(most, k.col.slots)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if c.slots == 1 && most != 1 || c.slots > 1 && most < 2 {
			t.Errorf("Buffer %d: a column had %d chunks that waited", c.buffer, most)
		}
		sum, err := digest(openBytes(t, buf.Bytes()), &scanOptions{batchRows: 1000})
		if err != nil {
			t.Fatal(err)
		}
		if rows == "" {
			rows = sum
		} else if sum != rows {
			t.Errorf("Buffer %d: other rows", c.buffer)
		}
	}
}

// TestWriteChecksOnEveryCore checks that the Data of a large Write, checked on every core, is
// refused for the first column that is wrong, as a small one is, and that the writer goes on
// with the columns of the next Write.
func TestWriteChecksOnEveryCore(t *testing.T) {
	old := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(old)
	const n = 3 * parallelRows
	s := NewSchema(Field{"a", Int64Type()}, Field{"b", Utf8Type()}, Field{"c", Utf8Type()})
	good, bad := make([]string, n), make([]string, n)
	for i := range good {
		good[i], bad[i] = "ok", "ok"
	}
	bad[n-1] = "\xff"
	var buf bytes.Buffer
	w := NewWriter(&buf, s, WriteOptions{})
	err := w.Write(Of(make([]int64, n)), OfStrings(bad), OfStrings(bad))
	if err == nil || !strings.Contains(err.Error(), `"b"`) {
		t.Fatalf("a string that is not UTF-8: %v", err)
	}
	w = NewWriter(&buf, s, WriteOptions{})
	if err := w.Write(Of(make([]int64, n)), OfStrings(good), OfStrings(good)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if f := openBytes(t, buf.Bytes()); f.NumRows() != n {
		t.Fatalf("%d rows", f.NumRows())
	}
}

// TestDecimalFits checks Decimal.fits against the bytes of the value: the ones above the
// width are its sign, and so is the top bit of the last one below.
func TestDecimalFits(t *testing.T) {
	words := []uint64{0, 1, 5, 0x7f, 0x80, 0xff, 0x7fff, 0x8000, 1 << 31, 1<<31 - 1, 1 << 63, 1<<63 - 1, ^uint64(0), 0xffffffffffffff80, 0xffffffff80000000}
	var vals []Decimal
	for _, a := range words {
		for _, b := range words {
			vals = append(vals, Decimal{w: [4]uint64{a, b, 0, 0}}, Decimal{w: [4]uint64{a, b, ^uint64(0), ^uint64(0)}},
				Decimal{w: [4]uint64{a, ^uint64(0), b, ^uint64(0)}}, Decimal{w: [4]uint64{a, 0, 0, b}})
		}
	}
	for _, d := range vals {
		for _, width := range []int{1, 2, 4, 8, 16, 32} {
			le := d.le()
			sign := byte(0)
			if d.negative() {
				sign = 0xff
			}
			want := le[width-1]&0x80 == sign&0x80
			for _, b := range le[width:] {
				want = want && b == sign
			}
			if got := d.fits(width); got != want {
				t.Fatalf("%x on %d bytes: fits %v, want %v", d.w, width, got, want)
			}
		}
	}
}

// TestScanBytes checks the smallest and the largest string, and the ones of booleans, against the
// general comparison of two rows: strings that share their first bytes, or have zeroes at their end.
func TestScanBytes(t *testing.T) {
	rng := newRand(11)
	str, boolean := newRanger(BinaryType()), newRanger(BoolType())
	for round := range 4000 {
		n := 1 + rng.IntN(12)
		b, flags := &body{kind: dBytes, n: n}, &body{kind: dBool, n: n}
		if round%2 == 1 {
			b.nulls = make([]bool, n)
			flags.nulls = b.nulls
		}
		share := rng.IntN(20)
		for i := range n {
			v := append(bytes.Repeat([]byte{'x'}, share), make([]byte, rng.IntN(4))...)
			if len(v) > 0 && rng.IntN(2) == 0 {
				v[len(v)-1] = byte(rng.IntN(3)) * 100
			}
			b.bins, flags.bools = append(b.bins, v), append(flags.bools, rng.IntN(5) == 0)
			if b.nulls != nil {
				b.nulls[i] = rng.IntN(3) == 0
			}
		}
		for _, c := range []struct {
			r *ranger
			b *body
		}{{&str, b}, {&boolean, flags}} {
			wmin, wmax := -1, -1
			for i := range n {
				if isNull(c.b.nulls, i) {
					continue
				}
				if wmin < 0 || c.r.order(c.b, i, wmin) < 0 {
					wmin = i
				}
				if wmax < 0 || c.r.order(c.b, i, wmax) > 0 {
					wmax = i
				}
			}
			if imin, imax, _ := c.r.scan(c.b, 0, n); imin != wmin || imax != wmax {
				t.Fatalf("%q, %v, nulls %v: min %d, max %d, want %d, %d",
					b.bins, flags.bools, b.nulls, imin, imax, wmin, wmax)
			}
		}
	}
}

// TestIsASCII puts a byte over 127 at every place of strings of every length.
func TestIsASCII(t *testing.T) {
	for n := range 80 {
		v := bytes.Repeat([]byte{0x7f}, n)
		if !isASCII(v) {
			t.Fatalf("%d bytes are ASCII", n)
		}
		for i := range v {
			v[i] = 0x80
			if isASCII(v) {
				t.Fatalf("byte %d of %d is not ASCII", i, n)
			}
			v[i] = 0x7f
		}
	}
}

// TestFitWord compares the check of all the decimals at once with the one of each.
func TestFitWord(t *testing.T) {
	for _, width := range []int{1, 2, 4, 8} {
		top := new(big.Int).Lsh(big.NewInt(1), uint(8*width-1))
		for _, by := range []int64{-2, -1, 0, 1} {
			for _, sign := range []int64{-1, 1} {
				for _, add := range []uint{0, 64, 128, 192} { // a bit of each word
					x := new(big.Int).Add(new(big.Int).Mul(top, big.NewInt(sign)), big.NewInt(by))
					if add > 0 {
						x.Add(x, new(big.Int).Lsh(big.NewInt(1), add))
					}
					d, err := DecimalFromBig(x)
					if err != nil {
						t.Fatal(err)
					}
					if got := fitWord([]Decimal{{}, d}, width); got != d.fits(width) {
						t.Errorf("%s in %d bytes: %v", x, width, got)
					}
				}
			}
		}
	}
}
