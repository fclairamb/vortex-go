package array

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/fclairamb/vortex-go/internal/flatbuf/fbtest"
)

// The array specs of the hand-built segments, as a footer would list them.
var specs = []string{
	"vortex.null", "vortex.bool", "vortex.primitive", "vortex.struct", "vortex.chunked",
	"vortex.constant", "vortex.ext", "vortex.masked", "vortex.bytebool", "vortex.fsst",
	"vortex.varbin", "vortex.varbinview", "vortex.list", "vortex.listview", "vortex.fixed_size_list", "vortex.map", "vortex.decimal",
	"fastlanes.bitpacked", "fastlanes.for", "fastlanes.rle", "vortex.zigzag", "vortex.sequence", "vortex.runend", "vortex.dict", "vortex.sparse",
	"vortex.alp", "vortex.alprd", "vortex.decimal_byte_parts", "vortex.datetimeparts",
	"vortex.unsupported", "vortex.onpair", "vortex.zstd", "vortex.pco", "vortex.variant", "vortex.parquet.variant",
	"fastlanes.delta",
}

const (
	eNull = iota
	eBool
	ePrim
	eStruct
	eChunked
	eConst
	eExt
	eMasked
	eByteBool
	eFsst
	eVarBin
	eVarBinView
	eList
	eListView
	eFSL
	eMap
	eDecimal
	eBitPacked
	eFoR
	eRLE
	eZigZag
	eSequence
	eRunEnd
	eDict
	eSparse
	eAlp
	eAlpRD
	eDecParts
	eDateParts
	eUnsupported
	eOnPair
	eZstd
	ePco
	eVariant
	eParquetVariant
	eDelta
)

var (
	i32  = DType{Kind: Prim, PType: I32}
	u64  = DType{Kind: Prim, PType: U64}
	bl   = DType{Kind: Bool}
	nul  = DType{Kind: Null, Nullable: true}
	i32n = DType{Kind: Prim, PType: I32, Nullable: true}
)

func structOf(nullable bool, fields ...DType) DType {
	t := DType{Kind: Struct, Nullable: nullable}
	for i, f := range fields {
		t.Fields = append(t.Fields, Field{Name: string(rune('a' + i)), Type: f})
	}
	return t
}

// buf is a buffer of a hand-built segment.
type buf struct {
	data []byte
	pad  int
	comp uint8
}

// node is an ArrayNode: encoding index, metadata, buffer indexes, children.
func node(enc int, meta []byte, bufs []uint16, kids ...fbtest.Tab) fbtest.Tab {
	t := fbtest.Tab{0: fbtest.U16(uint16(enc))}
	if meta != nil {
		t[1] = fbtest.Bytes(meta)
	}
	if kids != nil {
		t[2] = fbtest.Tables(kids...)
	}
	if bufs != nil {
		t[3] = fbtest.U16s(bufs...)
	}
	return t
}

// segment serializes an array: the buffers, the flatbuffer, its length.
func segment(root fbtest.Tab, bufs ...buf) []byte {
	var body []byte
	var descs [][]byte
	for _, b := range bufs {
		body = append(body, make([]byte, b.pad)...)
		body = append(body, b.data...)
		d := binary.LittleEndian.AppendUint16(nil, uint16(b.pad))
		d = append(d, 0, b.comp)
		descs = append(descs, binary.LittleEndian.AppendUint32(d, uint32(len(b.data))))
	}
	msg := fbtest.Tab{0: fbtest.T(root)}
	if descs != nil {
		msg[1] = fbtest.Structs(8, descs...)
	}
	fb := fbtest.Build(msg)
	out := append(body, fb...)
	return binary.LittleEndian.AppendUint32(out, uint32(len(fb)))
}

func le32(v ...int32) []byte {
	var b []byte
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, uint32(x))
	}
	return b
}

func le64(v ...uint64) []byte {
	var b []byte
	for _, x := range v {
		b = binary.LittleEndian.AppendUint64(b, x)
	}
	return b
}

// scalar messages: the field of the oneof, then its value.
func sNull() []byte       { return []byte{0x08, 0x00} }
func sBool(v bool) []byte { return []byte{0x10, map[bool]byte{false: 0, true: 1}[v]} }
func sInt(v int64) []byte {
	return append([]byte{0x18}, binary.AppendUvarint(nil, uint64(v<<1)^uint64(v>>63))...)
}
func sUint(v uint64) []byte { return append([]byte{0x20}, binary.AppendUvarint(nil, v)...) }
func sF16(bits uint16) []byte {
	return append([]byte{0x50}, binary.AppendUvarint(nil, uint64(bits))...)
}
func sF32(v float32) []byte {
	return binary.LittleEndian.AppendUint32([]byte{0x2d}, math.Float32bits(v))
}
func sF64(v float64) []byte {
	return binary.LittleEndian.AppendUint64([]byte{0x31}, math.Float64bits(v))
}

