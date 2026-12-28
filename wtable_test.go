package vortex

import (
	"bytes"
	"slices"
	"strconv"
	"testing"

	"github.com/fclairamb/vortex-go/internal/unsafex"
)

// TestCodeTable gives codes to numbers and to strings, through the growth of the table and a
// null in the middle, and finds each one back after a reset.
func TestCodeTable(t *testing.T) {
	for _, strs := range []bool{false, true} {
		tab := newCodeTable(strs)
		var vals [][]byte
		find := func(i int) (code, slot int, id uint64) {
			if strs {
				return tab.str(vals, []byte("v"+strconv.Itoa(i)))
			}
			code, slot = tab.number(uint64(i))
			return code, slot, uint64(i)
		}
		for round := range 2 {
			const n = 1000
			for i := range n {
				if i == 10 {
					tab.skip() // code 10 is null, which the table does not hold
					vals = append(vals, nil)
				}
				code, slot, id := find(i)
				if code >= 0 {
					t.Fatalf("strs %v, round %d: %d has code %d before it is put", strs, round, i, code)
				}
				tab.put(slot, id)
				vals = append(vals, []byte("v"+strconv.Itoa(i)))
			}
			for i := range n {
				want := i + boolInt(i >= 10)
				if code, _, _ := find(i); code != want {
					t.Fatalf("strs %v, round %d: %d has code %d, want %d", strs, round, i, code, want)
				}
			}
			if len(tab.slots) < 2*len(tab.ids) {
				t.Fatalf("strs %v: %d slots for %d codes", strs, len(tab.slots), len(tab.ids))
			}
			tab.reset()
			vals = vals[:0]
		}
	}
}

// TestCodeTableStrings gives codes to strings of every length around the ones that the hash treats
// apart, with zeroes at their ends, which the hash of a short string does not see.
func TestCodeTableStrings(t *testing.T) {
	tab, vals := newCodeTable(true), [][]byte{}
	for n := range 40 {
		for _, last := range []byte{0, 1, 'a'} {
			for _, first := range []byte{0, 1, 'a'} {
				v := bytes.Repeat([]byte{0}, n)
				if n > 0 {
					v[0], v[n-1] = first, last
				}
				want := slices.IndexFunc(vals, func(x []byte) bool { return bytes.Equal(x, v) })
				code, slot, id := tab.str(vals, v)
				if code != want {
					t.Fatalf("%q has code %d, want %d", v, code, want)
				}
				if code < 0 {
					tab.put(slot, id)
					vals = append(vals, v)
				}
			}
		}
	}
}

// TestCodeRuns codes columns of constant stretches that start and end at every place of a step, and
// reads the values back by their codes.
func TestCodeRuns(t *testing.T) {
	for run := 1; run < 3*codeStep; run += 7 {
		for skip := range 5 {
			v := make([]int64, 1000)
			for i := range v {
				v[i] = int64((i + skip) / run)
			}
			d := Of(v)
			c := &column{t: Int64Type()}
			c.buf = d.body
			c.startDict()
			if next, full := c.dict.codeRows(c, 0, len(v)); next != len(v) || full {
				t.Fatalf("runs of %d: stopped at %d, %v", run, next, full)
			}
			vals := Data{&body{kind: dPrim, pk: Int64, raw: c.dict.raw, n: c.dict.n}}
			for i := range v {
				code := rawUint(c.dict.codes, 2, i)
				if got := rawInt(vals.raw, 8, int(code)); got != v[i] {
					t.Fatalf("runs of %d, row %d: %d, want %d", run, i, got, v[i])
				}
			}
			tab := newCodeTable(false)
			distinct := v[len(v)-1] - v[0] + 1
			if got, want := fewNumbers(&tab, unsafex.Slice[uint64](d.raw), nil), 2*distinct < int64(len(v)); got != want {
				t.Fatalf("runs of %d: few is %v with %d values", run, got, distinct)
			}
		}
	}
}

// TestNullOfRun checks that what the caller left in a null row does not reach the values of the run:
// null is a zero, or an empty string.
func TestNullOfRun(t *testing.T) {
	nulls := []bool{false, true, false, true}
	for _, d := range []Data{Of([]int32{5, 99, 5, 98}).Nulls(nulls), OfBytes([][]byte{{5}, {99}, {5}, {98}}).Nulls(nulls)} {
		c := &column{t: Int32Type().AsNullable()}
		c.buf = d.body
		c.startDict()
		c.dict.codeRows(c, 0, len(nulls))
		if want := []byte{0, 0, 1, 0, 0, 0, 1, 0}; !bytes.Equal(c.dict.codes, want) {
			t.Fatalf("%s: codes %v, want %v", d.describe(), c.dict.codes, want)
		}
		if d.kind == dPrim && !bytes.Equal(c.dict.raw, []byte{5, 0, 0, 0, 0, 0, 0, 0}) ||
			d.kind == dBytes && len(c.dict.vals[1]) != 0 {
			t.Fatalf("%s: values %v, %v", d.describe(), c.dict.raw, c.dict.vals)
		}
	}
}
