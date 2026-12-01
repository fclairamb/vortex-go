package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"slices"
	"sync"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/format"

	vortex "github.com/fclairamb/vortex-go"
)

// pqReadBuffer is the read buffer of parquet-go: its default of 4 KiB makes a read call for each
// 4 KiB of a page, which is the cost of a network disk and not of a local one.
const pqReadBuffer = 1 << 20

// pqFile is an open Parquet file.
type pqFile struct {
	f    *parquet.File
	fh   *os.File
	cr   *countingReader
	cols []column
	leaf []int // the leaf column (the column chunk) of each column, -1 for a group
	size int64
}

func openParquet(path string) (*pqFile, error) {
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
	f, err := parquet.OpenFile(cr, st.Size(), parquet.SkipBloomFilters(true), parquet.ReadBufferSize(pqReadBuffer))
	if err != nil {
		_ = fh.Close()
		return nil, fmt.Errorf("%s: not a Parquet file: %w", path, err)
	}
	p := &pqFile{f: f, fh: fh, cr: cr, size: st.Size()}
	for _, c := range f.Root().Columns() {
		col, leaf := pqColumn(c)
		p.cols = append(p.cols, col)
		p.leaf = append(p.leaf, leaf)
	}
	return p, nil
}

func (p *pqFile) columns() []column { return p.cols }
func (p *pqFile) fileSize() int64   { return p.size }
func (p *pqFile) bytesRead() int64  { return p.cr.bytes.Load() }
func (p *pqFile) close() error      { return p.fh.Close() }

// pqColumn maps a column of a Parquet schema to a column of ours, and gives its leaf index.
func pqColumn(c *parquet.Column) (column, int) {
	col := column{name: c.Name()}
	switch {
	case !c.Leaf():
		col.why = "nested columns are not supported"
		return col, -1
	case c.Repeated():
		col.why = "repeated columns are not supported"
		return col, c.Index()
	}
	col.typ, col.why = pqType(c.Type())
	if col.why == "" && c.Optional() {
		col.typ = col.typ.AsNullable()
	}
	return col, c.Index()
}

// pqType maps the type of a Parquet leaf column to a Vortex type, or says why it cannot.
func pqType(t parquet.Type) (vortex.Type, string) {
	var lv format.LogicalTypeValue
	if lt := t.LogicalType(); lt != nil {
		lv = lt.Value
	}
	var out vortex.Type
	ok := false
	switch t.Kind() {
	case parquet.Boolean:
		out, ok = vortex.BoolType(), true
	case parquet.Int32:
		out, ok = pqInt32(lv)
	case parquet.Int64:
		out, ok = pqInt64(lv)
	case parquet.Float:
		out, ok = vortex.Float32Type(), true
	case parquet.Double:
		out, ok = vortex.Float64Type(), true
	case parquet.ByteArray:
		out, ok = pqBytes(lv)
	}
	if !ok {
		return vortex.Type{}, "the Parquet type " + t.String() + " is not supported"
	}
	if d, isDec := lv.(*format.DecimalType); isDec && d.Precision > maxDecimal {
		return vortex.Type{}, fmt.Sprintf("decimal of precision %d is not supported (at most %d)", d.Precision, maxDecimal)
	}
	return out, ""
}

func pqInt32(lv format.LogicalTypeValue) (vortex.Type, bool) {
	switch x := lv.(type) {
	case *format.DateType:
		return vortex.DateType(vortex.Day), true
	case *format.DecimalType:
		return vortex.DecimalOf(int(x.Precision), int(x.Scale)), true
	case *format.IntType:
		return pqInt(x, 32)
	case nil:
		return vortex.Int32Type(), true
	}
	return vortex.Type{}, false
}

