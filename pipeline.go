package vortex

import (
	"bytes"
	"context"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/fclairamb/vortex-go/internal/array"
)

// The gaps under which two reads are merged into one, and the largest merged read. A local
// reader pays little per call, so only close ranges are merged; any other one pays a round
// trip per call, so reading the bytes between two ranges is cheaper.
const (
	localGap     = 4 << 10
	localMaxRead = 256 << 10
	remoteGap    = 1 << 20
	remoteMax    = 16 << 20
	mappedMax    = 64 << 10 // of a mapped file, which has no read to save: only small segments go together
)

// mergeLimits are the gap and the largest merged read for r.
func mergeLimits(r io.ReaderAt) (gap, maxRead int64) {
	switch r.(type) {
	case *os.File, *bytes.Reader, *strings.Reader:
		return localGap, localMaxRead
	}
	return remoteGap, remoteMax
}

// unit is a segment of a scan: a flat that the loader reads and decodes, on the goroutine
// of the scan or ahead of it.
type unit struct {
	fl    *flat
	ld    *loader
	ready chan struct{} // closed once arr and err are set
	arr   *array.Array
	err   error
	buf   *ioBuf       // the buffer of the read, released when the unit is dropped
	arena *array.Arena // the buffers of arr, released with buf
	open  *array.Rows  // the segment, opened, whose rows the scan decodes
	seg   []byte       // the segment, in buf, of a unit that was read and not decoded
	mu    sync.Mutex
	start int // the row of the file the flat starts at
	idx   int // the place of the unit in the order of the scan
	state unitState
	drop  bool // the scan no longer needs the unit
	// late is set for a column that a filter does not read: when the filter keeps few rows,
	// the unit is read ahead and not decoded, and the scan decodes the rows kept.
	late bool
}

type unitState uint8

const (
	unitIdle unitState = iota // nobody reads it yet
	unitBusy                  // being read
	unitDone                  // arr and err are set
)

// claim reports whether the caller is the one to read the unit.
func (u *unit) claim() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.state != unitIdle || u.drop {
		return false
	}
	u.state = unitBusy
	return true
}

// finish stores the result of a read, the buffer b holding the segment: nil when the rows are not
// read from it.
func (u *unit) finish(b *ioBuf, seg []byte, ar *array.Arena, a *array.Array, err error) {
	u.mu.Lock()
	u.arr, u.seg, u.err, u.state = a, seg, err, unitDone
	drop := u.drop
	if !drop {
		u.buf, u.arena = b, ar
	}
	u.mu.Unlock()
	if drop {
		b.release()
		ar.Release()
	}
	close(u.ready)
}

// dropped reports whether the scan no longer needs the unit.
func (u *unit) dropped() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.drop
}

// release tells that the scan is done with the unit: its buffer goes back to the pool, now
// when it is read, or when its read ends.
func (u *unit) release() {
	u.mu.Lock()
	u.drop = true
	b, ar := u.buf, u.arena
	u.arr, u.seg, u.buf, u.arena = nil, nil, nil, nil
	u.mu.Unlock()
	b.release()
	ar.Release()
}

// ioBuf is the buffer of a read, shared by the units it holds.
type ioBuf struct {
	pool  *bufPool
	b     []byte
	stamp uint64 // the epoch of the array pool when the buffer was handed out, see array.Hold
	refs  atomic.Int32
}

func (b *ioBuf) release() {
	if b != nil && b.refs.Add(-1) == 0 && b.pool != nil { // a view of a mapped file goes nowhere
		b.pool.put(b)
	}
}

// bufPool is the buffers of a scan. A buffer goes back to it when every unit it holds is done
// and the consumer has moved to the next batch.
type bufPool struct {
	arrays *array.Pool // whose Holds keep the buffers too: an array may be a view of a read
	free   []*ioBuf
	mu     sync.Mutex
}

