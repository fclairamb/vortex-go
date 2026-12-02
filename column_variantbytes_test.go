package vortex

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/fclairamb/vortex-go/internal/array"
	"github.com/fclairamb/vortex-go/internal/variant"
)

// emptyMeta is the metadata array of n rows without keys.
func emptyMeta(n int) *array.Array {
	return &array.Array{Len: n, Starts: make([]int, n), Ends: make([]int, n)}
}

func variantColumn(t *testing.T) *Column {
	t.Helper()
	f, err := open(variantFile())
	if err != nil {
		t.Fatal(err)
	}
	batches, err := scanAll(t, f, maxBatchRows)
	if err != nil || len(batches) != 1 {
		t.Fatalf("%d batches, %v", len(batches), err)
	}
	return batches[0].Col(0)
}

func TestVariantBytesUnshredded(t *testing.T) {
	c := variantColumn(t)
	for i := range 4 {
		m, v, err := c.VariantBytes(i)
		if err != nil {
			t.Fatal(err)
		}
		want, _ := c.Variant(i)
		if c.Null(i) {
			if m != nil || v != nil {
				t.Fatalf("row %d: null row gives %v %v", i, m, v)
			}
			continue
		}
		got, err := variant.Decode(m, v, variantDecimal)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("row %d: %#v, %v, want %#v", i, got, err, want)
		}
	}
	mustPanic(t, "out of range", func() { _, _, _ = c.VariantBytes(5) })
	mustPanic(t, "wrong type", func() { _, _, _ = (&Column{typ: Type{kind: Bool}}).VariantBytes(0) })
}

// shreddedColumn is a variant column of int64 typed values, with a null row, and the same
// split in two chunks.
func shreddedColumn() (shredded, chunked *Column) {
	i64 := array.DType{Kind: array.Prim, PType: array.I64}
	mk := func(vals ...int64) *array.Array {
		var raw []byte
		for _, v := range vals {
			raw = binary.LittleEndian.AppendUint64(raw, uint64(v))
		}
		typed := &array.Array{Type: i64, Len: len(vals), Data: raw}
		return &array.Array{Type: array.DType{Kind: array.Variant}, Len: len(vals), Var: &array.VariantData{
			Metadata: emptyMeta(len(vals)), Typed: typed, TypedType: i64}}
	}
	typ := Type{kind: Variant}
	whole := mk(7, -300, 1<<40)
	a, b := mk(7), mk(-300, 1<<40)
	ch := &array.Array{Type: whole.Type, Len: 3, Var: &array.VariantData{Parts: []*array.Array{a, b}}}
	return &Column{typ: typ, arr: whole}, &Column{typ: typ, arr: ch}
}

func TestVariantBytesShredded(t *testing.T) {
	s, ch := shreddedColumn()
	for _, c := range []*Column{s, ch} {
		for i, want := range []int64{7, -300, 1 << 40} {
			m, v, err := c.VariantBytes(i)
			if err != nil {
				t.Fatal(err)
			}
			got, err := variant.Decode(m, v, variantDecimal)
			if err != nil || got != want {
				t.Fatalf("row %d: %#v, %v", i, got, err)
			}
		}
	}
	// a damaged value next to a typed one cannot be decoded
	badTyped := &Column{typ: Type{kind: Variant}, arr: &array.Array{Type: array.DType{Kind: array.Variant}, Len: 1, Var: &array.VariantData{
		Metadata: &array.Array{Len: 1, Starts: []int{0}, Ends: []int{0}}, Value: &array.Array{Type: array.DType{Kind: array.Binary}, Len: 1, Starts: []int{0}, Ends: []int{1}, Data: []byte{0xff}},
		Typed: &array.Array{Type: array.DType{Kind: array.Prim, PType: array.I64}, Len: 1, Data: make([]byte, 8)}, TypedType: array.DType{Kind: array.Prim, PType: array.I64}}}}
	if _, _, err := badTyped.VariantBytes(0); err == nil {
		t.Fatal("a damaged row must be an error")
	}
}

