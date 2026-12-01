package vortex

import (
	"github.com/fclairamb/vortex-go/internal/array"
)

// LayoutNode describes a node of the layout tree of a file: how its rows are stored. It is a
// copy, read-only for the caller.
type LayoutNode struct {
	// ID is the identifier of the layout: "vortex.struct", "vortex.chunked", "vortex.flat",
	// "vortex.zoned", "vortex.dict"...
	ID string
	// Name is what the node is for its parent: the field of a struct layout, "data" or
	// "zones" for a zoned layout, "values" or "codes" for a dictionary, "validity" for the
	// validity of a nullable struct. It is empty for the root and the chunks of a chunked
	// layout.
	Name string
	// Encoding is the identifier of the encoding of the root array of a flat layout
	// ("vortex.bitpacked", "vortex.fsst"...), and is empty for another one.
	Encoding string
	// Children are the nodes below, in the order of the file.
	Children []*LayoutNode
	// Rows is the number of rows of the node.
	Rows int64
	// Offset and Bytes locate the segment of a flat layout, and are 0 for another one.
	Offset, Bytes int64
}

// Layout returns a copy of the layout tree of the file. For a flat layout it reads the end of
// its segment, the description of the array, and not its data: the error is the one of that
// read.
func (f *File) Layout() (*LayoutNode, error) {
	return f.describe(f.layout, "", arrayType(f.schema.root))
}

// The names of the children of a layout, by layout identifier.
var childNames = map[string][]string{
	layoutZoned: {"data", "zones"},
	layoutStats: {"data", "zones"},
	layoutDict:  {"values", "codes"},
}

func (f *File) describe(l *layoutNode, name string, t array.DType) (*LayoutNode, error) {
	id := f.layoutEncodings[l.encoding]
	n := &LayoutNode{ID: id, Name: name, Rows: int64(l.rowCount)}
	if id == layoutFlat && len(l.segments) == 1 {
		s := f.segments[l.segments[0]]
		n.Offset, n.Bytes = int64(s.Offset), int64(s.Length)
		var err error
		if n.Encoding, err = f.rootEncoding(s.Offset, int64(s.Length)); err != nil {
			return nil, err
		}
	}
	for i, c := range l.children {
		cname, ct := "", t
		switch {
		case id == layoutStruct && t.Kind == array.Struct:
			first := 0
			if t.Nullable {
				first = 1
			}
			cname, ct = "validity", array.DType{Kind: array.Bool}
			if k := i - first; k >= 0 && k < len(t.Fields) {
				cname, ct = t.Fields[k].Name, t.Fields[k].Type
			}
		case childNames[id] != nil && i < len(childNames[id]):
			cname = childNames[id][i]
		}
		k, err := f.describe(c, cname, ct)
		if err != nil {
			return nil, err
		}
		n.Children = append(n.Children, k)
	}
	return n, nil
}

// rootEncoding reads the encoding of the array of the segment at off, of size bytes.
func (f *File) rootEncoding(off uint64, size int64) (string, error) {
	var last [4]byte
	if size < 4 {
		return "", corrupt(int64(off), "segment of %d bytes has no flatbuffer length", size)
	}
	if err := readFull(f.r, last[:], int64(off)+size-4); err != nil {
		return "", err
	}
	n := int64(array.TailLen(last[:]))
	if n > size {
		return "", corrupt(int64(off), "flatbuffer of %d bytes in a segment of %d", n-4, size)
	}
	tail := make([]byte, n)
	if err := readFull(f.r, tail, int64(off)+size-n); err != nil {
		return "", err
	}
	id, err := array.RootEncoding(tail, f.arrayEncodings)
	if err != nil {
		return "", wrapCorrupt("array", off, err)
	}
	return id, nil
}
