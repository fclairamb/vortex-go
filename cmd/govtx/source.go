package main

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// source is a file the command can read, Parquet or Vortex.
type source interface {
	columns() []column
	fileSize() int64
	// bytesRead is the bytes that the reads of the file have asked of the disk so far.
	bytesRead() int64
	scan(spec scanSpec, st *scanStats) error
	close() error
}

// scanSpec is what a scan reads.
type scanSpec struct {
	// emit gets each row kept, as cells (see types.go): the slice is reused. A nil emit
	// touches every value of the rows kept and builds nothing, which is what compare times.
	emit  func(cells []any) error
	ret   []int // the columns returned, by index in the schema
	w     where
	limit int // 0 keeps every row
}

// scanStats is what a scan did.
type scanStats struct {
	elapsed time.Duration
	bytes   int64
	alloc   uint64
	// rowsRead are the rows that were decoded to be filtered or returned, rowsKept the rows
	// that meet the filter.
	rowsRead, rowsKept int64
	// Vortex: the flat segments read or skipped.
	chunks, chunksSkipped int
	// Parquet: the row groups and the pages of the columns read.
	groups, groupsSkipped int
	pages, pagesSkipped   int
	sink                  uint64 // what touching the values gave: it keeps them from being dropped
}

// format of a file, from its extension.
const (
	fmtParquet = "parquet"
	fmtVortex  = "vortex"
)

func formatOf(path string) (string, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".parquet":
		return fmtParquet, nil
	case ".vortex":
		return fmtVortex, nil
	}
	return "", fmt.Errorf("%s: unknown format, the extension must be .parquet or .vortex", path)
}

// openSource opens a file of either format, from its extension.
func openSource(path string) (source, error) {
	f, err := formatOf(path)
	if err != nil {
		return nil, err
	}
	if f == fmtParquet {
		return openParquet(path)
	}
	return openVortex(path)
}

// plan resolves the columns and the filter of a scan against the schema of a file.
func plan(src source, columns []string, cond string, limit int) (scanSpec, error) {
	cols := src.columns()
	spec := scanSpec{limit: limit}
	for _, name := range columns {
		i := slices.IndexFunc(cols, func(c column) bool { return c.name == name })
		if i < 0 {
			return spec, fmt.Errorf("unknown column %q", name)
		}
		spec.ret = append(spec.ret, i)
	}
	if len(columns) == 0 {
		for i := range cols {
			spec.ret = append(spec.ret, i)
		}
	}
	for _, i := range spec.ret {
		if why := cols[i].why; why != "" {
			return spec, fmt.Errorf("column %q: %s", cols[i].name, why)
		}
	}
	if cond != "" {
		w, err := parseWhere(cond, cols)
		if err != nil {
			return spec, err
		}
		spec.w = w
	}
	return spec, nil
}

// measure runs a scan and fills the time, the bytes read and the memory allocated.
func measure(src source, spec scanSpec) (scanStats, error) {
	var st scanStats
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	b0, t0 := src.bytesRead(), time.Now()
	err := src.scan(spec, &st)
	st.elapsed = time.Since(t0)
	runtime.ReadMemStats(&after)
	st.bytes = src.bytesRead() - b0
	st.alloc = after.TotalAlloc - before.TotalAlloc
	return st, err
}

// add sums the counters of another scan of the same file into st: the ones of the row groups
// of a parallel scan. The time, the bytes and the memory are measured on the whole.
func (st *scanStats) add(o *scanStats) {
	st.rowsRead += o.rowsRead
	st.rowsKept += o.rowsKept
	st.groups += o.groups
	st.groupsSkipped += o.groupsSkipped
	st.pages += o.pages
	st.pagesSkipped += o.pagesSkipped
	st.sink += o.sink
}
