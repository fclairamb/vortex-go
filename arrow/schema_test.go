package vortexarrow

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	vortex "github.com/fclairamb/vortex-go"
)

// jsonOf is the form of the oracle (tools/oracle/oracle.py, arrow-schemas) of an Arrow field.
func jsonOf(f arrow.Field) map[string]any {
	d := typeJSON(f.Type)
	d["name"], d["nullable"] = f.Name, f.Nullable
	return d
}

func typeJSON(dt arrow.DataType) map[string]any {
	out := map[string]any{"type": dt.Name()}
	switch dt := dt.(type) {
	case arrow.ExtensionType:
		out = map[string]any{"type": "extension", "extension": dt.ExtensionName(), "storage": typeJSON(dt.StorageType())}
	case *arrow.FixedSizeBinaryType:
		out["size"] = dt.ByteWidth
	case arrow.DecimalType:
		out["type"] = "decimal128"
		if dt.ID() == arrow.DECIMAL256 {
			out["type"] = "decimal256"
		}
		out["precision"], out["scale"] = dt.GetPrecision(), dt.GetScale()
	case *arrow.TimestampType:
		out["unit"], out["tz"] = dt.Unit.String(), dt.TimeZone
	case *arrow.Time32Type:
		out["unit"] = dt.Unit.String()
	case *arrow.Time64Type:
		out["unit"] = dt.Unit.String()
	case *arrow.FixedSizeListType:
		out["size"] = dt.Len()
	}
	switch dt := dt.(type) {
	case arrow.ExtensionType: // its storage is not its child
	case *arrow.MapType:
		out["children"] = []any{jsonOf(dt.KeyField()), jsonOf(dt.ItemField())}
	case arrow.NestedType:
		var kids []any
		for _, f := range dt.Fields() {
			kids = append(kids, jsonOf(f))
		}
		out["children"] = kids
	}
	return out
}

// normalize turns the JSON of the oracle, or of Go, into the same generic value.
func normalize(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// viewsAsPlain reads string_view and binary_view as utf8 and binary, in the oracle's JSON.
func viewsAsPlain(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			v[k] = viewsAsPlain(x)
		}
		switch v["type"] {
		case "string_view":
			v["type"] = "utf8"
		case "binary_view":
			v["type"] = "binary"
		}
	case []any:
		for i, x := range v {
			v[i] = viewsAsPlain(x)
		}
	}
	return v
}

func TestOracleSchemas(t *testing.T) {
	ver, err := os.ReadFile("../.vortex-version")
	if err != nil {
		t.Fatal(err)
	}
	version := strings.TrimSpace(string(ver))
	raw, err := os.ReadFile("../testdata/arrow/" + version + ".schemas.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, pat := range []string{
		"../testdata/fixtures/" + version + "/*.vortex",
		"../testdata/fixtures/" + version + "/extra/*.vortex",
		"../testdata/fixtures/compat/*/*.vortex",
	} {
		m, err := filepath.Glob(pat)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, m...)
	}
	if len(paths) < 40 || len(paths) != len(want) {
		t.Fatalf("%d fixtures, %d reference schemas", len(paths), len(want))
	}
	for _, p := range paths {
		key := strings.TrimPrefix(p, "../")
		f, err := vortex.OpenFile(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		schema := f.Schema()
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		for _, views := range []bool{true, false} {
			got, err := ToArrowSchema(schema, TypeOptions{ViewTypes: views})
			if err != nil {
				t.Fatalf("%s: %v", key, err)
			}
			var fields []any
			for _, af := range got.Fields() {
				fields = append(fields, jsonOf(af))
			}
			wantFields := want[key]
			if !views {
				wantFields = viewsAsPlain(normalize(t, wantFields))
			}
			if !reflect.DeepEqual(normalize(t, fields), normalize(t, wantFields)) {
				t.Errorf("%s (views %v) differs from the reference", key, views)
			}
			// And the way back is the schema of the file.
			back, err := FromArrowSchema(got)
			if err != nil || back.String() != schema.String() {
				t.Errorf("%s: back to %v, %v, want %v", key, back, err, schema)
			}
		}
	}
}

