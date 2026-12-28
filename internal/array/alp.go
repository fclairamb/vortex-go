package array

import (
	"errors"
	"fmt"
	"math"

	"github.com/fclairamb/vortex-go/internal/protowire"
	"github.com/fclairamb/vortex-go/internal/unsafex"
)

// The powers of ten of the alp crate (0.0.6): F10[i] is 10^i and IF10[i] is 10^-i, each one
// rounded to the nearest float, which is what the literals of the crate are.
var (
	f10f64 = [...]float64{
		1e0, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7,
		1e8, 1e9, 1e10, 1e11, 1e12, 1e13, 1e14, 1e15,
		1e16, 1e17, 1e18,
	}
	if10f64 = [...]float64{
		1e-0, 1e-1, 1e-2, 1e-3, 1e-4, 1e-5, 1e-6, 1e-7,
		1e-8, 1e-9, 1e-10, 1e-11, 1e-12, 1e-13, 1e-14, 1e-15,
		1e-16, 1e-17, 1e-18,
	}
	f10f32 = [...]float32{
		1e0, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7,
		1e8, 1e9, 1e10,
	}
	if10f32 = [...]float32{
		1e-0, 1e-1, 1e-2, 1e-3, 1e-4, 1e-5, 1e-6, 1e-7,
		1e-8, 1e-9, 1e-10,
	}
)

// decodeALP decodes vortex.alp: metadata {exp_e, exp_f, patches?}, child 0 the encoded
// integers (i32 for an f32, i64 for an f64), then the children of the patches, which hold the
// floats that did not round-trip. A value is encoded * 10^exp_f * 10^-exp_e, the two products
// in that order, each one rounded to the float type.
func decodeALP(n *Node, t DType, rows int) (*Array, error) {
	m, err := n.alpParts(t)
	if err != nil {
		return nil, err
	}
	ints, err := n.primChild(0, m.enc, t, rows)
	if err != nil {
		return nil, err
	}
	out := &Array{Type: t, Len: n.cnt, Validity: ints.Validity}
	out.Data = alpFloats(n.target(ints), ints.Data, t.PType, m.e, m.f)
	if !m.hasPatches {
		return out, nil
	}
	pt, err := n.patchesChild(m.patches, 1, t, rows)
	if err != nil {
		return nil, err
	}
	pt.within(n.lo, n.cnt)
	return out, pt.apply(out.Data, t.PType.Width())
}

// alp is what the metadata of a vortex.alp node says.
type alp struct {
	patches    patchesMeta
	e, f       uint64
	enc        PType // the type of the encoded integers
	hasPatches bool
}

// alpParts reads a vortex.alp node of an array of type t.
func (n *Node) alpParts(t DType) (m alp, err error) {
	if t.Kind != Prim || (t.PType != F32 && t.PType != F64) {
		return m, fmt.Errorf("cannot be a %s", t)
	}
	meta, err := readMessage(n.Metadata())
	if err != nil {
		return m, err
	}
	m.e, m.f = meta.varint[1], meta.varint[2]
	limit := uint64(18)
	m.enc = I64
	if t.PType == F32 {
		limit, m.enc = 10, I32
	}
	if m.e > limit || m.f > limit {
		return m, fmt.Errorf("exponents e=%d, f=%d, want at most %d for %s", m.e, m.f, limit, t.PType)
	}
	if n.NumBuffers() != 0 {
		return m, fmt.Errorf("expected no buffer, got %d", n.NumBuffers())
	}
	if n.NumChildren() < 1 {
		return m, errors.New("has no child")
	}
	if m.hasPatches = meta.hasBlob[3]; !m.hasPatches {
		if n.NumChildren() != 1 {
			return m, fmt.Errorf("expected 1 child without patches, got %d", n.NumChildren())
		}
		return m, nil
	}
	m.patches, err = parsePatchesMeta(meta.blob[3])
	return m, err
}

// alpFloats turns the encoded integers into the bits of floats of type p: in out, which may
// be ints.
func alpFloats(out, ints []byte, p PType, e, f uint64) []byte {
	if p == F32 {
		m, inv := f10f32[f], if10f32[e]
		src := unsafex.Slice[int32](ints)
		dst := unsafex.Slice[float32](out)[:len(src)] // no bounds check per value
		for i, v := range src {
			dst[i] = float32(float32(v)*m) * inv
		}
		return out
	}
	m, inv := f10f64[f], if10f64[e]
	src := unsafex.Slice[int64](ints)
	dst := unsafex.Slice[float64](out)[:len(src)]
	for i, v := range src {
		dst[i] = float64(float64(v)*m) * inv
	}
	return out
}

