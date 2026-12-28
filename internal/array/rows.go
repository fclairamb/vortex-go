package array

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
)

// The rows of an array can be decoded without the others, when its encodings let a value be
// read at its place: a filter that keeps few rows then pays for the rows it returns, not for
// the segment. DecodeRange is for rows that follow each other, and costs less for each.

// The encodings whose rows are decoded some at a time.
const (
	idPrimitive    = "vortex.primitive"
	idBitPacked    = "fastlanes.bitpacked"
	idFoR          = "fastlanes.for"
	idZigZag       = "vortex.zigzag"
	idALP          = "vortex.alp"
	idALPRD        = "vortex.alprd"
	idSequence     = "vortex.sequence"
	idExt          = "vortex.ext"
	idDecimalParts = "vortex.decimal_byte_parts"
	idFSST         = "vortex.fsst"
	idOnPair       = "vortex.onpair"
	idConstant     = "vortex.constant"
)

// errNoRows says that an encoding of the tree has no way to decode some rows only.
var errNoRows = errors.New("no decoding of some rows")

// Rows is a serialized array whose rows are decoded some at a time. Its nodes are opened
// once, on the first Decode, and its arrays come from a slab it keeps: a segment decoded
// batch after batch allocates nothing once it is running.
type Rows struct {
	ctx  *context
	root *Node
	id   string
	ref  nodeRef
}

// OpenRows reads the tree of the serialized array of seg, like Decode does, and decodes
// nothing: Decode does, for the rows it is given. seg holds all its bytes: there is no
// Options.Fetch.
func OpenRows(seg []byte, specs []string, opt Options) (*Rows, error) {
	ctx, root, err := open(seg, specs, opt)
	if err != nil {
		return nil, err
	}
	return &Rows{ctx: ctx, ref: root}, nil
}

// Can reports whether every encoding on the way to the rows of the array decodes some rows
// only: Decode is then ok, unless the array is not what its tree says.
func (r *Rows) Can() bool { return r.ctx.canRows(r.ref) }

// canRows reports whether rowsOf has a path for the node fb and for the children it reads by
// rows.
func (c *context) canRows(fb nodeRef) bool {
	id, _ := c.spec(fb)
	kids, _ := fb.Children()
	child := func(i int) bool {
		k, err := kids.At(i)
		return err == nil && c.canRows(k)
	}
	switch id {
	case idPrimitive, idBitPacked, idSequence, idConstant:
		return true
	case idFoR, idZigZag, idALP, idExt, idDecimalParts:
		return child(0)
	case idALPRD:
		return child(0) && child(1)
	case idFSST:
		bufs, _ := fb.Buffers()
		return len(bufs) == 3 && child(0) && child(1)
	case idOnPair:
		return child(1) && child(2) && child(3)
	}
	return false
}

// Decode decodes the rows idx, in increasing order, of the array, of type t and of that many
// rows, into buffers of the arena ar: row k of the result is row idx[k] of the array. It is
// not ok when an encoding of the array has no way to decode some rows only: the caller then
// decodes all of them.
func (r *Rows) Decode(t DType, rows int, idx []int, ar *Arena) (*Array, bool, error) {
	r.ctx.opt.Arena = ar
	r.ctx.rowAt = 0
	if r.root == nil {
		id, n, err := r.ctx.node(r.ref, "", rows)
		if err != nil {
			return nil, false, err
		}
		r.id, r.root = id, n
	}
	a, err := r.root.rowsOf(r.id, t, rows, idx)
	if errors.Is(err, errNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", r.id, err)
	}
	return a, true, nil
}

