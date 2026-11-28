package vortex

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/fclairamb/vortex-go/internal/array"
	"github.com/fclairamb/vortex-go/internal/edition"
)

// reader yields the rows of a layout, in order.
type reader interface {
	// avail is the number of rows take can return now, without crossing the boundary of a
	// chunk or of a segment. It is 0 once every row has been read.
	avail() int
	// take returns the next n rows, n being at most avail().
	take(n int) (*array.Array, error)
	// skip drops the next n rows, n being at most avail(), without reading what only they need.
	skip(n int)
	// units appends the flats under the reader to out, with the row of the file they start
	// at, the reader starting at row base. It returns the rows of the reader.
	units(base int, out *[]*unit) int
}

// selReader is a reader that can decode some rows of its next rows only.
type selReader interface {
	// takeSel returns the rows sel, in increasing order, of the next n rows, and moves past
	// the n rows. It is not ok when the reader has no such path for these rows: nothing is
	// read then, and the caller takes the n rows.
	takeSel(n int, sel []int) (*array.Array, bool, error)
}

// takeSel is r.takeSel when r is a selReader, and not ok otherwise.
func takeSel(r reader, n int, sel []int) (*array.Array, bool, error) {
	if s, ok := r.(selReader); ok {
		return s.takeSel(n, sel)
	}
	return nil, false, nil
}

// newReader makes the reader of the rows lo to hi (excluded) of a layout whose rows have
// type t. Only what these rows need is read: a chunk outside the range is never touched.
func (f *File) newReader(l *layoutNode, t array.DType, opt array.Options, path string, lo, hi int) (reader, error) {
	if lo < 0 || hi < lo || uint64(hi) > l.rowCount {
		return nil, badLayout("rows %d to %d of a layout of %d rows", lo, hi, l.rowCount)
	}
	id := f.layoutEncodings[l.encoding]
	edition.Met(edition.KindLayout, id)
	mk, ok := f.readers[id]
	if !ok {
		return nil, fmt.Errorf("vortex: unsupported layout %q at column %q: %w", id, path, errors.ErrUnsupported)
	}
	return mk(f, l, t, opt, path, lo, hi)
}

// layoutMaker builds the reader of one kind of layout.
type layoutMaker func(f *File, l *layoutNode, t array.DType, opt array.Options, path string, lo, hi int) (reader, error)

// layoutReaders is the table of the layout readers, by identifier. A function, so that the
// readers can call newReader without an initialization cycle.
var layoutReaders = sync.OnceValue(func() map[string]layoutMaker {
	zoned := func(legacy bool) layoutMaker {
		return func(f *File, l *layoutNode, t array.DType, opt array.Options, path string, lo, hi int) (reader, error) {
			return f.newZoned(l, legacy, t, opt, path, lo, hi)
		}
	}
	return map[string]layoutMaker{
		layoutFlat:    (*File).newFlat,
		layoutStruct:  (*File).newStruct,
		layoutChunked: (*File).newChunked,
		layoutZoned:   zoned(false),
		layoutStats:   zoned(true),
		layoutDict:    (*File).newDict,
	}
})

// The identifiers of the layouts the scan looks at.
const (
	layoutFlat    = "vortex.flat"
	layoutStruct  = "vortex.struct"
	layoutChunked = "vortex.chunked"
	layoutZoned   = "vortex.zoned"
	layoutStats   = "vortex.stats"
	layoutDict    = "vortex.dict"
)

// readerLayoutIDs lists the layouts that have a reader.
func readerLayoutIDs() []string {
	return slices.Sorted(maps.Keys(layoutReaders()))
}

var _ = edition.Register(edition.KindLayout, readerLayoutIDs)

// flat is vortex.flat: one segment, no child. Its metadata is ignored.
type flat struct {
	f     *File
	arr   *array.Array
	u     *unit // the unit of the scan, nil when the flat is read on its own
	path  string
	t     array.DType
	opt   array.Options
	sel   *array.Arena // the buffers of the rows takeSel returned last
	slot  array.Array  // the rows take returns
	rows  int          // the rows of the segment
	pos   int
	end   int
	seg   uint32
	whole bool // an encoding of the segment decodes every row or none
}

