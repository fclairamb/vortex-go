package vortexarrow

import (
	"errors"
	"fmt"

	"github.com/apache/arrow-go/v18/arrow"

	vortex "github.com/fclairamb/vortex-go"
)

// TypeOptions are the options of the mapping, shared by the reader and the writer.
type TypeOptions struct {
	// ViewTypes maps utf8 and binary to string_view and binary_view, as the reference does,
	// instead of string and binary.
	ViewTypes bool
}

// toArrowSimple are the Vortex types that map to one Arrow type whatever the options.
var toArrowSimple = map[vortex.Kind]arrow.DataType{
	vortex.Null: arrow.Null, vortex.Bool: arrow.FixedWidthTypes.Boolean,
	vortex.Int8: arrow.PrimitiveTypes.Int8, vortex.Int16: arrow.PrimitiveTypes.Int16,
	vortex.Int32: arrow.PrimitiveTypes.Int32, vortex.Int64: arrow.PrimitiveTypes.Int64,
	vortex.Uint8: arrow.PrimitiveTypes.Uint8, vortex.Uint16: arrow.PrimitiveTypes.Uint16,
	vortex.Uint32: arrow.PrimitiveTypes.Uint32, vortex.Uint64: arrow.PrimitiveTypes.Uint64,
	vortex.Float16: arrow.FixedWidthTypes.Float16, vortex.Float32: arrow.PrimitiveTypes.Float32,
	vortex.Float64: arrow.PrimitiveTypes.Float64,
}

// fromArrowSimple are the Arrow types that map to one Vortex type (not nullable), by id.
var fromArrowSimple = map[arrow.Type]vortex.Type{
	arrow.NULL: vortex.NullType(), arrow.BOOL: vortex.BoolType(),
	arrow.INT8: vortex.Int8Type(), arrow.INT16: vortex.Int16Type(),
	arrow.INT32: vortex.Int32Type(), arrow.INT64: vortex.Int64Type(),
	arrow.UINT8: vortex.Uint8Type(), arrow.UINT16: vortex.Uint16Type(),
	arrow.UINT32: vortex.Uint32Type(), arrow.UINT64: vortex.Uint64Type(),
	arrow.FLOAT16: vortex.Float16Type(), arrow.FLOAT32: vortex.Float32Type(),
	arrow.FLOAT64: vortex.Float64Type(),
	arrow.STRING:  vortex.Utf8Type(), arrow.LARGE_STRING: vortex.Utf8Type(),
	arrow.STRING_VIEW: vortex.Utf8Type(),
	arrow.BINARY:      vortex.BinaryType(), arrow.LARGE_BINARY: vortex.BinaryType(),
	arrow.BINARY_VIEW: vortex.BinaryType(),
}

// arrowUnits and vortexUnits convert the time units of times and timestamps.
var arrowUnits = map[vortex.Unit]arrow.TimeUnit{
	vortex.Second: arrow.Second, vortex.Millisecond: arrow.Millisecond,
	vortex.Microsecond: arrow.Microsecond, vortex.Nanosecond: arrow.Nanosecond,
}

var vortexUnits = map[arrow.TimeUnit]vortex.Unit{
	arrow.Second: vortex.Second, arrow.Millisecond: vortex.Millisecond,
	arrow.Microsecond: vortex.Microsecond, arrow.Nanosecond: vortex.Nanosecond,
}

// ToArrowSchema returns the Arrow schema of a Vortex schema. A type with no Arrow equivalent is
// an error that names the field.
func ToArrowSchema(s *vortex.Schema, o TypeOptions) (*arrow.Schema, error) {
	fields := make([]arrow.Field, 0, len(s.Fields()))
	for _, f := range s.Fields() {
		af, err := ToArrowField(f.Name, f.Type, o)
		if err != nil {
			return nil, err
		}
		fields = append(fields, af)
	}
	return arrow.NewSchema(fields, nil), nil
}

// ToArrowField returns the Arrow field of a Vortex type: its nullability is the one of the type.
func ToArrowField(name string, t vortex.Type, o TypeOptions) (arrow.Field, error) {
	return toArrowField(name, name, t, o)
}

