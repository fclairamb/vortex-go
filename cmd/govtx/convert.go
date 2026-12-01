package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"reflect"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/compress/zstd"

	vortex "github.com/fclairamb/vortex-go"
)

// convertBlock is the rows read from a Parquet file and given to the Vortex writer at once.
const convertBlock = 65536

// pqRowGroupRows is the rows of a row group of the Parquet files this command writes. The
// compression is zstd, which is what a Vortex file is compared with.
const pqRowGroupRows = 1 << 20

func runConvert(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("convert", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: govtx convert <in> <out>")
		_, _ = fmt.Fprintln(stderr, "\nThe format of each side is its extension: .parquet or .vortex.")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		fs.Usage()
		return fmt.Errorf("convert takes two files, %d given", fs.NArg())
	}
	in, out := fs.Arg(0), fs.Arg(1)
	fi, err := formatOf(in)
	if err != nil {
		return err
	}
	fo, err := formatOf(out)
	if err != nil {
		return err
	}
	if fi == fo {
		return fmt.Errorf("both files are %s: convert goes from one format to the other", fi)
	}
	var rows int64
	if fi == fmtParquet {
		rows, err = parquetToVortex(in, out)
	} else {
		rows, err = vortexToParquet(in, out)
	}
	if err != nil {
		_ = os.Remove(out) // no half file
		return err
	}
	a, _ := os.Stat(in)
	b, _ := os.Stat(out)
	_, err = fmt.Fprintf(stdout, "%d rows: %s %d bytes -> %s %d bytes\n", rows, in, a.Size(), out, b.Size())
	return err
}

// parquetToVortex writes the Vortex file out from the Parquet file in, and returns its rows.
func parquetToVortex(in, out string) (rows int64, err error) {
	src, err := openParquet(in)
	if err != nil {
		return 0, err
	}
	defer src.close()
	var fields []vortex.Field
	for _, c := range src.cols {
		if c.why != "" {
			return 0, fmt.Errorf("column %q: %s", c.name, c.why)
		}
		fields = append(fields, vortex.Field{Name: c.name, Type: c.typ})
	}
	dst, err := os.Create(out)
	if err != nil {
		return 0, err
	}
	defer func() {
		if cerr := dst.Close(); err == nil {
			err = cerr
		}
	}()
	w := vortex.NewWriter(dst, vortex.NewSchema(fields...), vortex.WriteOptions{})
	for _, rg := range src.f.RowGroups() {
		if err := copyGroup(w, src, rg); err != nil {
			return 0, err
		}
		rows += rg.NumRows()
	}
	return rows, w.Close()
}

// copyGroup gives the rows of a row group to the writer, a block at a time.
func copyGroup(w *vortex.Writer, src *pqFile, rg parquet.RowGroup) error {
	readers := make([]*colReader, len(src.cols))
	vals := make([][]parquet.Value, len(src.cols))
	for i := range readers {
		readers[i] = newColReader(rg.ColumnChunks()[src.leaf[i]])
		defer readers[i].close()
		vals[i] = make([]parquet.Value, convertBlock)
	}
	data := make([]vortex.Data, len(src.cols))
	for done, n := int64(0), rg.NumRows(); done < n; {
		k := int(min(convertBlock, n-done))
		for i, r := range readers {
			if err := r.read(vals[i][:k]); err != nil {
				return fmt.Errorf("column %q: %w", src.cols[i].name, err)
			}
			data[i] = dataOf(&src.cols[i], vals[i][:k])
		}
		if err := w.Write(data...); err != nil {
			return err
		}
		done += int64(k)
	}
	return nil
}

// dataOf is the column c of a block of Parquet values, as the Vortex writer takes it.
func dataOf(c *column, vs []parquet.Value) vortex.Data {
	var nulls []bool
	for i, v := range vs {
		if v.IsNull() {
			if nulls == nil {
				nulls = make([]bool, len(vs))
			}
			nulls[i] = true
		}
	}
	d := dataValues(c, vs)
	if nulls != nil {
		d = d.Nulls(nulls)
	}
	return d
}

