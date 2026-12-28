package pco

import (
	"math"
	"math/bits"
	"slices"
	"sync"
)

// The histogram of the latents of a chunk, and the bins it is cut in. The bins of the histogram
// hold about the same number of latents each, kept whole around the values that repeat: what
// they need of the latents is the ones at their bounds, not all of them sorted.

// histogram is the bins that a chunk starts from, and the cut of them in fewer bins.
type histogram struct {
	pos   []int32  // the rank of the first latent of each bin, then the number of latents
	lows  []uint64 // the smallest latent of each bin
	highs []uint64 // the largest
	dp    []float64
	from  []int32 // the bins of the best cut, by the bin after the last of each
}

// maxCounted is the largest range of the latents that are counted by their value: the
// counters of a larger one leave the cache.
const maxCounted = 1 << 17

// countLanes is the counters of a value, taken in turn: an increment waits for the one before
// it when the two are of the same value. Only a small range has them.
const (
	countLanes = 4
	laneRange  = 1 << 10
)

// histogram cuts the latents lat in at most nbins bins of about the same number of latents.
func (c *Coder) histogram(h *histogram, lat []uint64, nbins int) {
	lo, hi := lat[0], lat[0]
	for _, x := range lat {
		lo, hi = min(lo, x), max(hi, x)
	}
	h.pos, h.lows, h.highs = h.pos[:0], h.lows[:0], h.highs[:0]
	if hi-lo < uint64(min(4*len(lat), maxCounted)) {
		h.fromCounts(c.count(lat, lo, int(hi-lo)+1), lo, len(lat), nbins)
		return
	}
	c.sorted = append(c.sorted[:0], lat...)
	c.sortTmp = grow(c.sortTmp, len(lat))
	c.nbins, c.total = nbins, len(lat)
	c.partition(0, len(lat))
	h.fromSorted(c.sorted, nbins)
}

// count counts the latents by their value, lo being the smallest and size the values there are
// from it to the largest.
func (c *Coder) count(lat []uint64, lo uint64, size int) []uint32 {
	if size > laneRange {
		c.counts = grow(c.counts, size)
		counts := c.counts
		clear(counts)
		for _, x := range lat {
			counts[x-lo]++
		}
		return counts
	}
	c.counts = grow(c.counts, countLanes*size)
	clear(c.counts)
	c0, c1 := c.counts[:size], c.counts[size:2*size]
	c2, c3 := c.counts[2*size:3*size], c.counts[3*size:]
	for ; len(lat) >= countLanes; lat = lat[countLanes:] {
		c0[lat[0]-lo]++
		c1[lat[1]-lo]++
		c2[lat[2]-lo]++
		c3[lat[3]-lo]++
	}
	for _, x := range lat {
		c0[x-lo]++
	}
	for i := range c0 {
		c0[i] += c1[i] + c2[i] + c3[i]
	}
	return c0
}

// fromCounts makes the bins of n latents from the counts of their values, the first one being lo.
func (h *histogram) fromCounts(counts []uint32, lo uint64, n, nbins int) {
	h.pos, h.lows = append(h.pos, 0), append(h.lows, lo)
	// the latents of rank from to end are of the value v, and prev is the value before
	v, prev, from, end := 0, 0, 0, int(counts[0])
	last := 0
	for k := 1; k < nbins; k++ {
		p := k * n / nbins
		if p <= last {
			continue
		}
		for end <= p {
			prev, from = v, end
			for v++; counts[v] == 0; v++ {
			}
			end += int(counts[v])
		}
		if p > from {
			// the value is on both sides of p: the bound goes to its nearest end
			if from > last && p-from <= end-p {
				p = from
			} else {
				if p = end; p == n {
					break
				}
				prev, from = v, end
				for v++; counts[v] == 0; v++ {
				}
				end += int(counts[v])
			}
		}
		h.highs = append(h.highs, lo+uint64(prev))
		h.pos, h.lows = append(h.pos, int32(p)), append(h.lows, lo+uint64(v))
		last = p
	}
	h.pos, h.highs = append(h.pos, int32(n)), append(h.highs, lo+uint64(len(counts)-1))
}

