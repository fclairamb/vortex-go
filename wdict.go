package vortex

import (
	"encoding/binary"
	"slices"

	"github.com/fclairamb/vortex-go/internal/flatbuf"
	"github.com/fclairamb/vortex-go/internal/unsafex"
)

// The dictionary layout (vortex-layout/src/layouts/dict/writer.rs): a column of numbers,
// strings or binary whose first block has few distinct values is written as runs. A run is
// a set of values, and the codes of the rows that use it; a new run starts when the set is
// full.

// The limits of a dictionary: variables so that the tests can lower them.
var (
	maxDictLen   = 1<<16 - 1 // the values
	maxDictBytes = 1 << 20   // the bytes of the values, a view of 16 bytes each for strings
)

// dictEligible says whether a column of type t can be written as a dictionary.
func dictEligible(t Type) bool {
	switch t.kind {
	case Utf8, Binary, Float16, Float32, Float64:
		return true
	}
	return t.kind >= Int8 && t.kind <= Uint64
}

// codeWidth is the bytes of a code: a column of bytes that cannot be null has at most 256
// values and u8 codes, the others u16 codes.
func (c *column) codeWidth() int {
	if c.t.kind == Utf8 || c.t.kind == Binary || c.t.nullable || numberWidth(storageKind(c.t)) > 1 {
		return 2
	}
	return 1
}

// decide chooses between plain chunks and a dictionary, from the rows lo to hi of the
// buffer, the first of the column: a dictionary is used when the compressor would pick one for
// them, as the reference does. When the chunks are not compressed (and for a Float16), it is
// used when fewer than half of them are distinct, a null counting as a value.
func (c *column) decide(w *Writer, lo, hi int) {
	c.mode = modePlain
	if !c.eligible || hi == lo {
		return
	}
	if w.compressing() && c.t.kind != Float16 {
		if w.probeDict(c, lo, hi) {
			c.startDict()
		}
		return
	}
	seen := newCodeTable(c.buf.kind != dPrim)
	var nulls []bool
	if c.t.nullable {
		nulls = c.buf.nulls[lo:hi]
	}
	var few bool
	switch b, w := c.buf, numberWidth(c.buf.pk); {
	case b.kind == dBytes:
		few = fewBytes(&seen, b.bins[lo:hi], nulls)
	case w == 1:
		few = fewNumbers(&seen, b.raw[lo:hi], nulls)
	case w == 2:
		few = fewNumbers(&seen, unsafex.Slice[uint16](b.raw)[lo:hi], nulls)
	case w == 4:
		few = fewNumbers(&seen, unsafex.Slice[uint32](b.raw)[lo:hi], nulls)
	default:
		few = fewNumbers(&seen, unsafex.Slice[uint64](b.raw)[lo:hi], nulls)
	}
	if few {
		c.startDict()
	}
}

// codeStep is the rows that are looked at together, to see whether they are all equal to the row
// before: many columns are constant, or nearly.
const codeStep = 64

// allEqual says whether all the values of v are x.
func allEqual[T unsafex.Unsigned](v []T, x T) bool {
	var diff T
	for _, y := range v {
		diff |= x ^ y
	}
	return diff == 0
}

// fewNumbers says whether fewer than half of the values of v are distinct, a null counting as a
// value. t is an empty table.
func fewNumbers[T unsafex.Unsigned](t *codeTable, v []T, nulls []bool) bool {
	null := 0
	for lo := 0; lo < len(v); lo += codeStep {
		part := v[lo:min(lo+codeStep, len(v))]
		if lo > 0 && nulls == nil && allEqual(part, v[lo-1]) {
			continue
		}
		for i, x := range part {
			if isNull(nulls, lo+i) {
				null = 1
			} else if code, slot := t.number(uint64(x)); code < 0 {
				t.put(slot, uint64(x))
			}
		}
		if 2*(len(t.ids)+null) >= len(v) {
			return false
		}
	}
	return true
}

// fewBytes is fewNumbers for strings.
func fewBytes(t *codeTable, v [][]byte, nulls []bool) bool {
	null := 0
	var vals [][]byte // the distinct strings, by code
	for i, x := range v {
		if isNull(nulls, i) {
			null = 1
		} else if code, slot, id := t.str(vals, x); code < 0 {
			t.put(slot, id)
			vals = append(vals, x)
		}
		if 2*(len(t.ids)+null) >= len(v) {
			return false
		}
	}
	return true
}