// coreTypes are the types of the core, nested ones included.
func coreTypes() []vortex.Type {
	leaf := []vortex.Type{
		vortex.NullType(), vortex.BoolType(), vortex.Int8Type(), vortex.Int16Type(), vortex.Int32Type(),
		vortex.Int64Type(), vortex.Uint8Type(), vortex.Uint16Type(), vortex.Uint32Type(), vortex.Uint64Type(),
		vortex.Float16Type(), vortex.Float32Type(), vortex.Float64Type(),
		vortex.DecimalOf(1, 0), vortex.DecimalOf(38, 10), vortex.DecimalOf(39, 0), vortex.DecimalOf(76, 76),
		vortex.Utf8Type(), vortex.BinaryType(), vortex.UUIDType(), vortex.VariantType(),
		vortex.DateType(vortex.Day), vortex.DateType(vortex.Millisecond),
		vortex.TimeType(vortex.Second), vortex.TimeType(vortex.Millisecond),
		vortex.TimeType(vortex.Microsecond), vortex.TimeType(vortex.Nanosecond),
		vortex.TimestampType(vortex.Second, ""), vortex.TimestampType(vortex.Millisecond, "UTC"),
		vortex.TimestampType(vortex.Microsecond, "America/New_York"), vortex.TimestampType(vortex.Nanosecond, ""),
	}
	out := slicesClone(leaf)
	for _, t := range leaf {
		out = append(out, t.AsNullable())
	}
	return out
}

func slicesClone(s []vortex.Type) []vortex.Type { return append([]vortex.Type(nil), s...) }

// randomType builds a type of at most depth levels of nesting.
func randomType(r *rand.Rand, pool []vortex.Type, depth int) vortex.Type {
	var t vortex.Type
	switch n := r.IntN(8); {
	case depth == 0 || n < 3:
		t = pool[r.IntN(len(pool))]
	case n == 3:
		t = vortex.ListOf(randomType(r, pool, depth-1))
	case n == 4:
		t = vortex.FixedSizeListOf(randomType(r, pool, depth-1), 1+r.IntN(5))
	case n == 5:
		t = vortex.MapOf(randomKey(r, pool), randomType(r, pool, depth-1))
	default:
		var fields []vortex.Field
		for i := range r.IntN(4) {
			fields = append(fields, vortex.Field{Name: string(rune('a' + i)), Type: randomType(r, pool, depth-1)})
		}
		t = vortex.StructOf(fields...)
	}
	if r.IntN(2) == 0 {
		t = t.AsNullable()
	}
	return t
}

func randomKey(r *rand.Rand, pool []vortex.Type) vortex.Type {
	for {
		if k := pool[r.IntN(len(pool))]; !k.Nullable() {
			return k
		}
	}
}

func TestRoundTrip(t *testing.T) {
	pool := coreTypes()
	types := slicesClone(pool)
	types = append(types,
		// The edge cases: a map of list of struct, a struct of everything nullable.
		vortex.MapOf(vortex.Utf8Type(), vortex.ListOf(vortex.StructOf(
			vortex.Field{Name: "a", Type: vortex.Int32Type()},
			vortex.Field{Name: "b", Type: vortex.Utf8Type().AsNullable()}).AsNullable()).AsNullable()),
		vortex.StructOf(),
		vortex.ListOf(vortex.ListOf(vortex.Int8Type().AsNullable()).AsNullable()),
		vortex.FixedSizeListOf(vortex.Float64Type(), 3),
	)
	r := rand.New(rand.NewPCG(1, 2))
	for range 300 {
		types = append(types, randomType(r, pool, 3))
	}
	for _, views := range []bool{false, true} {
		o := TypeOptions{ViewTypes: views}
		for _, vt := range types {
			f, err := ToArrowField("c", vt, o)
			if err != nil {
				t.Fatalf("%v: %v", vt, err)
			}
			if f.Nullable != vt.Nullable() {
				t.Errorf("%v: nullable %v", vt, f.Nullable)
			}
			back, err := FromArrowField(f)
			if err != nil || !back.Equal(vt) {
				t.Fatalf("%v came back as %v, %v", vt, back, err)
			}
		}
	}
}