func pqInt64(lv format.LogicalTypeValue) (vortex.Type, bool) {
	switch x := lv.(type) {
	case *format.TimestampType:
		zone := ""
		if x.IsAdjustedToUTC {
			zone = "UTC"
		}
		unit, ok := map[string]vortex.Unit{
			"MILLIS": vortex.Millisecond, "MICROS": vortex.Microsecond, "NANOS": vortex.Nanosecond,
		}[x.Unit.Value.String()]
		return vortex.TimestampType(unit, zone), ok
	case *format.DecimalType:
		return vortex.DecimalOf(int(x.Precision), int(x.Scale)), true
	case *format.IntType:
		return pqInt(x, 64)
	case nil:
		return vortex.Int64Type(), true
	}
	return vortex.Type{}, false
}

func pqBytes(lv format.LogicalTypeValue) (vortex.Type, bool) {
	switch lv.(type) {
	case *format.StringType, *format.EnumType, *format.JsonType:
		return vortex.Utf8Type(), true
	case nil:
		return vortex.BinaryType(), true
	}
	return vortex.Type{}, false
}

func pqInt(x *format.IntType, physical int) (vortex.Type, bool) {
	signed := map[int8]vortex.Type{
		8: vortex.Int8Type(), 16: vortex.Int16Type(), 32: vortex.Int32Type(), 64: vortex.Int64Type(),
	}
	unsigned := map[int8]vortex.Type{
		8: vortex.Uint8Type(), 16: vortex.Uint16Type(), 32: vortex.Uint32Type(), 64: vortex.Uint64Type(),
	}
	t, ok := unsigned[x.BitWidth]
	if x.IsSigned {
		t, ok = signed[x.BitWidth]
	}
	return t, ok && int(x.BitWidth) <= physical
}

// norm is the cell of a Parquet value for a column: nil for a null, else the normalized value
// (a float32 stays a float32, see types.go).
func norm(c *column, v parquet.Value) any {
	if v.IsNull() {
		return nil
	}
	switch classOf(c.typ) {
	case cBool:
		return v.Boolean()
	case cInt, cDate, cTimestamp, cDecimal:
		if v.Kind() == parquet.Int32 {
			return int64(v.Int32())
		}
		return v.Int64()
	case cUint:
		if v.Kind() == parquet.Int32 {
			return uint64(uint32(v.Int32()))
		}
		return uint64(v.Int64())
	case cFloat:
		if v.Kind() == parquet.Float {
			return v.Float()
		}
		return v.Double()
	}
	return string(v.ByteArray())
}

// colReader reads the values of a column chunk in order, and can jump to a row. A flat
// column has one value a row, so a row is a value.
type colReader struct {
	pages parquet.Pages
	vals  parquet.ValueReader
	row   int64 // the row of the next value
}

func newColReader(c parquet.ColumnChunk) *colReader { return &colReader{pages: c.Pages()} }

func (r *colReader) close() { _ = r.pages.Close() }

// seek moves to a row: the pages before it are not read.
func (r *colReader) seek(row int64) error {
	if row == r.row {
		return nil
	}
	if err := r.pages.SeekToRow(row); err != nil {
		return err
	}
	r.vals, r.row = nil, row
	return nil
}

// read fills dst with the next values.
func (r *colReader) read(dst []parquet.Value) error {
	for n := 0; n < len(dst); {
		if r.vals == nil {
			p, err := r.pages.ReadPage()
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = io.ErrUnexpectedEOF
				}
				return err
			}
			r.vals = p.Values()
		}
		k, err := r.vals.ReadValues(dst[n:])
		n += k
		r.row += int64(k)
		switch {
		case errors.Is(err, io.EOF):
			r.vals = nil
		case err != nil:
			return err
		case k == 0:
			return io.ErrNoProgress
		}
	}
	return nil
}

// span is a range of rows, the end excluded.
type span [2]int64

// intersect is the rows that are in both lists of spans, each sorted and without overlap.
func intersect(a, b []span) []span {
	var out []span
	for i, j := 0, 0; i < len(a) && j < len(b); {
		lo, hi := max(a[i][0], b[j][0]), min(a[i][1], b[j][1])
		if lo < hi {
			out = append(out, span{lo, hi})
		}
		if a[i][1] < b[j][1] {
			i++
		} else {
			j++
		}
	}
	return out
}