func dataValues(c *column, vs []parquet.Value) vortex.Data {
	switch c.typ.Kind() {
	case vortex.Bool:
		return vortex.OfBools(valuesOf(vs, parquet.Value.Boolean))
	case vortex.Int8:
		return vortex.Of(valuesOf(vs, func(v parquet.Value) int8 { return int8(v.Int32()) }))
	case vortex.Int16:
		return vortex.Of(valuesOf(vs, func(v parquet.Value) int16 { return int16(v.Int32()) }))
	case vortex.Int32, vortex.Date:
		return vortex.Of(valuesOf(vs, parquet.Value.Int32))
	case vortex.Int64, vortex.Timestamp:
		return vortex.Of(valuesOf(vs, parquet.Value.Int64))
	case vortex.Uint8:
		return vortex.Of(valuesOf(vs, func(v parquet.Value) uint8 { return uint8(v.Int32()) }))
	case vortex.Uint16:
		return vortex.Of(valuesOf(vs, func(v parquet.Value) uint16 { return uint16(v.Int32()) }))
	case vortex.Uint32:
		return vortex.Of(valuesOf(vs, parquet.Value.Uint32))
	case vortex.Uint64:
		return vortex.Of(valuesOf(vs, parquet.Value.Uint64))
	case vortex.Float32:
		return vortex.Of(valuesOf(vs, parquet.Value.Float))
	case vortex.Float64:
		return vortex.Of(valuesOf(vs, parquet.Value.Double))
	case vortex.Utf8:
		return vortex.OfStrings(valuesOf(vs, func(v parquet.Value) string { return string(v.ByteArray()) }))
	case vortex.Binary:
		return vortex.OfBytes(valuesOf(vs, parquet.Value.ByteArray))
	}
	// A decimal: the unscaled value is an int32 or an int64.
	return vortex.OfDecimals(valuesOf(vs, func(v parquet.Value) vortex.Decimal {
		if v.Kind() == parquet.Int32 {
			return vortex.DecimalFromInt64(int64(v.Int32()))
		}
		return vortex.DecimalFromInt64(v.Int64())
	}))
}

// valuesOf converts the values, a null one to the zero value.
func valuesOf[T any](vs []parquet.Value, conv func(parquet.Value) T) []T {
	out := make([]T, len(vs))
	for i, v := range vs {
		if !v.IsNull() {
			out[i] = conv(v)
		}
	}
	return out
}

// plainTypes are the Go types of the Parquet columns that need no tag.
var plainTypes = map[vortex.Kind]reflect.Type{
	vortex.Bool: reflect.TypeFor[bool](), vortex.Int8: reflect.TypeFor[int8](), vortex.Int16: reflect.TypeFor[int16](),
	vortex.Int32: reflect.TypeFor[int32](), vortex.Int64: reflect.TypeFor[int64](), vortex.Uint8: reflect.TypeFor[uint8](),
	vortex.Uint16: reflect.TypeFor[uint16](), vortex.Uint32: reflect.TypeFor[uint32](),
	vortex.Uint64:  reflect.TypeFor[uint64](),
	vortex.Float32: reflect.TypeFor[float32](), vortex.Float64: reflect.TypeFor[float64](),
	vortex.Utf8: reflect.TypeFor[string](), vortex.Binary: reflect.TypeFor[[]byte](),
}

// timestampUnits are the units of a Parquet timestamp.
var timestampUnits = map[vortex.Unit]string{
	vortex.Millisecond: "millisecond", vortex.Microsecond: "microsecond", vortex.Nanosecond: "nanosecond",
}

// parquetField is the Go field type and the struct tag options of the Parquet column of a
// Vortex type, or says why there is none.
func parquetField(c *column) (reflect.Type, string, error) {
	t := c.typ
	typ, opts := plainTypes[t.Kind()], ""
	switch t.Kind() {
	case vortex.Date:
		typ, opts = reflect.TypeFor[int32](), ",date"
	case vortex.Timestamp:
		unit, ok := timestampUnits[t.Unit()]
		if !ok {
			return nil, "", fmt.Errorf("a timestamp in %s is not supported by Parquet", t.Unit())
		}
		adjusted := "local"
		if t.Zone() != "" {
			adjusted = "utc"
		}
		typ, opts = reflect.TypeFor[int64](), fmt.Sprintf(",timestamp(%s:%s)", unit, adjusted)
	case vortex.KindDecimal:
		typ, opts = reflect.TypeFor[int64](), fmt.Sprintf(",decimal(%d:%d)", t.Scale(), t.Precision())
	}
	if typ == nil {
		return nil, "", fmt.Errorf("type %s is not supported", t)
	}
	if t.Nullable() {
		opts += ",optional"
	}
	return typ, opts, nil
}