// fromSorted makes the bins of the latents s, which partition sorted as far as the bounds of
// the bins need it.
func (h *histogram) fromSorted(s []uint64, nbins int) {
	n := len(s)
	h.pos = append(h.pos, 0)
	last := 0
	for k := 1; k < nbins; k++ {
		p := k * n / nbins
		if p <= last {
			continue
		}
		if s[p-1] == s[p] {
			a, b := lower(s, s[p]), upper(s, s[p])
			if a > last && p-a <= b-p {
				p = a
			} else if p = b; p == n {
				break
			}
		}
		h.pos = append(h.pos, int32(p))
		last = p
	}
	h.pos = append(h.pos, int32(n))
	for i, p := range h.pos[1:] {
		b := s[h.pos[i]:p]
		lo, hi := b[0], b[0]
		for _, x := range b {
			lo, hi = min(lo, x), max(hi, x)
		}
		h.lows, h.highs = append(h.lows, lo), append(h.highs, hi)
	}
}

// partBits is the bits of a latent that a step of partition splits on, at most, and partSmall
// the latents that are sorted by comparing them.
const (
	partBits  = 11
	partSmall = 48
)

// partition sorts the latents lo to hi of c.sorted, all of them between the ones before and the
// ones after, as far as the bounds of the bins need it: they are split on their high bits, and a
// part is only split again when it holds the rank of a bound. The latent of each of those ranks
// is then in its place, between parts that are under and over it, and so are the ones equal to it.
func (c *Coder) partition(lo, hi int) {
	s := c.sorted[lo:hi]
	if len(s) <= partSmall {
		slices.Sort(s)
		return
	}
	least, most := s[0], s[0]
	for _, x := range s {
		least, most = min(least, x), max(most, x)
	}
	if least == most {
		return
	}
	// about 16 latents a part
	width := min(max(bits.Len(uint(len(s)))-5, 4), partBits)
	shift := uint(max(bits.Len64(most-least)-width, 0))
	var ends [1 << partBits]int32
	for _, x := range s {
		ends[(x-least)>>shift&(1<<partBits-1)]++
	}
	at := int32(0)
	parts := ends[:(most-least)>>shift+1]
	for i, n := range parts {
		parts[i], at = at, at+n
	}
	tmp := c.sortTmp[:len(s)]
	for _, x := range s {
		p := &ends[(x-least)>>shift&(1<<partBits-1)]
		tmp[*p] = x
		*p++
	}
	copy(s, tmp)
	if shift == 0 {
		return // the latents of a part are the same
	}
	from := lo
	for _, end := range parts {
		to := lo + int(end)
		if c.bounded(from, to) {
			c.partition(from, to)
		}
		from = to
	}
}

// bounded says whether the bound of a bin is between the ranks from and to: at one of them, it
// is between two parts, whose latents are not the same.
func (c *Coder) bounded(from, to int) bool {
	k := ((from+1)*c.nbins + c.total - 1) / c.total // the first k whose bound is after from
	return k < c.nbins && k*c.total/c.nbins < to
}

// logTable is the base 2 logarithms of the numbers up to 1<<logBits.
const logBits = 12

var logTable = sync.OnceValue(func() *[1<<logBits + 1]float64 {
	t := new([1<<logBits + 1]float64)
	for i := range t {
		t[i] = math.Log2(float64(i))
	}
	return t
})

// cut looks for the bins, made of the ones of the histogram, that take the fewest bits for the
// latents, of nb bits, and returns those bits, an estimate. The bins are in from.
func (h *histogram) cut(nb int) float64 {
	nu := len(h.lows)
	m := int(h.pos[nu])
	meta := float64(ansEst(m) + nb + bits.Len(uint(nb)))
	h.dp, h.from = grow(h.dp, nu+1), grow(h.from, nu+1)
	h.dp[0] = 0
	lm := math.Log2(float64(m))
	logs := logTable()
	for i := 1; i <= nu; i++ {
		end, high := h.pos[i], h.highs[i-1]
		best, from := math.Inf(1), 0
		pos, lows, dp := h.pos[:i], h.lows[:i], h.dp[:i]
		for j, low := range lows {
			n := uint32(end - pos[j])
			var lg float64
			if n <= 1<<logBits {
				lg = logs[n]
			} else {
				lg = log2(logs, n)
			}
			cost := dp[j] + float64(int32(n))*(lm-lg+float64(int32(bits.Len64(high-low))))
			if cost < best {
				best, from = cost, j
			}
		}
		h.dp[i], h.from[i] = best+meta, int32(from)
	}
	return h.dp[nu]
}

// log2 is the base 2 logarithm of n, more than 1<<logBits, from the ones of the table around it.
func log2(logs *[1<<logBits + 1]float64, n uint32) float64 {
	e := uint(bits.Len32(n)-logBits) & 31
	i, f := n>>e, float64(int32(n&(1<<e-1)))/float64(int32(1)<<e)
	i &= 1<<logBits - 1
	return logs[i] + (logs[i+1]-logs[i])*f + float64(int32(e))
}
