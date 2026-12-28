package array

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/fclairamb/vortex-go/internal/edition"
	"github.com/fclairamb/vortex-go/internal/fbs"
)

// maxDepth bounds the nesting of the array nodes.
const maxDepth = 128

// Options changes how an array is decoded.
type Options struct {
	// Tolerate is asked, for a struct field whose decoding failed with an unsupported
	// encoding, whether to carry on: the field then is an Array with Skipped set. The path
	// is the dotted names of the fields from the root. Tests use it, a scan never does.
	Tolerate func(path string, err error) bool
	// Fetch, when not nil, reads the bytes from to to of the segment where they are in seg,
	// which holds none before: the decoding asks for the ones it reads.
	Fetch func(from, to int) error
	// Pool, when not nil, is where a scan takes the buffers of its arrays from.
	Pool *Pool
	// Arena, when not nil, is where the buffers of the decoded array come from: the array
	// must not be read once the arena is released.
	Arena *Arena
	// MaxRows, when not 0, is the most rows of any node: the rows of a child come from the
	// file (the elements of a list, the codes of a dictionary), and a node that expands
	// without a buffer to bound it (a constant, a sequence) allocates as many.
	MaxRows int
}

type context struct {
	table map[string]Decoder
	opt   Options
	specs []string
	bufs  []buffer
	slab  []Node // the nodes not given out yet
	// rowArrays are the arrays the rows path gives out, kept from one Decode to the next:
	// rowAt counts the ones of the current decode. A segment decoded batch after batch then
	// allocates no array.
	rowArrays []Array
	rowAt     int
}

// Node is a node of the tree of a serialized array, as a decoder sees it.
type Node struct {
	ctx      *context
	path     string
	metadata []byte
	buffers  []uint16
	rowKids  []rowKid // the children opened for the rows path, kept from one Decode to the next
	children fbs.List[fbs.ArrayNode]
	// The node is decoded for the cnt rows from row lo of the array. A decoder that knows how
	// returns these rows, the others return every row of the array (see decodeWith).
	lo, cnt int
	inline  [4]uint16 // where buffers is, for a node of at most 4 buffers
}

// rowKid is a child opened for the rows path: its encoding and its node, read once.
type rowKid struct {
	n  *Node
	id string
}

// rowsArray returns an empty array of the rows path, from the slab of the context: the
// arrays of the decode before are overwritten, as the batch that reads them is done with.
func (c *context) rowsArray() *Array {
	if c.rowAt == len(c.rowArrays) {
		c.rowArrays = append(c.rowArrays, Array{})
	}
	a := &c.rowArrays[c.rowAt]
	c.rowAt++
	*a = Array{}
	return a
}

// Decoder builds the array of the given type and number of rows from a node, or the rows of it
// that the node is decoded for.
type Decoder func(n *Node, t DType, rows int) (*Array, error)

// decoders is the table of the decoders, by identifier of encoding. It is built once, and
// reached through the context: a package variable would be an initialization cycle.
var decoders = sync.OnceValue(registry)

// registry builds the table of the decoders.
func registry() map[string]Decoder {
	return map[string]Decoder{
		"vortex.null":            decodeNull,
		"vortex.bool":            decodeBool,
		"vortex.primitive":       decodePrimitive,
		"vortex.struct":          decodeStruct,
		"vortex.chunked":         decodeChunked,
		"vortex.constant":        decodeConstant,
		"vortex.ext":             decodeExt,
		"vortex.masked":          decodeMasked,
		"vortex.bytebool":        decodeByteBool,
		"vortex.varbin":          decodeVarBin,
		"vortex.varbinview":      decodeVarBinView,
		"vortex.list":            decodeList,
		"vortex.listview":        decodeListView,
		"vortex.fixed_size_list": decodeFixedSizeList,
		"vortex.map":             decodeMap,
		"vortex.decimal":         decodeDecimal,
		"fastlanes.bitpacked":    decodeBitPacked,
		"fastlanes.for":          decodeFoR,
		"fastlanes.rle":          decodeRLE,
		"fastlanes.delta":        decodeDelta,
		"vortex.zigzag":          decodeZigZag,
		"vortex.sequence":        decodeSequence,
		"vortex.runend":          decodeRunEnd,
		"vortex.dict":            decodeDict,
		"vortex.sparse":          decodeSparse,
		"vortex.alp":             decodeALP,
		"vortex.alprd":           decodeALPRD,
		"vortex.datetimeparts":   decodeDateTimeParts,
		"vortex.fsst":            decodeFSST,
		"vortex.onpair":          decodeOnPair,
		"vortex.zstd":            decodeZstd,
		"vortex.pco":             decodePco,
		"vortex.variant":         decodeVariant,
		"vortex.parquet.variant": decodeParquetVariant,

		"vortex.decimal_byte_parts": decodeDecimalBytePartsV1,
	}
}