// rowsOf decodes the rows idx of the node, whose encoding is id.
func (n *Node) rowsOf(id string, t DType, rows int, idx []int) (*Array, error) {
	switch id {
	case idPrimitive:
		return n.primitiveRows(t, rows, idx)
	case idBitPacked:
		return n.bitPackedRows(t, rows, idx)
	case idFoR:
		return n.forRows(t, rows, idx)
	case idZigZag:
		return n.zigZagRows(t, rows, idx)
	case idALP:
		return n.alpRows(t, rows, idx)
	case idALPRD:
		return n.alpRDRows(t, rows, idx)
	case idSequence:
		return n.sequenceRows(t, rows, idx)
	case idExt:
		if err := n.extParts(t); err != nil {
			return nil, err
		}
		return n.childRows(0, *t.Storage, rows, idx)
	case idDecimalParts:
		return n.decimalPartsRows(t, rows, idx)
	case idFSST:
		return n.fsstRows(t, rows, idx)
	case idOnPair:
		return n.onPairRows(t, rows, idx)
	case idConstant:
		// Every row is the same: the rows asked for are as many rows of the array.
		if err := checkRows(idx, rows); err != nil {
			return nil, err
		}
		n.cnt = len(idx)
		return decodeConstant(n, t, rows)
	}
	return nil, errNoRows
}

// childRows decodes the rows idx of child i, opened once and kept for the next decode.
func (n *Node) childRows(i int, t DType, rows int, idx []int) (*Array, error) {
	if i >= len(n.rowKids) {
		n.rowKids = slices.Grow(n.rowKids, i+1-len(n.rowKids))[:i+1]
	}
	k := &n.rowKids[i]
	if k.n == nil {
		id, node, err := n.ctx.node(n.childRef(i), "", rows)
		if err != nil {
			return nil, err
		}
		k.id, k.n = id, node
	}
	a, err := k.n.rowsOf(k.id, t, rows, idx)
	if err != nil && !errors.Is(err, errNoRows) {
		return nil, fmt.Errorf("%s: %w", k.id, err)
	}
	return a, err
}

// validityRows is the validity of the rows idx, from the validity of all the rows: nil when
// there is none. The bitmap is out's own, not a new one.
func (n *Node) validityRows(valid *Bitmap, idx []int, out *Array) *Bitmap {
	if valid == nil {
		return nil
	}
	out.vbits = Bitmap{Bytes: n.ctx.opt.Arena.Bytes((len(idx)+7)/8, true)}
	for k, i := range idx {
		if valid.Get(i) {
			out.vbits.Bytes[k>>3] |= 1 << (k & 7)
		}
	}
	return &out.vbits
}

// checkRows checks that the rows idx are rows of an array of that many: they are in
// increasing order, so the last one tells.
func checkRows(idx []int, rows int) error {
	if len(idx) > 0 && (idx[0] < 0 || idx[len(idx)-1] >= rows) {
		return errors.New("a row past the array")
	}
	return nil
}

// primitiveRows is decodePrimitive for the rows idx.
func (n *Node) primitiveRows(t DType, rows int, idx []int) (*Array, error) {
	all, err := decodePrimitive(n, t, rows) // the buffer where it is, and the validity
	if err != nil {
		return nil, err
	}
	if err := checkRows(idx, rows); err != nil {
		return nil, err
	}
	w := t.PType.Width()
	out := n.ctx.rowsArray()
	*out = Array{Type: t, Len: len(idx), Data: n.ctx.opt.Arena.Bytes(len(idx)*w, false), fresh: true}
	if k := len(idx); k > 0 && idx[k-1]-idx[0] == k-1 {
		copy(out.Data, all.Data[idx[0]*w:]) // rows that follow each other
	} else {
		for k, i := range idx {
			copy(out.Data[k*w:(k+1)*w], all.Data[i*w:])
		}
	}
	out.Validity = n.validityRows(all.Validity, idx, out)
	return out, nil
}

// laneOf is, for a block of words of that many bits, the lane and the row of the lane of the
// value at position pos of the block: see unpackBlock.
func laneOf(pos, bits int) (lane, row int) {
	lanes := blockSize / bits
	x := pos % 128
	return x % lanes, 8*flRank[x/lanes*lanes/16] + pos/128
}

// flRank is the place of a group of 8 rows in flOrder.
var flRank = func() (r [8]int) {
	for k, v := range flOrder {
		r[v] = k
	}
	return r
}()