func TestMapping(t *testing.T) {
	i32 := arrow.PrimitiveTypes.Int32
	sortedMap := arrow.MapOf(arrow.BinaryTypes.String, i32)
	sortedMap.KeysSorted = true // a hint: the core has no such flag
	cases := []struct {
		name string
		f    arrow.Field
		want vortex.Type
	}{
		{"decimal32", arrow.Field{Type: &arrow.Decimal32Type{Precision: 9, Scale: 2}}, vortex.DecimalOf(9, 2)},
		{"decimal64", arrow.Field{Type: &arrow.Decimal64Type{Precision: 18, Scale: 0}, Nullable: true}, vortex.DecimalOf(18, 0).AsNullable()},
		{"decimal128", arrow.Field{Type: &arrow.Decimal128Type{Precision: 38, Scale: 5}}, vortex.DecimalOf(38, 5)},
		{"decimal256", arrow.Field{Type: &arrow.Decimal256Type{Precision: 60, Scale: 5}}, vortex.DecimalOf(60, 5)},
		{"large_utf8", arrow.Field{Type: arrow.BinaryTypes.LargeString}, vortex.Utf8Type()},
		{"string_view", arrow.Field{Type: arrow.BinaryTypes.StringView}, vortex.Utf8Type()},
		{"large_binary", arrow.Field{Type: arrow.BinaryTypes.LargeBinary}, vortex.BinaryType()},
		{"binary_view", arrow.Field{Type: arrow.BinaryTypes.BinaryView}, vortex.BinaryType()},
		{"large_list", arrow.Field{Type: arrow.LargeListOf(i32)}, vortex.ListOf(vortex.Int32Type().AsNullable())},
		{"list_view", arrow.Field{Type: arrow.ListViewOfNonNullable(i32)}, vortex.ListOf(vortex.Int32Type())},
		{"large_list_view", arrow.Field{Type: arrow.LargeListViewOf(i32)}, vortex.ListOf(vortex.Int32Type().AsNullable())},
		{"fixed_size_list", arrow.Field{Type: arrow.FixedSizeListOfNonNullable(2, i32)}, vortex.FixedSizeListOf(vortex.Int32Type(), 2)},
		{"map keys_sorted", arrow.Field{Type: sortedMap}, vortex.MapOf(vortex.Utf8Type(), vortex.Int32Type().AsNullable())},
		{"dictionary", arrow.Field{Type: &arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int8, ValueType: arrow.BinaryTypes.String}, Nullable: true}, vortex.Utf8Type().AsNullable()},
		{"run_end_encoded", arrow.Field{Type: arrow.RunEndEncodedOf(i32, arrow.PrimitiveTypes.Int64)}, vortex.Int64Type()},
		{"date32", arrow.Field{Type: arrow.FixedWidthTypes.Date32}, vortex.DateType(vortex.Day)},
		{"date64", arrow.Field{Type: arrow.FixedWidthTypes.Date64}, vortex.DateType(vortex.Millisecond)},
		{"time32", arrow.Field{Type: arrow.FixedWidthTypes.Time32s}, vortex.TimeType(vortex.Second)},
		{"time64", arrow.Field{Type: arrow.FixedWidthTypes.Time64ns}, vortex.TimeType(vortex.Nanosecond)},
		{"timestamp", arrow.Field{Type: &arrow.TimestampType{Unit: arrow.Microsecond, TimeZone: "UTC"}}, vortex.TimestampType(vortex.Microsecond, "UTC")},
		{"dictionary of structs", arrow.Field{Type: arrow.StructOf(arrow.Field{Name: "d", Type: &arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int16, ValueType: i32}})},
			vortex.StructOf(vortex.Field{Name: "d", Type: vortex.Int32Type()})},
	}
	for _, c := range cases {
		got, err := FromArrowField(c.f)
		if err != nil || !got.Equal(c.want) {
			t.Errorf("%s: got %v, %v, want %v", c.name, got, err, c.want)
		}
	}
	// The reader never says keys_sorted, and names the entries of a map key and value.
	mf, err := ToArrowField("m", vortex.MapOf(vortex.Utf8Type(), vortex.Int32Type()), TypeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mt := mf.Type.(*arrow.MapType)
	if mt.KeysSorted || mt.KeyField().Name != "key" || mt.ItemField().Name != "value" || mt.ValueField().Name != "entries" {
		t.Errorf("map %v", mt)
	}
}