// alpRDMeta is the metadata of vortex.alprd.
type alpRDMeta struct {
	patches    []byte
	dict       []uint16
	rightBits  int
	left       PType
	hasPatches bool
}

// parseALPRDMeta reads {right_bit_width, dict_len, dict: [uint32], left_parts_ptype, patches}.
func parseALPRDMeta(b []byte) (m alpRDMeta, err error) {
	var dict []uint64
	var f [6]uint64
	it := protowire.NewIter(b)
	for it.Next() {
		num, typ := it.Num(), it.Type()
		switch {
		case num == 3 && typ == protowire.Bytes:
			vals, err := protowire.PackedVarints(it.Bytes())
			if err != nil {
				return m, fmt.Errorf("dictionary: %w", err)
			}
			dict = append(dict, vals...)
		case num == 3 && typ == protowire.Varint:
			dict = append(dict, it.Uint())
		case num == 5 && typ == protowire.Bytes:
			m.patches, m.hasPatches = it.Bytes(), true
		case num >= 1 && num <= 4 && typ == protowire.Varint:
			f[num] = it.Uint()
		}
	}
	if err := it.Err(); err != nil {
		return m, err
	}
	return m, m.finish(dict, f)
}

// finish checks the fields read by parseALPRDMeta and stores them: f is the varint fields 1 to 4.
func (m *alpRDMeta) finish(dict []uint64, f [6]uint64) (err error) {
	if m.dict, err = dictCodes(dict, f[2]); err != nil {
		return err
	}
	if f[1] > 255 {
		return fmt.Errorf("right_bit_width %d is out of range", f[1])
	}
	m.rightBits = int(f[1])
	if m.left, err = intType("left_parts_ptype", f[4]); err != nil {
		return err
	}
	if m.left.Signed() {
		return fmt.Errorf("left parts are %s, not unsigned", m.left)
	}
	return nil
}

// dictCodes checks the first n entries of the dictionary and narrows them to 16 bits.
func dictCodes(dict []uint64, n uint64) ([]uint16, error) {
	if n > uint64(len(dict)) {
		return nil, fmt.Errorf("dictionary length %d exceeds the %d stored entries", n, len(dict))
	}
	out := make([]uint16, n)
	for i := range out {
		if dict[i] > math.MaxUint16 {
			return nil, fmt.Errorf("dictionary code %d does not fit in 16 bits", dict[i])
		}
		out[i] = uint16(dict[i])
	}
	return out, nil
}

// decodeALPRD decodes vortex.alprd: child 0 the left parts (dictionary codes), child 1 the right
// parts (u32 or u64, never null), then the patches of the left parts. The bits of a float are
// dict[left] << right_bit_width | right. A patched row has its left bits from the patch.
func decodeALPRD(n *Node, t DType, rows int) (*Array, error) {
	m, err := n.alpRDParts(t)
	if err != nil {
		return nil, err
	}
	left, right, err := n.rdParts(m.left, t, rows)
	if err != nil {
		return nil, err
	}
	pt, err := n.leftPatches(&m, rows)
	if err != nil {
		return nil, err
	}
	if pt != nil {
		pt.within(n.lo, n.cnt)
	}
	out := &Array{Type: t, Len: n.cnt, Validity: left.Validity}
	out.Data = n.ctx.opt.Arena.Bytes(n.cnt*t.PType.Width(), false)
	return out, joinParts(out, left, right, &m, pt)
}

// alpRDParts reads the metadata of a vortex.alprd node of an array of type t.
func (n *Node) alpRDParts(t DType) (alpRDMeta, error) {
	if t.Kind != Prim || (t.PType != F32 && t.PType != F64) {
		return alpRDMeta{}, fmt.Errorf("cannot be a %s", t)
	}
	m, err := parseALPRDMeta(n.Metadata())
	if bits := 8 * t.PType.Width(); err == nil && m.rightBits > bits {
		err = fmt.Errorf("right_bit_width %d is above the %d bits of a %s", m.rightBits, bits, t.PType)
	}
	return m, err
}

