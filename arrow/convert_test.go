package vortexarrow

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"

	vortex "github.com/fclairamb/vortex-go"
	"github.com/fclairamb/vortex-go/internal/variant"
)

// convertRows converts the rows s of c and returns the canonical bytes of the array.
func convertRows(t testing.TB, a memory.Allocator, c *vortex.Column, dt arrow.DataType, s sel) [][]byte {
	t.Helper()
	d, err := convert(a, nil, c, dt, s)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Release()
	arr := array.MakeFromData(d)
	defer arr.Release()
	return rowBytes(t, arr)
}

// TestConvertGather converts every column of every fixture with the rows in reverse order: the
// elements are gathered by index, as for the unordered ranges of a list view.
func TestConvertGather(t *testing.T) {
	a := checked(t)
	for _, path := range corpus(t) {
		f := openFixture(t, path)
		for _, o := range []TypeOptions{{}, {ViewTypes: true}} {
			schema, err := projection(f.Schema(), nil, o)
			if err != nil {
				t.Fatal(err)
			}
			for b, err := range f.Scan(context.Background(), vortex.Query{}) {
				if err != nil {
					t.Fatal(err)
				}
				idx := make([]int, b.Len())
				for i := range idx {
					idx[i] = b.Len() - 1 - i
				}
				for k, fld := range schema.Fields() {
					full := convertRows(t, a, b.Col(k), fld.Type, sel{n: b.Len()})
					rev := convertRows(t, a, b.Col(k), fld.Type, sel{n: b.Len(), idx: idx})
					slices.Reverse(rev)
					if !equalRows(full, rev) {
						t.Fatalf("%s: column %s gathered in reverse differs", path, fld.Name)
					}
				}
			}
		}
	}
}

// firstBatch returns the first batch of a scan of the fixture; it is valid in the loop only, so
// fn runs inside it.
func withBatch(t testing.TB, path string, fn func(b *vortex.Batch)) {
	t.Helper()
	f := openFixture(t, path)
	for b, err := range f.Scan(context.Background(), vortex.Query{}) {
		if err != nil {
			t.Fatal(err)
		}
		fn(b)
		return
	}
	t.Fatal("no batch")
}

// TestConvertWrongType asks for an Arrow type the column is not: the error is the reader's,
// at the column, the child of a struct or the element of a list, and nothing leaks.
func TestConvertWrongType(t *testing.T) {
	a := checked(t)
	withBatch(t, testdata+"/0.97.0/primitives.vortex", func(b *vortex.Batch) {
		// f32 is the first column of the fixture
		if _, err := convert(a, nil, b.Col(0), arrow.PrimitiveTypes.Int64, sel{n: 1}); err == nil {
			t.Fatal("a number of the wrong type must fail")
		}
	})
	withBatch(t, testdata+"/0.97.0/list.vortex", func(b *vortex.Batch) {
		_, err := convert(a, nil, b.Col(0), arrow.ListOf(arrow.PrimitiveTypes.Float64), sel{n: b.Len()})
		if err == nil {
			t.Fatal("a list of the wrong element type must fail")
		}
	})
	withBatch(t, testdata+"/0.97.0/struct_nested.vortex", func(b *vortex.Batch) {
		wrong := arrow.StructOf(arrow.Field{Name: "x", Type: arrow.PrimitiveTypes.Float64})
		_, err := convert(a, nil, b.Col(0), wrong, sel{n: b.Len()})
		if err == nil {
			t.Fatal("a struct of the wrong field type must fail")
		}
	})
}

func TestElemSel(t *testing.T) {
	// ranges that follow each other are one block
	if s := elemSel([]int{4, 6, 6}, []int{2, 0, 3}, 5); s.idx != nil || s.off != 4 || s.n != 5 {
		t.Fatalf("%+v", s)
	}
	// overlapping and unordered ranges are gathered in row order
	s := elemSel([]int{3, 0, 2}, []int{2, 2, 2}, 6)
	if want := []int{3, 4, 0, 1, 2, 3}; !reflect.DeepEqual(s.idx, want) || s.n != 6 {
		t.Fatalf("%+v, want %v", s, want)
	}
	if s := elemSel(nil, nil, 0); s.n != 0 || s.idx != nil {
		t.Fatalf("%+v", s)
	}
}

