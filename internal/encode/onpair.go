package encode

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/bits"
	"slices"

	"github.com/fclairamb/vortex-go/internal/unsafex"
)

// OnPair: a dictionary of at most 4096 tokens of 1 to 16 bytes, trained on the strings of a
// column, and each string written as the codes (16 bits) of the longest tokens that cover it.
//
// It follows the onpair crate (0.3.0, Apache-2.0, the one vortex-onpair 0.93.0 calls with its
// DEFAULT_CONFIG): the 256 bytes are the first tokens, and a token is made by merging two
// tokens that follow each other in the strings often enough, a threshold that adapts so that
// the dictionary fills while a sample of 15% of the bytes is read. Then the tokens are sorted
// and the strings are written with the longest token at each position. The sample is not the
// crate's (its random generator is not ported), so the dictionary that comes out is not always
// the crate's; the encoding of a string with a given dictionary is.

const (
	onPairMaxBits   = 12 // DEFAULT_CONFIG.max_dict_bits
	onPairMaxTokens = 1 << onPairMaxBits
	onPairMaxToken  = 16   // MAX_TOKEN_SIZE
	onPairFraction  = 0.15 // DEFAULT_CONFIG.threshold: the share of the bytes the training reads
	// OnPairSampleFraction is the share of the bytes the training reads on the sample of a
	// compressor (SAMPLE_TRAINING_FRACTION of vortex-btrblocks): 15% of a sample of about a
	// thousand rows trains a dictionary too poor to rank OnPair against FSST.
	OnPairSampleFraction = 0.5
	onPairSeed           = 42 // DEFAULT_CONFIG.seed
	onPairPairsMin       = 1 << 12
)

// onPairState is what the training and the encoding of OnPair need, in the memory of an Encoder.
type onPairState struct {
	bytes []byte // the bytes of the tokens by id, end to end
	// the table of the pairs of tokens the training sees: a pair, see onPairKey, and in the low 8
	// bits its count. The other one is the memory of the next size.
	pairs, pairsNext []uint32

	order  []uint32 // the rows of the sample
	rows   [][]byte
	codes  []uint16 // the codes of the strings, and where the codes of each end
	ends32 []int

	pairCount int
	pairShift int // 32 less the bits of a slot of pairs
	n         int
	rng       uint64
	words     [onPairMaxTokens][2]uint64 // the bytes of each token as two words
	ends      [onPairMaxTokens + 1]uint32
	starts    [onPairSlots]uint16 // the lengths of the tokens by the bytes they start with, see starting
	slots     [onPairSlots]uint16 // (l&15)<<12 | id for the token of l bytes of each slot, never 0: the id 0 is a byte
	rank      [onPairMaxTokens]uint16
	perm      [onPairMaxTokens]uint16
	keys      [onPairMaxTokens]uint64 // what finish sorts
}

func (e *Encoder) onPairState() *onPairState {
	if e.op == nil {
		e.op = onPairStates.Get().(*onPairState)
	}
	return e.op
}

// onPairSlots is the slots of the two tables that find the tokens, of 64 KB each. They are mostly
// empty: a token that is not in its first slot, or two starts that share one, make the processor
// guess wrong, and that costs as much as the rest of a token.
const (
	onPairMul      = 0x9e3779b97f4a7c15
	onPairSlotBits = 15
	onPairSlots    = 1 << onPairSlotBits
)

// onPairSlot is the slot of a word, onPairSlot2 the one of two words, and onPairSlot12 the one of
// their first 12 bytes, which waits for one step less.
func onPairSlot(a uint64) uint64 { return a * onPairMul >> (64 - onPairSlotBits) }

func onPairSlot2(a, b uint64) uint64 { return onPairSlot(a ^ bits.RotateLeft64(b, 29)) }

func onPairSlot12(a, b uint64) uint64 {
	return (a*onPairMul ^ b<<32*0xc2b2ae3d27d4eb4f) >> (64 - onPairSlotBits)
}