func (f *File) newFlat(l *layoutNode, t array.DType, opt array.Options, path string, lo, hi int) (reader, error) {
	if len(l.segments) != 1 || len(l.children) != 0 {
		return nil, badLayout("a flat layout has %d segments and %d children, want 1 and 0", len(l.segments), len(l.children))
	}
	if l.rowCount > maxFlatRows {
		return nil, badLayout("a flat layout of %d rows, at most %d", l.rowCount, maxFlatRows)
	}
	return &flat{f: f, t: t, opt: opt, path: path, seg: l.segments[0], rows: int(l.rowCount), pos: lo, end: hi}, nil
}

// maxFlatRows is the most rows of a flat layout. A flat is decoded whole, so its rows bound
// the memory of a scan. The reference writer cuts its chunks at 1 MiB, 8 Mi rows of booleans.
var maxFlatRows uint64 = 1 << 24

// partRatio is the rows of a segment for one row that a scan reads from which the segment is
// not decoded whole: the rows read are decoded, a batch at a time, when its encodings can.
const partRatio = 2

func (r *flat) avail() int { return r.end - r.pos }

func (r *flat) units(base int, out *[]*unit) int {
	if r.pos < r.end {
		r.u = &unit{fl: r, start: base, part: (r.end-r.pos)*partRatio <= r.rows}
		*out = append(*out, r.u)
	}
	return r.end - r.pos
}

func (r *flat) skip(n int) {
	r.pos += n
	r.done()
}

// done hands the unit back once every row has been taken or skipped.
func (r *flat) done() {
	if r.pos == r.end && r.u != nil {
		r.u.ld.retire(r.u)
		r.arr = nil
	}
}

func (r *flat) take(n int) (*array.Array, error) {
	if r.arr == nil && r.u != nil && r.u.part && !r.whole {
		// The scan reads a part of the segment: its rows are decoded without the others.
		if a, ok, err := r.decodeRows(n, nil, true); err != nil || ok {
			return a, err
		}
	}
	if r.arr == nil {
		a, err := r.load()
		if err != nil {
			return nil, err
		}
		r.arr = a
	}
	a := r.arr.SliceInto(&r.slot, r.pos, n)
	r.pos += n
	r.done()
	return a, nil
}

// takeSel decodes the rows kept of a segment that the loader read and did not decode: the
// segment of a column that the filter does not read, when the filter keeps few rows.
func (r *flat) takeSel(n int, sel []int) (*array.Array, bool, error) {
	if r.arr != nil || r.u == nil || r.whole {
		return nil, false, nil
	}
	return r.decodeRows(n, sel, false)
}

// decodeRows decodes the rows sel of the next n rows of the segment, every one of them when
// all is set, and moves past the n rows. It is not ok, and nothing moves, when the segment is
// decoded already, or when one of its encodings decodes every row or none.
func (r *flat) decodeRows(n int, sel []int, all bool) (*array.Array, bool, error) {
	seg, err := r.u.ld.segment(r.u)
	if err != nil || seg == nil {
		r.whole = true // decoded ahead: it is read as the other segments are
		return nil, false, err
	}
	if r.u.open == nil { // the loader could not open the segment
		_, err := array.OpenRows(seg, r.f.arrayEncodings, r.opt)
		return nil, false, r.decodeErr(err)
	}
	if r.sel == nil {
		r.sel = r.opt.Pool.NewArena()
	}
	r.sel.Release() // the rows of the batch before
	// The rows in the segment, in the memory of the batch: none is made for a segment that
	// is decoded already.
	var idx []int
	if all {
		idx = r.sel.Ints(n, false)
		for i := range idx {
			idx[i] = r.pos + i
		}
	} else {
		idx = r.sel.Ints(len(sel), false)
		for k, i := range sel {
			idx[k] = r.pos + i
		}
	}
	a, ok, err := r.u.open.Decode(r.t, r.rows, idx, r.sel)
	if err != nil {
		return nil, false, r.decodeErr(err)
	}
	if r.whole = !ok; ok { // not ok: an encoding under one that decodes some rows does not
		if r.pos += n; r.pos == r.end {
			r.opt.Pool.Retire(r.sel) // the batch is the last one to read them
		}
		r.done()
	}
	return a, ok, nil
}