// unpackAt reads the values of w bits at the positions pos of the blocks of packed, the first
// position of the first block being offset, into out.
func unpackAt[T word](out, packed []T, w, offset int, idx []int) {
	bits := bitsOf[T]()
	lanes := blockSize / bits
	mask := T(1)<<w - 1 // w == bits shifts everything out: the mask is all ones
	for k, i := range idx {
		p := i + offset
		block := packed[p/blockSize*lanes*w:][:lanes*w]
		lane, row := laneOf(p%blockSize, bits)
		word, shift := row*w/bits, row*w%bits
		v := block[word*lanes+lane] >> shift
		if shift+w > bits {
			v |= block[(word+1)*lanes+lane] << (bits - shift)
		}
		out[k] = v & mask
	}
}

// bitPackedRows is decodeBitPacked for the rows idx.
func (n *Node) bitPackedRows(t DType, rows int, idx []int) (*Array, error) {
	m, err := n.bitPackedParts(t, rows)
	if err != nil {
		return nil, err
	}
	if err := checkRows(idx, rows); err != nil {
		return nil, err
	}
	width := t.PType.Width()
	a := n.ctx.rowsArray()
	*a = Array{Type: t, Len: len(idx), Data: n.ctx.opt.Arena.Bytes(len(idx)*width, false), fresh: true}
	if k := len(idx); k > 0 && idx[k-1]-idx[0] == k-1 {
		// Rows that follow each other are unpacked a block at a time, from the block of the first.
		at := idx[0] + m.off
		unpackWidth(width, a.Data, m.packed[at/blockSize*128*m.w:], m.w, at%blockSize, k, 0)
	} else if m.w > 0 {
		switch width {
		case 1:
			unpackAt(a.Data, m.packed, m.w, m.off, idx)
		case 2:
			unpackAt(words[uint16](a.Data), words[uint16](m.packed), m.w, m.off, idx)
		case 4:
			unpackAt(words[uint32](a.Data), words[uint32](m.packed), m.w, m.off, idx)
		default:
			unpackAt(words[uint64](a.Data), words[uint64](m.packed), m.w, m.off, idx)
		}
	} else {
		clear(a.Data)
	}
	if m.patches != nil {
		m.patches.only(idx)
		if err := m.patches.apply(a.Data, width); err != nil {
			return nil, err
		}
	}
	a.Validity = n.validityRows(m.valid, idx, a)
	return a, nil
}

// forRows is decodeFoR for the rows idx.
func (n *Node) forRows(t DType, rows int, idx []int) (*Array, error) {
	width, ref, err := n.forParts(t)
	if err != nil {
		return nil, err
	}
	enc, err := n.childRows(0, t, rows, idx)
	if err != nil {
		return nil, err
	}
	out := n.ctx.rowsArray()
	*out = *enc
	out.Data = addConst(n.target(enc), enc.Data, width, ref)
	out.fresh, out.bound = true, 0
	return out, nil
}

// zigZagRows is decodeZigZag for the rows idx.
func (n *Node) zigZagRows(t DType, rows int, idx []int) (*Array, error) {
	width, err := n.zigZagParts(t)
	if err != nil {
		return nil, err
	}
	enc, err := n.childRows(0, DType{Kind: Prim, PType: unsignedOf(t.PType), Nullable: t.Nullable}, rows, idx)
	if err != nil {
		return nil, err
	}
	out := n.ctx.rowsArray()
	*out = *enc
	out.Type = t
	out.Data = unzigzag(n.target(enc), enc.Data, width)
	out.fresh, out.bound = true, 0
	return out, nil
}

// alpRows is decodeALP for the rows idx.
func (n *Node) alpRows(t DType, rows int, idx []int) (*Array, error) {
	m, err := n.alpParts(t)
	if err != nil {
		return nil, err
	}
	ints, err := n.childRows(0, DType{Kind: Prim, PType: m.enc, Nullable: t.Nullable}, rows, idx)
	if err != nil {
		return nil, err
	}
	out := n.ctx.rowsArray()
	*out = Array{Type: t, Len: len(idx), Validity: ints.Validity}
	out.Data = alpFloats(n.target(ints), ints.Data, t.PType, m.e, m.f)
	if !m.hasPatches {
		return out, nil
	}
	pt, err := n.patchesChild(m.patches, 1, t, rows)
	if err != nil {
		return nil, err
	}
	pt.only(idx)
	return out, pt.apply(out.Data, t.PType.Width())
}