// get returns a buffer of n bytes, shared by refs units: the last one given back that is large
// enough, which is the most likely to be in the cache.
func (p *bufPool) get(n int, refs int32) *ioBuf {
	p.mu.Lock()
	var b *ioBuf
	for i, f := range slices.Backward(p.free) {
		if cap(f.b) >= n {
			b = f
			p.free = slices.Delete(p.free, i, i+1)
			break
		}
	}
	p.mu.Unlock()
	if b == nil {
		b = &ioBuf{pool: p, b: make([]byte, n)}
	}
	b.b = b.b[:n]
	b.stamp = p.arrays.Stamp()
	b.refs.Store(refs)
	return b
}

// put gives a buffer back, or to the Hold of a kept batch that may read it.
func (p *bufPool) put(b *ioBuf) {
	if p.arrays.Holding() && p.arrays.Park(b.stamp, func() { p.free1(b) }) { // no closure otherwise
		return
	}
	p.free1(b)
}

func (p *bufPool) free1(b *ioBuf) {
	p.mu.Lock()
	p.free = append(p.free, b)
	p.mu.Unlock()
}

// scanMem is the memory of a scan: the buffers of its reads and of its decoded arrays. A scan
// takes the one a scan of the file left, when there is one, so that scans that follow each
// other work in the same memory in place of allocating theirs again. The collector frees the
// ones nobody takes.
type scanMem struct {
	bufs   bufPool
	arrays array.Pool
}

// takeMem returns the memory of a scan of the file that ended, or a new one.
func (f *File) takeMem() *scanMem {
	if m, ok := f.mem.Get().(*scanMem); ok {
		return m
	}
	m := new(scanMem)
	m.bufs.arrays = &m.arrays
	return m
}

// putMem keeps the memory of a scan that ended for the next one, the batch the scan ended on
// included: a batch is valid for the loop iteration that reads it, so its memory is free once
// the scanner has stopped.
func (f *File) putMem(m *scanMem) {
	m.arrays.Recycle()
	f.mem.Put(m)
}

// loader reads and decodes the units of a scan in parallel, a bounded number of units ahead
// of the consumer. The consumer asks for the units one at a time with get; a unit nobody has
// started yet is read by the consumer itself, so the order the consumer takes them in never
// blocks it.
type loader struct {
	ctx      context.Context
	f        *File
	sem      chan struct{} // a token per running read
	progress chan struct{} // the consumer moved forward
	stop     chan struct{} // closed when the scan ends
	arrays   *array.Pool   // the buffers of the decoded arrays
	pool     *bufPool      // the buffers of the reads
	units    []*unit       // in the order of the scan
	retired  []*unit       // the units done with in the current batch
	wg       sync.WaitGroup
	front    atomic.Int64 // the units the consumer has reached
	sparse   atomic.Bool  // the filter keeps few rows: the late units are not decoded ahead
	ahead    int          // the units read before the consumer reaches them
	gap      int64
	maxRead  int64
}

// newLoader plans the units of a scan: the flats of its readers, in the order of their first
// row, without the ones whose rows the filter rules out. It starts the reads ahead.
func newLoader(ctx context.Context, f *File, p *scanPlan, workers int) *loader {
	l := &loader{ctx: ctx, f: f, gap: f.gap, maxRead: f.maxRead, arrays: p.pool, pool: &p.mem.bufs,
		sem: make(chan struct{}, workers), progress: make(chan struct{}, 1), stop: make(chan struct{})}
	// Until a batch says otherwise, a filter is taken to keep few rows: the units of the
	// columns it does not read are not decoded before the first batch asks for their rows.
	l.sparse.Store(p.wantFilter)
	var all []*unit
	p.src.units(int(p.lo), &all)
	for i, u := range all {
		u.idx = i // the order of creation, which is the order of the fields in a row
	}
	slices.SortStableFunc(all, func(a, b *unit) int { return a.start - b.start })
	width := 0
	if p.stats != nil {
		p.stats.Chunks = len(all)
	}
	for _, u := range all {
		if p.wantFilter && !p.filter.canMatch(int64(u.start), int64(u.start+u.fl.end-u.fl.pos)) {
			u.fl.u = nil
			if p.stats != nil {
				p.stats.ChunksSkipped++
			}
			continue
		}
		if u.start == all[0].start {
			width++
		}
		u.ld, u.idx, u.ready = l, len(l.units), make(chan struct{})
		l.units = append(l.units, u)
	}
	if f.mapped != nil {
		l.maxRead = mappedMax
	}
	l.ahead = 2 * max(width, workers)
	if workers == 1 && l.gap == localGap {
		// One core gains nothing from the units decoded long before the scan reads them: they
		// only take memory, and leave the cache before they are read.
		l.ahead = 2
	}
	if len(l.units) > 0 {
		l.wg.Add(1)
		go l.prefetch()
	}
	return l
}

