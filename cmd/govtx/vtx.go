package main

import (
	"context"
	"fmt"
	"os"

	vortex "github.com/fclairamb/vortex-go"
)

// vtxFile is an open Vortex file. It is opened with vortex.Open and not OpenMapped, so that
// every read goes through the counting reader.
type vtxFile struct {
	f    *vortex.File
	fh   *os.File
	cr   *countingReader
	cols []column
	size int64
}

func openVortex(path string) (*vtxFile, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := fh.Stat()
	if err != nil {
		_ = fh.Close()
		return nil, err
	}
	cr := &countingReader{r: fh}
	f, err := vortex.Open(cr, st.Size())
	if err != nil {
		_ = fh.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	v := &vtxFile{f: f, fh: fh, cr: cr, size: st.Size()}
	for _, fl := range f.Schema().Fields() {
		v.cols = append(v.cols, column{name: fl.Name, typ: fl.Type, why: vortexWhy(fl.Type)})
	}
	return v, nil
}

// vortexWhy is the reason a Vortex column cannot be read, empty when it can.
func vortexWhy(t vortex.Type) string {
	if why := supported(t); why != "" {
		return why
	}
	if classOf(t) == cDate && t.Unit() != vortex.Day {
		return "a date in " + t.Unit().String() + " is not supported, only in days"
	}
	return ""
}

func (v *vtxFile) columns() []column { return v.cols }
func (v *vtxFile) fileSize() int64   { return v.size }
func (v *vtxFile) bytesRead() int64  { return v.cr.bytes.Load() }
func (v *vtxFile) close() error      { return v.fh.Close() }

// getter returns the cell of row i of a column of a batch, in the form of types.go.
type getter func(i int) any

// cellGetter makes the getter of the column c of a batch, whose type is t.
func cellGetter(c *vortex.Column, t vortex.Type) (getter, error) {
	switch t.Kind() {
	case vortex.Bool:
		return nullable(c, func(i int) any { return c.Bool(i) }), nil
	case vortex.Int8:
		return numGetter(c, func(x int8) int64 { return int64(x) })
	case vortex.Int16:
		return numGetter(c, func(x int16) int64 { return int64(x) })
	case vortex.Int32, vortex.Date:
		return numGetter(c, func(x int32) int64 { return int64(x) })
	case vortex.Int64, vortex.Timestamp:
		return numGetter(c, func(x int64) int64 { return x })
	case vortex.Uint8:
		return numGetter(c, func(x uint8) uint64 { return uint64(x) })
	case vortex.Uint16:
		return numGetter(c, func(x uint16) uint64 { return uint64(x) })
	case vortex.Uint32:
		return numGetter(c, func(x uint32) uint64 { return uint64(x) })
	case vortex.Uint64:
		return numGetter(c, func(x uint64) uint64 { return x })
	case vortex.Float32:
		return numGetter(c, func(x float32) float32 { return x })
	case vortex.Float64:
		return numGetter(c, func(x float64) float64 { return x })
	case vortex.Utf8, vortex.Binary:
		return nullable(c, func(i int) any { return string(c.Bytes(i)) }), nil
	case vortex.KindDecimal:
		return nullable(c, func(i int) any {
			v, _ := c.Decimal(i).Int64() // at most 18 digits, which fit
			return v
		}), nil
	}
	return nil, fmt.Errorf("type %s is not supported", t)
}

func nullable(c *vortex.Column, get getter) getter {
	return func(i int) any {
		if c.Null(i) {
			return nil
		}
		return get(i)
	}
}

func numGetter[T vortex.Number, R any](c *vortex.Column, conv func(T) R) (getter, error) {
	vs, err := vortex.Values[T](c)
	if err != nil {
		return nil, err
	}
	return nullable(c, func(i int) any { return conv(vs[i]) }), nil
}

// touchers read every value of a column of a batch, by kind, and return something of them.
var touchers = map[vortex.Kind]func(c *vortex.Column, n int) (uint64, error){
	vortex.Bool: func(c *vortex.Column, n int) (uint64, error) {
		var sum uint64
		for i := range n {
			if c.Bool(i) {
				sum++
			}
		}
		return sum, nil
	},
	vortex.Int8:      func(c *vortex.Column, _ int) (uint64, error) { return sumOf[int8](c) },
	vortex.Int16:     func(c *vortex.Column, _ int) (uint64, error) { return sumOf[int16](c) },
	vortex.Int32:     func(c *vortex.Column, _ int) (uint64, error) { return sumOf[int32](c) },
	vortex.Date:      func(c *vortex.Column, _ int) (uint64, error) { return sumOf[int32](c) },
	vortex.Int64:     func(c *vortex.Column, _ int) (uint64, error) { return sumOf[int64](c) },
	vortex.Timestamp: func(c *vortex.Column, _ int) (uint64, error) { return sumOf[int64](c) },
	vortex.Uint8:     func(c *vortex.Column, _ int) (uint64, error) { return sumOf[uint8](c) },
	vortex.Uint16:    func(c *vortex.Column, _ int) (uint64, error) { return sumOf[uint16](c) },
	vortex.Uint32:    func(c *vortex.Column, _ int) (uint64, error) { return sumOf[uint32](c) },
	vortex.Uint64:    func(c *vortex.Column, _ int) (uint64, error) { return sumOf[uint64](c) },
	vortex.Float32:   func(c *vortex.Column, _ int) (uint64, error) { return sumOf[float32](c) },
	vortex.Float64:   func(c *vortex.Column, _ int) (uint64, error) { return sumOf[float64](c) },
	vortex.Utf8:      touchBytes,
	vortex.Binary:    touchBytes,
	vortex.KindDecimal: func(c *vortex.Column, n int) (uint64, error) {
		var sum uint64
		for i := range n {
			v, _ := c.Decimal(i).Int64()
			sum += uint64(v)
		}
		return sum, nil
	},
}

func touchBytes(c *vortex.Column, n int) (uint64, error) {
	var sum uint64
	for i := range n {
		sum += uint64(len(c.Bytes(i)))
	}
	return sum, nil
}

func sumOf[T vortex.Number](c *vortex.Column) (uint64, error) {
	vs, err := vortex.Values[T](c)
	if err != nil {
		return 0, err
	}
	var sum uint64
	for _, v := range vs {
		sum += uint64(v)
	}
	return sum, nil
}

// vtxRun is a scan of a Vortex file.
type vtxRun struct {
	v       *vtxFile
	st      *scanStats
	cells   []any
	getters []getter
	spec    scanSpec
	kept    int
}

// scan reads the rows that meet the filter, the columns of spec.ret.
func (v *vtxFile) scan(spec scanSpec, st *scanStats) error {
	var vs vortex.ScanStats
	q := vortex.Query{Stats: &vs}
	if len(spec.w) > 0 {
		q.Filter = spec.w.expr(v.cols)
	}
	names := make([]string, len(spec.ret))
	for i, c := range spec.ret {
		names[i] = v.cols[c].name
	}
	defer func() {
		st.chunks, st.chunksSkipped, st.rowsRead, st.rowsKept = vs.Chunks, vs.ChunksSkipped, vs.RowsRead, vs.RowsKept
	}()
	r := &vtxRun{v: v, spec: spec, st: st, cells: make([]any, len(spec.ret)), getters: make([]getter, len(spec.ret))}
	for b, err := range v.f.Scan(context.Background(), q, names...) {
		if err != nil {
			return err
		}
		if done, err := r.batch(b); err != nil || done {
			return err
		}
	}
	return nil
}

// batch handles the rows of a batch, and reports whether the limit was reached.
func (r *vtxRun) batch(b *vortex.Batch) (bool, error) {
	n := b.Len()
	if r.spec.limit > 0 {
		n = min(n, r.spec.limit-r.kept)
	}
	for k, c := range r.spec.ret {
		col, t := b.Col(k), r.v.cols[c].typ
		if r.spec.emit == nil {
			s, err := touchers[t.Kind()](col, b.Len())
			if err != nil {
				return false, err
			}
			r.st.sink += s
			continue
		}
		g, err := cellGetter(col, t)
		if err != nil {
			return false, err
		}
		r.getters[k] = g
	}
	for i := 0; r.spec.emit != nil && i < n; i++ {
		for k, g := range r.getters {
			r.cells[k] = g(i)
		}
		if err := r.spec.emit(r.cells); err != nil {
			return false, err
		}
	}
	r.kept += n
	return r.spec.limit > 0 && r.kept >= r.spec.limit, nil
}
