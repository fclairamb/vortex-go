package main

import (
	"bufio"
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
)

// scanFlags are the flags of scan.
type scanFlags struct {
	columns, where, format string
	limit                  int
	stats                  bool
}

func runScan(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var fl scanFlags
	fs.StringVar(&fl.columns, "columns", "", "the columns to return, separated by commas (default all)")
	fs.StringVar(&fl.where, "where", "", `a filter: col OP literal [and col OP literal]..., OP in = != < <= > >=`)
	fs.StringVar(&fl.format, "format", "csv", "csv or json (one object a line)")
	fs.IntVar(&fl.limit, "limit", 0, "stop after this many rows (default all)")
	fs.BoolVar(&fl.stats, "stats", false, "print on stderr what the scan read and skipped")
	fs.Usage = func() { _, _ = fmt.Fprintln(stderr, "usage: govtx scan <file> [flags]"); fs.PrintDefaults() }
	files, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(files) != 1 {
		fs.Usage()
		return fmt.Errorf("scan takes one file, %d given", len(files))
	}
	if fl.format != "csv" && fl.format != "json" {
		return fmt.Errorf("unknown format %q, expected csv or json", fl.format)
	}
	if fl.limit < 0 {
		return fmt.Errorf("--limit %d is negative", fl.limit)
	}
	return scanFile(files[0], &fl, stdout, stderr)
}

// scanFile prints the rows asked for.
func scanFile(path string, fl *scanFlags, stdout, stderr io.Writer) error {
	src, err := openSource(path)
	if err != nil {
		return err
	}
	defer src.close()
	spec, err := plan(src, splitColumns(fl.columns), fl.where, fl.limit)
	if err != nil {
		return err
	}
	out := bufio.NewWriter(stdout)
	sink := newSink(fl.format, out, src.columns(), spec.ret)
	if err := sink.header(); err != nil {
		return err
	}
	spec.emit = sink.row
	st, err := measure(src, spec)
	if err != nil {
		return err
	}
	if err := sink.close(); err != nil {
		return err
	}
	if err := out.Flush(); err != nil {
		return err
	}
	if fl.stats {
		printStats(stderr, src, &st)
	}
	return nil
}

// splitColumns cuts the list of --columns.
func splitColumns(list string) []string {
	if list == "" {
		return nil
	}
	return strings.Split(list, ",")
}

// sink prints the rows of a scan.
type sink struct {
	csv    *csv.Writer
	out    *bufio.Writer
	cols   []column
	record []string
	line   []byte
	json   bool
}

func newSink(format string, out *bufio.Writer, all []column, ret []int) *sink {
	s := &sink{out: out, json: format == "json"}
	for _, i := range ret {
		s.cols = append(s.cols, all[i])
	}
	if !s.json {
		s.csv = csv.NewWriter(out)
		s.record = make([]string, len(s.cols))
	}
	return s
}

func (s *sink) header() error {
	if s.json {
		return nil
	}
	for i, c := range s.cols {
		s.record[i] = c.name
	}
	return s.csv.Write(s.record)
}

func (s *sink) row(cells []any) error {
	if !s.json {
		for i, v := range cells {
			s.record[i] = cellText(s.cols[i].typ, v)
		}
		return s.csv.Write(s.record)
	}
	s.line = append(s.line[:0], '{')
	for i, v := range cells {
		if i > 0 {
			s.line = append(s.line, ',')
		}
		s.line = append(s.line, jsonString(s.cols[i].name)...)
		s.line = append(s.line, ':')
		if v == nil {
			s.line = append(s.line, "null"...)
		} else {
			s.line = append(s.line, cellJSON(s.cols[i].typ, v)...)
		}
	}
	s.line = append(s.line, "}\n"...)
	_, err := s.out.Write(s.line)
	return err
}

func (s *sink) close() error {
	if s.json {
		return nil
	}
	s.csv.Flush()
	return s.csv.Error()
}

// printStats prints what a scan did.
func printStats(w io.Writer, src source, st *scanStats) {
	_, _ = fmt.Fprintf(w, "time:        %s\n", st.elapsed.Round(time.Microsecond))
	share := 100 * float64(st.bytes) / float64(max(src.fileSize(), 1))
	_, _ = fmt.Fprintf(w, "bytes read:  %s of %s (%.1f%%)\n", human(st.bytes), human(src.fileSize()), share)
	if st.chunks > 0 {
		_, _ = fmt.Fprintf(w, "chunks:      %d seen, %d skipped\n", st.chunks, st.chunksSkipped)
	}
	if st.groups > 0 {
		_, _ = fmt.Fprintf(w, "row groups:  %d seen, %d skipped\n", st.groups, st.groupsSkipped)
		_, _ = fmt.Fprintf(w, "pages:       %d seen, %d skipped\n", st.pages, st.pagesSkipped)
	}
	_, _ = fmt.Fprintf(w, "rows:        %d read, %d kept\n", st.rowsRead, st.rowsKept)
	_, _ = fmt.Fprintf(w, "allocated:   %s\n", human(int64(st.alloc)))
}

// human prints a number of bytes.
func human(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGT"[exp])
}
