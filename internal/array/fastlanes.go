package array

import "encoding/binary"

// blockSize is the number of values of a FastLanes block.
const blockSize = 1024

// flOrder is the order of the groups of 8 rows of a block.
var flOrder = [8]int{0, 4, 2, 6, 1, 5, 3, 7}

// rowBytes is the size of a row of a FastLanes block, in bytes: its lanes, each a word.
const rowBytes = 128

// unpackBlock unpacks the 1024 values of w bits of a FastLanes block into out, as
// little-endian words of the given number of bits, plus ref, wrapping: the reference of a
// fastlanes.for over the block, 0 for none. w is below bits when ref is not 0. packed is the
// 128*w bytes of the block.
//
// The block is laid out in lanes: a lane is one word wide, there are 1024/bits of them, and
// row r of lane l holds the value at position flOrder[r/8]*16 + (r%8)*128 + l. A lane packs
// its rows one after the other, from the low bit of its first word, a value that does not
// fit the end of a word going on in the same lane of the next word.
//
// A row is 128 bytes whatever the word, and it is unpacked 8 bytes at a time, which is 8, 4,
// 2 or 1 lanes: the same shift and the same mask go for every lane of the 8 bytes. What a
// shift brings in from the lane next to it is what the mask takes off.
//
// The reference is added to the 8 bytes at once too: a value has w bits, under the high bit
// of its lane, so the low bits of the reference add to it with no carry into the next lane,
// and its high bit then flips the high bit of the sum.
func unpackBlock(out, packed []byte, w, bits int, ref uint64) {
	out = out[:blockSize*bits/8]
	lanes := ^uint64(0) / (1<<(bits-1)<<1 - 1) // the low bit of each lane
	r := ref & (1<<(bits-1)<<1 - 1) * lanes
	switch {
	case w == 0 && r == 0:
		clear(out)
		return
	case w == 0:
		for j := 0; j < len(out); j += 8 {
			binary.LittleEndian.PutUint64(out[j:], r)
		}
		return
	case r != 0:
		unpackPlus(out, packed, w, bits, lanes, r)
		return
	}
	// With no reference, the loops have no add and no xor: a quarter faster.
	// A row starts at bit shift of word word of its lane: both move by w bits a row, with no
	// division.
	size, word, shift := bits/8, 0, 0
	for row := range bits {
		dst := out[(flOrder[row>>3]*16+row&7*128)*size:][:rowBytes]
		lo := packed[word*rowBytes:][:rowBytes]
		if end := shift + w; end <= bits {
			rowIn((*[rowBytes]byte)(dst), (*[rowBytes]byte)(lo), uint(shift), lanes*(1<<(w-1)<<1-1))
		} else {
			// The value starts in this word, bits-shift bits of it, and ends in the next one.
			hi := packed[(word+1)*rowBytes:][:rowBytes]
			rowAcross((*[rowBytes]byte)(dst), (*[rowBytes]byte)(lo), (*[rowBytes]byte)(hi), uint(shift), uint(bits-shift),
				lanes*(1<<(bits-shift)-1), lanes*(1<<(end-bits)-1))
		}
		if shift += w; shift >= bits {
			shift -= bits
			word++
		}
	}
}

// unpackPlus is unpackBlock for a reference r, in every lane, that is not 0, and w above 0.
func unpackPlus(out, packed []byte, w, bits int, lanes, r uint64) {
	high := lanes << (bits - 1)
	rl, rh := r&^high, r&high
	size, word, shift := bits/8, 0, 0
	for row := range bits {
		dst := out[(flOrder[row>>3]*16+row&7*128)*size:][:rowBytes]
		lo := packed[word*rowBytes:][:rowBytes]
		if end := shift + w; end <= bits {
			rowInPlus((*[rowBytes]byte)(dst), (*[rowBytes]byte)(lo), uint(shift), lanes*(1<<(w-1)<<1-1), rl, rh)
		} else {
			hi := packed[(word+1)*rowBytes:][:rowBytes]
			rowAcrossPlus((*[rowBytes]byte)(dst), (*[rowBytes]byte)(lo), (*[rowBytes]byte)(hi), uint(shift), uint(bits-shift),
				lanes*(1<<(bits-shift)-1), lanes*(1<<(end-bits)-1), rl, rh)
		}
		if shift += w; shift >= bits {
			shift -= bits
			word++
		}
	}
}