// onPairMasks are the masks of the two words of a token of l bytes.
var onPairMasks = func() (m [32][2]uint64) {
	for l := range onPairMaxToken + 1 {
		m[l] = [2]uint64{lowBytes(min(l, 8)), lowBytes(max(l-8, 0))}
	}
	return m
}()

// onPairWords is the bytes of b (at most 16) as two little-endian words, zero past the end.
func onPairWords(b []byte, l int) (uint64, uint64) {
	return wordAt(b, 0) & onPairMasks[l][0], wordAt(b, 8) & onPairMasks[l][1]
}

// lowBytes is the mask of the first n (0 to 8) bytes of a word.
func lowBytes(n int) uint64 {
	if n >= 8 {
		return math.MaxUint64
	}
	return 1<<(8*n) - 1
}

// clear empties the dictionary.
func (s *onPairState) clear() {
	s.bytes, s.n = s.bytes[:0], 0
	s.starts, s.slots = [onPairSlots]uint16{}, [onPairSlots]uint16{}
	s.ends[0] = 0
}

// reset empties the dictionary and makes it the 256 bytes, in the order of their values.
func (s *onPairState) reset() {
	s.clear()
	for b := range 256 {
		s.add([]byte{byte(b)})
	}
}

// add appends a token, which is not in the dictionary, and returns its id.
func (s *onPairState) add(tok []byte) int {
	id, l := s.n, len(tok)
	s.n++
	s.bytes = append(s.bytes, tok...)
	s.ends[id+1] = uint32(len(s.bytes))
	a, c := onPairWords(tok, l)
	s.words[id] = [2]uint64{a, c}
	// the start is the first 2, 3, 4, 8 or 12 bytes
	switch {
	case l >= 12:
		s.starts[onPairSlot12(a, c)] |= 1 << (l - 1)
	case l >= 8:
		s.starts[onPairSlot(a)] |= 1 << (l - 1)
	case l >= 4:
		s.starts[onPairSlot(a<<32)] |= 1 << (l - 1)
	case l >= 2:
		s.starts[onPairSlot(a<<(64-8*l))] |= 1 << (l - 1)
	}
	i := onPairSlot2(a, c)
	for s.slots[i] != 0 {
		i = (i + 1) & (onPairSlots - 1)
	}
	s.slots[i] = uint16(l&15)<<onPairMaxBits | uint16(id)
	return id
}

func (s *onPairState) token(id int) []byte { return s.bytes[s.ends[id]:s.ends[id+1]] }

// short and long are the lengths of the tokens that start like the words w0 and w1, the bit l-1
// for the length l: up to 7 bytes for short, by their first 2, 3 or 4, and up to 16 for long, by
// their first 8 or 12. A length may have no token, when the bytes after the start are not the
// ones of w0 and w1, or when another start has the slot.
func (s *onPairState) short(w0 uint64) uint32 {
	return uint32(s.starts[onPairSlot(w0<<48)])&0x2 |
		uint32(s.starts[onPairSlot(w0<<40)])&0x4 |
		uint32(s.starts[onPairSlot(w0<<32)])&0x78
}

func (s *onPairState) long(w0, w1 uint64) uint32 {
	return uint32(s.starts[onPairSlot(w0)])&0x780 |
		uint32(s.starts[onPairSlot12(w0, w1)])&0xf800
}

// longest is the slot of the longest token that starts the bytes of w0 and w1, and its length,
// which is in cand, the lengths that short and long give and 1.
func (s *onPairState) longest(w0, w1 uint64, cand uint32) (t, l int) {
	for {
		l = bits.Len32(cand)
		cand &^= 1 << ((l - 1) & 31)
		m := &onPairMasks[l&31]
		a, c := w0&m[0], w1&m[1]
		for i := onPairSlot2(a, c); s.slots[i] != 0; i = (i + 1) & (onPairSlots - 1) {
			t = int(s.slots[i])
			if w := &s.words[t&(onPairMaxTokens-1)]; w[0] == a && w[1] == c && t>>onPairMaxBits == l&15 {
				return t, l
			}
		}
	}
}

