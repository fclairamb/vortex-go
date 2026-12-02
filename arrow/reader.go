package vortexarrow

import (
	"context"
	"fmt"
	"iter"
	"sync/atomic"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"

	vortex "github.com/fclairamb/vortex-go"
)

// ReadOptions are the options of NewRecordReader.
type ReadOptions struct { //nolint:govet // fields in the order of the documentation
	// Query is passed to File.Scan as it is: the filter, the rows and the stats.
	Query vortex.Query
	// Columns is the projection, passed to File.Scan: every column when empty.
	Columns []string
	// Allocator allocates the buffers of the records. Nil is memory.DefaultAllocator.
	Allocator memory.Allocator
	// Types are the options of the type mapping.
	Types TypeOptions
}

// reader is the array.RecordReader of a scan.
type reader struct {
	ctx    context.Context //nolint:containedctx // the reader pulls a scan that runs under it
	schema *arrow.Schema
	alloc  memory.Allocator
	rec    arrow.RecordBatch
	err    error
	next   func() (*vortex.Batch, error, bool) //nolint:revive // the shape of iter.Pull2
	stop   func()
	refs   atomic.Int64
	done   bool
}

// NewRecordReader returns a reader of the records of a scan of f, one record a batch, with the
// Arrow schema of the projected columns. A column that does not exist, or whose type has no
// Arrow equivalent, is an error here, before any read. A record is valid after the next call
// to Next, until it is released: it wraps the buffers of its batch that Arrow can read as
// they are (numbers, dates and times, bitmaps on a byte boundary, decimals stored at Arrow's
// width, UUIDs, strings stored in order) and holds the batch (vortex.Batch.Keep) until its
// last release; the others are built in buffers of the allocator. A record not released keeps
// the memory of its batch from the scan.
//
// The scan runs on the goroutine that calls Next. Release the reader, also when it is not
// read to the end: that stops the scan. The reader is not safe for concurrent use, except
// Retain and Release.
func NewRecordReader(ctx context.Context, f *vortex.File, o ReadOptions) ( //nolint:gocritic // by value, like NewWriter
	array.RecordReader, error) {
	schema, err := projection(f.Schema(), o.Columns, o.Types)
	if err != nil {
		return nil, err
	}
	if o.Allocator == nil {
		o.Allocator = memory.DefaultAllocator
	}
	r := &reader{ctx: ctx, schema: schema, alloc: o.Allocator}
	r.refs.Store(1)
	r.next, r.stop = iter.Pull2(f.Scan(ctx, o.Query, o.Columns...))
	return r, nil
}

// projection returns the Arrow schema of the columns of s, in the order asked, all of them when
// there are none.
func projection(s *vortex.Schema, columns []string, o TypeOptions) (*arrow.Schema, error) {
	if len(columns) == 0 {
		for _, fld := range s.Fields() {
			columns = append(columns, fld.Name)
		}
	}
	fields := make([]arrow.Field, 0, len(columns))
	for _, name := range columns {
		fld, ok := s.Field(name)
		if !ok {
			return nil, fmt.Errorf("vortexarrow: no column %q in the file", name)
		}
		af, err := ToArrowField(name, fld.Type, o)
		if err != nil {
			return nil, err
		}
		fields = append(fields, af)
	}
	return arrow.NewSchema(fields, nil), nil
}

// Schema returns the Arrow schema of the records.
func (r *reader) Schema() *arrow.Schema { return r.schema }

// Retain adds a reference.
func (r *reader) Retain() { r.refs.Add(1) }

// Release drops a reference. The last one releases the current record and stops the scan.
func (r *reader) Release() {
	if r.refs.Add(-1) != 0 {
		return
	}
	r.finish()
	if r.rec != nil {
		r.rec.Release()
		r.rec = nil
	}
}

// finish ends the scan, once.
func (r *reader) finish() {
	if !r.done {
		r.done = true
		r.stop()
	}
}

// Next reads the next batch of the scan into a record. It returns false at the end and on an
// error, which Err returns.
func (r *reader) Next() bool {
	if r.rec != nil {
		r.rec.Release()
		r.rec = nil
	}
	if r.done {
		return false
	}
	if r.err = r.ctx.Err(); r.err != nil {
		r.finish()
		return false
	}
	b, err, ok := r.next()
	if !ok {
		r.finish()
		return false
	}
	if err == nil {
		r.rec, err = r.record(b)
	}
	if err != nil {
		r.err = err
		r.finish()
		return false
	}
	return true
}

// record makes a record of a batch, which it keeps: the record wraps the buffers of the batch
// that have the layout of Arrow, and the batch is released with the last of them.
func (r *reader) record(b *vortex.Batch) (arrow.RecordBatch, error) {
	sh := newShare(b.Keep())
	defer sh.done() // the reference of the build: the batch goes now when nothing wraps it
	cols := make([]arrow.Array, 0, r.schema.NumFields())
	defer func() {
		for _, c := range cols {
			c.Release()
		}
	}()
	for i, f := range r.schema.Fields() {
		d, err := convert(r.alloc, sh, b.Col(i), f.Type, sel{n: b.Len()})
		if err != nil {
			return nil, fmt.Errorf("column %q: %w", f.Name, err)
		}
		cols = append(cols, array.MakeFromData(d))
		d.Release()
	}
	return array.NewRecordBatch(r.schema, cols, int64(b.Len())), nil
}

// RecordBatch returns the current record, valid until the next call to Next.
func (r *reader) RecordBatch() arrow.RecordBatch { return r.rec }

// Record returns the current record.
//
// Deprecated: use RecordBatch.
func (r *reader) Record() arrow.RecordBatch { return r.rec }

// Err returns the error that ended the reading, nil at the end of the scan.
func (r *reader) Err() error { return r.err }

// ReadTable reads every record of the scan into a table, for tests and small files.
func ReadTable(ctx context.Context, f *vortex.File, o ReadOptions) ( //nolint:gocritic // by value, like NewRecordReader
	arrow.Table, error) {
	r, err := NewRecordReader(ctx, f, o)
	if err != nil {
		return nil, err
	}
	defer r.Release()
	var recs []arrow.RecordBatch
	defer func() {
		for _, rec := range recs {
			rec.Release()
		}
	}()
	for r.Next() {
		rec := r.RecordBatch()
		rec.Retain()
		recs = append(recs, rec)
	}
	if r.Err() != nil {
		return nil, r.Err()
	}
	return array.NewTableFromRecords(r.Schema(), recs), nil
}