// primNode is a primitive array of i32 values, as a root node and its buffer.
func primSeg(vals ...int32) []byte {
	return segment(node(ePrim, nil, []uint16{0}), buf{data: le32(vals...)})
}

// constSeg is a constant array of the scalar message.
func constSeg(msg []byte) []byte {
	return segment(node(eConst, nil, []uint16{0}), buf{data: msg})
}

func sStr(s string) []byte   { return append([]byte{0x3a, byte(len(s))}, s...) }
func sBytes(b []byte) []byte { return append([]byte{0x42, byte(len(b))}, b...) }

// sList is a list scalar of the scalar messages.
func sList(vals ...[]byte) []byte {
	var body []byte
	for _, v := range vals {
		body = append(body, 0x0a, byte(len(v)))
		body = append(body, v...)
	}
	return append([]byte{0x4a, byte(len(body))}, body...)
}

func mustDecode(t *testing.T, seg []byte, dt DType, rows int) *Array {
	t.Helper()
	a, err := Decode(seg, specs, dt, rows, Options{})
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	sameAsRows(t, seg, dt, rows, a)
	sameAsRanges(t, seg, dt, rows, a)
	sameWhenTrimmed(t, seg, dt, rows, a)
	return a
}

// sameWhenTrimmed checks that the rows of an array are not read from what Trim gives back: the
// buffers it returns to the pool, and the segment when it says so, are filled with other bytes.
func sameWhenTrimmed(t *testing.T, seg []byte, dt DType, rows int, want *Array) {
	t.Helper()
	p := new(Pool)
	ar, buf := p.NewArena(), bytes.Clone(seg)
	got, err := Decode(buf, specs, dt, rows, Options{Arena: ar})
	if err != nil {
		t.Fatalf("in an arena: %v", err)
	}
	if !ar.Trim(got, buf) {
		for i := range buf {
			buf[i] = 0xa5
		}
	}
	for c := range p.bytes {
		for _, b := range p.bytes[c] {
			for i := range b {
				b[i] = 0xa5
			}
		}
		for _, b := range p.ints[c] {
			for i := range b {
				b[i] = -1 << 40
			}
		}
	}
	sameArray(t, "trimmed", got, want)
}

// sameAsRanges checks, for an array that Decode decoded as all, that the decoding of a range of
// its rows gives the same rows: at the start, at the end, none, one, and across blocks.
func sameAsRanges(t *testing.T, seg []byte, dt DType, rows int, all *Array) {
	t.Helper()
	for _, r := range [][2]int{
		{0, rows}, {0, rows / 2}, {rows / 2, rows}, {rows / 3, rows / 3}, {rows / 3, rows - rows/3},
		{min(1, rows), rows}, {max(0, rows-1), rows}, {min(1023, rows), min(1025, rows)},
	} {
		lo, n := r[0], r[1]-r[0]
		what := fmt.Sprintf("rows %d to %d", lo, r[1])
		got, err := DecodeRange(seg, specs, dt, rows, lo, n, Options{})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		sameArray(t, what, got, all.Slice(lo, n))
		if rows < 5000 {
			sameWhenFetched(t, what, seg, dt, rows, lo, n, got)
		}
	}
}

// sameWhenFetched checks that a range decodes the same from a segment that holds other bytes
// than its own until the decoding asks for them, and that the error of any of its reads is the
// one of the decoding.
func sameWhenFetched(t *testing.T, what string, seg []byte, dt DType, rows, lo, n int, want *Array) {
	t.Helper()
	failed := errors.New("the read failed")
	for fail := 0; ; fail++ {
		buf := bytes.Repeat([]byte{0xa5}, len(seg))
		reads := 0
		got, err := DecodeRange(buf, specs, dt, rows, lo, n, Options{Fetch: func(from, to int) error {
			if reads++; reads > fail {
				return failed
			}
			copy(buf[from:to], seg[from:to])
			return nil
		}})
		if reads <= fail {
			if err != nil {
				t.Fatalf("%s, fetched: %v", what, err)
			}
			sameArray(t, what+", fetched", got, want)
			return
		}
		if !errors.Is(err, failed) {
			t.Fatalf("%s: read %d fails, the decoding says %v", what, fail, err)
		}
	}
}

// sameArray checks that two arrays hold the same rows.
func sameArray(t *testing.T, what string, got, want *Array) {
	t.Helper()
	if got.Len != want.Len || got.Type.Kind != want.Type.Kind {
		t.Fatalf("%s: %d rows of %s, want %d of %s", what, got.Len, got.Type, want.Len, want.Type)
	}
	if want.Type.Kind == Prim && got.Validity == nil && want.Validity == nil && bytes.Equal(got.Data, want.Data) {
		return // the long arrays
	}
	for i := range want.Len {
		if g, w := rowText(got, i), rowText(want, i); g != w {
			t.Fatalf("%s: row %d is %s, want %s", what, i, g, w)
		}
	}
}

