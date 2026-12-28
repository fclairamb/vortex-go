package pco

import (
	"encoding/binary"
	"math"
	"math/bits"
	"slices"
)

// The write side of the package: a Coder turns the numbers of a column into the chunks of the
// wrapped format that the reader (Header.Chunk, Chunk.Page) takes back.
//
// The stream is valid Pco, which any reader of the format decodes to the same numbers. It is not
// the stream of the pco crate (Apache-2.0, https://github.com/pcodec/pcodec), whose search is
// larger: this encoder keeps from it the classic and float-multiplier modes, the consecutive
// deltas of order 1 and 2, the bins found by sorting the latents and cutting them where the
// total of the entropy of the bins and of their offset bits is the smallest, and the tANS
// tables of the format.

// ChunkN is the most numbers a chunk holds, as in the crate (DEFAULT_MAX_PAGE_N).
const ChunkN = 1 << 18

const (
	level       = 8          // the default compression level of the crate
	maxBins     = 1 << level // the bins the histogram starts from
	sampleRuns  = 4          // the runs of the sample a mode is chosen on
	sampleRunN  = 1024       // the numbers of a run
	maxOrder    = 2          // the highest consecutive delta order tried
	floatTol    = 16         // the units in the last place that a multiple of the base may be off
	headerMajor = 4          // the format version written
	headerMinor = 1
	maxANSEst   = level + 2 // the tANS size the bins are optimized for
)

// WriteHeader appends the header of a stream, written once before the chunks.
func WriteHeader(dst []byte) []byte { return append(dst, headerMajor, headerMinor) }

// Coded is a chunk: its metadata, its pages, and the numbers of each page.
type Coded struct {
	Meta  []byte
	Pages [][]byte
	N     []int
}

// grow returns s with n elements, kept when it is large enough. What it holds is not cleared.
func grow[E any](s []E, n int) []E {
	if cap(s) < n {
		return make([]E, n, n+n/2)
	}
	return s[:n]
}

// bitWriter writes a little-endian bit stream.
type bitWriter struct {
	buf []byte
	acc uint64
	n   int // bits in acc
}

func (w *bitWriter) write(v uint64, n int) {
	if n == 0 {
		return
	}
	if n < 64 {
		v &= 1<<n - 1
	}
	w.acc |= v << uint(w.n)
	w.n += n
	if w.n >= 64 {
		w.buf = binary.LittleEndian.AppendUint64(w.buf, w.acc)
		w.n -= 64
		w.acc = 0
		if w.n > 0 {
			w.acc = v >> uint(n-w.n)
		}
	}
}

// align pads to the next byte with zeros.
func (w *bitWriter) align() {
	for i := 0; i < w.n; i += 8 {
		w.buf = append(w.buf, byte(w.acc>>uint(i)))
	}
	w.acc, w.n = 0, 0
}

// plan is how a chunk is coded.
type plan struct {
	base  uint64 // the base of the float multiplier mode, as a latent
	bits  uint64 // and as the bits of a float
	order int    // the consecutive delta order, 0 for none
	mult  bool
}

// binCode is how a latent of a bin is written.
type binCode struct {
	lower uint64
	// the state x of the coder, from the size of the table to twice it, writes its low
	// (x+nb)>>16 bits, k, and goes to the state states[next+x>>k]
	nb      uint32
	next    int32
	offBits uint8
}

// table is a latent variable of a chunk: its bins, and the tANS table they give.
type table struct {
	lowers  []uint64
	offBits []uint8
	weights []uint32
	counts  []int
	fw      []float64
	cnt     []uint32
	sym     []uint32 // per state
	// the bin of each latent, by its difference with the smallest one, when their range is
	// small, and else the lowers again, to a power of two, for a search with no branch
	binOf  []uint8
	search []uint64
	maxOff int // the largest of offBits
	ansLog int
	codes  [maxBins]binCode
	states [1 << maxANSEst]uint16 // the states of each symbol, in the order of the table
}

// varEnc is a table, and the symbols of the latents of a page.
type varEnc struct {
	bins []uint8  // the bin of each latent
	ans  []uint32 // the bits the tANS coder writes for it, and their number above them
	table
	init [interleaving]uint32
}

type seg struct{ start, n int }