// alpRDRows is decodeALPRD for the rows idx.
func (n *Node) alpRDRows(t DType, rows int, idx []int) (*Array, error) {
	m, err := n.alpRDParts(t)
	if err != nil {
		return nil, err
	}
	left, err := n.childRows(0, DType{Kind: Prim, PType: m.left, Nullable: t.Nullable}, rows, idx)
	if err != nil {
		return nil, err
	}
	right, err := n.childRows(1, rightPart(t), rows, idx)
	if err != nil {
		return nil, err
	}
	pt, err := n.leftPatches(&m, rows)
	if err != nil {
		return nil, err
	}
	if pt != nil {
		pt.only(idx)
	}
	out := n.ctx.rowsArray()
	*out = Array{Type: t, Len: len(idx), Validity: left.Validity}
	out.Data = n.ctx.opt.Arena.Bytes(len(idx)*t.PType.Width(), false)
	return out, joinParts(out, left, right, &m, pt)
}

// sequenceRows is decodeSequence for the rows idx.
func (n *Node) sequenceRows(t DType, rows int, idx []int) (*Array, error) {
	width, base, step, err := n.sequenceParts(t)
	if err != nil {
		return nil, err
	}
	if err := checkRows(idx, rows); err != nil {
		return nil, err
	}
	a := n.ctx.rowsArray()
	*a = Array{Type: t, Len: len(idx), Data: n.ctx.opt.Arena.Bytes(len(idx)*width, false)}
	var b [8]byte
	for k, i := range idx {
		binary.LittleEndian.PutUint64(b[:], base+uint64(i)*step)
		copy(a.Data[k*width:(k+1)*width], b[:width])
	}
	return a, nil
}

// decimalPartsRows is decodeDecimalBytePartsV1 for the rows idx.
func (n *Node) decimalPartsRows(t DType, rows int, idx []int) (*Array, error) {
	p, err := n.decimalPartsType(t)
	if err != nil {
		return nil, err
	}
	msp, err := n.childRows(0, DType{Kind: Prim, PType: p, Nullable: t.Nullable}, rows, idx)
	if err != nil {
		return nil, err
	}
	out := n.ctx.rowsArray()
	*out = Array{Type: t, Len: len(idx), Data: msp.Data, Width: p.Width(), Validity: msp.Validity}
	return out, nil
}

// intRows decodes the rows idx of child i, non-null integers of type p, as ints.
func (n *Node) intRows(i int, what string, p PType, rows int, idx []int) ([]int, error) {
	a, err := n.denseRows(i, what, p, rows, idx)
	if err != nil {
		return nil, err
	}
	return toInts(n.ctx.opt.Arena, a, what, p, nil)
}

// denseRows decodes the rows idx of child i, non-null integers of type p.
func (n *Node) denseRows(i int, what string, p PType, rows int, idx []int) (*Array, error) {
	a, err := n.childRows(i, DType{Kind: Prim, PType: p}, rows, idx)
	if err != nil {
		return nil, err
	}
	if a.Validity != nil {
		return nil, fmt.Errorf("%s: has nulls", what)
	}
	return a, nil
}

// fsstRows is decodeFSST for the rows idx, in the form with 3 buffers: the codes of the other
// rows are not read.
func (n *Node) fsstRows(t DType, rows int, idx []int) (*Array, error) {
	m, lp, tbl, err := n.fsstHead(t)
	if err != nil {
		return nil, err
	}
	if n.NumBuffers() != 3 {
		return nil, errNoRows
	}
	cp, err := intType("codes_offsets_ptype", m.varint[2])
	if err != nil {
		return nil, err
	}
	if c := n.NumChildren(); c != 2 && c != 3 {
		return nil, fmt.Errorf("expected 2 or 3 children, got %d", c)
	}
	codes, err := n.Buffer(2)
	if err != nil {
		return nil, err
	}
	ulen, err := n.intRows(0, "uncompressed lengths", lp, rows, idx)
	if err != nil {
		return nil, err
	}
	starts, ends, err := n.codeRanges(1, cp, rows, idx, len(codes))
	if err != nil {
		return nil, err
	}
	ar := n.ctx.opt.Arena
	a := n.ctx.rowsArray()
	*a = Array{Type: t, Len: len(idx)}
	if n.NumChildren() == 3 {
		valid, err := n.Validity(2, rows)
		if err != nil {
			return nil, err
		}
		a.Validity = n.validityRows(valid, idx, a)
	}
	total, err := outputSize(ulen, starts, ends, fsstMaxSymbol)
	if err != nil {
		return nil, err
	}
	a.Data = ar.Bytes(total, false)
	a.Starts, a.Ends = ar.Ints(len(idx), false), ar.Ints(len(idx), false)
	return a, tbl.decode(a.Data, a.Starts, a.Ends, codes, starts, ends, ulen)
}