func TestMapKeyNeverNullable(t *testing.T) {
	// A nullable key of the core still gives a non-nullable key field.
	f, err := ToArrowField("m", vortex.MapOf(vortex.Utf8Type().AsNullable(), vortex.Int32Type()), TypeOptions{})
	if err != nil || f.Type.(*arrow.MapType).KeyField().Nullable {
		t.Fatalf("%v, %v", f, err)
	}
	back, err := FromArrowField(f)
	if err != nil || back.Key().Nullable() {
		t.Fatalf("%v, %v", back, err)
	}
}

// foreign is an extension type that arrow-go (or anybody) could define.
type foreign struct {
	arrow.ExtensionBase
	name string
}

func (*foreign) ArrayType() reflect.Type                  { return reflect.TypeFor[extensionArray]() }
func (f *foreign) ExtensionName() string                  { return f.name }
func (*foreign) ExtensionEquals(arrow.ExtensionType) bool { return false }
func (*foreign) Serialize() string                        { return "" }
func (*foreign) Deserialize(arrow.DataType, string) (arrow.ExtensionType, error) {
	return nil, errors.New("no")
}

func binaryStruct(names ...string) arrow.DataType {
	var fields []arrow.Field
	for _, n := range names {
		fields = append(fields, arrow.Field{Name: n, Type: arrow.BinaryTypes.Binary})
	}
	return arrow.StructOf(fields...)
}

func TestExtensions(t *testing.T) {
	uuid16 := &arrow.FixedSizeBinaryType{ByteWidth: 16}
	ok := []struct {
		dt   arrow.DataType
		want vortex.Type
	}{
		{UUIDType(), vortex.UUIDType()},
		{VariantType(), vortex.VariantType()},
		{&foreign{arrow.ExtensionBase{Storage: uuid16}, "arrow.uuid"}, vortex.UUIDType()},
		{&foreign{arrow.ExtensionBase{Storage: binaryStruct("value", "metadata")}, "arrow.parquet.variant"}, vortex.VariantType()},
		{&foreign{arrow.ExtensionBase{Storage: arrow.StructOf(
			arrow.Field{Name: "metadata", Type: arrow.BinaryTypes.LargeBinary},
			arrow.Field{Name: "value", Type: arrow.BinaryTypes.BinaryView})}, "arrow.parquet.variant"}, vortex.VariantType()},
	}
	for _, c := range ok {
		got, err := FromArrowField(arrow.Field{Name: "x", Type: c.dt})
		if err != nil || !got.Equal(c.want) {
			t.Errorf("%v: %v, %v", c.dt, got, err)
		}
	}
	bad := []arrow.DataType{
		&foreign{arrow.ExtensionBase{Storage: &arrow.FixedSizeBinaryType{ByteWidth: 8}}, "arrow.uuid"},
		&foreign{arrow.ExtensionBase{Storage: arrow.BinaryTypes.Binary}, "arrow.uuid"},
		&foreign{arrow.ExtensionBase{Storage: uuid16}, "acme.thing"},
		&foreign{arrow.ExtensionBase{Storage: arrow.BinaryTypes.Binary}, "arrow.parquet.variant"},
		// Shredded: with a typed_value.
		&foreign{arrow.ExtensionBase{Storage: binaryStruct("metadata", "value", "typed_value")}, "arrow.parquet.variant"},
		&foreign{arrow.ExtensionBase{Storage: binaryStruct("metadata", "typed_value")}, "arrow.parquet.variant"},
		&foreign{arrow.ExtensionBase{Storage: binaryStruct("meta", "value")}, "arrow.parquet.variant"},
		&foreign{arrow.ExtensionBase{Storage: arrow.StructOf(
			arrow.Field{Name: "metadata", Type: arrow.BinaryTypes.Binary},
			arrow.Field{Name: "value", Type: arrow.PrimitiveTypes.Int32})}, "arrow.parquet.variant"},
		&foreign{arrow.ExtensionBase{Storage: arrow.StructOf(
			arrow.Field{Name: "metadata", Type: arrow.PrimitiveTypes.Int32},
			arrow.Field{Name: "value", Type: arrow.BinaryTypes.Binary})}, "arrow.parquet.variant"},
	}
	for _, dt := range bad {
		_, err := FromArrowField(arrow.Field{Name: "x", Type: dt})
		if err == nil || !errors.Is(err, errors.ErrUnsupported) || !strings.Contains(err.Error(), `"x"`) {
			t.Errorf("%v: %v", dt, err)
		}
	}
}