// startDict makes the column a dictionary.
func (c *column) startDict() {
	c.mode = modeDict
	c.dict = &dictEnc{nullCode: -1, width: c.codeWidth(), tab: newCodeTable(c.buf.kind != dPrim)}
}

// dictKey is the bytes of the number of row i.
func dictKey(c *column, i int) []byte {
	w := numberWidth(c.buf.pk)
	return c.buf.raw[i*w : (i+1)*w]
}

// dictEnc is the run being built.
type dictEnc struct {
	raw      []byte   // the values of a column of numbers
	vals     [][]byte // the values of a column of strings
	arena    []byte
	nulls    []bool // the null values, nil until there is one
	codes    []byte
	chunks   []chunk   // the chunks of codes written
	tab      codeTable // the code of a value
	nullCode int       // the code of null, -1 when there is none
	n        int       // the values
	bytes    int       // the size of the values
	rows     int       // the rows of the run
	width    int       // the bytes of a code
}

// add adds a value, when the run has room for it: the slot and the id of the table that
// the lookup of a value that is not null returned.
func (d *dictEnc) add(c *column, key []byte, null bool, slot int, id uint64) (int, bool) {
	cost := 16
	if c.buf.kind == dPrim {
		cost = numberWidth(c.buf.pk)
	} else if len(key) > maxInline {
		cost += len(key)
	}
	if d.n > 0 && (d.n >= maxDictLen || d.bytes+cost > maxDictBytes) {
		return 0, false
	}
	code := d.n
	if null {
		d.nullCode = code
		d.nulls = append(d.nulls, make([]bool, code-len(d.nulls))...)
		d.nulls = append(d.nulls, true)
		d.tab.skip()
	} else {
		d.tab.put(slot, id)
		if d.nulls != nil {
			d.nulls = append(d.nulls, false)
		}
	}
	if c.buf.kind == dPrim {
		d.raw = append(d.raw, make([]byte, numberWidth(c.buf.pk))...) // null is a zero
		copy(d.raw[len(d.raw)-len(key):], key)
	} else {
		d.vals = append(d.vals, copyBytes(&d.arena, key))
	}
	d.n++
	d.bytes += cost
	return code, true
}

// codeRows codes the rows lo to hi of the buffer, up to the first one that needs a write: it
// returns the row it stopped at, hi when there is none. full says that it stopped after a row
// whose code fills a chunk of codes; otherwise the row it stopped at does not fit the run. It
// only touches the column.
func (d *dictEnc) codeRows(c *column, lo, hi int) (next int, full bool) {
	at := len(d.codes)
	hi = min(hi, lo+(chunkBytes-at+d.width-1)/d.width) // the rows whose codes the chunk has room for
	d.codes = slices.Grow(d.codes, (hi-lo)*d.width)
	out, b := d.codes[at:at+(hi-lo)*d.width], c.buf
	switch w := numberWidth(b.pk); {
	case b.kind == dBytes:
		next = d.codeBytes(c, out, lo, hi)
	case w == 1:
		next = codeNumbers(d, c, b.raw, out, lo, hi)
	case w == 2:
		next = codeNumbers(d, c, unsafex.Slice[uint16](b.raw), out, lo, hi)
	case w == 4:
		next = codeNumbers(d, c, unsafex.Slice[uint32](b.raw), out, lo, hi)
	default:
		next = codeNumbers(d, c, unsafex.Slice[uint64](b.raw), out, lo, hi)
	}
	d.rows += next - lo
	d.codes = d.codes[:at+(next-lo)*d.width]
	return next, len(d.codes) >= chunkBytes
}

// codeNumbers writes to out the codes of the rows lo to hi of v, the numbers of the buffer, up to
// the first one that the run has no room for, which it returns, hi when there is none. The first
// value of a run is always taken.
func codeNumbers[T unsafex.Unsigned](d *dictEnc, c *column, v []T, out []byte, lo, hi int) int {
	nulls := c.buf.nulls
	code := 0
	for i := lo; i < hi; i++ {
		if (i-lo)%codeStep == 0 && i > lo && nulls == nil && allEqual(v[i:min(i+codeStep, hi)], v[i-1]) {
			for end := min(i+codeStep, hi); i < end; i++ {
				putCode(out, d.width, i-lo, code)
			}
			i--
			continue
		}
		ok := true
		if isNull(nulls, i) {
			if code = d.nullCode; code < 0 {
				code, ok = d.add(c, nil, true, 0, 0)
			}
		} else {
			var slot int
			if code, slot = d.tab.number(uint64(v[i])); code < 0 {
				code, ok = d.add(c, dictKey(c, i), false, slot, uint64(v[i]))
			}
		}
		if !ok {
			return i
		}
		putCode(out, d.width, i-lo, code)
	}
	return hi
}