// codeRanges is, for each of the rows idx of an FSST or OnPair array, the range of its codes:
// the offsets i and i+1 of the child, of type p, read once each. There are that many codes.
func (n *Node) codeRanges(child int, p PType, rows int, idx []int, codes int) (starts, ends []int, err error) {
	ar := n.ctx.opt.Arena
	at, first := ar.Ints(2*len(idx), false)[:0], ar.Ints(len(idx), false)
	for k, i := range idx {
		if len(at) == 0 || at[len(at)-1] != i {
			at = append(at, i)
		}
		first[k] = len(at) - 1
		at = append(at, i+1)
	}
	offs, err := n.intRows(child, "codes offsets", p, rows+1, at)
	if err != nil {
		return nil, nil, err
	}
	if err := checkOffsets(offs, codes); err != nil {
		return nil, nil, err
	}
	starts, ends = ar.Ints(len(idx), false), ar.Ints(len(idx), false)
	for k, f := range first {
		starts[k], ends[k] = offs[f], offs[f+1]
	}
	return starts, ends, nil
}

// onPairRows is decodeOnPair for the rows idx: the codes of the other rows are not read.
func (n *Node) onPairRows(t DType, rows int, idx []int) (*Array, error) {
	d, ptypes, codesLen, err := n.onPairHead(t)
	if err != nil {
		return nil, err
	}
	ulen, err := n.intRows(3, "uncompressed lengths", ptypes[0], rows, idx)
	if err != nil {
		return nil, err
	}
	starts, ends, err := n.codeRanges(2, ptypes[3], rows, idx, codesLen)
	if err != nil {
		return nil, err
	}
	ar := n.ctx.opt.Arena
	a := n.ctx.rowsArray()
	*a = Array{Type: t, Len: len(idx)}
	if n.NumChildren() == 5 {
		valid, err := n.Validity(4, rows)
		if err != nil {
			return nil, err
		}
		a.Validity = n.validityRows(valid, idx, a)
	}
	total, err := outputSize(ulen, starts, ends, d.maxTok)
	if err != nil {
		return nil, err
	}
	at := codesAt(ar, starts, ends)
	codes, err := n.denseRows(1, "codes", ptypes[2], codesLen, at)
	if err != nil {
		return nil, err
	}
	a.Starts, a.Ends = ar.Ints(len(idx), false), ar.Ints(len(idx), false)
	if d.fast {
		if a.Data = d.bulkOf(ar, codes.Data, ptypes[2], total); a.Data != nil {
			o := 0
			for k, l := range ulen {
				a.Starts[k], a.Ends[k] = o, o+l
				o += l
			}
			return a, nil
		}
	}
	all, err := toInts(ar, codes, "codes", ptypes[2], nil)
	if err != nil {
		return nil, err
	}
	a.Data = ar.Bytes(total, false)
	return a, d.decode(a.Data, a.Starts, a.Ends, all, starts, ends, ulen)
}

// codesAt is the places of the codes of the ranges starts to ends, one range after the other.
// The codes read at these places follow each other: the ranges are moved to where they are
// then.
func codesAt(ar *Arena, starts, ends []int) []int {
	count := 0
	for k := range starts {
		count += ends[k] - starts[k]
	}
	at := ar.Ints(count, false)[:0]
	for k := range starts {
		first := len(at)
		for c := starts[k]; c < ends[k]; c++ {
			at = append(at, c)
		}
		starts[k], ends[k] = first, len(at)
	}
	return at
}