// canMatch reports whether a row from lo to hi (excluded) may meet the filter.
func (n *node) canMatch(lo, hi int64) bool {
	for pos := lo; pos < hi; {
		b, limit := n.bounds(pos)
		if b.canTrue {
			return true
		}
		pos = limit
	}
	return false
}

// close stops the reads ahead and waits for them, then gives back what the last batch read:
// the batch was valid for its loop iteration, so its memory is free for the next scan.
func (l *loader) close() {
	close(l.stop)
	l.wg.Wait()
	l.recycle()
}

// reach records that the consumer got to unit i.
func (l *loader) reach(i int) {
	for {
		cur := l.front.Load()
		if int64(i) < cur {
			return
		}
		if l.front.CompareAndSwap(cur, int64(i)+1) {
			break
		}
	}
	select {
	case l.progress <- struct{}{}:
	default:
	}
}

// get returns the array of unit u, read and decoded.
func (l *loader) get(u *unit) (*array.Array, error) {
	if err := l.wait(u); err != nil {
		return nil, err
	}
	if u.arr == nil && u.err == nil { // read ahead and not decoded: the scan wants every row
		ar := l.arrays.NewArena()
		a, err := u.fl.decode(u.seg, ar, nil)
		if err == nil {
			ar.Trim(a, u.seg)
		}
		u.mu.Lock()
		u.arr, u.err, u.arena = a, err, ar
		u.mu.Unlock()
	}
	return u.arr, u.err
}

// segment returns the bytes of the segment of unit u when it was read and not decoded, and
// nil when it is decoded.
func (l *loader) segment(u *unit) ([]byte, error) {
	if err := l.wait(u); err != nil || u.arr != nil {
		return nil, err
	}
	return u.seg, u.err
}

// wait reads unit u when nobody has, and waits for its read to end.
func (l *loader) wait(u *unit) error {
	l.reach(u.idx)
	if u.claim() {
		l.read(l.merge([]*unit{u})[0])
	}
	select {
	case <-u.ready:
		return nil
	case <-l.ctx.Done():
		return l.ctx.Err()
	}
}

// retire records that the scan is done with unit u once the current batch is: its buffer is
// reused only when the consumer has moved on.
func (l *loader) retire(u *unit) {
	l.reach(u.idx)
	l.retired = append(l.retired, u)
}

// recycle releases the units retired by the previous batch, and the rows their flats
// returned last.
func (l *loader) recycle() {
	for _, u := range l.retired {
		u.release()
		u.fl.slot = array.Array{}
	}
	l.retired = l.retired[:0]
	l.arrays.Recycle()
}

// prefetch claims the units ahead of the consumer, merges their reads and runs them.
func (l *loader) prefetch() {
	defer l.wg.Done()
	for next := 0; next < len(l.units); {
		limit := min(int(l.front.Load())+l.ahead, len(l.units))
		if next >= limit {
			select {
			case <-l.progress:
				continue
			case <-l.stop:
				return
			}
		}
		var group []*unit
		for _, u := range l.units[next:limit] {
			if u.claim() {
				group = append(group, u)
			}
		}
		next = limit
		for _, e := range l.merge(group) {
			select {
			case l.sem <- struct{}{}:
			case <-l.stop:
				return
			}
			l.wg.Add(1)
			go func() {
				defer l.wg.Done()
				l.read(e)
				<-l.sem
			}()
		}
	}
}

// lazy reports whether the segment seg of the unit is left as it is, for the scan to decode
// the rows it reads: the filter keeps few of its rows, and its encodings decode some rows
// only. A segment that cannot be opened is left to the scan too, which reports it.
func (u *unit) lazy(l *loader, seg []byte) bool {
	if !u.late || !l.sparse.Load() {
		return false
	}
	open, err := array.OpenRows(seg, u.fl.f.arrayEncodings, u.fl.opt)
	if err == nil && !open.Can() {
		return false
	}
	u.open = open // read by the scan once the unit is ready
	return true
}

