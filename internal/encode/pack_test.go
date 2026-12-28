package encode

import (
	"bytes"
	"math/rand/v2"
	"testing"

	"github.com/fclairamb/vortex-go/internal/unsafex"
)

// packNaive is pack for one whole block, one bit at a time, as the layout is defined: the values of
// the row r and the lane l of the block follow each other in the lane l, from its low bit.
func packNaive(raw []byte, width, w int) []byte {
	nb := 8 * width
	lanes, out := blockSize/nb, make([]byte, 128*w)
	for row := range nb {
		for l := range lanes {
			at := (flOrder[row/8]*16 + row%8*128 + l) * nb // the first bit of the value
			for b := range w {
				if raw[(at+b)/8]>>((at+b)%8)&1 == 0 {
					continue
				}
				word, bit := (row*w+b)/nb, (row*w+b)%nb
				to := (word*lanes+l)*nb + bit
				out[to/8] |= 1 << (to % 8)
			}
		}
	}
	return out
}

// TestPack packs random blocks of every type in every width, a whole one, one that is not aligned
// and one that is not full, and compares them with packNaive.
func TestPack(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	room := make([]uint64, blockSize+1)
	for i := range room {
		room[i] = rng.Uint64()
	}
	for _, width := range []int{1, 2, 4, 8} {
		size := blockSize * width
		full, shifted := unsafex.Bytes(room)[:size], unsafex.Bytes(room)[width:][:size]
		part := append(bytes.Clone(full[:size-3*width]), make([]byte, 3*width)...)
		for w := 1; w < 8*width; w++ {
			got := unsafex.Bytes(make([]uint64, 3*16*w))
			pack(got[:128*w], shifted, width, w)
			pack(got[128*w:], append(bytes.Clone(full), part[:size-3*width]...), width, w)
			for i, raw := range [][]byte{shifted, full, part} {
				if !bytes.Equal(got[i*128*w:][:128*w], packNaive(raw, width, w)) {
					t.Fatalf("block %d of %d-byte integers in %d bits", i, width, w)
				}
			}
		}
	}
}