// toArrowField is ToArrowField with the path of the field, for the errors.
func toArrowField(path, name string, t vortex.Type, o TypeOptions) (arrow.Field, error) {
	dt, err := toArrowType(path, t, o)
	if err != nil {
		return arrow.Field{}, err
	}
	return arrow.Field{Name: name, Type: dt, Nullable: t.Nullable()}, nil
}

func toArrowType(path string, t vortex.Type, o TypeOptions) (arrow.DataType, error) {
	if dt, ok := toArrowSimple[t.Kind()]; ok {
		return dt, nil
	}
	switch t.Kind() {
	case vortex.KindDecimal:
		return decimalToArrow(path, t)
	case vortex.Utf8:
		if o.ViewTypes {
			return arrow.BinaryTypes.StringView, nil
		}
		return arrow.BinaryTypes.String, nil
	case vortex.Binary:
		if o.ViewTypes {
			return arrow.BinaryTypes.BinaryView, nil
		}
		return arrow.BinaryTypes.Binary, nil
	case vortex.List, vortex.FixedSizeList:
		return listToArrow(path, t, o)
	case vortex.Map:
		return mapToArrow(path, t, o)
	case vortex.Struct:
		return structToArrow(path, t, o)
	case vortex.Date, vortex.Time, vortex.Timestamp:
		return timeToArrow(path, t)
	case vortex.UUID:
		return UUIDType(), nil
	default: // the variant, the last kind
		return VariantType(), nil
	}
}

func decimalToArrow(path string, t vortex.Type) (arrow.DataType, error) {
	p, s := int32(t.Precision()), int32(t.Scale())
	switch {
	case p < 1 || p > 76 || s > p:
		return nil, fmt.Errorf("vortexarrow: field %q: %s: want a precision of 1 to 76 and a scale up to it", path, t)
	case p <= 38:
		return &arrow.Decimal128Type{Precision: p, Scale: s}, nil
	}
	return &arrow.Decimal256Type{Precision: p, Scale: s}, nil
}

func listToArrow(path string, t vortex.Type, o TypeOptions) (arrow.DataType, error) {
	item, err := toArrowField(path+".item", "item", t.Elem(), o)
	if err != nil {
		return nil, err
	}
	if t.Kind() == vortex.FixedSizeList {
		return arrow.FixedSizeListOfField(int32(t.Size()), item), nil
	}
	return arrow.ListOfField(item), nil
}

func mapToArrow(path string, t vortex.Type, o TypeOptions) (arrow.DataType, error) {
	key, err := toArrowField(path+".key", "key", t.Key(), o)
	if err != nil {
		return nil, err
	}
	key.Nullable = false // a key is never nullable
	value, err := toArrowField(path+".value", "value", t.Value(), o)
	if err != nil {
		return nil, err
	}
	return arrow.MapOfFields(key, value), nil
}

func structToArrow(path string, t vortex.Type, o TypeOptions) (arrow.DataType, error) {
	fields := make([]arrow.Field, 0, len(t.Fields()))
	for _, f := range t.Fields() {
		af, err := toArrowField(path+"."+f.Name, f.Name, f.Type, o)
		if err != nil {
			return nil, err
		}
		fields = append(fields, af)
	}
	return arrow.StructOf(fields...), nil
}

func timeToArrow(path string, t vortex.Type) (arrow.DataType, error) {
	u := t.Unit()
	au, ok := arrowUnits[u]
	switch t.Kind() {
	case vortex.Date:
		switch u {
		case vortex.Day:
			return arrow.FixedWidthTypes.Date32, nil
		case vortex.Millisecond:
			return arrow.FixedWidthTypes.Date64, nil
		}
	case vortex.Time:
		switch u {
		case vortex.Second, vortex.Millisecond:
			return &arrow.Time32Type{Unit: au}, nil
		case vortex.Microsecond, vortex.Nanosecond:
			return &arrow.Time64Type{Unit: au}, nil
		}
	default: // a timestamp
		if ok {
			return &arrow.TimestampType{Unit: au, TimeZone: t.Zone()}, nil
		}
	}
	return nil, fmt.Errorf("vortexarrow: field %q: %s: no Arrow type for the unit %s", path, t, u)
}

