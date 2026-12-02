package vortexarrow

import (
	"fmt"
	"reflect"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
)

// The canonical names of the two extension types of the mapping.
const (
	uuidName    = "arrow.uuid"
	variantName = "arrow.parquet.variant"
)

// extensionArray is the array type of both extension types: the storage array, wrapped.
type extensionArray struct{ array.ExtensionArrayBase }

// extension is an Arrow extension type of the adapter. It is defined here and not taken from
// arrow-go's extensions package, whose dependencies (Parquet variants, compression) the adapter
// does not want. It is not registered in the global registry of arrow-go: a program that imports
// that package too would otherwise get a duplicate.
type extension struct {
	arrow.ExtensionBase
	name string
}

// UUIDType returns the Arrow extension type "arrow.uuid", with a storage of fixed_size_binary(16),
// which a Vortex uuid maps to. To build a schema by hand.
func UUIDType() arrow.ExtensionType {
	storage := &arrow.FixedSizeBinaryType{ByteWidth: 16}
	return &extension{ExtensionBase: arrow.ExtensionBase{Storage: storage}, name: uuidName}
}

// VariantType returns the Arrow extension type "arrow.parquet.variant", with a storage of
// struct<metadata: binary, value: binary>, which a Vortex variant maps to. To build a schema
// by hand.
func VariantType() arrow.ExtensionType {
	storage := arrow.StructOf(
		arrow.Field{Name: "metadata", Type: arrow.BinaryTypes.Binary},
		arrow.Field{Name: "value", Type: arrow.BinaryTypes.Binary},
	)
	return &extension{ExtensionBase: arrow.ExtensionBase{Storage: storage}, name: variantName}
}

// ArrayType implements arrow.ExtensionType.
func (*extension) ArrayType() reflect.Type { return reflect.TypeFor[extensionArray]() }

// ExtensionName implements arrow.ExtensionType.
func (e *extension) ExtensionName() string { return e.name }

// ExtensionEquals implements arrow.ExtensionType.
func (e *extension) ExtensionEquals(o arrow.ExtensionType) bool {
	return e.name == o.ExtensionName() && arrow.TypeEqual(e.Storage, o.StorageType())
}

// Serialize implements arrow.ExtensionType: neither type has parameters.
func (*extension) Serialize() string { return "" }

// Deserialize implements arrow.ExtensionType.
func (e *extension) Deserialize(storage arrow.DataType, _ string) (arrow.ExtensionType, error) {
	if !validStorage(e.name, storage) {
		return nil, fmt.Errorf("vortexarrow: storage %s is not valid for %s", storage, e.name)
	}
	return &extension{ExtensionBase: arrow.ExtensionBase{Storage: storage}, name: e.name}, nil
}

// String implements arrow.DataType.
func (e *extension) String() string { return "extension<" + e.name + ">" }

// validStorage tells whether the storage is the one of the extension of this name. An extension
// is recognized by its name and storage, whoever defined its Go type.
func validStorage(name string, storage arrow.DataType) bool {
	if name == uuidName {
		fsb, ok := storage.(*arrow.FixedSizeBinaryType)
		return ok && fsb.ByteWidth == 16
	}
	st, ok := storage.(*arrow.StructType)
	if !ok || st.NumFields() != 2 {
		return false
	}
	md, okM := st.FieldByName("metadata")
	val, okV := st.FieldByName("value")
	return okM && okV && isBinary(md.Type) && isBinary(val.Type)
}

func isBinary(t arrow.DataType) bool {
	switch t.ID() {
	case arrow.BINARY, arrow.LARGE_BINARY, arrow.BINARY_VIEW:
		return true
	}
	return false
}