// statBounds are the min and max of a column chunk, from the footer, normalized. They are
// false when the footer has none.
func (p *pqFile) statBounds(g, col int) (lo, hi any, nulls, values int64, ok bool) {
	md := p.f.Metadata().RowGroups[g].Columns[p.leaf[col]].MetaData
	st := md.Statistics
	mn, mx := st.MinValue, st.MaxValue
	if mn == nil || mx == nil {
		// The older fields compare as signed values: right for what is not unsigned.
		if c := classOf(p.cols[col].typ); c == cUint || c == cString || c == cBinary {
			return nil, nil, st.NullCount, md.NumValues, false
		}
		mn, mx = st.Min, st.Max
	}
	if mn == nil || mx == nil {
		return nil, nil, st.NullCount, md.NumValues, false
	}
	kind := parquet.Kind(md.Type)
	return norm(&p.cols[col], kind.Value(mn)), norm(&p.cols[col], kind.Value(mx)), st.NullCount, md.NumValues, true
}

// groupMayMatch reports whether a row group can hold a row that meets the filter, from the
// statistics of its column chunks.
func (p *pqFile) groupMayMatch(g int, w where) bool {
	for _, pr := range w {
		lo, hi, nulls, values, ok := p.statBounds(g, pr.col)
		switch {
		case !ok && values > 0 && nulls == values: // nothing but nulls
			return false
		case !ok:
		case !pr.mayMatch(lo, hi):
			return false
		}
	}
	return true
}

// rowSpans is the rows of a row group that the page indexes of the filter columns do not
// rule out, whole pages at a time. A column without page index rules nothing out.
func (p *pqFile) rowSpans(rg parquet.RowGroup, w where) []span {
	n := rg.NumRows()
	spans := []span{{0, n}}
	for _, pr := range w {
		chunk := rg.ColumnChunks()[p.leaf[pr.col]]
		ci, err := chunk.ColumnIndex()
		if err != nil {
			continue
		}
		oi, err := chunk.OffsetIndex()
		if err != nil || oi.NumPages() != ci.NumPages() {
			continue
		}
		var keep []span
		for i := range ci.NumPages() {
			if ci.NullPage(i) {
				continue
			}
			lo, hi := ci.MinValue(i), ci.MaxValue(i)
			if !lo.IsNull() && !hi.IsNull() && !pr.mayMatch(norm(&p.cols[pr.col], lo), norm(&p.cols[pr.col], hi)) {
				continue
			}
			s := span{oi.FirstRowIndex(i), n}
			if i+1 < oi.NumPages() {
				s[1] = oi.FirstRowIndex(i + 1)
			}
			if k := len(keep) - 1; k >= 0 && keep[k][1] == s[0] {
				keep[k][1] = s[1]
			} else {
				keep = append(keep, s)
			}
		}
		spans = intersect(spans, keep)
	}
	return spans
}

// pagesIn counts the pages of a column chunk, and how many of them hold none of the spans.
func pagesIn(chunk parquet.ColumnChunk, n int64, spans []span) (total, skipped int) {
	oi, err := chunk.OffsetIndex()
	if err != nil {
		return 0, 0
	}
	for i := range oi.NumPages() {
		lo, hi := oi.FirstRowIndex(i), n
		if i+1 < oi.NumPages() {
			hi = oi.FirstRowIndex(i + 1)
		}
		if !slices.ContainsFunc(spans, func(s span) bool { return s[0] < hi && lo < s[1] }) {
			skipped++
		}
		total++
	}
	return total, skipped
}

// The most rows read from the columns at once: a scan that reads the columns of a group in
// parallel takes more, so that the goroutines wait for each other less, and a scan that reads
// the groups in parallel takes less, for the memory of the blocks.
const (
	pqBlockWide   = 65536
	pqBlockNarrow = 8192
)