// lookup is the id and the length of the longest token that starts b, which is not empty. e0
// and e1 are the endWords of a string that b is the end of.
func (s *onPairState) lookup(b []byte, e0, e1 uint64) (id, l int) {
	var w0, w1 uint64
	left := uint32(1<<onPairMaxToken - 1)
	if len(b) >= onPairMaxToken {
		w0, w1 = binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[8:])
	} else {
		w0, w1 = shiftWords(e0, e1, onPairMaxToken-len(b))
		left = 1<<(len(b)&31) - 1
	}
	cand := (s.short(w0)|s.long(w0, w1))&left | 1
	l = bits.Len32(cand)
	m := &onPairMasks[l&31]
	a, c := w0&m[0], w1&m[1]
	t := int(s.slots[onPairSlot2(a, c)])
	if w := &s.words[t&(onPairMaxTokens-1)]; w[0] != a || w[1] != c || t>>onPairMaxBits != l&15 {
		t, l = s.longest(w0, w1, cand)
	}
	return t & (onPairMaxTokens - 1), l
}

// shiftWords drops the first n bytes (1 to 16) of two words.
func shiftWords(w0, w1 uint64, n int) (uint64, uint64) {
	sh := uint(8 * n)
	return w0>>sh | w1<<(64-sh) | w1>>(sh-64), w1 >> sh
}

// onPairKey is the key of the tokens a and b that follow each other, in the high bits of a slot of
// the table of the pairs. It is not zero: the training ends with the last id.
func onPairKey(a, b int) uint32 { return ^uint32(a<<onPairMaxBits|b) << 8 }

// pairSlot is the slot of the pair key, or the empty one where it goes.
func (s *onPairState) pairSlot(key uint32) *uint32 {
	mask := uint32(len(s.pairs) - 1)
	for i := key * 2654435761 >> (s.pairShift & 31); ; i++ {
		// the key of the slot is this one, or nothing: which of the two is not predictable
		p := &s.pairs[i&mask]
		if (*p&^0xff^key)&-uint32((uint64(*p)+math.MaxUint32)>>32) == 0 {
			return p
		}
	}
}

// increment counts the pair key and returns its count, which stops at 255.
func (s *onPairState) increment(key uint32) uint8 {
	if 3*s.pairCount >= 2*len(s.pairs) {
		s.growPairs()
	}
	p := s.pairSlot(key)
	n := *p & 0xff
	if *p == 0 {
		s.pairCount++
	}
	n += (n - 0xff) >> 31
	*p = key | n
	return uint8(n)
}

// forget resets the count of the pair key, which is in the table.
func (s *onPairState) forget(key uint32) { *s.pairSlot(key) = key }

func (s *onPairState) growPairs() {
	old := s.pairs
	s.pairs, s.pairsNext = grow(s.pairsNext, 2*len(old)), old
	clear(s.pairs)
	s.pairShift--
	for _, p := range old {
		if p != 0 {
			*s.pairSlot(p &^ 0xff) = p
		}
	}
}

// onPairController adapts the threshold of the merges so that the dictionary fills while the
// sample is read: a merge is made at the second time a pair is seen, and the threshold goes up
// when the dictionary fills faster than the budget of bytes allows.
type onPairController struct {
	capacity, budget, interval     int
	threshold                      uint8
	created, scanned               int
	createdAtCheck, scannedAtCheck int
	nextCheck                      int
}

func newOnPairController(capacity, total int, fraction float64) onPairController {
	interval := max(capacity/128, 64)
	return onPairController{
		capacity: capacity, budget: int(float64(total) * fraction), interval: interval,
		threshold: 2, nextCheck: interval,
	}
}