// extent is a read that covers the segments of some units.
type extent struct {
	units    []*unit
	off, end int64
	part     bool // of one unit, whose decoding reads what it needs
}

// partSkip is the least bytes of a segment that a scan does not need for the segment to be read
// in parts: its end, which holds its tree, then the bytes of the rows, for each of its buffers.
const partSkip = 64 << 10

// part reports whether the segment of the unit is read in parts. It costs several reads: only a
// local file is read this way.
func (u *unit) part(l *loader) bool {
	if l.gap != localGap || l.f.mapped != nil || (u.late && l.sparse.Load()) {
		return false
	}
	r := u.fl
	return int64(r.segLen())*int64(r.rows-(r.end-r.first)) >= partSkip*int64(r.rows)
}

// merge groups the segments of units into reads: by offset, merged when the gap between two
// is small and the read stays under the largest one. The units of a read are decoded one after
// the other, so the largest read is small where a read costs little.
func (l *loader) merge(units []*unit) []extent {
	slices.SortFunc(units, func(a, b *unit) int { return int(a.off() - b.off()) })
	var out []extent
	for _, u := range units {
		off, end := u.off(), u.off()+int64(u.fl.segLen())
		if u.part(l) {
			out = append(out, extent{units: []*unit{u}, off: off, end: end, part: true})
			continue
		}
		if n := len(out); n > 0 && !out[n-1].part {
			e := &out[n-1]
			if last := max(end, e.end); off-e.end <= l.gap && last-e.off <= l.maxRead {
				e.units, e.end = append(e.units, u), last
				continue
			}
		}
		out = append(out, extent{units: []*unit{u}, off: off, end: end})
	}
	return out
}

func (u *unit) off() int64 { return int64(u.fl.f.segments[u.fl.seg].Offset) }

// read runs one extent: one read, then the decoding of each of its units.
func (l *loader) read(e extent) {
	// The bytes sit in memory as they are aligned in the file: a buffer of numbers is then
	// read where it is, not copied.
	pad := e.off & 7
	var b *ioBuf
	var err error
	if m := l.f.mapped; m != nil {
		// A mapped file is read where it is: its bytes are aligned as they are in the file.
		b = &ioBuf{b: m.view(e.off-pad, e.end)}
		b.refs.Store(int32(len(e.units)))
	} else {
		b = l.pool.get(int(pad+e.end-e.off), int32(len(e.units)))
		if !e.part {
			err = readFull(l.f.r, b.b[pad:], e.off)
		}
	}
	for _, u := range e.units {
		var a *array.Array
		var ar *array.Arena
		var seg []byte
		var uerr error
		switch {
		case err != nil:
			uerr = u.fl.ioErr(err)
		case !u.dropped():
			start := pad + u.off() - e.off
			seg = b.b[start : start+int64(u.fl.segLen())]
			switch {
			case e.part:
				ar = u.fl.opt.Pool.NewArena()
				a, uerr = u.fl.decode(seg, ar, func(from, to int) error {
					err = readFull(l.f.r, seg[from:to], e.off+int64(from))
					return err
				})
				if err != nil {
					uerr = u.fl.ioErr(err)
				}
			case !u.lazy(l, seg):
				ar = u.fl.opt.Pool.NewArena()
				a, uerr = u.fl.decode(seg, ar, nil)
			}
		}
		if a == nil || len(seg) < trimMin || ar.Trim(a, seg) {
			u.finish(b, seg, ar, a, uerr)
			continue
		}
		b.release() // decoded, and its rows are elsewhere
		u.finish(nil, nil, ar, a, nil)
	}
}

// trimMin is the least bytes of a segment for the memory of its decoding to go back before the scan is
// done with it: a small one leaves little out of the cache, and looking for it takes longer.
const trimMin = 64 << 10

// workers is the number of reads a scan runs at once.
func workers() int { return runtime.GOMAXPROCS(0) }
