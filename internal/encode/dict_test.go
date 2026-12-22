package encode

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// TestClassifyBytes: the classes of bytes with no null are the ones of classifyWords, the
// general path: the same codes, the same first rows and the same counts.
func TestClassifyBytes(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	random, few := make([]byte, 5000), make([]byte, 5000)
	for i := range random {
		random[i] = byte(rng.Uint32())
		few[i] = 250 + byte(rng.IntN(3))
	}
	all := make([]byte, 256) // each value once, the largest first
	for i := range all {
		all[i] = byte(255 - i)
	}
	for name, v := range map[string][]byte{
		"none": {}, "one": {0}, "same": make([]byte, 100), "all": all, "few": few, "random": random,
	} {
		tables := func() *dictTables {
			return &dictTables{codes: make([]uint32, len(v)), first: make([]int32, len(v)+1), count: make([]int32, len(v)+1)}
		}
		got, want := tables(), tables()
		n := classifyBytes(got, v)
		m, nullCode := classifyWords(want, v, nil, 1<<14)
		if n != m || nullCode != -1 {
			t.Fatalf("%s: %d values, want %d (null %d)", name, n, m, nullCode)
		}
		if !slices.Equal(got.codes, want.codes) || !slices.Equal(got.first[:n], want.first[:n]) ||
			!slices.Equal(got.count[:n], want.count[:n]) {
			t.Fatalf("%s: other codes, first rows or counts than classifyWords", name)
		}
	}
}
