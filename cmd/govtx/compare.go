package main

import (
	"flag"
	"fmt"
	"io"
	"runtime"
	"slices"
	"text/tabwriter"
	"time"
)

func runCompare(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cols := fs.String("columns", "", "the columns to read, separated by commas (default all)")
	cond := fs.String("where", "", `a filter: col OP literal [and col OP literal]...`)
	runs := fs.Int("runs", 5, "timed runs of each side, after one that is not timed")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: govtx compare <a.parquet> <b.vortex> [flags]")
		fs.PrintDefaults()
	}
	files, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(files) != 2 {
		fs.Usage()
		return fmt.Errorf("compare takes two files, %d given", len(files))
	}
	if *runs < 1 {
		return fmt.Errorf("--runs %d: at least one run", *runs)
	}
	var srcs [2]source
	var specs [2]scanSpec
	for i, path := range files {
		if srcs[i], err = openSource(path); err != nil {
			return err
		}
		defer srcs[i].close()
		if specs[i], err = plan(srcs[i], splitColumns(*cols), *cond, 0); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	all, err := timeBoth(files, &srcs, &specs, *runs)
	if err != nil {
		return err
	}
	printComparison(stdout, files, &srcs, &all)
	return nil
}

// timeBoth scans both files alternately, once without timing it, which also checks that both
// keep the same rows, then runs times.
func timeBoth(files []string, srcs *[2]source, specs *[2]scanSpec, runs int) ([2][]scanStats, error) {
	var all [2][]scanStats
	var warm [2]scanStats
	for i := range srcs {
		var err error
		if warm[i], err = measure(srcs[i], specs[i]); err != nil {
			return all, fmt.Errorf("%s: %w", files[i], err)
		}
	}
	if warm[0].rowsKept != warm[1].rowsKept {
		return all, fmt.Errorf("the files do not hold the same rows: %s keeps %d, %s keeps %d",
			files[0], warm[0].rowsKept, files[1], warm[1].rowsKept)
	}
	for range runs {
		for i := range srcs {
			st, err := measure(srcs[i], specs[i])
			if err != nil {
				return all, fmt.Errorf("%s: %w", files[i], err)
			}
			all[i] = append(all[i], st)
		}
	}
	return all, nil
}

// median returns the median of a measure of the runs.
func median[T int64 | uint64 | time.Duration](runs []scanStats, f func(scanStats) T) T {
	v := make([]T, len(runs))
	for i, r := range runs {
		v[i] = f(r)
	}
	slices.Sort(v)
	return v[len(v)/2]
}

func printComparison(w io.Writer, files []string, srcs *[2]source, all *[2][]scanStats) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	row := func(name, x, y string, ratio float64) {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%.2fx\n", name, x, y, ratio)
	}
	elapsed := func(s scanStats) time.Duration { return s.elapsed }
	bytes := func(s scanStats) int64 { return s.bytes }
	alloc := func(s scanStats) uint64 { return s.alloc }
	_, _ = fmt.Fprintf(tw, "\t%s\t%s\tb / a\n", files[0], files[1])
	row("file size", human(srcs[0].fileSize()), human(srcs[1].fileSize()),
		float64(srcs[1].fileSize())/float64(srcs[0].fileSize()))
	ta, tb := median(all[0], elapsed), median(all[1], elapsed)
	row("scan time (median)", ta.Round(time.Microsecond).String(), tb.Round(time.Microsecond).String(),
		ratio(float64(tb), float64(ta)))
	ba, bb := median(all[0], bytes), median(all[1], bytes)
	row("bytes read (median)", human(ba), human(bb), ratio(float64(bb), float64(ba)))
	aa, ab := median(all[0], alloc), median(all[1], alloc)
	row("allocated (median)", human(int64(aa)), human(int64(ab)), ratio(float64(ab), float64(aa)))
	_, _ = fmt.Fprintf(tw, "rows kept\t%d\t%d\t\n", all[0][0].rowsKept, all[1][0].rowsKept)
	_ = tw.Flush()
	_, _ = fmt.Fprintf(w, "\nMeasured warm (the page cache holds the files): median of %d runs after one that is not "+
		"timed, %s/%s, %d CPUs, %s.\n", len(all[0]), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.Version())
}

// ratio is a / b, 0 when b is.
func ratio(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}