type stubVariants struct {
	meta, value [][]byte
	err         error
}

func (s stubVariants) VariantBytes(i int) (metadata, value []byte, err error) {
	return s.meta[i], s.value[i], s.err
}

func TestVariantInto(t *testing.T) {
	a := checked(t)
	boom := errors.New("damaged")
	o := &owner{}
	if err := variantInto(a, stubVariants{meta: [][]byte{nil}, value: [][]byte{nil}, err: boom}, sel{n: 1}, o); !errors.Is(err, boom) {
		t.Fatalf("an error of VariantBytes is the reader's: %v", err)
	}
	o.release()
	o = &owner{}
	st := stubVariants{meta: [][]byte{{1, 2}, nil}, value: [][]byte{{3}, nil}}
	if err := variantInto(a, st, sel{n: 2}, o); err != nil {
		t.Fatal(err)
	}
	if len(o.kids) != 2 || o.kids[0].Len() != 2 || o.kids[1].Len() != 2 {
		t.Fatalf("%d children", len(o.kids))
	}
	o.release()
	defer func(old int) { maxOffset = old }(maxOffset)
	maxOffset = 2
	o = &owner{}
	if err := variantInto(a, st, sel{n: 2}, o); err == nil {
		t.Fatal("want an overflow")
	}
	o.release()
}

func TestProjectionTypes(t *testing.T) {
	s := vortex.NewSchema(vortex.Field{Name: "t", Type: vortex.TimeType(vortex.Day)})
	if _, err := projection(s, nil, TypeOptions{}); err == nil {
		t.Fatal("a type with no Arrow equivalent is an error before any read")
	}
}

// TestVariants reads Variant columns, alone and in a struct, written in memory: each row of the
// Arrow struct of metadata and value decodes to what Column.Variant says.
func TestVariants(t *testing.T) {
	vals := []any{
		nil, true, int64(-7), 1.5, "text", []any{int64(1), "x", nil},
		map[string]any{"id": int64(3), "tags": []any{"a", "b"}}, nil,
	}
	v := vortex.VariantType().AsNullable()
	s := vortex.NewSchema(vortex.Field{Name: "v", Type: v},
		vortex.Field{Name: "s", Type: vortex.StructOf(vortex.Field{Name: "w", Type: v}).AsNullable()})
	f := openBytes(t, writeFile(t, s, vortex.OfVariants(vals),
		vortex.OfStruct(vortex.OfVariants(vals)).Nulls([]bool{false, false, true, false, false, false, false, false})))
	defer f.Close()

	var want []any
	for b, err := range f.Scan(context.Background(), vortex.Query{}) {
		if err != nil {
			t.Fatal(err)
		}
		for i := range b.Len() {
			got, err := b.Col(0).Variant(i)
			if err != nil {
				t.Fatal(err)
			}
			want = append(want, got)
		}
	}
	recs := read(t, f, ReadOptions{Allocator: checked(t)})
	var decoded []any
	for _, rec := range recs {
		ext := rec.Column(0).(array.ExtensionArray)
		st := ext.Storage().(*array.Struct)
		md, val := st.Field(0).(*array.Binary), st.Field(1).(*array.Binary)
		for i := range st.Len() {
			if st.IsNull(i) {
				decoded = append(decoded, nil)
				continue
			}
			got, err := variant.Decode(md.Value(i), val.Value(i), nil)
			if err != nil {
				t.Fatalf("row %d: %v", i, err)
			}
			decoded = append(decoded, got)
		}
		inner := rec.Column(1).(*array.Struct).Field(0).(array.ExtensionArray).Storage().(*array.Struct)
		if inner.Len() != st.Len() {
			t.Fatalf("struct of a variant: %d rows", inner.Len())
		}
	}
	if !reflect.DeepEqual(decoded, want) {
		t.Fatalf("decoded %#v, want %#v", decoded, want)
	}
}