// load reads and decodes the segment, through the loader of the scan when there is one.
func (r *flat) load() (*array.Array, error) {
	if r.u != nil {
		return r.u.ld.get(r.u)
	}
	// The bytes sit in memory as they are aligned in the file, like the ones of the loader.
	off := int64(r.f.segments[r.seg].Offset)
	buf := r.opt.Arena.Bytes(int(off&7)+r.segLen(), false)[off&7:]
	if err := readFull(r.f.r, buf, off); err != nil {
		return nil, r.ioErr(err)
	}
	return r.decode(buf, r.opt.Arena)
}

func (r *flat) segLen() int { return int(r.f.segments[r.seg].Length) }

// decode decodes the segment, in buf, into buffers of the arena ar.
func (r *flat) decode(buf []byte, ar *array.Arena) (*array.Array, error) {
	opt := r.opt
	opt.Arena = ar
	a, err := array.Decode(buf, r.f.arrayEncodings, r.t, r.rows, opt)
	if err != nil {
		return nil, r.decodeErr(err)
	}
	return a, nil
}

// decodeErr names the column and the segment of an array that could not be decoded.
func (r *flat) decodeErr(err error) error {
	off := r.f.segments[r.seg].Offset
	if errors.Is(err, errors.ErrUnsupported) {
		return fmt.Errorf("vortex: column %q: segment at offset %d: %w", r.path, off, err)
	}
	return fmt.Errorf("%w: column %q: array at offset %d: %w", ErrCorrupt, r.path, off, err)
}

// ioErr names the column and the layout of a failed read, whose offset err gives. The array
// encoding is in the bytes that could not be read.
func (r *flat) ioErr(err error) error {
	return fmt.Errorf("%w, column %q, layout %s", err, r.path, layoutFlat)
}

// structLayout is vortex.struct: the validity when the struct is nullable, then one child
// per field.
type structLayout struct {
	valid  reader
	fields []reader
	t      array.DType
	vbits  array.Bitmap
	slot   array.Array // the rows take returns
	left   int
}

func (f *File) newStruct(l *layoutNode, t array.DType, opt array.Options, path string, lo, hi int) (reader, error) {
	valid, fields, err := f.structParts(l, t, opt, path, lo, hi, nil)
	if err != nil {
		return nil, err
	}
	return &structLayout{t: t, left: hi - lo, valid: valid, fields: fields,
		slot: array.Array{Fields: make([]*array.Array, len(fields))}}, nil
}

func (s *structLayout) units(base int, out *[]*unit) int {
	if s.valid != nil {
		s.valid.units(base, out)
	}
	for _, r := range s.fields {
		r.units(base, out)
	}
	return s.left
}

// structParts makes the readers of the validity (nil when the struct is not nullable) and of
// the fields of a struct layout. A field that want rejects (nil want accepts all) has no
// reader: its entry is nil.
func (f *File) structParts(
	l *layoutNode, t array.DType, opt array.Options, path string, lo, hi int, want []bool,
) (reader, []reader, error) {
	if t.Kind != array.Struct {
		return nil, nil, badLayout("a struct layout for the type %s", t)
	}
	first := 0
	if t.Nullable {
		first = 1
	}
	if len(l.children) != first+len(t.Fields) {
		return nil, nil, badLayout("a struct layout of %d children for %d fields", len(l.children), len(t.Fields))
	}
	for i, c := range l.children {
		if c.rowCount != l.rowCount {
			return nil, nil, badLayout("struct child %d has %d rows, its parent %d", i, c.rowCount, l.rowCount)
		}
	}
	var valid reader
	var err error
	if first == 1 {
		if valid, err = f.newReader(l.children[0], array.DType{Kind: array.Bool}, opt, "", lo, hi); err != nil {
			return nil, nil, err
		}
	}
	fields := make([]reader, len(t.Fields))
	for i, ft := range t.Fields {
		if want != nil && !want[i] {
			continue
		}
		fp := ft.Name
		if path != "" {
			fp = path + "." + ft.Name
		}
		r, err := f.newReader(l.children[first+i], ft.Type, opt, fp, lo, hi)
		if err != nil {
			return nil, nil, err
		}
		if opt.Tolerate != nil {
			r = &tolerant{reader: r, path: fp, t: ft.Type, tolerate: opt.Tolerate, left: hi - lo}
		}
		fields[i] = r
	}
	return valid, fields, nil
}

