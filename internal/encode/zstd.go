package encode

import (
	"encoding/binary"

	"github.com/klauspost/compress/zstd"

	"github.com/fclairamb/vortex-go/internal/protowire"
	"github.com/fclairamb/vortex-go/internal/stash"
	"github.com/fclairamb/vortex-go/internal/unsafex"
)

// The frames of vortex.zstd are cut as the reference's string compressor cuts them: 8192 valid
// values each, level 3, no dictionary. The valid values of an array, and only those, are in
// the frames: the bytes of the numbers, or each string as a u32 length and its bytes.
const zstdValuesPerFrame = 8192

// zstdWindows are the windows of the encoders of zstd, how far back a match may be: the one of the
// level, and one of 1 MiB. The encoder of a frame of more than 128 KiB holds twice its window, so
// a frame takes the smaller one that it fits in, which changes nothing of what it is compressed to.
var zstdWindows = [2]int{1 << 20, 8 << 20}

// zstdEncoders are the encoders of each window. One holds more than a megabyte from its first
// frame.
var zstdEncoders = [len(zstdWindows)]stash.Pool[*zstd.Encoder]{
	{New: func() *zstd.Encoder { return newZstd(zstdWindows[0]) }},
	{New: func() *zstd.Encoder { return newZstd(zstdWindows[1]) }},
}

func newZstd(window int) *zstd.Encoder {
	// the options are constants: they cannot fail
	// a single segment declares its content size, which the reference needs, even for the
	// frames of under 256 bytes that the encoder writes without it otherwise
	enc, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithWindowSize(window),
		zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(false), zstd.WithSingleSegment(true))
	return enc
}

// zstdFrame appends the frame of src to dst.
func zstdFrame(dst, src []byte) []byte {
	i := 0
	if len(src) > zstdWindows[0] {
		i = 1
	}
	enc := zstdEncoders[i].Get()
	dst = enc.EncodeAll(src, dst)
	zstdEncoders[i].Put(enc)
	return dst
}

// Zstd is the zstd encoding of the numbers of v.
func Zstd[T Number](e *Encoder, v []T, nulls []bool) *Node {
	w := unsafex.Size[T]()
	valid := 0
	for i := range v {
		if !isNull(nulls, i) {
			valid++
		}
	}
	raw := e.allocDirty(valid * w) // every valid value is written
	src := unsafex.Bytes(v)
	k := 0
	for i := range v {
		if !isNull(nulls, i) {
			copy(raw[k*w:], src[i*w:(i+1)*w])
			k++
		}
	}
	// a frame is zstdValuesPerFrame values: the sizes are in bytes, the values counted by value
	return e.zstdNode(raw, valid, nulls, len(v), func(frame int) int {
		return min(zstdValuesPerFrame, valid-frame*zstdValuesPerFrame) * w
	})
}

// ZstdBytes is the zstd encoding of the byte slices of vals.
func ZstdBytes(e *Encoder, vals [][]byte, nulls []bool) *Node {
	return e.zstdStrings(lineSet{bins: vals}, nulls, len(vals))
}

// ZstdStrings is the zstd encoding of the strings of vals.
func ZstdStrings(e *Encoder, vals []string, nulls []bool) *Node {
	return e.zstdStrings(lineSet{strs: vals}, nulls, len(vals))
}

func (e *Encoder) zstdStrings(ls lineSet, nulls []bool, rows int) *Node {
	valid, total := 0, 0
	for i := range rows {
		if !isNull(nulls, i) {
			valid++
			total += len(ls.get(i))
		}
	}
	raw := e.allocDirty(total + 4*valid) // each value writes its length and its bytes
	o := 0
	sizes := e.allocDirty(8 * ((valid + zstdValuesPerFrame - 1) / zstdValuesPerFrame))
	k := 0
	for i := range rows {
		if isNull(nulls, i) {
			continue
		}
		if k%zstdValuesPerFrame == 0 {
			binary.LittleEndian.PutUint64(sizes[8*(k/zstdValuesPerFrame):], uint64(o))
		}
		line := ls.get(i)
		binary.LittleEndian.PutUint32(raw[o:], uint32(len(line)))
		o += 4 + copy(raw[o+4:], line)
		k++
	}
	// the size of a frame is where the next one starts
	return e.zstdNode(raw, valid, nulls, rows, func(frame int) int {
		start := int(binary.LittleEndian.Uint64(sizes[8*frame:]))
		if 8*(frame+1) < len(sizes) {
			return int(binary.LittleEndian.Uint64(sizes[8*(frame+1):])) - start
		}
		return len(raw) - start
	})
}

// zstdNode compresses the frames of raw: the valid values, frameBytes giving the bytes of each.
func (e *Encoder) zstdNode(raw []byte, valid int, nulls []bool, rows int, frameBytes func(frame int) int) *Node {
	node := e.node(IDZstd)
	frames := (valid + zstdValuesPerFrame - 1) / zstdValuesPerFrame
	meta := e.tmp[:0]
	start := 0
	for f := range frames {
		size := frameBytes(f)
		src := raw[start : start+size]
		start += size
		dst := e.allocDirty(len(src) + len(src)>>10 + 64) // the frame is appended to it
		node.add(zstdFrame(dst[:0], src), 1)
		values := min(zstdValuesPerFrame, valid-f*zstdValuesPerFrame)
		e.tmp2 = putUint(protowire.AppendUint(e.tmp2[:0], 1, uint64(size)), 2, uint64(values))
		meta = protowire.AppendBytes(meta, 2, e.tmp2)
	}
	node.kid(e.validity(nulls, rows, rows))
	e.tmp = meta
	node.Meta = e.keep(meta)
	return node
}

// EstimateZstd is the size of Zstd: the sample is compressed and what comes out scaled.
func EstimateZstd[T Number](e *Encoder, sample []T, nulls []bool, rows int) int {
	return e.estimateZstd(Zstd(e, sample, nulls), len(sample), nulls, rows)
}

// EstimateZstdBytes is the size of ZstdBytes.
func EstimateZstdBytes(e *Encoder, sample [][]byte, nulls []bool, rows int) int {
	return e.estimateZstd(ZstdBytes(e, sample, nulls), len(sample), nulls, rows)
}

// EstimateZstdStrings is the size of ZstdStrings.
func EstimateZstdStrings(e *Encoder, sample []string, nulls []bool, rows int) int {
	return e.estimateZstd(ZstdStrings(e, sample, nulls), len(sample), nulls, rows)
}

// zstdFrameCost is what a frame costs whatever it holds: its header and its block headers.
const zstdFrameCost = 20

func (e *Encoder) estimateZstd(n *Node, sampled int, nulls []bool, rows int) int {
	bytes := 0
	for _, b := range n.Bufs {
		bytes += len(b.Data)
	}
	if sampled == rows {
		return bytes + validBytes(nulls, rows)
	}
	nullRows := 0
	for _, null := range nulls {
		if null {
			nullRows++
		}
	}
	valid := rows - scale(nullRows, sampled, rows)
	frames := (valid + zstdValuesPerFrame - 1) / zstdValuesPerFrame
	body := max(bytes-len(n.Bufs)*zstdFrameCost, 0)
	return scale(body, sampled, rows) + frames*zstdFrameCost + validBytes(nulls, rows)
}
