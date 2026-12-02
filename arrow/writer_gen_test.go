package vortexarrow

import (
	"encoding/base64"
	"fmt"
	"math/rand/v2"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/bitutil"
	dec "github.com/apache/arrow-go/v18/arrow/decimal"
	"github.com/apache/arrow-go/v18/arrow/decimal128"
	"github.com/apache/arrow-go/v18/arrow/decimal256"
	"github.com/apache/arrow-go/v18/arrow/float16"
	"github.com/apache/arrow-go/v18/arrow/memory"

	"github.com/fclairamb/vortex-go/internal/variant"
)

// mapping returns one column of every type of the mapping table, nested at least three levels,
// each under the nullability n: a column that is not nullable has no null at any level.
func mapping(n bool) []arrow.Field {
	f := func(name string, t arrow.DataType) arrow.Field { return arrow.Field{Name: name, Type: t, Nullable: n} }
	item := func(t arrow.DataType) arrow.Field { return f("item", t) }
	deep := arrow.StructOf(
		f("id", arrow.PrimitiveTypes.Int32),
		f("tags", arrow.ListOfField(item(arrow.StructOf(
			f("k", arrow.BinaryTypes.String),
			f("m", arrow.MapOfFields(
				arrow.Field{Name: "key", Type: arrow.BinaryTypes.String},
				f("value", arrow.ListOfField(item(arrow.PrimitiveTypes.Float64)))))))),
		))
	return []arrow.Field{
		f("null", arrow.Null),
		f("bool", arrow.FixedWidthTypes.Boolean),
		f("i8", arrow.PrimitiveTypes.Int8), f("i16", arrow.PrimitiveTypes.Int16),
		f("i32", arrow.PrimitiveTypes.Int32), f("i64", arrow.PrimitiveTypes.Int64),
		f("u8", arrow.PrimitiveTypes.Uint8), f("u16", arrow.PrimitiveTypes.Uint16),
		f("u32", arrow.PrimitiveTypes.Uint32), f("u64", arrow.PrimitiveTypes.Uint64),
		f("f16", arrow.FixedWidthTypes.Float16), f("f32", arrow.PrimitiveTypes.Float32),
		f("f64", arrow.PrimitiveTypes.Float64),
		f("dec128", &arrow.Decimal128Type{Precision: 10, Scale: 2}),
		f("dec128w", &arrow.Decimal128Type{Precision: 38, Scale: 5}),
		f("dec256", &arrow.Decimal256Type{Precision: 60, Scale: 10}),
		f("utf8", arrow.BinaryTypes.String), f("binary", arrow.BinaryTypes.Binary),
		f("date32", arrow.FixedWidthTypes.Date32), f("date64", arrow.FixedWidthTypes.Date64),
		f("time_s", arrow.FixedWidthTypes.Time32s), f("time_ms", arrow.FixedWidthTypes.Time32ms),
		f("time_us", arrow.FixedWidthTypes.Time64us), f("time_ns", arrow.FixedWidthTypes.Time64ns),
		f("ts_s", &arrow.TimestampType{Unit: arrow.Second}),
		f("ts_ms", &arrow.TimestampType{Unit: arrow.Millisecond, TimeZone: "UTC"}),
		f("ts_us", &arrow.TimestampType{Unit: arrow.Microsecond}),
		f("ts_ns", &arrow.TimestampType{Unit: arrow.Nanosecond, TimeZone: "Europe/Paris"}),
		f("list", arrow.ListOfField(item(arrow.PrimitiveTypes.Int64))),
		f("fsl", arrow.FixedSizeListOfField(3, item(arrow.BinaryTypes.String))),
		f("map", arrow.MapOfFields(arrow.Field{Name: "key", Type: arrow.PrimitiveTypes.Int32}, f("value", arrow.BinaryTypes.String))),
		f("struct", arrow.StructOf(f("a", arrow.PrimitiveTypes.Int16), f("b", arrow.BinaryTypes.String))),
		f("uuid", UUIDType()), f("variant", VariantType()),
		f("deep", deep),
		f("lists", arrow.ListOfField(item(arrow.ListOfField(item(arrow.FixedSizeListOfField(2, item(arrow.PrimitiveTypes.Int8))))))),
	}
}