// unpack decodes the values of w bits of the blocks of packed, starting at value offset of
// the first block, into out, which they fill, plus ref (see unpackBlock). A whole block is
// unpacked where it goes.
func unpack(out, packed []byte, w, offset, bits int, ref uint64) {
	var block [blockSize * 8]byte
	size, blockBytes := bits/8, rowBytes*w
	for b := 0; len(out) > 0; b++ {
		in := packed[b*blockBytes:][:blockBytes]
		if offset == 0 && len(out) >= blockSize*size {
			unpackBlock(out, in, w, bits, ref)
			out = out[blockSize*size:]
			continue
		}
		unpackBlock(block[:], in, w, bits, ref)
		n := copy(out, block[offset*size:blockSize*size])
		out = out[n:]
		offset = 0
	}
}

// unpackWidth is unpack for the integers of the given width in bytes.
func unpackWidth(width int, out, packed []byte, w, offset, rows int, ref uint64) {
	unpack(out[:rows*width], packed, w, offset, 8*width, ref)
}

// The four loops of a row, each a function of its own, and unrolled: inside unpackBlock the
// compiler ran out of registers and kept the index of the loop on the stack, which a row then
// waited for at every word (on amd64 the count of a shift has to be in CX). A word of a row is
// at a constant place of its 128 bytes, so there is no index and no test left: a block takes
// 40% less time (BenchmarkUnpackBlock). They are too long to be inlined, which is the point:
// each has the registers for itself.

// rowIn unpacks a row whose values are whole in the words of lo: 8 bytes at a time, the
// values from bit shift of each lane.

func rowIn(dst, lo *[rowBytes]byte, shift uint, mask uint64) {
	le := binary.LittleEndian
	le.PutUint64(dst[0:], le.Uint64(lo[0:])>>(shift&63)&mask)
	le.PutUint64(dst[8:], le.Uint64(lo[8:])>>(shift&63)&mask)
	le.PutUint64(dst[16:], le.Uint64(lo[16:])>>(shift&63)&mask)
	le.PutUint64(dst[24:], le.Uint64(lo[24:])>>(shift&63)&mask)
	le.PutUint64(dst[32:], le.Uint64(lo[32:])>>(shift&63)&mask)
	le.PutUint64(dst[40:], le.Uint64(lo[40:])>>(shift&63)&mask)
	le.PutUint64(dst[48:], le.Uint64(lo[48:])>>(shift&63)&mask)
	le.PutUint64(dst[56:], le.Uint64(lo[56:])>>(shift&63)&mask)
	le.PutUint64(dst[64:], le.Uint64(lo[64:])>>(shift&63)&mask)
	le.PutUint64(dst[72:], le.Uint64(lo[72:])>>(shift&63)&mask)
	le.PutUint64(dst[80:], le.Uint64(lo[80:])>>(shift&63)&mask)
	le.PutUint64(dst[88:], le.Uint64(lo[88:])>>(shift&63)&mask)
	le.PutUint64(dst[96:], le.Uint64(lo[96:])>>(shift&63)&mask)
	le.PutUint64(dst[104:], le.Uint64(lo[104:])>>(shift&63)&mask)
	le.PutUint64(dst[112:], le.Uint64(lo[112:])>>(shift&63)&mask)
	le.PutUint64(dst[120:], le.Uint64(lo[120:])>>(shift&63)&mask)
}

// rowAcross unpacks a row whose values start at bit shift of the words of lo, low bits of
// them, and end in the words of hi.

func rowAcross(dst, lo, hi *[rowBytes]byte, shift, low uint, loMask, hiMask uint64) {
	le := binary.LittleEndian
	le.PutUint64(dst[0:], le.Uint64(lo[0:])>>(shift&63)&loMask|le.Uint64(hi[0:])&hiMask<<(low&63))
	le.PutUint64(dst[8:], le.Uint64(lo[8:])>>(shift&63)&loMask|le.Uint64(hi[8:])&hiMask<<(low&63))
	le.PutUint64(dst[16:], le.Uint64(lo[16:])>>(shift&63)&loMask|le.Uint64(hi[16:])&hiMask<<(low&63))
	le.PutUint64(dst[24:], le.Uint64(lo[24:])>>(shift&63)&loMask|le.Uint64(hi[24:])&hiMask<<(low&63))
	le.PutUint64(dst[32:], le.Uint64(lo[32:])>>(shift&63)&loMask|le.Uint64(hi[32:])&hiMask<<(low&63))
	le.PutUint64(dst[40:], le.Uint64(lo[40:])>>(shift&63)&loMask|le.Uint64(hi[40:])&hiMask<<(low&63))
	le.PutUint64(dst[48:], le.Uint64(lo[48:])>>(shift&63)&loMask|le.Uint64(hi[48:])&hiMask<<(low&63))
	le.PutUint64(dst[56:], le.Uint64(lo[56:])>>(shift&63)&loMask|le.Uint64(hi[56:])&hiMask<<(low&63))
	le.PutUint64(dst[64:], le.Uint64(lo[64:])>>(shift&63)&loMask|le.Uint64(hi[64:])&hiMask<<(low&63))
	le.PutUint64(dst[72:], le.Uint64(lo[72:])>>(shift&63)&loMask|le.Uint64(hi[72:])&hiMask<<(low&63))
	le.PutUint64(dst[80:], le.Uint64(lo[80:])>>(shift&63)&loMask|le.Uint64(hi[80:])&hiMask<<(low&63))
	le.PutUint64(dst[88:], le.Uint64(lo[88:])>>(shift&63)&loMask|le.Uint64(hi[88:])&hiMask<<(low&63))
	le.PutUint64(dst[96:], le.Uint64(lo[96:])>>(shift&63)&loMask|le.Uint64(hi[96:])&hiMask<<(low&63))
	le.PutUint64(dst[104:], le.Uint64(lo[104:])>>(shift&63)&loMask|le.Uint64(hi[104:])&hiMask<<(low&63))
	le.PutUint64(dst[112:], le.Uint64(lo[112:])>>(shift&63)&loMask|le.Uint64(hi[112:])&hiMask<<(low&63))
	le.PutUint64(dst[120:], le.Uint64(lo[120:])>>(shift&63)&loMask|le.Uint64(hi[120:])&hiMask<<(low&63))
}

