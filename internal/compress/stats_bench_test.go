package compress

import (
	"math/rand/v2"
	"testing"

	"github.com/fclairamb/vortex-go/internal/encode"
)

// BenchmarkByteStats is the statistics and the histogram of the bytes of a uuid column,
// which are random.
func BenchmarkByteStats(b *testing.B) {
	rng := rand.New(rand.NewPCG(3, 4))
	v := make([]uint8, 1<<20)
	for i := range v {
		v[i] = uint8(rng.Uint32())
	}
	b.Run("stats", func(b *testing.B) {
		b.SetBytes(int64(len(v)))
		for b.Loop() {
			if st := statsOfInts(v, nil); st.valid != len(v) {
				b.Fatal(st)
			}
		}
	})
	b.Run("histogram", func(b *testing.B) {
		b.SetBytes(int64(len(v)))
		h := make([]int, 9)
		for b.Loop() {
			encode.Histogram(v, nil, h)
		}
	})
}