// Encodings lists the identifiers of the encodings that have a decoder.
func Encodings() []string {
	t := decoders()
	out := make([]string, 0, len(t))
	for id := range t {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

var _ = edition.Register(edition.KindArray, Encodings)

// Decode decodes the serialized array of seg: its buffers, the flatbuffer of the tree, then
// the length of the flatbuffer. specs are the array specs of the footer, rows the number of
// rows and t the type the array must have.
func Decode(seg []byte, specs []string, t DType, rows int, opt Options) (*Array, error) {
	return DecodeRange(seg, specs, t, rows, 0, rows, opt)
}

// DecodeRange is Decode for the n rows from row lo only, which are rows of the array. The
// encodings whose rows have a known place do not decode the others: the blocks of integers
// before and after, the codes of the other strings. What is wrong in them is not reported.
func DecodeRange(seg []byte, specs []string, t DType, rows, lo, n int, opt Options) (*Array, error) {
	ctx, root, err := open(seg, specs, opt)
	if err != nil {
		return nil, err
	}
	return ctx.decodeWith(root, "", t, rows, lo, n, nil)
}

// nodeRef is a node of the tree of a serialized array, not read yet.
type nodeRef = fbs.ArrayNode

// open reads the tree and the buffers of the serialized array of seg, and returns its root.
func open(seg []byte, specs []string, opt Options) (*context, nodeRef, error) {
	var root nodeRef
	if len(seg) < 4 {
		return nil, root, fmt.Errorf("segment of %d bytes has no flatbuffer length", len(seg))
	}
	tail := max(0, len(seg)-tailRead)
	if err := opt.fetch(tail, len(seg)); err != nil {
		return nil, root, err
	}
	fbLen := int(binary.LittleEndian.Uint32(seg[len(seg)-4:]))
	if fbLen > len(seg)-4 {
		return nil, root, fmt.Errorf("flatbuffer of %d bytes in a segment of %d", fbLen, len(seg))
	}
	body := seg[:len(seg)-4-fbLen]
	if err := opt.fetch(len(body), tail); err != nil { // the start of a long flatbuffer
		return nil, root, err
	}
	msg, err := fbs.ReadArray(seg[len(body):len(seg)-4], maxDepth)
	if err != nil {
		return nil, root, err
	}
	bufs, err := buffers(msg, body)
	if err != nil {
		return nil, root, err
	}
	root, err = rootOf(msg)
	if err != nil {
		return nil, root, err
	}
	return &context{opt: opt, specs: specs, bufs: bufs, table: decoders()}, root, nil
}

// tailRead is the bytes read at the end of a segment whose flatbuffer is not read yet: more
// than the ones of most.
const tailRead = 1 << 10

// fetch reads the bytes from to to of the segment, when they are not there.
func (o *Options) fetch(from, to int) error {
	if o.Fetch == nil || from >= to {
		return nil
	}
	return o.Fetch(from, to)
}

// buffer is a data buffer of an array, and where it starts in its segment.
type buffer struct {
	b  []byte
	at int
}

// rootOf is the root node of the tree of an array.
func rootOf(msg fbs.Array) (nodeRef, error) {
	root, ok, err := msg.Root()
	if err == nil && !ok {
		err = errors.New("array has no root node")
	}
	return root, err
}

// buffers cuts the data buffers out of body, each one after its padding.
func buffers(msg fbs.Array, body []byte) ([]buffer, error) {
	list, err := msg.Buffers()
	if err != nil {
		return nil, err
	}
	out := make([]buffer, list.Len())
	pos := 0
	for i := range out {
		b, _ := list.At(i) // i < Len, and a struct vector has nothing else to check
		if b.Compression != 0 {
			return nil, fmt.Errorf("buffer %d is compressed (%d), which is not supported", i, b.Compression)
		}
		start := pos + int(b.Padding)
		end := start + int(b.Length)
		if end > len(body) {
			return nil, fmt.Errorf("buffer %d of %d bytes at %d is past the %d bytes of data", i, b.Length, start, len(body))
		}
		out[i] = buffer{body[start:end:end], start}
		pos = end
	}
	return out, nil
}

// spec is the identifier of the encoding of a node.
func (c *context) spec(fb fbs.ArrayNode) (string, error) {
	enc, err := fb.Encoding()
	if err != nil {
		return "", err
	}
	if int(enc) >= len(c.specs) {
		return "", fmt.Errorf("encoding %d, the footer has %d array specs", enc, len(c.specs))
	}
	return c.specs[enc], nil
}

// decodeWith decodes the cnt rows from row lo of the node fb, an array of that many rows, with
// f, when it is not nil, in place of the decoder of the encoding of fb: a parent that knows the
// encoding of its child decodes it its own way.
func (c *context) decodeWith(fb fbs.ArrayNode, path string, t DType, rows, lo, cnt int, f Decoder) (*Array, error) {
	id, n, err := c.node(fb, path, rows)
	if err != nil {
		return nil, err
	}
	if f == nil {
		f = c.table[id]
	}
	n.lo, n.cnt = lo, cnt
	a, err := f(n, t, rows)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", id, err)
	}
	if a.Len != cnt { // the decoder gives every row
		a = a.Slice(lo, cnt)
	}
	return a, nil
}

// node reads the node fb of an array of that many rows: the identifier of its encoding, which
// has a decoder, and what the decoder reads.
func (c *context) node(fb fbs.ArrayNode, path string, rows int) (string, *Node, error) {
	id, err := c.spec(fb)
	if err != nil {
		return "", nil, err
	}
	edition.Met(edition.KindArray, id)
	if _, ok := c.table[id]; !ok {
		return "", nil, fmt.Errorf("unsupported encoding %q at column %q: %w", id, path, errors.ErrUnsupported)
	}
	if c.opt.MaxRows > 0 && rows > c.opt.MaxRows {
		return "", nil, fmt.Errorf("%s: %d rows, more than the %d the file allows", id, rows, c.opt.MaxRows)
	}
	n := c.newNode()
	n.ctx, n.path, n.lo, n.cnt = c, path, 0, rows
	if n.metadata, err = fb.Metadata(); err != nil {
		return "", nil, err
	}
	if n.children, err = fb.Children(); err != nil {
		return "", nil, err
	}
	if n.buffers, err = fb.AppendBuffers(n.inline[:0]); err != nil {
		return "", nil, err
	}
	return id, n, nil
}

// nodeSlab is the number of nodes a context allocates at once.
const nodeSlab = 16

// newNode returns a node of the slab of the context: a decode allocates its nodes 16 at a
// time, not one by one.
func (c *context) newNode() *Node {
	if len(c.slab) == 0 {
		c.slab = make([]Node, nodeSlab)
	}
	n := &c.slab[0]
	c.slab = c.slab[1:]
	return n
}

// Metadata is the protobuf of the encoding.
func (n *Node) Metadata() []byte { return n.metadata }

// NumChildren is the number of children.
func (n *Node) NumChildren() int { return n.children.Len() }

// NumBuffers is the number of buffers.
func (n *Node) NumBuffers() int { return len(n.buffers) }

// Buffer returns buffer i of the node.
func (n *Node) Buffer(i int) ([]byte, error) {
	b, err := n.view(i)
	if err != nil {
		return nil, err
	}
	return b, n.load(i, 0, len(b))
}

// load reads the bytes from to to of buffer i of the node, which view returned.
func (n *Node) load(i, from, to int) error {
	at := n.ctx.bufs[n.buffers[i]].at
	return n.ctx.opt.fetch(at+from, at+to)
}

// view returns buffer i of the node, whose bytes are there once load has read them.
func (n *Node) view(i int) ([]byte, error) {
	if i >= len(n.buffers) {
		return nil, fmt.Errorf("buffer %d is missing, the node has %d", i, len(n.buffers))
	}
	idx := int(n.buffers[i])
	if idx >= len(n.ctx.bufs) {
		return nil, fmt.Errorf("buffer %d is buffer %d of the array, which has %d", i, idx, len(n.ctx.bufs))
	}
	return n.ctx.bufs[idx].b, nil
}

// Child decodes child i as an array of type t with the given number of rows.
func (n *Node) Child(i int, t DType, rows int) (*Array, error) {
	return n.child(i, n.path, t, rows)
}

// childRange decodes the cnt rows from row lo of child i, an array of type t of that many rows.
func (n *Node) childRange(i int, t DType, rows, lo, cnt int) (*Array, error) {
	return n.ctx.decodeWith(n.childRef(i), n.path, t, rows, lo, cnt, nil)
}

// childPart decodes the rows of child i, of type t, that the node is decoded for.
func (n *Node) childPart(i int, t DType, rows int) (*Array, error) {
	return n.childRange(i, t, rows, n.lo, n.cnt)
}

// ChildEncoding is the identifier of the encoding that Child decodes child i with, "" when the
// footer has none for it.
func (n *Node) ChildEncoding(i int) string {
	fb, _ := n.children.At(i)
	id, _ := n.ctx.spec(fb)
	return id
}

func (n *Node) child(i int, path string, t DType, rows int) (*Array, error) {
	return n.ctx.decodeWith(n.childRef(i), path, t, rows, 0, rows, nil)
}

// childRef is child i of the node, which the node has: a child that cannot be read is an
// error of its decoding.
func (n *Node) childRef(i int) nodeRef {
	fb, _ := n.children.At(i)
	return fb
}

// Field decodes child i as the struct field called name. When it fails with an unsupported
// encoding and Options.Tolerate accepts it, the result is an Array with Skipped set.
func (n *Node) Field(i int, name string, t DType, rows int) (*Array, error) {
	path := name
	if n.path != "" {
		path = n.path + "." + name
	}
	a, err := n.child(i, path, t, rows)
	if err != nil && errors.Is(err, errors.ErrUnsupported) && n.ctx.opt.Tolerate != nil && n.ctx.opt.Tolerate(path, err) {
		return &Array{Type: t, Len: rows, Skipped: err}, nil
	}
	return a, err
}

// Validity decodes child i as the validity of an array of the given number of rows.
func (n *Node) Validity(i, rows int) (*Bitmap, error) {
	return n.validityRange(i, rows, 0, rows)
}

// validityPart is Validity for the rows that the node is decoded for.
func (n *Node) validityPart(i, rows int) (*Bitmap, error) {
	return n.validityRange(i, rows, n.lo, n.cnt)
}

// validityRange is Validity for the cnt rows from row lo.
func (n *Node) validityRange(i, rows, lo, cnt int) (*Bitmap, error) {
	a, err := n.childRange(i, DType{Kind: Bool}, rows, lo, cnt)
	if err != nil {
		return nil, fmt.Errorf("validity: %w", err)
	}
	return &a.Bits, nil
}

// noMetadata checks that an encoding without metadata has none.
func (n *Node) noMetadata() error {
	if len(n.metadata) != 0 {
		return fmt.Errorf("expects no metadata, got %d bytes", len(n.metadata))
	}
	return nil
}

// optionalValidity reads the validity child of an encoding that has at most one child, for the
// cnt rows from row lo.
func (n *Node) optionalValidity(rows, lo, cnt int) (*Bitmap, error) {
	switch n.NumChildren() {
	case 0:
		return nil, nil
	case 1:
		return n.validityRange(0, rows, lo, cnt)
	}
	return nil, fmt.Errorf("expected 0 or 1 child, got %d", n.NumChildren())
}

// TailLen is the number of bytes that end a segment and hold the flatbuffer of its tree, the
// length included, given the last four bytes of the segment. A segment too short to say
// returns 4 + the length it claims; the caller checks it against the size of the segment.
func TailLen(last4 []byte) int { return 4 + int(binary.LittleEndian.Uint32(last4)) }

// RootEncoding is the identifier of the encoding of the root of the array of a segment, read
// from the tail of the segment (see TailLen) without touching its buffers. specs are the
// array specs of the footer.
func RootEncoding(tail []byte, specs []string) (string, error) {
	if len(tail) < 4 {
		return "", fmt.Errorf("segment tail of %d bytes has no flatbuffer length", len(tail))
	}
	msg, err := fbs.ReadArray(tail[:len(tail)-4], maxDepth)
	if err != nil {
		return "", err
	}
	root, err := rootOf(msg)
	if err != nil {
		return "", err
	}
	return (&context{specs: specs}).spec(root)
}