// Coder codes numbers. The memory it uses is kept from one call to the next.
type Coder struct {
	w      bitWriter
	out    []byte
	marks  []int
	coded  []Coded
	pages  [][]byte
	pageN  []int
	prim   []uint64
	sec    []uint64
	state  []uint64
	segs   []seg
	sample []seg
	// the training of the bins
	sorted  []uint64
	sortTmp []uint64
	counts  []uint32
	tried   [2]histogram // of prim and sec
	best    [2]histogram // the ones of the best plan
	cuts    []int32
	vars    [2]varEnc
	bins    int // the bins of the histograms, see binsFor
	nbins   int // the bins and the latents of the histogram that partition sorts for
	total   int
	t       Type
	measure bool
}

// Measure makes the pages of the next calls ones that are only measured: their bytes are not
// written, and their sizes are the ones of the pages Compress writes.
func (c *Coder) Measure(on bool) { c.measure = on }

// Compress codes the numbers vals, the bits of numbers of type t in their low bits, in chunks
// of at most ChunkN numbers and pages of about pageN. What it returns is valid until the next
// call.
func (c *Coder) Compress(t Type, vals []uint64, pageN int) []Coded {
	c.t = t
	c.out = c.out[:0]
	c.marks, c.pageN = c.marks[:0], c.pageN[:0]
	for start := 0; start < len(vals); start += ChunkN {
		c.chunk(vals[start:min(start+ChunkN, len(vals))], pageN)
	}
	c.coded, c.pages = c.coded[:0], c.pages[:0]
	pos, m, p := 0, 0, 0
	for m < len(c.marks) {
		k := c.marks[m] // the pages of the chunk
		meta := c.out[pos:c.marks[m+1]]
		pos = c.marks[m+1]
		first := len(c.pages)
		for i := range k {
			c.pages = append(c.pages, c.out[pos:c.marks[m+2+i]:c.marks[m+2+i]])
			pos = c.marks[m+2+i]
		}
		c.coded = append(c.coded, Coded{Meta: meta[:len(meta):len(meta)], Pages: c.pages[first:], N: c.pageN[p : p+k]})
		m += 2 + k
		p += k
	}
	return c.coded
}

func (c *Coder) chunk(vals []uint64, pageN int) {
	n := len(vals)
	pages := (n + pageN - 1) / pageN
	c.segs = c.segs[:0]
	for i := range pages {
		size := n / pages
		if i < n%pages {
			size++
		}
		start := 0
		if i > 0 {
			last := c.segs[i-1]
			start = last.start + last.n
		}
		c.segs = append(c.segs, seg{start, size})
	}
	c.bins = binsFor(n) // the plans of the chunk are compared with as many
	pl := c.choose(vals, n/pages)
	c.split(pl, vals, c.segs)
	if pages > 1 || len(c.sample) > 1 { // else the sample is the page
		c.histograms(&c.best, pl)
	}
	c.train(&c.vars[0].table, &c.best[0])
	if pl.mult {
		c.train(&c.vars[1].table, &c.best[1])
	}
	c.w = bitWriter{buf: c.out}
	c.meta(pl)
	c.w.align()
	c.out = c.w.buf
	c.marks = append(c.marks, pages, len(c.out))
	pOff, sOff := 0, 0
	for i, s := range c.segs {
		cnt := s.n - pl.order
		c.page(pl, i, s.n, c.prim[pOff:pOff+cnt], c.sec[min(sOff, len(c.sec)):min(sOff+s.n, len(c.sec))])
		c.marks = append(c.marks, len(c.out))
		c.pageN = append(c.pageN, s.n)
		pOff += cnt
		sOff += s.n
	}
}