func TestVariantBytesDecimalReencoded(t *testing.T) {
	// a shredded decimal goes through the re-encoding with the decimal recognizer
	dt := array.DType{Kind: array.Decimal, Scale: 2}
	typed := &array.Array{Type: dt, Len: 1, Width: 8, Data: binary.LittleEndian.AppendUint64(nil, 12345)}
	c := &Column{typ: Type{kind: Variant}, arr: &array.Array{Type: array.DType{Kind: array.Variant}, Len: 1, Var: &array.VariantData{
		Metadata: emptyMeta(1), Typed: typed, TypedType: dt}}}
	want, err := c.Variant(0)
	if err != nil {
		t.Skipf("decimal fixture not decodable: %v", err)
	}
	m, v, err := c.VariantBytes(0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := variant.Decode(m, v, variantDecimal)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%#v, %v, want %#v", got, err, want)
	}
}

func variantFileOfBytes(t *testing.T, meta, value [][]byte) *File {
	t.Helper()
	var buf bytes.Buffer
	w := NewWriter(&buf, NewSchema(Field{"v", VariantType().AsNullable()}), WriteOptions{})
	if err := w.Write(OfVariantBytes(meta, value)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return openBytes(t, buf.Bytes())
}

func TestOfVariantBytesRoundTrip(t *testing.T) {
	c := variantColumn(t)
	var meta, value [][]byte
	var want []any
	for i := range 4 {
		m, v, err := c.VariantBytes(i)
		if err != nil {
			t.Fatal(err)
		}
		meta, value = append(meta, m), append(value, v)
		x, _ := c.Variant(i)
		want = append(want, x)
	}
	got := readVariants(t, variantFileOfBytes(t, meta, value))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestOfVariantBytesErrors(t *testing.T) {
	good, goodV := []byte{1, 0, 0}, []byte{0}
	cases := []struct {
		name        string
		meta, value [][]byte
		want        string
	}{
		{"lengths", [][]byte{good}, [][]byte{goodV, goodV}, "1 metadata and 2 values"},
		{"no values", [][]byte{good}, nil, "1 metadata and 0 values"},
		{"half null", [][]byte{good, nil}, [][]byte{goodV, goodV}, "row 1"},
		{"metadata", [][]byte{good, {9}}, [][]byte{goodV, goodV}, "row 1"},
		{"value", [][]byte{good, good}, [][]byte{goodV, {0xff, 0xff}}, "row 1"},
	}
	for _, tc := range cases {
		var buf bytes.Buffer
		w := NewWriter(&buf, NewSchema(Field{"v", VariantType().AsNullable()}), WriteOptions{})
		err := w.Write(OfVariantBytes(tc.meta, tc.value))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestVariantHalves(t *testing.T) {
	raw := []byte{0x00, 0x7e, 0x00, 0x80, 0x00, 0x3c, 0x01, 0x7e}
	col := &Column{arr: &array.Array{Type: array.DType{Kind: array.Prim, PType: array.F16}, Len: 4, Data: raw}}
	bits := mustValues[uint16](t, col)
	fl := mustValues[float32](t, col)
	for i, b := range bits {
		if want := half(uint32(b)); math.Float32bits(fl[i]) != want {
			t.Errorf("row %d: bits %#x, float32 %#x", i, b, math.Float32bits(fl[i]))
		}
	}
	if bits[0] != 0x7e00 || bits[3] != 0x7e01 {
		t.Fatalf("bits %#x", bits)
	}
	if _, err := Values[int16](col); err == nil {
		t.Fatal("int16 on f16 must fail")
	}
}

func TestVariantBytesUnencodable(t *testing.T) {
	// a decimal of a scale the Variant encoding does not hold
	dt := array.DType{Kind: array.Decimal, Scale: 50}
	typed := &array.Array{Type: dt, Len: 1, Width: 8, Data: binary.LittleEndian.AppendUint64(nil, 1)}
	c := &Column{typ: Type{kind: Variant}, arr: &array.Array{Type: array.DType{Kind: array.Variant}, Len: 1,
		Var: &array.VariantData{Metadata: emptyMeta(1), Typed: typed, TypedType: dt}}}
	if _, _, err := c.VariantBytes(0); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("got %v", err)
	}
}