// mappingSchema is a schema with both the nullable and the non-nullable columns of mapping.
func mappingSchema() *arrow.Schema {
	var fields []arrow.Field
	for _, n := range []bool{true, false} {
		for _, f := range mapping(n) {
			if !n {
				f.Name += "_nn"
			}
			fields = append(fields, f)
		}
	}
	return arrow.NewSchema(fields, nil)
}

// gen makes seeded data.
type gen struct {
	r   *rand.Rand
	mem memory.Allocator
}

func newGen(seed uint64, mem memory.Allocator) *gen {
	return &gen{r: rand.New(rand.NewPCG(seed, seed+1)), mem: mem}
}

// record returns a record of n rows of the schema, which the caller releases.
func (g *gen) record(s *arrow.Schema, n int) arrow.RecordBatch {
	cols := make([]arrow.Array, s.NumFields())
	for i, f := range s.Fields() {
		cols[i] = g.column(f, n)
	}
	rec := array.NewRecordBatch(s, cols, int64(n))
	for _, c := range cols {
		c.Release()
	}
	return rec
}

func (g *gen) column(f arrow.Field, n int) arrow.Array {
	b := array.NewBuilder(g.mem, f.Type)
	defer b.Release()
	for range n {
		g.item(b, f.Type, f.Nullable)
	}
	return b.NewArray()
}

func (g *gen) item(b array.Builder, dt arrow.DataType, nullable bool) {
	if nullable && g.r.IntN(5) == 0 {
		b.AppendNull()
		return
	}
	g.value(b, dt)
}

func (g *gen) text() string {
	// short strings (inline in a view) and longer ones, ascii and not
	words := []string{"", "a", "héllo", "acme", "a string that is longer than twelve bytes", "zz"}
	return words[g.r.IntN(len(words))] + fmt.Sprint(g.r.IntN(50))
}

func (g *gen) bytes(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(g.r.IntN(256))
	}
	return out
}

func (g *gen) variantValue() any {
	switch g.r.IntN(5) {
	case 0:
		return int64(g.r.IntN(1000) - 500)
	case 1:
		return g.text()
	case 2:
		return []any{true, int64(g.r.IntN(9)), nil}
	case 3:
		return map[string]any{"id": int64(g.r.IntN(100)), "tag": g.text()}
	default:
		return float64(g.r.IntN(1000)) / 8
	}
}

