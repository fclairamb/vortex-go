package encode

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

// BenchmarkEncode is one encoder per encoding, on 64Ki values of a shape it likes, into the
// buffers of an Encoder that has already done the same work. MB/s is of the input.
func BenchmarkEncode(b *testing.B) {
	const n = 1 << 16
	rng := rand.New(rand.NewPCG(1, 2))
	small := make([]int64, n)
	runs := make([]int64, n)
	seq := make([]int64, n)
	same := make([]int64, n)
	floats := make([]float64, n)
	for i := range small {
		small[i] = int64(rng.IntN(1000))
		runs[i] = int64(i / 50)
		seq[i] = int64(3 + 2*i)
		same[i] = 7
		floats[i] = float64(rng.IntN(100000)) / 100
	}
	strs := make([]string, n)
	for i := range strs {
		strs[i] = "customer#" + string(rune('a'+rng.IntN(26))) + string(rune('a'+rng.IntN(26)))
	}
	bins := make([][]byte, n)
	for i, s := range strs {
		bins[i] = []byte(s)
	}
	e := New()
	cases := []struct {
		name  string
		bytes int
		run   func()
	}{
		{"bitpacked", 8 * n, func() { _, _ = BitPackBest(e, small, nil) }},
		{"for", 8 * n, func() { FoR(e, small, nil) }},
		{"zigzag", 8 * n, func() { ZigZag(e, small, nil) }},
		{"rle", 8 * n, func() { RLE(e, runs, nil) }},
		{"runend", 8 * n, func() { RunEnd(e, runs, nil) }},
		{"dict", 8 * n, func() { Dict(e, small, nil) }},
		{"sequence", 8 * n, func() { _, _ = Sequence(e, seq, nil) }},
		{"constant", 8 * n, func() { _, _ = Constant(e, same, nil) }},
		{"sparse", 8 * n, func() { _, _ = Sparse(e, same, nil) }},
		{"alp", 8 * n, func() { ALP(e, floats, nil) }},
		{"alprd", 8 * n, func() { _, _ = ALPRD(e, floats, nil) }},
		{"fsst", 14 * n, func() { FSSTStrings(e, strs, nil) }},
		{"onpair", 14 * n, func() { OnPairBytes(e, bins, nil) }},
		{"zstd", 8 * n, func() { Zstd(e, small, nil) }},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			e.Reset()
			c.run()
			b.SetBytes(int64(c.bytes))
			b.ReportAllocs()
			for b.Loop() {
				e.Reset()
				c.run()
			}
			b.ReportMetric(float64(n)*float64(b.N)/b.Elapsed().Seconds(), "values/s")
		})
	}
}

// BenchmarkOnPair is the two loops of OnPair on 100,000 rows of JSON of about 150 bytes, whose
// dictionary fills: the training, which reads 15% of the bytes, and the parse of every row with
// the dictionary it made. Both are the longest token at a position, which the parse asks more
// than 2 million times. MB/s is of the bytes read.
func BenchmarkOnPair(b *testing.B) {
	rng := rand.New(rand.NewPCG(1, 2))
	rows := make([][]byte, 100000)
	total := 0
	for i := range rows {
		rows[i] = fmt.Appendf(nil, `{"amount":%v,"created_at":"2023-11-%02dT%02d:%02d:%02dZ","email":"user%d@example.com","id":%d,"note":"order %d for customer %d","status":%q}`,
			rng.Float64()*1000, 1+rng.IntN(28), rng.IntN(24), rng.IntN(60), rng.IntN(60), rng.IntN(50000), i, rng.IntN(1e6), rng.IntN(5000),
			[]string{"active", "pending", "closed"}[rng.IntN(3)])
		total += len(rows[i])
	}
	s := New().onPairState()
	b.Run("train", func(b *testing.B) {
		b.SetBytes(int64(float64(total) * onPairFraction))
		for b.Loop() {
			s.train(rows, nil, total, onPairFraction)
		}
	})
	b.Run("parse", func(b *testing.B) {
		s.train(rows, nil, total, onPairFraction)
		b.SetBytes(int64(total))
		for b.Loop() {
			s.parse(rows, nil)
		}
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(len(s.codes)), "ns/token")
	})
}