func (c *onPairController) onEntry() {
	c.created++
	if c.created < c.nextCheck {
		return
	}
	recent := 1e9
	if db := c.scanned - c.scannedAtCheck; db > 0 {
		recent = float64(c.created-c.createdAtCheck) / float64(db)
	}
	eRem, bRem := 1, 1
	if c.capacity > c.created {
		eRem = c.capacity - c.created
	}
	if c.budget > c.scanned {
		bRem = c.budget - c.scanned
	}
	target := float64(eRem) / float64(bRem)
	ratio := 1e9
	if target > 0 {
		ratio = recent / target
	}
	if ratio > 2 && c.threshold < 255 {
		c.threshold++
	} else if ratio < 0.5 && c.threshold > 2 {
		c.threshold--
	}
	c.createdAtCheck, c.scannedAtCheck = c.created, c.scanned
	c.nextCheck = c.created + c.interval
}

func (s *onPairState) next() uint64 { // splitmix64
	s.rng += 0x9e3779b97f4a7c15
	z := s.rng
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return z ^ z>>31
}

// sample picks the rows the training reads: a random part of the rows (twice the share of the
// bytes it reads, and 1024 more), cut where their bytes pass the budget. A column whose rows
// are skewed in length takes more rows until they hold the budget.
func (s *onPairState) sample(vals [][]byte, nulls []bool, total int, fraction float64) {
	n := len(vals)
	budget := int(float64(total) * fraction)
	k := min(int(min(2*fraction, 1)*float64(n))+1024, n)
	for {
		s.order = slices.Grow(s.order[:0], n)[:n]
		for i := range s.order {
			s.order[i] = uint32(i)
		}
		s.rng = onPairSeed
		for i := range k {
			j := i + int(s.next()%uint64(n-i))
			s.order[i], s.order[j] = s.order[j], s.order[i]
		}
		held := 0
		for _, r := range s.order[:k] {
			if !isNull(nulls, int(r)) {
				held += len(vals[r])
			}
		}
		if held > budget || k == n {
			break
		}
		k = min(2*k, n)
	}
	s.rows = s.rows[:0]
	cut := budget <= total/2
	held := 0
	for _, r := range s.order[:k] {
		if cut && held > budget {
			break
		}
		if isNull(nulls, int(r)) {
			s.rows = append(s.rows, nil)
			continue
		}
		s.rows = append(s.rows, vals[r])
		held += len(vals[r])
	}
}

// train makes the dictionary from the valid strings, which hold total bytes, reading the given
// share of them.
func (s *onPairState) train(vals [][]byte, nulls []bool, total int, fraction float64) {
	s.reset()
	s.sample(vals, nulls, total, fraction)
	ctrl := newOnPairController(onPairMaxTokens-256, total, fraction)
	threshold := ctrl.threshold
	size := bits.Len(uint(max(onPairPairsMin-1, ctrl.budget/3)))
	s.pairs, s.pairShift = grow(s.pairs, 1<<size), 32-size
	clear(s.pairs)
	s.pairCount = 0
	for _, row := range s.rows {
		if len(row) == 0 {
			continue
		}
		e0, e1 := endWords(row)
		prevID, prevLen := s.lookup(row, e0, e1)
		pos := prevLen
		if ctrl.scanned += prevLen; ctrl.scanned > ctrl.budget {
			break
		}
		for pos < len(row) {
			curID, curLen := s.lookup(row[pos:], e0, e1)
			if ctrl.scanned += curLen; ctrl.scanned > ctrl.budget {
				s.finish()
				return
			}
			if pairLen := prevLen + curLen; pairLen <= onPairMaxToken {
				key := onPairKey(prevID, curID)
				if s.increment(key) >= threshold {
					id := s.add(row[pos-prevLen : pos+curLen])
					if s.n == onPairMaxTokens {
						s.finish()
						return
					}
					ctrl.onEntry()
					threshold = ctrl.threshold
					s.forget(key)
					prevID, prevLen = id, pairLen
					pos += curLen
					continue
				}
			}
			prevID, prevLen = curID, curLen
			pos += curLen
		}
	}
	s.finish()
}

// finish sorts the tokens and gives each id its rank.
func (s *onPairState) finish() {
	keys := s.keys[:s.n]
	for i := range keys {
		keys[i] = uint64(i)
	}
	s.sort(keys, 0)
	for r, k := range keys {
		id := uint16(k & (onPairMaxTokens - 1))
		s.perm[r], s.rank[id] = id, uint16(r)
	}
}

