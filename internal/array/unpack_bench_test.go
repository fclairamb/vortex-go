package array

import (
	"fmt"
	"testing"
)

// BenchmarkUnpackBlock is the kernel of fastlanes.bitpacked: one block of 1024 values.
func BenchmarkUnpackBlock(b *testing.B) {
	for _, c := range []struct{ w, bits int }{{3, 8}, {11, 16}, {7, 32}, {20, 32}, {17, 64}, {40, 64}} {
		for _, ref := range []uint64{0, 1000} {
			b.Run(fmt.Sprintf("w%d_u%d_ref%d", c.w, c.bits, ref), func(b *testing.B) {
				packed := make([]byte, rowBytes*c.w)
				for i := range packed {
					packed[i] = byte(i*131 + i>>8)
				}
				out := make([]byte, blockSize*c.bits/8)
				b.SetBytes(int64(len(out)))
				for b.Loop() {
					unpackBlock(out, packed, c.w, c.bits, ref)
				}
			})
		}
	}
}