// FromArrowSchema returns the Vortex schema of an Arrow schema. A type with no Vortex
// equivalent is an error that names the field and the type.
func FromArrowSchema(s *arrow.Schema) (*vortex.Schema, error) {
	fields := make([]vortex.Field, 0, s.NumFields())
	for _, f := range s.Fields() {
		t, err := FromArrowField(f)
		if err != nil {
			return nil, err
		}
		fields = append(fields, vortex.Field{Name: f.Name, Type: t})
	}
	return vortex.NewSchema(fields...), nil
}

// FromArrowField returns the Vortex type of an Arrow field: it is nullable when the field is.
// The dictionary and run-end encoded types give the type of their values.
func FromArrowField(f arrow.Field) (vortex.Type, error) { //nolint:gocritic // by value, like arrow-go
	return fromArrowField(f.Name, f.Type, f.Nullable)
}

func fromArrowField(path string, dt arrow.DataType, nullable bool) (vortex.Type, error) {
	t, err := fromArrowType(path, dt)
	if err != nil {
		return vortex.Type{}, err
	}
	if nullable {
		t = t.AsNullable()
	}
	return t, nil
}

func fromArrowType(path string, dt arrow.DataType) (vortex.Type, error) {
	if t, ok := fromArrowSimple[dt.ID()]; ok {
		return t, nil
	}
	switch dt := dt.(type) {
	case arrow.DecimalType:
		return vortex.DecimalOf(int(dt.GetPrecision()), int(dt.GetScale())), nil
	case *arrow.FixedSizeListType:
		item, err := fromArrowField(path+"."+dt.ElemField().Name, dt.Elem(), dt.ElemField().Nullable)
		return vortex.FixedSizeListOf(item, int(dt.Len())), err
	case *arrow.MapType: // before the lists: a map is one too
		return mapFromArrow(path, dt)
	case arrow.ListLikeType:
		item, err := fromArrowField(path+"."+dt.ElemField().Name, dt.Elem(), dt.ElemField().Nullable)
		return vortex.ListOf(item), err
	case *arrow.StructType:
		return structFromArrow(path, dt)
	case *arrow.Date32Type:
		return vortex.DateType(vortex.Day), nil
	case *arrow.Date64Type:
		return vortex.DateType(vortex.Millisecond), nil
	case *arrow.Time32Type:
		return vortex.TimeType(vortexUnits[dt.Unit]), nil
	case *arrow.Time64Type:
		return vortex.TimeType(vortexUnits[dt.Unit]), nil
	case *arrow.TimestampType:
		return vortex.TimestampType(vortexUnits[dt.Unit], dt.TimeZone), nil
	case *arrow.DictionaryType:
		return fromArrowType(path, dt.ValueType)
	case *arrow.RunEndEncodedType:
		return fromArrowType(path, dt.Encoded())
	case arrow.ExtensionType:
		return extensionFromArrow(path, dt)
	}
	return vortex.Type{}, unsupported(path, dt)
}

func mapFromArrow(path string, dt *arrow.MapType) (vortex.Type, error) {
	key, err := fromArrowField(path+".key", dt.KeyType(), false)
	if err != nil {
		return vortex.Type{}, err
	}
	value, err := fromArrowField(path+".value", dt.ItemType(), dt.ItemField().Nullable)
	return vortex.MapOf(key, value), err
}

func structFromArrow(path string, dt *arrow.StructType) (vortex.Type, error) {
	fields := make([]vortex.Field, 0, dt.NumFields())
	for _, f := range dt.Fields() {
		t, err := fromArrowField(path+"."+f.Name, f.Type, f.Nullable)
		if err != nil {
			return vortex.Type{}, err
		}
		fields = append(fields, vortex.Field{Name: f.Name, Type: t})
	}
	return vortex.StructOf(fields...), nil
}

func extensionFromArrow(path string, dt arrow.ExtensionType) (vortex.Type, error) {
	name := dt.ExtensionName()
	if (name == uuidName || name == variantName) && validStorage(name, dt.StorageType()) {
		if name == uuidName {
			return vortex.UUIDType(), nil
		}
		return vortex.VariantType(), nil
	}
	return vortex.Type{}, unsupported(path, dt)
}

func unsupported(path string, dt arrow.DataType) error {
	return fmt.Errorf("vortexarrow: field %q: arrow type %s has no Vortex equivalent: %w", path, dt, errors.ErrUnsupported)
}