// sort sorts the tokens whose ids are in the low bits of keys, which share their first 6*part
// bytes: by the next 6 bytes, then the ones that share these too by the next.
func (s *onPairState) sort(keys []uint64, part int) {
	for i, k := range keys {
		id := k & (onPairMaxTokens - 1)
		w := &s.words[id]
		var b uint64
		switch part {
		case 0:
			b = bits.ReverseBytes64(w[0]) >> 16
		case 1:
			b = bits.ReverseBytes64(w[0]>>48|w[1]<<16) >> 16
		default: // the last 4 bytes, and the length for the tokens that end with zeros
			b = bits.ReverseBytes64(w[1])<<32>>27 | uint64(s.ends[id+1]-s.ends[id])
		}
		keys[i] = b<<onPairMaxBits | id
	}
	slices.Sort(keys)
	for i := 0; i < len(keys) && part < 2; {
		j := i + 1
		for j < len(keys) && keys[j]>>onPairMaxBits == keys[i]>>onPairMaxBits {
			j++
		}
		if j-i > 1 {
			s.sort(keys[i:j], part+1)
		}
		i = j
	}
}

// load makes the dictionary of the sorted tokens given by their bytes and ends (the first end
// being 0), which must be at most 4096 tokens of 1 to 16 bytes, with the 256 bytes.
func (s *onPairState) load(dict []byte, ends []uint32) bool {
	n := len(ends) - 1
	if n < 256 || n > onPairMaxTokens || ends[0] != 0 || int(ends[n]) > len(dict) {
		return false
	}
	s.clear()
	var seen [256]bool
	for i := range n {
		if ends[i+1] <= ends[i] || ends[i+1]-ends[i] > onPairMaxToken {
			return false
		}
		tok := dict[ends[i]:ends[i+1]]
		if i > 0 && bytes.Compare(s.token(i-1), tok) >= 0 {
			return false
		}
		if len(tok) == 1 {
			seen[tok[0]] = true
		}
		s.add(tok)
		s.rank[i] = uint16(i)
	}
	return !slices.Contains(seen[:], false)
}

// parseRow writes the codes of the string v to out, which has room for one a byte, and returns
// their number. Its loop is lookup, which is too large for the compiler to put it there.
func (s *onPairState) parseRow(out []uint16, v []byte) (n int) {
	e0, e1 := endWords(v)
	for p := 0; p < len(v); n++ {
		var w0, w1 uint64
		left := uint32(1<<onPairMaxToken - 1)
		if b := v[p:]; len(b) >= onPairMaxToken {
			w0, w1 = binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[8:])
		} else {
			w0, w1 = shiftWords(e0, e1, onPairMaxToken-len(b))
			left = 1<<(len(b)&31) - 1
		}
		cand := (s.short(w0)|s.long(w0, w1))&left | 1
		l := bits.Len32(cand)
		m := &onPairMasks[l&31]
		a, c := w0&m[0], w1&m[1]
		t := int(s.slots[onPairSlot2(a, c)])
		if w := &s.words[t&(onPairMaxTokens-1)]; w[0] != a || w[1] != c || t>>onPairMaxBits != l&15 {
			t, l = s.longest(w0, w1, cand)
		}
		out[n] = s.rank[t&(onPairMaxTokens-1)]
		p += l
	}
	return n
}

// endWords is the last 16 bytes of v as two words, zero before its first one. A shorter string is
// read in two parts that overlap: a copy of it, read back at once as words, makes the processor wait.
func endWords(v []byte) (uint64, uint64) {
	n := len(v)
	switch {
	case n >= onPairMaxToken:
		return binary.LittleEndian.Uint64(v[n-16:]), binary.LittleEndian.Uint64(v[n-8:])
	case n >= 8:
		return binary.LittleEndian.Uint64(v) << (8 * (16 - n)), binary.LittleEndian.Uint64(v[n-8:])
	case n >= 4:
		return 0, uint64(binary.LittleEndian.Uint32(v))<<(8*(8-n)) | uint64(binary.LittleEndian.Uint32(v[n-4:]))<<32
	case n > 0:
		return 0, uint64(v[0])<<(8*(8-n)) | uint64(v[n/2])<<(8*(8-n+n/2)) | uint64(v[n-1])<<56
	}
	return 0, 0
}