// joinParts is joinRD for the floats of out.
func joinParts(out, left, right *Array, m *alpRDMeta, pt *patches) error {
	// A shift of the full width gives 0 in Go, which is what a right part of every bit needs.
	if out.Type.PType == F32 {
		return joinRD(unsafex.Slice[uint32](out.Data), left, unsafex.Slice[uint32](right.Data), m, pt)
	}
	return joinRD(unsafex.Slice[uint64](out.Data), left, unsafex.Slice[uint64](right.Data), m, pt)
}

// joinRD sets out[i] to the left bits of row i above its right bits. The left bits are the
// entry of the dictionary at the code of the row, 0 for a null row, and the value of the
// patch for a patched row.
func joinRD[T uint32 | uint64](out []T, left *Array, right []T, m *alpRDMeta, pt *patches) error {
	rb := m.rightBits
	right = right[:len(out)]
	if m.left == U16 && left.Validity == nil && len(m.dict) <= 256 {
		codes := unsafex.Slice[uint16](left.Data)
		// Without a null, a code is read where it is: the largest one tells whether all are known.
		var dict [256]uint16
		copy(dict[:], m.dict)
		most := uint16(0)
		for i, c := range codes[:len(out)] {
			out[i] = T(dict[uint8(c)])<<rb | right[i]
			most = max(most, c)
		}
		if int(most) >= len(m.dict) {
			_, err := m.leftBits(nil, left) // names the first code that is wrong
			return err
		}
	} else {
		bits, err := m.leftBits(nil, left)
		if err != nil {
			return err
		}
		bits, right = bits[:len(out)], right[:len(out)]
		for i := range out {
			out[i] = T(bits[i])<<rb | right[i]
		}
	}
	if pt == nil {
		return nil
	}
	vals, err := toInts(nil, pt.values, "left patch values", m.left, nil)
	if err != nil {
		return err
	}
	for k, v := range vals {
		if i := pt.rows[k]; i >= 0 {
			out[i] = T(v)<<rb | right[i]
		}
	}
	return nil
}

// rdParts decodes the left parts (type p) and the right parts of an array of floats of type t,
// for the rows that the node is decoded for.
func (n *Node) rdParts(p PType, t DType, rows int) (left, right *Array, err error) {
	if n.NumChildren() < 2 {
		return nil, nil, fmt.Errorf("expected at least 2 children, got %d", n.NumChildren())
	}
	if left, err = n.primChild(0, p, t, rows); err != nil {
		return nil, nil, fmt.Errorf("left parts: %w", err)
	}
	if right, err = n.childPart(1, rightPart(t), rows); err != nil {
		return nil, nil, fmt.Errorf("right parts: %w", err)
	}
	return left, right, nil
}

// rightPart is the type of the right parts of floats of type t.
func rightPart(t DType) DType {
	if t.PType == F64 {
		return DType{Kind: Prim, PType: U64}
	}
	return DType{Kind: Prim, PType: U32}
}

// leftBits maps the codes of the left parts through the dictionary. Every valid code must be in
// it, patched or not. The rows that are null are 0. The bits take the place of the codes.
func (m *alpRDMeta) leftBits(ar *Arena, left *Array) ([]int, error) {
	bits, err := toInts(ar, left, "left parts", m.left, left.Validity)
	if err != nil {
		return nil, err
	}
	for i, c := range bits {
		if left.Null(i) {
			continue
		}
		if c >= len(m.dict) {
			return nil, fmt.Errorf("left code %d at row %d is past the dictionary of %d entries", c, i, len(m.dict))
		}
		bits[i] = int(m.dict[c])
	}
	return bits, nil
}

// leftPatches reads the patches of the left bits, nil when there is none: they are the
// children from child 2, and hold the left bits themselves, not codes.
func (n *Node) leftPatches(m *alpRDMeta, rows int) (*patches, error) {
	if !m.hasPatches {
		if n.NumChildren() != 2 {
			return nil, fmt.Errorf("expected 2 children without patches, got %d", n.NumChildren())
		}
		return nil, nil
	}
	pm, err := parsePatchesMeta(m.patches)
	if err != nil {
		return nil, err
	}
	return n.patchesChild(pm, 2, DType{Kind: Prim, PType: m.left}, rows)
}