// rowInPlus is rowIn plus the reference: its low bits rl, then its high bit rh.

func rowInPlus(dst, lo *[rowBytes]byte, shift uint, mask, rl, rh uint64) {
	le := binary.LittleEndian
	le.PutUint64(dst[0:], (le.Uint64(lo[0:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[8:], (le.Uint64(lo[8:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[16:], (le.Uint64(lo[16:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[24:], (le.Uint64(lo[24:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[32:], (le.Uint64(lo[32:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[40:], (le.Uint64(lo[40:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[48:], (le.Uint64(lo[48:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[56:], (le.Uint64(lo[56:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[64:], (le.Uint64(lo[64:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[72:], (le.Uint64(lo[72:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[80:], (le.Uint64(lo[80:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[88:], (le.Uint64(lo[88:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[96:], (le.Uint64(lo[96:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[104:], (le.Uint64(lo[104:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[112:], (le.Uint64(lo[112:])>>(shift&63)&mask+rl)^rh)
	le.PutUint64(dst[120:], (le.Uint64(lo[120:])>>(shift&63)&mask+rl)^rh)
}

// rowAcrossPlus is rowAcross plus the reference: its low bits rl, then its high bit rh.

func rowAcrossPlus(dst, lo, hi *[rowBytes]byte, shift, low uint, loMask, hiMask, rl, rh uint64) {
	le := binary.LittleEndian
	le.PutUint64(dst[0:], (le.Uint64(lo[0:])>>(shift&63)&loMask|le.Uint64(hi[0:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[8:], (le.Uint64(lo[8:])>>(shift&63)&loMask|le.Uint64(hi[8:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[16:], (le.Uint64(lo[16:])>>(shift&63)&loMask|le.Uint64(hi[16:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[24:], (le.Uint64(lo[24:])>>(shift&63)&loMask|le.Uint64(hi[24:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[32:], (le.Uint64(lo[32:])>>(shift&63)&loMask|le.Uint64(hi[32:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[40:], (le.Uint64(lo[40:])>>(shift&63)&loMask|le.Uint64(hi[40:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[48:], (le.Uint64(lo[48:])>>(shift&63)&loMask|le.Uint64(hi[48:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[56:], (le.Uint64(lo[56:])>>(shift&63)&loMask|le.Uint64(hi[56:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[64:], (le.Uint64(lo[64:])>>(shift&63)&loMask|le.Uint64(hi[64:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[72:], (le.Uint64(lo[72:])>>(shift&63)&loMask|le.Uint64(hi[72:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[80:], (le.Uint64(lo[80:])>>(shift&63)&loMask|le.Uint64(hi[80:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[88:], (le.Uint64(lo[88:])>>(shift&63)&loMask|le.Uint64(hi[88:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[96:], (le.Uint64(lo[96:])>>(shift&63)&loMask|le.Uint64(hi[96:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[104:], (le.Uint64(lo[104:])>>(shift&63)&loMask|le.Uint64(hi[104:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[112:], (le.Uint64(lo[112:])>>(shift&63)&loMask|le.Uint64(hi[112:])&hiMask<<(low&63)+rl)^rh)
	le.PutUint64(dst[120:], (le.Uint64(lo[120:])>>(shift&63)&loMask|le.Uint64(hi[120:])&hiMask<<(low&63)+rl)^rh)
}