// pqRun is a scan of a Parquet file, or of some of its row groups.
type pqRun struct {
	p     *pqFile
	st    *scanStats
	cells []any
	// retSlot and predSlot are the places in need of the columns returned and of the ones
	// the predicates read, and match the tests of the predicates on a Parquet value.
	retSlot, predSlot []int
	match             []func(parquet.Value) bool
	need              []int             // the columns read: the ones returned, then the ones only the filter needs
	vals              [][]parquet.Value // the values of the block being read, a slice a column of need
	spec              scanSpec
	block             int
	parallelColumns   bool
}

// slot is the place of a column in need.
func (r *pqRun) slot(col int) int { return slices.Index(r.need, col) }

func (p *pqFile) newRun(spec scanSpec, st *scanStats, wide bool) *pqRun {
	r := &pqRun{p: p, spec: spec, st: st, need: slices.Clone(spec.ret), cells: make([]any, len(spec.ret))}
	r.block, r.parallelColumns = pqBlockNarrow, false
	if wide {
		r.block, r.parallelColumns = pqBlockWide, true
	}
	for _, c := range spec.w.columns() {
		if !slices.Contains(r.need, c) {
			r.need = append(r.need, c)
		}
	}
	for _, c := range spec.ret {
		r.retSlot = append(r.retSlot, r.slot(c))
	}
	for _, pr := range spec.w {
		r.predSlot = append(r.predSlot, r.slot(pr.col))
		r.match = append(r.match, pr.valueMatcher(&p.cols[pr.col]))
	}
	r.vals = make([][]parquet.Value, len(r.need))
	for i := range r.vals {
		r.vals[i] = make([]parquet.Value, r.block)
	}
	return r
}