func TestExtensionType(t *testing.T) {
	u, v := UUIDType(), VariantType()
	if u.ExtensionName() != "arrow.uuid" || v.ExtensionName() != "arrow.parquet.variant" ||
		u.String() != "extension<arrow.uuid>" || u.Serialize() != "" || v.Serialize() != "" {
		t.Fatal(u, v)
	}
	if u.ArrayType() != reflect.TypeFor[extensionArray]() {
		t.Fatal(u.ArrayType())
	}
	if !u.ExtensionEquals(UUIDType()) || u.ExtensionEquals(v) || v.ExtensionEquals(u) ||
		u.ExtensionEquals(&foreign{arrow.ExtensionBase{Storage: arrow.BinaryTypes.Binary}, "arrow.uuid"}) ||
		!u.ExtensionEquals(&foreign{arrow.ExtensionBase{Storage: &arrow.FixedSizeBinaryType{ByteWidth: 16}}, "arrow.uuid"}) {
		t.Fatal("ExtensionEquals")
	}
	d, err := u.Deserialize(&arrow.FixedSizeBinaryType{ByteWidth: 16}, "")
	if err != nil || !d.ExtensionEquals(u) {
		t.Fatalf("%v, %v", d, err)
	}
	if _, err := u.Deserialize(arrow.BinaryTypes.Binary, ""); err == nil {
		t.Fatal("uuid over a binary")
	}
	if d, err = v.Deserialize(v.StorageType(), ""); err != nil || !d.ExtensionEquals(v) {
		t.Fatalf("%v, %v", d, err)
	}
	if _, err := v.Deserialize(arrow.PrimitiveTypes.Int8, ""); err == nil {
		t.Fatal("variant over an int")
	}
}

