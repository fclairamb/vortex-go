package compress

import (
	"math/rand/v2"
	"testing"

	"github.com/fclairamb/vortex-go/internal/encode"
)

// TestStatsOfBytes checks that the statistics and the histogram of bytes with no null, which
// have a path of their own, are the ones of the same values with a validity that marks none
// null, which take the path of every integer: for every length around the 8 bytes of a step,
// for random bytes, for runs, and for bytes that are far from 0 and from 255.
func TestStatsOfBytes(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for n := 1; n <= 70; n++ {
		for _, kind := range []string{"random", "runs", "narrow", "constant"} {
			v := make([]uint8, n)
			for i := range v {
				switch kind {
				case "random":
					v[i] = uint8(rng.Uint32())
				case "runs":
					v[i] = uint8(i / (1 + n%5))
				case "narrow":
					v[i] = 100 + uint8(rng.IntN(20))
				default:
					v[i] = 7
				}
			}
			none := make([]bool, n)
			if got, want := statsOfInts(v, nil), statsOfInts(v, none); got != want {
				t.Fatalf("%s, %d bytes: %+v, want %+v", kind, n, got, want)
			}
			got, want := make([]int, 9), make([]int, 9)
			encode.Histogram(v, nil, got)
			encode.Histogram(v, none, want)
			for b := range got {
				if got[b] != want[b] {
					t.Fatalf("%s, %d bytes: histogram %v, want %v", kind, n, got, want)
				}
			}
		}
	}
}

// TestLongRuns checks the runs around the threshold and around the rows of a step, with no null
// against the count of all of them, and with a validity that marks none null.
func TestLongRuns(t *testing.T) {
	for n := 1; n < 1100; n += 1 + n/40 {
		for each := 1; each <= 6; each++ {
			ints, floats, runs := make([]int32, n), make([]float64, n), 1
			for i := range ints {
				ints[i], floats[i] = int32(i/each), float64(i/each)
				if i > 0 && ints[i] != ints[i-1] {
					runs++
				}
			}
			want := n >= runThreshold*runs
			with := statsOfInts(ints, make([]bool, n)).long
			long, valid := runsOf(floats, make([]bool, n))
			if longRuns(ints) != want || longRuns(floats) != want || with != want || long != want || valid != n {
				t.Fatalf("%d rows, runs of %d: want %v", n, each, want)
			}
		}
	}
}
