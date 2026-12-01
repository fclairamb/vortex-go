package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	vortex "github.com/fclairamb/vortex-go"
)

func runInfo(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("info", flag.ContinueOnError)
	fs.SetOutput(stderr)
	maxKids := fs.Int("max-children", 16, "children of a node shown, the others are summed (0 shows all)")
	fs.Usage = func() { _, _ = fmt.Fprintln(stderr, "usage: govtx info <file.vortex> [flags]"); fs.PrintDefaults() }
	files, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(files) != 1 {
		fs.Usage()
		return fmt.Errorf("info takes one file, %d given", len(files))
	}
	path := files[0]
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return err
	}
	f, err := vortex.Open(fh, st.Size())
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	root, err := f.Layout()
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	printInfo(stdout, path, st.Size(), f, root, *maxKids)
	return nil
}

// printInfo prints everything about a file.
func printInfo(w io.Writer, path string, size int64, f *vortex.File, root *vortex.LayoutNode, maxKids int) {
	_, _ = fmt.Fprintf(w, "file:  %s\nsize:  %d bytes (%s)\nrows:  %d\n\n", path, size, human(size), f.NumRows())
	_, _ = fmt.Fprintln(w, "schema:")
	for _, fl := range f.Schema().Fields() {
		null := ""
		if fl.Type.Nullable() {
			null = " (nullable)"
		}
		_, _ = fmt.Fprintf(w, "  %-24s %s%s\n", fl.Name, strings.TrimSuffix(fl.Type.String(), "?"), null)
	}
	_, _ = fmt.Fprintln(w, "\nmetadata:")
	for _, k := range f.MetadataKeys() {
		v, _, _ := f.Metadata(k)
		_, _ = fmt.Fprintf(w, "  %s (%d bytes)\n", k, len(v))
	}
	if len(f.MetadataKeys()) == 0 {
		_, _ = fmt.Fprintln(w, "  none")
	}
	_, _ = fmt.Fprintln(w, "\nlayout:")
	printNode(w, root, 1, maxKids)
	_, _ = fmt.Fprintln(w, "\ncolumns (bytes of the segments):")
	var sum int64
	for _, c := range root.Children {
		n := segmentBytes(c)
		sum += n
		_, _ = fmt.Fprintf(w, "  %-24s %12d  %5.1f%%\n", c.Name, n, 100*float64(n)/float64(size))
	}
	other := size - sum
	_, _ = fmt.Fprintf(w, "  %-24s %12d  %5.1f%%\n", "(footer and the rest)", other, 100*float64(other)/float64(size))
}

// segmentBytes is the bytes of the segments under a node.
func segmentBytes(n *vortex.LayoutNode) int64 {
	total := n.Bytes
	for _, c := range n.Children {
		total += segmentBytes(c)
	}
	return total
}

// printNode prints a layout node and the ones under it, indented. A node with more than max
// children shows the first max and sums the others.
func printNode(w io.Writer, n *vortex.LayoutNode, depth, max int) {
	pad := strings.Repeat("  ", depth)
	name := ""
	if n.Name != "" {
		name = n.Name + ": "
	}
	if n.ID == "vortex.flat" {
		_, _ = fmt.Fprintf(w, "%s%s%s rows=%d bytes=%d encoding=%s\n", pad, name, n.ID, n.Rows, n.Bytes, n.Encoding)
		return
	}
	_, _ = fmt.Fprintf(w, "%s%s%s rows=%d bytes=%d\n", pad, name, n.ID, n.Rows, segmentBytes(n))
	for i, c := range n.Children {
		if max > 0 && i == max {
			var rows, bytes int64
			for _, r := range n.Children[i:] {
				rows += r.Rows
				bytes += segmentBytes(r)
			}
			_, _ = fmt.Fprintf(w, "%s  ... %d more nodes, rows=%d bytes=%d\n", pad, len(n.Children)-i, rows, bytes)
			return
		}
		printNode(w, c, depth+1, max)
	}
}