// parse writes the codes of the valid strings to s.codes and the end of each string's codes
// to s.ends32.
func (s *onPairState) parse(vals [][]byte, nulls []bool) {
	s.ends32 = grow(s.ends32, len(vals))
	codes, n := s.codes[:cap(s.codes)], 0
	for i, v := range vals {
		if !isNull(nulls, i) {
			if n+len(v) > len(codes) {
				codes = slices.Grow(codes[:n], len(v))
				codes = codes[:cap(codes)]
			}
			n += s.parseRow(codes[n:n+len(v)], v)
		}
		s.ends32[i] = n
	}
	s.codes = codes[:n]
}

// dictSize is the bytes of the dictionary, with the padding that lets the last token, in the
// order of the tokens, be read as 16 bytes.
func (s *onPairState) dictSize() int {
	last := s.perm[s.n-1]
	return max(len(s.bytes), len(s.bytes)-len(s.token(int(last)))+onPairMaxToken)
}

// OnPairBytes is the OnPair encoding of the byte slices of vals: the dictionary trained on the
// valid ones, in a buffer, and the children that give the offsets of the tokens, the codes, where
// the codes of each string end and its length, then the validity. A column where every row is
// null is a null constant.
func OnPairBytes(e *Encoder, vals [][]byte, nulls []bool) *Node {
	return OnPairBytesTrained(e, vals, nulls, onPairFraction)
}

// OnPairBytesTrained is OnPairBytes with a training that reads the given share of the bytes,
// OnPairSampleFraction for the sample of a compressor.
func OnPairBytesTrained(e *Encoder, vals [][]byte, nulls []bool, fraction float64) *Node {
	if allNull(nulls) {
		n, _ := ConstantBytes(e, vals, nulls, true)
		return n
	}
	s := e.onPairState()
	total := validBytesOf(vals, nulls)
	s.train(vals, nulls, total, fraction)
	return e.onPairColumn(vals, nulls)
}

// OnPairBytesWith is OnPairBytes with the dictionary given, the bytes of the tokens and their
// offsets (the ones of the reference's output): it returns false for a dictionary that is not
// one, which is sorted, has the 256 bytes and at most 4096 tokens of 1 to 16 bytes.
func OnPairBytesWith(e *Encoder, vals [][]byte, nulls []bool, dict []byte, offs []uint32) (*Node, bool) {
	s := e.onPairState()
	if !s.load(dict, offs) {
		return nil, false
	}
	s.perm = [onPairMaxTokens]uint16{}
	for i := range s.n {
		s.perm[i] = uint16(i)
	}
	return e.onPairColumn(vals, nulls), true
}

