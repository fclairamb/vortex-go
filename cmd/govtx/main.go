// Command govtx inspects, converts, scans and compares Vortex and Parquet files. It is a
// tool of its own, built on the vortex-go library: it is not the official `vx`.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

const usage = `govtx looks into Vortex and Parquet files. It is not the official vx tool.

Usage:
  govtx info    <file.vortex>                 size, schema, layout tree, bytes per column (alias: inspect)
  govtx convert <in> <out>                    .parquet to .vortex, or .vortex to .parquet
  govtx scan    <file> [--columns a,b] [--where "a > 1 and b = 'x'"] [--format csv|json] [--limit N] [--stats]
  govtx compare <a.parquet> <b.vortex> [--columns a,b] [--where "..."] [--runs N]

The format of a file is its extension.`

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintln(os.Stderr, "govtx:", err)
		}
		os.Exit(1)
	}
}

// run is main, with the arguments and the outputs given.
func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return errors.New("no command")
	}
	switch args[0] {
	case "info", "inspect":
		return runInfo(args[1:], stdout, stderr)
	case "convert":
		return runConvert(args[1:], stdout, stderr)
	case "scan":
		return runScan(args[1:], stdout, stderr)
	case "compare":
		return runCompare(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		_, err := fmt.Fprintln(stdout, usage)
		return err
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return fmt.Errorf("unknown command %q", args[0])
}

// parseArgs parses the flags of fs and returns the other arguments: the flags may come
// before, between or after them, which the flag package alone does not allow.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return rest, nil
		}
		rest = append(rest, fs.Arg(0))
		args = fs.Args()[1:]
	}
}