// choose is the plan of a chunk, the one that codes a sample of it in the fewest bits.
func (c *Coder) choose(vals []uint64, pageMin int) plan {
	t, n := c.t, len(vals)
	segs := c.sample[:0]
	if n > sampleRuns*sampleRunN {
		for i := range sampleRuns {
			segs = append(segs, seg{i * (n - sampleRunN) / (sampleRuns - 1), sampleRunN})
		}
	} else {
		segs = append(segs, seg{0, n})
	}
	hi := min(maxOrder, pageMin-1)
	best, bestCost := plan{}, math.Inf(1)
	try := func(p plan) {
		before := math.Inf(1)
		for o := 0; o <= hi; o++ {
			p.order = o
			c.split(p, vals, segs)
			cost := c.histograms(&c.tried, p)
			// a plan has to be 1% smaller to win: the estimate is a sample, and a tie is the simpler plan
			if cost < bestCost*0.99 {
				best, bestCost = p, cost
				c.best, c.tried = c.tried, c.best
			}
			if cost >= before {
				return // the crate stops there too: the next order is almost never better
			}
			before = cost
		}
	}
	try(plan{})
	if t.Float() {
		if bb, ok := c.findBase(vals, segs); ok {
			try(plan{mult: true, bits: bb, base: t.floatToOrdered(bb)})
		}
	}
	c.sample = segs
	return best
}

// histograms makes the histograms of prim, and of sec when the plan p has it, cuts them, and
// returns the bits that the latents take.
func (c *Coder) histograms(h *[2]histogram, p plan) float64 {
	nb := c.t.Bits()
	c.histogram(&h[0], c.prim, c.bins)
	total := h[0].cut(nb)
	if p.mult {
		c.histogram(&h[1], c.sec, c.bins)
		total += h[1].cut(nb)
	}
	return total
}

// split fills prim and sec with the latents of the segments, and state with their delta states.
func (c *Coder) split(p plan, vals []uint64, segs []seg) {
	t := c.t
	n := 0
	for _, s := range segs {
		n += s.n
	}
	c.prim, c.sec, c.state = grow(c.prim, n), c.sec[:0], c.state[:0]
	at := 0
	for _, s := range segs {
		a, src := c.prim[at:at+s.n], vals[s.start:s.start+s.n]
		switch {
		case p.mult:
			for i, x := range src {
				l, adj := multLatents(t, p.bits, x)
				a[i] = l
				c.sec = append(c.sec, adj)
			}
		case t.Float():
			mask, mid, sh := t.mask(), t.mid(), uint(64-t.Bits())
			for i, x := range src {
				a[i] = (x ^ (uint64(int64(x<<sh)>>63) | mid)) & mask // floatToOrdered
			}
		default:
			flip := uint64(0)
			if t.Signed() {
				flip = t.mid()
			}
			for i, x := range src {
				a[i] = x ^ flip
			}
		}
		at += len(c.delta(a, p.order))
	}
	c.prim = c.prim[:at]
}

// delta replaces the latents a by their consecutive deltas of this order, whose first latents
// go to state.
func (c *Coder) delta(a []uint64, order int) []uint64 {
	mask, mid := c.t.mask(), uint64(0)
	for o := range order {
		if o == order-1 {
			mid = c.t.mid() // the last deltas are signed: the middle of the range is their zero
		}
		prev := a[0]
		c.state = append(c.state, prev)
		for i, x := range a[1:] {
			a[i] = (x - prev + mid) & mask
			prev = x
		}
		a = a[:len(a)-1]
	}
	return a
}

// toFloat64 is the float of the bits of a number of type t.
func toFloat64(t Type, b uint64) float64 {
	switch t {
	case F16:
		return float64(f16ToF32(uint16(b)))
	case F32:
		return float64(math.Float32frombits(uint32(b)))
	}
	return math.Float64frombits(b)
}

// fromFloat64 is the bits of the float of type t nearest to f.
func fromFloat64(t Type, f float64) uint64 {
	switch t {
	case F16:
		return uint64(f32ToF16(float32(f)))
	case F32:
		return uint64(math.Float32bits(float32(f)))
	}
	return math.Float64bits(f)
}

// multLatents splits the float x (as bits) over the base bb: the latent of the integer k that
// is nearest to x/base, and the adjustment that takes k*base to x.
func multLatents(t Type, bb, x uint64) (l, adj uint64) {
	mid, mant := t.mid(), mantissaBits(t)
	k := 0.0
	if q := toFloat64(t, x) / toFloat64(t, bb); !math.IsNaN(q) && !math.IsInf(q, 0) {
		k = math.Round(q)
	}
	abs := fromFloat64(t, math.Abs(k))
	if exp := (uint64(1)<<(t.Bits()-1-mant) - 1) << mant; abs&exp == exp { // too large for the type
		k, abs = 0, 0
	}
	a := uint64(math.Abs(k))
	if gpi := uint64(1) << (mant + 1); abs >= numericalBits(t, gpi) {
		a = abs - numericalBits(t, gpi) + gpi
	}
	l = mid | a
	if k < 0 {
		l = mid - 1 - a
	}
	approx := floatMul(t, intFloatFromLatent(t, l), bb)
	return l, (t.floatToOrdered(x) - t.floatToOrdered(approx) - mid) & t.mask()
}