//nolint:gocyclo // one case per builder
func (g *gen) value(b array.Builder, dt arrow.DataType) {
	r := g.r
	switch b := b.(type) {
	case *array.NullBuilder:
		b.AppendNull()
	case *array.BooleanBuilder:
		b.Append(r.IntN(2) == 0)
	case *array.Int8Builder:
		b.Append(int8(r.IntN(256) - 128))
	case *array.Int16Builder:
		b.Append(int16(r.IntN(65536) - 32768))
	case *array.Int32Builder:
		b.Append(int32(r.Uint32()))
	case *array.Int64Builder:
		b.Append(int64(r.Uint64()))
	case *array.Uint8Builder:
		b.Append(uint8(r.IntN(256)))
	case *array.Uint16Builder:
		b.Append(uint16(r.IntN(65536)))
	case *array.Uint32Builder:
		b.Append(r.Uint32())
	case *array.Uint64Builder:
		b.Append(r.Uint64())
	case *array.Float16Builder:
		b.Append(float16.New(float32(r.IntN(2000)-1000) / 8))
	case *array.Float32Builder:
		b.Append(float32(r.IntN(100000)) / 16)
	case *array.Float64Builder:
		b.Append(float64(r.IntN(100000)) / 16)
	case *array.Decimal128Builder:
		b.Append(decimal128.FromI64(int64(r.IntN(2_000_000_000)) - 1_000_000_000))
	case *array.Decimal256Builder:
		b.Append(decimal256.FromI64(int64(r.Uint64() >> 2)).Negate())
	case *array.StringBuilder:
		b.Append(g.text())
	case *array.BinaryBuilder:
		b.Append(g.bytes(r.IntN(20)))
	case *array.Date32Builder:
		b.Append(arrow.Date32(r.IntN(40000)))
	case *array.Date64Builder:
		b.Append(arrow.Date64(int64(r.IntN(40000)) * 86_400_000))
	case *array.Time32Builder:
		b.Append(arrow.Time32(r.IntN(86400)))
	case *array.Time64Builder:
		b.Append(arrow.Time64(r.IntN(86400) * 1000))
	case *array.TimestampBuilder:
		b.Append(arrow.Timestamp(r.Int64N(1 << 40)))
	case *array.FixedSizeBinaryBuilder:
		b.Append(g.bytes(b.Type().(*arrow.FixedSizeBinaryType).ByteWidth))
	case *array.ListBuilder:
		b.Append(true)
		f := dt.(*arrow.ListType).ElemField()
		for range r.IntN(4) {
			g.item(b.ValueBuilder(), f.Type, f.Nullable)
		}
	case *array.MapBuilder:
		b.Append(true)
		mt := dt.(*arrow.MapType)
		for range r.IntN(4) {
			g.item(b.KeyBuilder(), mt.KeyType(), false)
			g.item(b.ItemBuilder(), mt.ItemType(), mt.ItemField().Nullable)
		}
	case *array.FixedSizeListBuilder:
		b.Append(true)
		f := dt.(*arrow.FixedSizeListType).ElemField()
		for range dt.(*arrow.FixedSizeListType).Len() {
			g.item(b.ValueBuilder(), f.Type, f.Nullable)
		}
	case *array.StructBuilder:
		b.Append(true)
		for i, f := range dt.(*arrow.StructType).Fields() {
			g.item(b.FieldBuilder(i), f.Type, f.Nullable)
		}
	case *array.ExtensionBuilder:
		g.extension(b, dt.(arrow.ExtensionType))
	default:
		panic(fmt.Sprintf("gen: no builder case for %T", b))
	}
}

func (g *gen) extension(b *array.ExtensionBuilder, dt arrow.ExtensionType) {
	if dt.ExtensionName() == uuidName {
		b.StorageBuilder().(*array.FixedSizeBinaryBuilder).Append(g.bytes(16))
		return
	}
	md, val, err := variant.Append(nil, nil, g.variantValue())
	if err != nil {
		panic(err)
	}
	st := b.StorageBuilder().(*array.StructBuilder)
	st.Append(true)
	st.FieldBuilder(0).(*array.BinaryBuilder).Append(md)
	st.FieldBuilder(1).(*array.BinaryBuilder).Append(val)
}

func encodeBase64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func decimal32(v int32) dec.Decimal32 { return dec.Decimal32(v) }
func decimal64(v int64) dec.Decimal64 { return dec.Decimal64(v) }

// listView builds a list view array over values, with these offsets, sizes and validity.
func listView[T int32 | int64](a memory.Allocator, dt arrow.DataType, values arrow.Array, offs, sizes []T, valid []bool) arrow.Array {
	n := len(offs)
	bm := memory.NewResizableBuffer(a)
	bm.Resize(int(bitutil.BytesForBits(int64(n))))
	nulls := 0
	for i, v := range valid {
		bitutil.SetBitTo(bm.Bytes(), i, v)
		if !v {
			nulls++
		}
	}
	ob := memory.NewBufferBytes(arrow.GetBytes(offs))
	sb := memory.NewBufferBytes(arrow.GetBytes(sizes))
	data := array.NewData(dt, n, []*memory.Buffer{bm, ob, sb}, []arrow.ArrayData{values.Data()}, nulls, 0)
	defer data.Release()
	bm.Release()
	return array.MakeFromData(data)
}