// scan reads the rows that meet the filter, the columns of spec.ret. The row groups are read
// in order, the columns of a group in parallel, when the rows are handed on or limited: their
// order matters then. A scan that only touches the rows reads the row groups in parallel.
func (p *pqFile) scan(spec scanSpec, st *scanStats) error {
	groups := p.f.RowGroups()
	if spec.emit != nil || spec.limit > 0 || len(groups) < 2 {
		r := p.newRun(spec, st, true)
		for g, rg := range groups {
			done, err := r.group(g, rg)
			if err != nil || done {
				return err
			}
		}
		return nil
	}
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		errs []error
		sem  = make(chan struct{}, runtime.GOMAXPROCS(0))
	)
	for g, rg := range groups {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			var local scanStats
			_, err := p.newRun(spec, &local, false).group(g, rg)
			mu.Lock()
			defer mu.Unlock()
			st.add(&local)
			errs = append(errs, err)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// group reads a row group, and reports whether the limit was reached.
func (r *pqRun) group(g int, rg parquet.RowGroup) (bool, error) {
	r.st.groups++
	skip := !r.p.groupMayMatch(g, r.spec.w)
	var spans []span
	if !skip {
		spans = r.p.rowSpans(rg, r.spec.w)
	}
	for _, c := range r.need {
		t, s := pagesIn(rg.ColumnChunks()[r.p.leaf[c]], rg.NumRows(), spans)
		r.st.pages += t
		r.st.pagesSkipped += s
	}
	if skip {
		r.st.groupsSkipped++
		return false, nil
	}
	if len(spans) == 0 {
		return false, nil
	}
	readers := make([]*colReader, len(r.need))
	for i, c := range r.need {
		readers[i] = newColReader(rg.ColumnChunks()[r.p.leaf[c]])
		defer readers[i].close()
	}
	for _, s := range spans {
		for pos := s[0]; pos < s[1]; pos += int64(r.block) {
			n := int(min(int64(r.block), s[1]-pos))
			if err := r.read(readers, pos, n); err != nil {
				return false, err
			}
			if done, err := r.keep(n); err != nil || done {
				return done, err
			}
		}
	}
	return false, nil
}

// read reads the n values from row pos of every column read, the columns in parallel: parquet-go
// decodes a column on the goroutine that asks, so a scan that does not do this would use one
// core, where the Vortex scan uses all of them.
func (r *pqRun) read(readers []*colReader, pos int64, n int) error {
	errs := make([]error, len(readers))
	var wg sync.WaitGroup
	for i, rd := range readers {
		do := func() {
			if errs[i] = rd.seek(pos); errs[i] != nil {
				return
			}
			if err := rd.read(r.vals[i][:n]); err != nil {
				errs[i] = fmt.Errorf("column %q: %w", r.p.cols[r.need[i]].name, err)
			}
		}
		if r.parallelColumns {
			wg.Go(do)
		} else {
			do()
		}
	}
	wg.Wait()
	r.st.rowsRead += int64(n)
	return errors.Join(errs...)
}

// keep filters the n rows read exactly, and hands the rows that meet the filter on. It reports
// whether the limit was reached.
func (r *pqRun) keep(n int) (bool, error) {
	for i := range n {
		if !r.matches(i) {
			continue
		}
		r.st.rowsKept++
		if r.spec.emit == nil {
			r.st.sink += r.touch(i)
		} else {
			for k, c := range r.spec.ret {
				r.cells[k] = norm(&r.p.cols[c], r.vals[r.retSlot[k]][i])
			}
			if err := r.spec.emit(r.cells); err != nil {
				return false, err
			}
		}
		if r.spec.limit > 0 && r.st.rowsKept >= int64(r.spec.limit) {
			return true, nil
		}
	}
	return false, nil
}

func (r *pqRun) matches(i int) bool {
	for k, m := range r.match {
		if !m(r.vals[r.predSlot[k]][i]) {
			return false
		}
	}
	return true
}

// touch reads every value of a row, and gives something of each that the compiler cannot
// drop.
func (r *pqRun) touch(i int) uint64 {
	var sum uint64
	for _, slot := range r.retSlot {
		v := r.vals[slot][i]
		if v.IsNull() {
			continue
		}
		switch v.Kind() {
		case parquet.Boolean:
			if v.Boolean() {
				sum++
			}
		case parquet.Int32:
			sum += uint64(v.Int32())
		case parquet.Int64:
			sum += uint64(v.Int64())
		case parquet.Float:
			sum += uint64(math.Float32bits(v.Float()))
		case parquet.Double:
			sum += math.Float64bits(v.Double())
		default:
			sum += uint64(len(v.ByteArray()))
		}
	}
	return sum
}

// valueMatcher is the test of the predicate on a Parquet value of the column c, which does not
// allocate: it reads the value as its type and compares it with the literal.
func (p pred) valueMatcher(c *column) func(parquet.Value) bool {
	switch lit := p.lit.(type) {
	case bool:
		return func(v parquet.Value) bool {
			return !v.IsNull() && p.holds(cmpOrdered(btoi(v.Boolean()), btoi(lit)))
		}
	case int64:
		return func(v parquet.Value) bool {
			if v.IsNull() {
				return false
			}
			if v.Kind() == parquet.Int32 {
				return p.holds(cmpOrdered(int64(v.Int32()), lit))
			}
			return p.holds(cmpOrdered(v.Int64(), lit))
		}
	case uint64:
		return func(v parquet.Value) bool {
			if v.IsNull() {
				return false
			}
			if v.Kind() == parquet.Int32 {
				return p.holds(cmpOrdered(uint64(uint32(v.Int32())), lit))
			}
			return p.holds(cmpOrdered(uint64(v.Int64()), lit))
		}
	case float64:
		return func(v parquet.Value) bool {
			if v.IsNull() {
				return false
			}
			if v.Kind() == parquet.Float {
				return p.holds(compareNorm(float64(v.Float()), lit))
			}
			return p.holds(compareNorm(v.Double(), lit))
		}
	case string:
		b := []byte(lit)
		return func(v parquet.Value) bool { return !v.IsNull() && p.holds(bytes.Compare(v.ByteArray(), b)) }
	}
	return func(v parquet.Value) bool { return p.match(norm(c, v)) }
}