// rowText is row i of an array, in a form to compare.
func rowText(a *Array, i int) string {
	if a.Skipped != nil {
		return "skipped"
	}
	if a.Null(i) {
		return "null"
	}
	switch a.Type.Kind {
	case Bool:
		return fmt.Sprint(a.Bits.Get(i))
	case Prim:
		w := a.Type.PType.Width()
		return fmt.Sprintf("%x", a.Data[i*w:(i+1)*w])
	case Decimal:
		return fmt.Sprintf("%x", a.Data[i*a.Width:(i+1)*a.Width])
	case Utf8, Binary:
		return fmt.Sprintf("%q", a.Data[a.Starts[i]:a.Ends[i]])
	case List, Map:
		s := "["
		for k := a.Starts[i]; k < a.Ends[i]; k++ {
			s += rowText(a.Elems, k) + " "
		}
		return s + "]"
	case FixedSizeList:
		s := "["
		for k := range a.Type.Size {
			s += rowText(a.Elems, i*a.Type.Size+k) + " "
		}
		return s + "]"
	case Struct:
		s := "{"
		for _, f := range a.Fields {
			s += rowText(f, i) + " "
		}
		return s + "}"
	}
	return a.Type.String()
}

// sameAsRows checks, for an array that Decode decoded as all, that the decoding of some of its
// rows gives the same rows, when the encodings of the array have one: every row, none, one row
// out of three, the first and the last, each in a pooled arena and without one.
func sameAsRows(t *testing.T, seg []byte, dt DType, rows int, all *Array) {
	t.Helper()
	r, err := OpenRows(seg, specs, Options{})
	if err != nil {
		t.Fatalf("OpenRows: %v", err)
	}
	every := make([]int, rows)
	var third, ends []int
	for i := range every {
		every[i] = i
		if i%3 == 1 {
			third = append(third, i)
		}
	}
	if rows > 0 {
		ends = []int{0, rows - 1}[:min(rows, 2)]
	}
	for k, idx := range [][]int{every, nil, third, ends} {
		var ar *Arena
		if k%2 == 0 {
			ar = new(Pool).NewArena()
		}
		got, ok, err := r.Decode(dt, rows, idx, ar)
		if err != nil {
			t.Fatalf("rows %v: %v", idx, err)
		}
		if !ok {
			return
		}
		if got.Len != len(idx) || got.Type.Kind != all.Type.Kind {
			t.Fatalf("rows %v: %d rows of %s, want %d of %s", idx, got.Len, got.Type, len(idx), all.Type)
		}
		for j, i := range idx {
			if got.Null(j) != all.Null(i) {
				t.Fatalf("row %d: null %v, want %v", i, got.Null(j), all.Null(i))
			}
			if all.Null(i) {
				continue
			}
			var g, e []byte
			switch got.Type.Kind {
			case Prim:
				w := got.Type.PType.Width()
				g, e = got.Data[j*w:(j+1)*w], all.Data[i*w:(i+1)*w]
			case Decimal:
				g, e = got.Data[j*got.Width:(j+1)*got.Width], all.Data[i*all.Width:(i+1)*all.Width]
			case Utf8, Binary:
				g, e = got.Data[got.Starts[j]:got.Ends[j]], all.Data[all.Starts[i]:all.Ends[i]]
			}
			if string(g) != string(e) {
				t.Fatalf("row %d: %x, want %x", i, g, e)
			}
		}
		if _, _, err := r.Decode(dt, rows, []int{rows}, ar); err == nil {
			t.Fatalf("a row past the %d of the array is decoded", rows)
		}
	}
}

func wantErr(t *testing.T, seg []byte, dt DType, rows int, sub string) {
	t.Helper()
	_, err := Decode(seg, specs, dt, rows, Options{})
	if err == nil || !strings.Contains(err.Error(), sub) {
		t.Fatalf("Decode error = %v, want %q", err, sub)
	}
	// What Decode refuses, the decoding of every row refuses too, or leaves to Decode.
	if r, err := OpenRows(seg, specs, Options{}); err == nil && rows < 1<<20 {
		every := make([]int, max(rows, 0))
		for i := range every {
			every[i] = i
		}
		if _, ok, err := r.Decode(dt, rows, every, nil); ok && err == nil {
			t.Fatalf("the rows of an array that Decode refuses (%q) are decoded", sub)
		}
	}
}

func i32s(t *testing.T, a *Array) []int32 {
	t.Helper()
	out := make([]int32, a.Len)
	for i := range out {
		out[i] = int32(binary.LittleEndian.Uint32(a.Data[4*i:]))
	}
	return out
}

var errors2 = errUnsupported("x")

type errUnsupported string

func (e errUnsupported) Error() string { return string(e) }