// onPairColumn parses the strings with the dictionary of the state and makes the node.
func (e *Encoder) onPairColumn(vals [][]byte, nulls []bool) *Node {
	s := e.op
	defer e.done()
	rows := len(vals)
	s.parse(vals, nulls)
	ptype, ow := narrow(uint64(len(s.codes)))
	ptype = max(ptype, pU32) // the reference writes u32, and u64 for more than u32 codes
	ow = max(ow, 4)
	// the dictionary is written in the order of the ranks
	dictBytes, dictOffs := e.alloc(s.dictSize()), e.alloc(4*(s.n+1))
	at := 0
	for r, id := range s.perm[:s.n] {
		at += copy(dictBytes[at:], s.token(int(id)))
		putWidth(dictOffs[4*(r+1):], 4, uint64(at))
	}
	codes := e.allocDirty(2 * len(s.codes))
	copy(codes, unsafex.Bytes(s.codes))
	offs := e.alloc(ow * (rows + 1))
	ulen := e.alloc(4 * rows)
	for i, v := range vals {
		putWidth(offs[ow*(i+1):], ow, uint64(s.ends32[i]))
		if !isNull(nulls, i) {
			putWidth(ulen[4*i:], 4, uint64(len(v)))
		}
	}
	n := e.node(IDOnPair)
	n.add(dictBytes, 8)
	n.kid(e.leaf(dictOffs, 4, nil, s.n+1))
	n.kid(e.leaf(codes, 2, nil, len(s.codes)))
	n.kid(e.leaf(offs, ow, nil, rows+1))
	n.kid(e.leaf(ulen, 4, nil, rows))
	n.kid(e.validity(nulls, rows, rows))
	e.tmp = putUint(e.tmp[:0], 1, pU32)
	e.tmp = putUint(e.tmp, 3, uint64(s.n))
	e.tmp = putUint(e.tmp, 4, uint64(len(s.codes)))
	e.tmp = putUint(e.tmp, 5, pU32)
	e.tmp = putUint(e.tmp, 6, pU16)
	e.tmp = putUint(e.tmp, 7, uint64(ptype))
	n.Meta = e.keep(e.tmp)
	return n
}

// EstimateOnPairBytes is the size of OnPairBytes, from the sample of rows rows.
func EstimateOnPairBytes(e *Encoder, sample [][]byte, nulls []bool, rows int) int {
	if allNull(nulls) {
		return 2 // a null constant
	}
	s := e.onPairState()
	defer e.done()
	n := len(sample)
	total := validBytesOf(sample, nulls)
	s.train(sample, nulls, total, onPairFraction)
	s.parse(sample, nulls)
	_, ow := narrow(uint64(scale(len(s.codes), n, rows)))
	ow = max(ow, 4)
	return s.dictSize() + 4*(s.n+1) + 2*scale(len(s.codes), n, rows) + ow*(rows+1) + 4*rows + validBytes(nulls, rows)
}

// NarrowOnPair narrows the four integer children of n, an array of OnPairBytes, each to the
// smallest unsigned integer that holds its values, and writes their types in the metadata, as
// the OnPair scheme of the reference does before it compresses them.
func NarrowOnPair(e *Encoder, n *Node) {
	if n.ID != IDOnPair {
		return // a null constant
	}
	var ptypes [4]int
	for i, k := range n.Kids[:4] {
		switch b := k.Bufs[0]; b.Align {
		case 2:
			n.Kids[i], ptypes[i] = narrowLeaf(e, k, unsafex.Slice[uint16](b.Data))
		case 4:
			n.Kids[i], ptypes[i] = narrowLeaf(e, k, unsafex.Slice[uint32](b.Data))
		default:
			n.Kids[i], ptypes[i] = narrowLeaf(e, k, unsafex.Slice[uint64](b.Data))
		}
	}
	e.tmp = putUint(e.tmp[:0], 1, uint64(ptypes[3]))
	e.tmp = putUint(e.tmp, 3, uint64(len(n.Kids[0].Bufs[0].Data)/(1<<ptypes[0])-1))
	e.tmp = putUint(e.tmp, 4, uint64(len(n.Kids[1].Bufs[0].Data)/(1<<ptypes[1])))
	e.tmp = putUint(e.tmp, 5, uint64(ptypes[0]))
	e.tmp = putUint(e.tmp, 6, uint64(ptypes[1]))
	e.tmp = putUint(e.tmp, 7, uint64(ptypes[2]))
	n.Meta = e.keep(e.tmp)
}

// narrowLeaf is k, the array of the integers v, on the smallest unsigned integer that holds
// them, and the PType number of that integer. k itself when it is already the smallest.
func narrowLeaf[T unsafex.Unsigned](e *Encoder, k *Node, v []T) (n *Node, ptype int) {
	var top T
	for _, x := range v {
		top = max(top, x)
	}
	ptype, w := narrow(uint64(top))
	if w == unsafex.Size[T]() {
		return k, ptype
	}
	out := e.allocDirty(w * len(v))
	storeWords(out, v, 8*w)
	return e.leaf(out, w, nil, len(v)), ptype
}