func (s *structLayout) avail() int {
	n := s.left
	if s.valid != nil {
		n = min(n, s.valid.avail())
	}
	for _, r := range s.fields {
		n = min(n, r.avail())
	}
	return n
}

func (s *structLayout) skip(n int) {
	if s.valid != nil {
		s.valid.skip(n)
	}
	for _, r := range s.fields {
		r.skip(n)
	}
	s.left -= n
}

func (s *structLayout) take(n int) (*array.Array, error) {
	a := &s.slot
	*a = array.Array{Type: s.t, Len: n, Fields: a.Fields}
	if s.valid != nil {
		v, err := s.valid.take(n)
		if err != nil {
			return nil, err
		}
		s.vbits = v.Bits
		a.Validity = &s.vbits
	}
	for i, r := range s.fields {
		f, err := r.take(n)
		if err != nil {
			return nil, err
		}
		a.Fields[i] = f
	}
	s.left -= n
	return a, nil
}

// chunked is vortex.chunked: row chunks of the same type. Only the chunks that overlap the
// range have a reader.
type chunked struct {
	chunks []reader
	i      int
}

func (f *File) newChunked(l *layoutNode, t array.DType, opt array.Options, path string, lo, hi int) (reader, error) {
	var total uint64
	c := &chunked{}
	for _, k := range l.children {
		start := total
		if total += k.rowCount; total < k.rowCount {
			return nil, badLayout("chunked row counts overflow")
		}
		from, to := max(uint64(lo), start), min(uint64(hi), total)
		if from >= to {
			continue
		}
		r, err := f.newReader(k, t, opt, path, int(from-start), int(to-start))
		if err != nil {
			return nil, err
		}
		c.chunks = append(c.chunks, r)
	}
	if total != l.rowCount {
		return nil, badLayout("chunked children have %d rows, their parent %d", total, l.rowCount)
	}
	return c, nil
}

func (c *chunked) avail() int {
	for ; c.i < len(c.chunks); c.i++ {
		if n := c.chunks[c.i].avail(); n > 0 {
			return n
		}
	}
	return 0
}

func (c *chunked) units(base int, out *[]*unit) int {
	start := base
	for _, k := range c.chunks {
		base += k.units(base, out)
	}
	return base - start
}

func (c *chunked) skip(n int) { c.chunks[c.i].skip(n) }

func (c *chunked) take(n int) (*array.Array, error) { return c.chunks[c.i].take(n) }

func (c *chunked) takeSel(n int, sel []int) (*array.Array, bool, error) {
	return takeSel(c.chunks[c.i], n, sel)
}

// tolerant is a field of a struct layout that Options.Tolerate may skip: when its rows fail
// with an unsupported encoding and the option accepts it, they are an array with Skipped set.
// Tests use it, a scan never does.
type tolerant struct {
	reader
	skipped  error
	tolerate func(path string, err error) bool
	path     string
	t        array.DType
	left     int
}

func (r *tolerant) avail() int {
	if r.skipped != nil {
		return r.left
	}
	return r.reader.avail()
}

func (r *tolerant) skip(n int) {
	if r.skipped == nil {
		r.reader.skip(n)
	}
	r.left -= n
}

func (r *tolerant) take(n int) (*array.Array, error) {
	if r.skipped == nil {
		a, err := r.reader.take(n)
		if err == nil || !errors.Is(err, errors.ErrUnsupported) || !r.tolerate(r.path, err) {
			r.left -= n
			return a, err
		}
		r.skipped = err
	}
	r.left -= n
	return &array.Array{Type: r.t, Len: n, Skipped: r.skipped}, nil
}

// badLayout reports a layout tree that does not fit the schema or itself.
func badLayout(format string, args ...any) error {
	return fmt.Errorf("%w: layout: %s", ErrCorrupt, fmt.Sprintf(format, args...))
}