func TestUnsupportedArrowTypes(t *testing.T) {
	i32 := arrow.PrimitiveTypes.Int32
	cases := map[string]arrow.DataType{
		"duration":           arrow.FixedWidthTypes.Duration_ms,
		"month_interval":     arrow.FixedWidthTypes.MonthInterval,
		"day_time_interval":  arrow.FixedWidthTypes.DayTimeInterval,
		"month_day_nano":     arrow.FixedWidthTypes.MonthDayNanoInterval,
		"sparse_union":       arrow.SparseUnionOf([]arrow.Field{{Name: "a", Type: i32}}, []arrow.UnionTypeCode{0}),
		"dense_union":        arrow.DenseUnionOf([]arrow.Field{{Name: "a", Type: i32}}, []arrow.UnionTypeCode{0}),
		"fixed_size_binary":  &arrow.FixedSizeBinaryType{ByteWidth: 4},
		"dictionary of dur.": &arrow.DictionaryType{IndexType: i32, ValueType: arrow.FixedWidthTypes.Duration_s},
		"ree of dur.":        arrow.RunEndEncodedOf(i32, arrow.FixedWidthTypes.Duration_s),
	}
	for name, dt := range cases {
		_, err := FromArrowField(arrow.Field{Name: "f", Type: dt})
		if err == nil || !errors.Is(err, errors.ErrUnsupported) || !strings.Contains(err.Error(), `"f"`) ||
			!strings.Contains(err.Error(), "no Vortex equivalent") {
			t.Errorf("%s: %v", name, err)
		}
	}
	dur := arrow.FixedWidthTypes.Duration_s
	nested := map[string]struct {
		dt   arrow.DataType
		path string
	}{
		"list":       {arrow.ListOf(dur), `"a.item"`},
		"large list": {arrow.LargeListOf(dur), `"a.item"`},
		"fixed list": {arrow.FixedSizeListOf(2, dur), `"a.item"`},
		"struct":     {arrow.StructOf(arrow.Field{Name: "b", Type: arrow.StructOf(arrow.Field{Name: "c", Type: dur})}), `"a.b.c"`},
		"map key":    {arrow.MapOf(dur, i32), `"a.key"`},
		"map value":  {arrow.MapOf(i32, dur), `"a.value"`},
	}
	for name, c := range nested {
		_, err := FromArrowField(arrow.Field{Name: "a", Type: c.dt})
		if err == nil || !strings.Contains(err.Error(), c.path) || !strings.Contains(err.Error(), "duration") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A schema names the field that failed, and stops.
	_, err := FromArrowSchema(arrow.NewSchema([]arrow.Field{{Name: "ok", Type: i32}, {Name: "bad", Type: dur}}, nil))
	if err == nil || !strings.Contains(err.Error(), `"bad"`) {
		t.Errorf("schema: %v", err)
	}
	s, err := FromArrowSchema(arrow.NewSchema([]arrow.Field{{Name: "ok", Type: i32, Nullable: true}}, nil))
	if err != nil || s.String() != vortex.NewSchema(vortex.Field{Name: "ok", Type: vortex.Int32Type().AsNullable()}).String() {
		t.Errorf("schema: %v, %v", s, err)
	}
}

func TestUnsupportedVortexTypes(t *testing.T) {
	bad := map[string]vortex.Type{
		"decimal 0":      vortex.DecimalOf(0, 0),
		"decimal 77":     vortex.DecimalOf(77, 0),
		"decimal scale":  vortex.DecimalOf(5, 6),
		"date s":         vortex.DateType(vortex.Second),
		"time days":      vortex.TimeType(vortex.Day),
		"timestamp days": vortex.TimestampType(vortex.Day, ""),
	}
	bad2 := map[string]vortex.Type{}
	for name, b := range bad {
		bad2["list of "+name] = vortex.ListOf(b)
		bad2["fixed list of "+name] = vortex.FixedSizeListOf(b, 2)
		bad2["map key "+name] = vortex.MapOf(b, vortex.Int32Type())
		bad2["map value "+name] = vortex.MapOf(vortex.Int32Type(), b)
		bad2["struct of "+name] = vortex.StructOf(vortex.Field{Name: "b", Type: b})
	}
	for name, vt := range bad {
		bad2[name] = vt
	}
	for name, vt := range bad2 {
		for _, views := range []bool{false, true} {
			_, err := ToArrowField("a", vt, TypeOptions{ViewTypes: views})
			if err == nil || !strings.Contains(err.Error(), `"a`) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	_, err := ToArrowSchema(vortex.NewSchema(
		vortex.Field{Name: "ok", Type: vortex.Int32Type()}, vortex.Field{Name: "bad", Type: vortex.DecimalOf(0, 0)}), TypeOptions{})
	if err == nil || !strings.Contains(err.Error(), `"bad"`) {
		t.Errorf("schema: %v", err)
	}
	_, err = ToArrowField("a", vortex.StructOf(vortex.Field{Name: "b", Type: vortex.ListOf(vortex.DateType(vortex.Second))}), TypeOptions{})
	if err == nil || !strings.Contains(err.Error(), `"a.b.item"`) {
		t.Errorf("path: %v", err)
	}
}