// codeBytes is codeNumbers for the strings of the buffer.
func (d *dictEnc) codeBytes(c *column, out []byte, lo, hi int) int {
	for i := lo; i < hi; i++ {
		code, ok := d.nullCode, true
		if isNull(c.buf.nulls, i) {
			if code < 0 {
				code, ok = d.add(c, nil, true, 0, 0)
			}
		} else {
			var slot int
			var id uint64
			if code, slot, id = d.tab.str(d.vals, c.buf.bins[i]); code < 0 {
				code, ok = d.add(c, c.buf.bins[i], false, slot, id)
			}
		}
		if !ok {
			return i
		}
		putCode(out, d.width, i-lo, code)
	}
	return hi
}

// putCode writes the code number i of out.
func putCode(out []byte, width, i, code int) {
	if width == 1 {
		out[i] = byte(code)
	} else {
		binary.LittleEndian.PutUint16(out[2*i:], uint16(code))
	}
}

// encodeDict ends the coding of the rows of the buffer up to hi, which prepare began: it writes
// the chunk of codes that is full, or ends the run that has no room for a row, and codes on.
func (w *Writer) encodeDict(c *column, hi int) {
	for i, full := c.coded, c.codesFull; w.err == nil; i, full = c.dict.codeRows(c, i, hi) {
		switch {
		case full:
			w.flushCodes(c)
		case i < hi:
			w.endRun(c) // the first value of a run is always taken
		default:
			return
		}
	}
}

// flushCodes writes the codes gathered as a flat chunk.
func (w *Writer) flushCodes(c *column) {
	d := c.dict
	n := len(d.codes) / d.width
	if n == 0 {
		return
	}
	t, codes := d.codesArray(n)
	w.start()
	w.beginFlat()
	var root flatbuf.Off
	encode := func() { root = w.encode(t, codes, n) }
	if c.last.run {
		w.withNode(c.last.codes, c.comp, encode)
	} else {
		w.withCompressor(c, encode)
	}
	if seg, ok := w.endFlat(root); ok {
		d.chunks = append(d.chunks, chunk{rows: uint64(n), seg: seg})
	}
	d.codes = d.codes[:0]
}

// codesArray is the array of the first n codes of the run, and its type.
func (d *dictEnc) codesArray(n int) (Type, Data) {
	if d.width == 1 {
		return Uint8Type(), Data{&body{kind: dPrim, pk: Uint8, n: n, raw: d.codes}}
	}
	return Uint16Type(), Data{&body{kind: dPrim, pk: Uint16, n: n, raw: d.codes}}
}

// valuesArray is the array of the values of the run.
func (c *column) valuesArray() Data {
	d := c.dict
	if c.buf.kind == dBytes {
		return Data{&body{kind: dBytes, n: d.n, bins: d.vals, nulls: d.nulls}}
	}
	return Data{&body{kind: dPrim, pk: c.buf.pk, n: d.n, raw: d.raw, nulls: d.nulls}}
}

// endRun writes the codes and the values of the run, and starts a new one.
func (w *Writer) endRun(c *column) {
	d := c.dict
	w.flushCodes(c)
	vals := c.valuesArray()
	w.beginFlat()
	var root flatbuf.Off
	encode := func() { root = w.encode(c.t, vals, d.n) }
	if c.last.run {
		w.withNode(c.last.vals, c.last.comp, encode)
		c.last.run, c.last.codes, c.last.vals = false, nil, nil
	} else {
		w.withCompressor(c, encode)
	}
	if seg, ok := w.endFlat(root); ok {
		c.pieces = append(c.pieces, piece{rows: uint64(d.rows), seg: seg, nvals: d.n, codes: d.chunks})
	}
	d.tab.reset()
	clear(d.vals)
	d.raw, d.vals, d.arena, d.nulls, d.chunks = d.raw[:0], d.vals[:0], d.arena[:0], nil, nil
	d.nullCode, d.n, d.bytes, d.rows = -1, 0, 0, 0
}