// parquetSchema is the Parquet schema of the columns of a Vortex file, in their order.
func parquetSchema(cols []column) (schema *parquet.Schema, err error) {
	var fields []reflect.StructField
	for i := range cols {
		c := &cols[i]
		if c.why != "" {
			return nil, fmt.Errorf("column %q: %s", c.name, c.why)
		}
		typ, opts, err := parquetField(c)
		if err != nil {
			return nil, fmt.Errorf("column %q: %w", c.name, err)
		}
		fields = append(fields, reflect.StructField{
			Name: fmt.Sprintf("C%d", i), Type: typ, Tag: reflect.StructTag(fmt.Sprintf("parquet:%q", c.name+opts)),
		})
	}
	defer func() { // an invalid combination of a name and tags makes parquet-go panic
		if r := recover(); r != nil {
			err = fmt.Errorf("the Parquet schema is not valid: %v", r)
		}
	}()
	return parquet.SchemaOf(reflect.New(reflect.StructOf(fields)).Interface()), nil
}

// pqValue is the Parquet value of a cell of column j.
func pqValue(c *column, j int, cell any) parquet.Value {
	if cell == nil {
		return parquet.NullValue().Level(0, 0, j)
	}
	def := 0
	if c.typ.Nullable() {
		def = 1
	}
	var v parquet.Value
	switch x := cell.(type) {
	case bool:
		v = parquet.BooleanValue(x)
	case int64:
		switch c.typ.Kind() {
		case vortex.Int8, vortex.Int16, vortex.Int32, vortex.Date:
			v = parquet.Int32Value(int32(x))
		default:
			v = parquet.Int64Value(x)
		}
	case uint64:
		switch c.typ.Kind() {
		case vortex.Uint8, vortex.Uint16, vortex.Uint32:
			v = parquet.Int32Value(int32(uint32(x)))
		default:
			v = parquet.Int64Value(int64(x))
		}
	case float32:
		v = parquet.FloatValue(x)
	case float64:
		v = parquet.DoubleValue(x)
	case string:
		v = parquet.ByteArrayValue([]byte(x))
	}
	return v.Level(0, def, j)
}

// vortexToParquet writes the Parquet file out from the Vortex file in, and returns its rows.
func vortexToParquet(in, out string) (rows int64, err error) {
	src, err := openVortex(in)
	if err != nil {
		return 0, err
	}
	defer src.close()
	schema, err := parquetSchema(src.cols)
	if err != nil {
		return 0, err
	}
	dst, err := os.Create(out)
	if err != nil {
		return 0, err
	}
	defer func() {
		if cerr := dst.Close(); err == nil {
			err = cerr
		}
	}()
	w := parquet.NewWriter(dst, schema, parquet.Compression(&zstd.Codec{}), parquet.MaxRowsPerRowGroup(pqRowGroupRows))
	getters := make([]getter, len(src.cols))
	for b, err := range src.f.Scan(context.Background(), vortex.Query{}) {
		if err != nil {
			return 0, err
		}
		for j, c := range src.cols {
			if getters[j], err = cellGetter(b.Col(j), c.typ); err != nil {
				return 0, err
			}
		}
		batch := make([]parquet.Row, b.Len())
		values := make([]parquet.Value, b.Len()*len(src.cols))
		for i := range batch {
			row := values[i*len(src.cols) : (i+1)*len(src.cols)]
			for j := range src.cols {
				row[j] = pqValue(&src.cols[j], j, getters[j](i))
			}
			batch[i] = row
		}
		if _, err := w.WriteRows(batch); err != nil {
			return 0, err
		}
		rows += int64(b.Len())
	}
	return rows, w.Close()
}