// findBase looks for a decimal base, 1, 0.1, 0.01..., that the numbers of the sample are all
// multiples of, give or take a few units in the last place: the first one that is.
func (c *Coder) findBase(vals []uint64, segs []seg) (uint64, bool) {
	t := c.t
	mask, mid, sh := t.mask(), t.mid(), uint(64-t.Bits())
	for d := 0; d <= 3*mantissaBits(t)/10; d++ {
		bb := fromFloat64(t, math.Pow10(-d))
		ok := true
		for _, s := range segs {
			for _, x := range vals[s.start : s.start+s.n] {
				if f := toFloat64(t, x); math.IsNaN(f) || math.IsInf(f, 0) {
					continue
				}
				_, adj := multLatents(t, bb, x)
				if abs64(int64(((adj-mid)&mask)<<sh)>>sh) > floatTol {
					ok = false
					break
				}
			}
			if !ok {
				break
			}
		}
		if ok {
			return bb, true
		}
	}
	return 0, false
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// lower is the first index of s whose value is at least x, upper the first one above x.
func lower(s []uint64, x uint64) int {
	lo, hi := 0, len(s)
	for lo < hi {
		if mid := (lo + hi) / 2; s[mid] < x {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

func upper(s []uint64, x uint64) int {
	lo, hi := 0, len(s)
	for lo < hi {
		if mid := (lo + hi) / 2; s[mid] <= x {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// binsFor is the bins that the histograms of a chunk of n numbers start from, as many as the
// crate takes (choose_unoptimized_bins_log): maxBins from 4096 numbers, fewer under. The search of
// the cut is quadratic in them, and most of the chunks are the ones of a sample of about a
// thousand rows, where 256 bins would have 4 latents each.
func binsFor(n int) int {
	fast := max(bits.Len(uint(n))-5, 0) // 16 latents a bin or more
	if fast >= level {
		return maxBins
	}
	return 1 << (fast + (level-fast)/2)
}

// ansEst is the base 2 logarithm of the tANS size the bins of m latents are optimized for.
func ansEst(m int) int {
	if m <= 1 {
		return 0
	}
	return min(maxANSEst, bits.Len(uint(m-1)))
}

// train makes the bins and the tANS table of the latents whose histogram is h.
func (c *Coder) train(tb *table, h *histogram) {
	c.cuts = c.cuts[:0]
	for i := int32(len(h.lows)); i > 0; i = h.from[i] {
		c.cuts = append(c.cuts, i)
	}
	slices.Reverse(c.cuts)
	nBins := len(c.cuts)
	tb.lowers, tb.offBits = grow(tb.lowers, nBins), grow(tb.offBits, nBins)
	tb.counts = grow(tb.counts, nBins)
	tb.maxOff = 0
	prev := int32(0)
	for b, cut := range c.cuts {
		tb.lowers[b] = h.lows[prev]
		off := bits.Len64(h.highs[cut-1] - h.lows[prev])
		tb.offBits[b] = uint8(off)
		tb.maxOff = max(tb.maxOff, off)
		tb.counts[b] = int(h.pos[cut] - h.pos[prev])
		prev = cut
	}
	n := int(h.pos[prev])
	tb.quantize(n, ansEst(n))
	tb.build()
	tb.indexBins(h.highs[len(h.highs)-1]-h.lows[0], n)
}

// quantize turns the counts of the bins into the weights of a tANS table of 2^est states, more
// when there are more bins, fewer when every weight is a multiple of a power of two.
func (tb *table) quantize(total, est int) {
	nBins := len(tb.counts)
	tb.weights = grow(tb.weights, nBins)
	if nBins == 1 {
		tb.weights[0], tb.ansLog = 1, 0
		return
	}
	lg := max(bits.Len(uint(nBins-1)), est)
	size := 1 << lg
	mult := float64(size) / float64(total)
	tb.fw = grow(tb.fw, nBins)
	desired := 0.0
	for i, n := range tb.counts {
		tb.fw[i] = max(float64(n)*mult-1, 0)
		desired += tb.fw[i]
	}
	surplus := 0.0
	if desired > 0 {
		surplus = float64(size-nBins) / desired
	}
	sum := 0
	for i := range tb.fw {
		tb.fw[i] = 1 + tb.fw[i]*surplus
		tb.weights[i] = uint32(math.Round(tb.fw[i]))
		sum += int(tb.weights[i])
	}
	w := tb.weights
	for i := 0; sum > size; i++ {
		if k := i % nBins; w[k] > 1 && (i >= 2*nBins || float64(w[k]) > tb.fw[k]) {
			w[k]--
			sum--
		}
	}
	for i := 0; sum < size; i++ {
		if k := i % nBins; i >= 2*nBins || float64(w[k]) < tb.fw[k] {
			w[k]++
			sum++
		}
	}
	tz := 32
	for _, x := range w {
		tz = min(tz, bits.TrailingZeros32(x))
	}
	for i := range w {
		w[i] >>= tz
	}
	tb.ansLog = lg - tz
}

// build derives the states of the tANS table from the weights: for each symbol, its states
// in the order of the table, which the encoder walks backwards.
func (tb *table) build() {
	size := 1 << tb.ansLog
	nBins := len(tb.weights)
	tb.sym = grow(tb.sym, size)
	spreadSymbols(tb.sym, tb.weights)
	// cnt is where the next state of each symbol goes
	tb.cnt = grow(tb.cnt, nBins)
	at := uint32(0)
	for b, w := range tb.weights {
		tb.cnt[b] = at
		// The decoder goes to a state from the state of the bin whose range holds it: the one
		// whose base is the high bits of the state, as many as make a number from the weight
		// of the bin to twice it. The low bits, k or k-1 of them, are what the decoder reads.
		k := tb.ansLog + 1 - bits.Len32(w)
		tb.codes[b] = binCode{
			lower: tb.lowers[b], offBits: tb.offBits[b],
			nb: uint32(k)<<16 - w<<k, next: int32(at) - int32(w),
		}
		at += w
	}
	for state, sym := range tb.sym {
		tb.states[tb.cnt[sym]] = uint16(size + state)
		tb.cnt[sym]++
	}
}

// maxDirect is the largest range of the latents whose bins are in a table: it is read for each
// latent, so it stays in the first level cache.
const maxDirect = 1 << 13

// indexBins prepares the search of the bins of n latents, whose largest is span over the first
// lower.
func (tb *table) indexBins(span uint64, n int) {
	tb.binOf, tb.search = tb.binOf[:0], tb.search[:0]
	last := len(tb.lowers) - 1
	if span < uint64(min(maxDirect, 4*n)) {
		tb.binOf = grow(tb.binOf, int(span)+1)
		at := tb.binOf
		for b, lower := range tb.lowers {
			end := span + 1
			if b < last {
				end = tb.lowers[b+1] - tb.lowers[0]
			}
			run := at[lower-tb.lowers[0] : end]
			for i := range run {
				run[i] = uint8(b)
			}
		}
		return
	}
	tb.search = append(tb.search, tb.lowers...)
	for len(tb.search)&(len(tb.search)-1) != 0 {
		tb.search = append(tb.search, math.MaxUint64)
	}
}

// binsOf finds the bin of each of the latents lat, which the bins were made from: the last bin
// whose lower is at most the latent.
func (tb *table) binsOf(out []uint8, lat []uint64) {
	out = out[:len(lat)]
	if len(tb.binOf) > 0 {
		lo := tb.lowers[0]
		binOf := tb.binOf
		for i, x := range lat {
			out[i] = binOf[x-lo]
		}
		return
	}
	last := len(tb.lowers) - 1
	for i, x := range lat {
		b := 0
		for step := len(tb.search) / 2; step > 0; step /= 2 {
			_, under := bits.Sub64(x, tb.search[b+step], 0)
			b += step & (int(under) - 1)
		}
		out[i] = uint8(min(b, last)) // the largest number is not under the lowers past the last
	}
}

// meta writes the metadata of a chunk.
func (c *Coder) meta(p plan) {
	w := &c.w
	nb := c.t.Bits()
	if p.mult {
		w.write(modeFloatMult, 4)
		w.write(p.base, nb)
	} else {
		w.write(modeClassic, 4)
	}
	if p.order > 0 {
		w.write(deltaConsecutive, 4)
		w.write(uint64(p.order), 3)
		w.write(0, 1)
	} else {
		w.write(deltaNone, 4)
	}
	c.writeVar(&c.vars[0].table)
	if p.mult {
		c.writeVar(&c.vars[1].table)
	}
}

func (c *Coder) writeVar(tb *table) {
	w, nb := &c.w, c.t.Bits()
	w.write(uint64(tb.ansLog), 4)
	w.write(uint64(len(tb.weights)), 15)
	for i, wt := range tb.weights {
		w.write(uint64(wt-1), tb.ansLog)
		w.write(tb.lowers[i], nb)
		w.write(uint64(tb.offBits[i]), bits.Len(uint(nb)))
	}
}

// symbols finds the bins of the latents lat of a page, and the states of the tANS coder: it
// goes through the latents of each of its lanes backwards, from any state, choosing for each
// the state of its bin that leads to the next one. What the decoder reads is then the bits that
// say where in the range of the state it goes to.
func (v *varEnc) symbols(lat []uint64) {
	n := len(lat)
	v.bins, v.ans = grow(v.bins, n), grow(v.ans, n)
	v.binsOf(v.bins, lat)
	size := uint32(1) << v.ansLog
	x := [interleaving]uint32{size, size, size, size}
	whole := n &^ (interleaving - 1)
	for i := n - 1; i >= whole; i-- {
		v.ans[i], x[i-whole] = v.encode(v.bins[i], x[i-whole])
	}
	x0, x1, x2, x3 := x[0], x[1], x[2], x[3]
	for i := whole - interleaving; i >= 0; i -= interleaving {
		b, out := v.bins[i:i+interleaving:i+interleaving], v.ans[i:i+interleaving:i+interleaving]
		out[3], x3 = v.encode(b[3], x3)
		out[2], x2 = v.encode(b[2], x2)
		out[1], x1 = v.encode(b[1], x1)
		out[0], x0 = v.encode(b[0], x0)
	}
	v.init = [interleaving]uint32{x0 - size, x1 - size, x2 - size, x3 - size}
}

// encode is the bits that the state x writes for a latent of the bin b, their number above
// them, and the state it goes to.
func (tb *table) encode(b uint8, x uint32) (out, next uint32) {
	c := &tb.codes[b]
	k := (x + c.nb) >> 16 & 31
	return x&(1<<k-1) | k<<16, uint32(tb.states[(uint32(c.next)+x>>k)&(1<<maxANSEst-1)])
}

// pageBits is the bits of the latents of a page: the ones of the states, and the offsets.
func (v *varEnc) pageBits() int {
	total := uint32(0)
	for _, a := range v.ans {
		total += a >> 16
	}
	if v.maxOff > 0 {
		for _, b := range v.bins {
			total += uint32(v.codes[b].offBits)
		}
	}
	return int(total)
}

// page writes the page i, of n numbers: the bodies of its latent variables.
func (c *Coder) page(p plan, i, n int, prim, sec []uint64) {
	nv := 1
	body := [2][]uint64{prim, sec}
	if p.mult {
		nv = 2
	}
	total := 0
	for k := range nv {
		c.vars[k].symbols(body[k])
		total += c.vars[k].pageBits()
	}
	w := &c.w
	w.buf = c.out
	nb := c.t.Bits()
	for _, s := range c.state[i*p.order : (i+1)*p.order] {
		w.write(s, nb)
	}
	for k := range nv {
		for _, s := range c.vars[k].init {
			w.write(uint64(s), c.vars[k].ansLog)
		}
	}
	w.align()
	at, size := len(w.buf), (total+7)/8
	c.out = slices.Grow(w.buf, size+8)[:at+size] // a word is written at the last byte
	if c.measure {
		return
	}
	b := packer{buf: c.out[at : at+size+8]}
	for start := 0; start < n; start += batchN {
		for k := range nv {
			v := &c.vars[k]
			if end := min(start+batchN, len(body[k])); start < end {
				b.states(v.ans[start:end])
				b.offsets(v, body[k][start:end], v.bins[start:end])
			}
		}
	}
	b.word()
}

// packer writes a little-endian bit stream in a buffer that is large enough for it and for 8
// bytes more.
type packer struct {
	buf []byte
	acc uint64 // the bits that are not written, under 8 of them between two calls
	n   uint
	pos int
}

func (b *packer) word() { binary.LittleEndian.PutUint64(b.buf[b.pos:], b.acc) }

// states writes the bits of the tANS coder: at most maxANSEst of them a latent, so the ones of
// four latents and of the byte before are written at once.
func (b *packer) states(ans []uint32) {
	acc, n, pos, buf := b.acc, b.n, b.pos, b.buf
	for ; len(ans) >= 4; ans = ans[4:] {
		a0, a1, a2, a3 := ans[0], ans[1], ans[2], ans[3]
		acc |= uint64(a0&0xffff) << (n & 63)
		n += uint(a0 >> 16)
		acc |= uint64(a1&0xffff) << (n & 63)
		n += uint(a1 >> 16)
		acc |= uint64(a2&0xffff) << (n & 63)
		n += uint(a2 >> 16)
		acc |= uint64(a3&0xffff) << (n & 63)
		n += uint(a3 >> 16)
		binary.LittleEndian.PutUint64(buf[pos:], acc)
		pos += int(n >> 3)
		acc >>= n &^ 7 & 63
		n &= 7
	}
	for _, a := range ans {
		acc |= uint64(a&0xffff) << (n & 63)
		n += uint(a >> 16)
	}
	b.acc, b.n, b.pos = acc, n, pos
	b.flush()
}

// flush writes the whole bytes of acc.
func (b *packer) flush() {
	b.word()
	b.pos += int(b.n >> 3)
	b.acc >>= b.n &^ 7 & 63
	b.n &= 7
}

// offsets writes the offsets of the latents lat in their bins.
func (b *packer) offsets(v *varEnc, lat []uint64, bins []uint8) {
	if v.maxOff == 0 {
		return
	}
	bins = bins[:len(lat)]
	if v.maxOff > 56 {
		b.wideOffsets(v, lat, bins)
		return
	}
	acc, n, pos, buf := b.acc, b.n, b.pos, b.buf
	if v.maxOff <= 14 {
		for ; len(lat) >= 4; lat, bins = lat[4:], bins[4:] {
			c0, c1, c2, c3 := &v.codes[bins[0]], &v.codes[bins[1]], &v.codes[bins[2]], &v.codes[bins[3]]
			acc |= (lat[0] - c0.lower) << (n & 63)
			n += uint(c0.offBits)
			acc |= (lat[1] - c1.lower) << (n & 63)
			n += uint(c1.offBits)
			acc |= (lat[2] - c2.lower) << (n & 63)
			n += uint(c2.offBits)
			acc |= (lat[3] - c3.lower) << (n & 63)
			n += uint(c3.offBits)
			binary.LittleEndian.PutUint64(buf[pos:], acc)
			pos += int(n >> 3)
			acc >>= n &^ 7 & 63
			n &= 7
		}
	}
	for i, x := range lat {
		c := &v.codes[bins[i]]
		acc |= (x - c.lower) << (n & 63)
		n += uint(c.offBits)
		binary.LittleEndian.PutUint64(buf[pos:], acc)
		pos += int(n >> 3)
		acc >>= n &^ 7 & 63
		n &= 7
	}
	b.acc, b.n, b.pos = acc, n, pos
}

// wideOffsets is offsets for the ones that may not fit the 56 bits that acc has free: the low 32
// bits are written first, then the others.
func (b *packer) wideOffsets(v *varEnc, lat []uint64, bins []uint8) {
	for i, x := range lat {
		c := &v.codes[bins[i]]
		x -= c.lower
		low := uint(min(c.offBits, 32))
		b.acc |= x & (1<<low - 1) << b.n
		b.n += low
		b.flush()
		b.acc |= x >> 32 << b.n
		b.n += uint(c.offBits) - low
		b.flush()
	}
}
