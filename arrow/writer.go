package vortexarrow

import (
	"fmt"
	"io"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"

	vortex "github.com/fclairamb/vortex-go"
)

// Writer writes Arrow records into a Vortex file. The Arrow schema metadata is not written: use
// WriteOptions.Metadata or SetMetadata. It is not safe for concurrent use.
type Writer struct {
	w      *vortex.Writer
	schema *arrow.Schema
	err    error // the error that closed the writer for writing, if it is not the core's
	conv   converter
	closed bool
}

// NewWriter returns a Writer of a file with the Vortex schema of s (see FromArrowSchema). A
// field with no Vortex equivalent is an error that names it. Nothing is written until the first
// Write or Close.
func NewWriter(w io.Writer, s *arrow.Schema, o vortex.WriteOptions) (*Writer, error) {
	vs, err := FromArrowSchema(s)
	if err != nil {
		return nil, err
	}
	return &Writer{w: vortex.NewWriter(w, vs, o), schema: s}, nil
}

// Write adds the rows of a record. Its schema must be the one of the Writer, metadata aside:
// the error names the first field that differs. A null in a field the schema declares
// non-nullable is an error that names the field and the row, Arrow allows it in the buffers and
// Vortex does not. The values are given to the core writer as views of the Arrow buffers where
// the layouts agree, which keeps none of them when Write returns. After an error, the writer is
// closed for writing, and Close returns that error.
func (w *Writer) Write(rec arrow.RecordBatch) error {
	switch {
	case w.err != nil:
		return w.err
	case w.closed:
		return vortex.ErrWriterClosed
	}
	if err := sameSchema(w.schema, rec.Schema()); err != nil {
		w.err = err
		return err
	}
	defer w.conv.reset()
	n := int(rec.NumRows())
	cols := make([]vortex.Data, rec.NumCols())
	for i, f := range w.schema.Fields() {
		d, err := w.conv.data(f.Name, rec.Column(i), f.Nullable, &wsel{n: n})
		if err != nil {
			w.err = err
			return err
		}
		cols[i] = d
	}
	if err := w.w.Write(cols...); err != nil {
		w.err = err
		return err
	}
	return nil
}

// SetMetadata adds an entry to the user metadata of the file, see vortex.Writer.SetMetadata.
func (w *Writer) SetMetadata(key string, value []byte) error {
	return w.w.SetMetadata(key, value)
}

// Close writes the footer, see vortex.Writer.Close. It does not close the io.Writer. After an
// error of Write it returns that error.
func (w *Writer) Close() error {
	w.closed = true
	if w.err != nil {
		return w.err
	}
	return w.w.Close()
}

// WriteRecords writes every record of r, then closes the writer (not w). It does not release r.
func WriteRecords(w io.Writer, r array.RecordReader, o vortex.WriteOptions) error {
	vw, err := NewWriter(w, r.Schema(), o)
	if err != nil {
		return err
	}
	for r.Next() {
		if err := vw.Write(r.RecordBatch()); err != nil {
			return err
		}
	}
	if err := r.Err(); err != nil {
		return err
	}
	return vw.Close()
}

// sameSchema returns an error that names the first field of got that differs from want. The
// metadata is ignored.
func sameSchema(want, got *arrow.Schema) error {
	if want.NumFields() != got.NumFields() {
		return fmt.Errorf("vortexarrow: the record has %d fields, the writer %d", got.NumFields(), want.NumFields())
	}
	for i, wf := range want.Fields() {
		gf := got.Field(i)
		if gf.Name != wf.Name || gf.Nullable != wf.Nullable || !arrow.TypeEqual(gf.Type, wf.Type) {
			return fmt.Errorf("vortexarrow: field %q of the record is %s (nullable %v), the writer has %q: %s (nullable %v)",
				gf.Name, gf.Type, gf.Nullable, wf.Name, wf.Type, wf.Nullable)
		}
	}
	return nil
}
