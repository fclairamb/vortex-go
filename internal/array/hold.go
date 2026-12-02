package array

import (
	"slices"
	"sync"
	"sync/atomic"
)

// The memory a consumer keeps past its batch. A batch reads buffers handed out before it was
// returned, so a Keep need not know which ones: every buffer handed out before it, and given
// back while it lives, waits for it (parked) in place of going back to the free lists. A
// buffer handed out after the Keep is not covered: the kept batch was decoded already.

// holds are the live Keeps of a pool, by epoch.
type holds struct {
	list  []*Hold       // by epoch
	epoch atomic.Uint64 // advanced by each Keep; a buffer handed out is stamped with it
	live  atomic.Int32  // len(list), read without the lock
	mu    sync.Mutex
}

// parked is memory given back while a Hold that covers it lives.
type parked struct {
	give  func() // gives the memory back for good
	stamp uint64
}

// Hold keeps the buffers that a pool handed out before it, until Drop.
type Hold struct {
	h      *holds
	parked []parked
	epoch  uint64
}

// Stamp is the epoch to stamp a buffer handed out now with. A nil pool has 0.
func (p *Pool) Stamp() uint64 {
	if p == nil {
		return 0
	}
	return p.holds.epoch.Load()
}

// Keep returns a Hold of the buffers the pool handed out until now. Safe for concurrent use.
func (p *Pool) Keep() *Hold {
	h := &p.holds
	h.mu.Lock()
	defer h.mu.Unlock()
	k := &Hold{h: h, epoch: h.epoch.Add(1)}
	h.list = append(h.list, k)
	h.live.Add(1)
	return k
}

// Holding reports whether a Hold of the pool lives: Park can keep memory only then. A nil
// pool holds nothing.
func (p *Pool) Holding() bool { return p != nil && p.holds.live.Load() > 0 }

// Park keeps the memory of stamp, which give gives back, when a live Hold covers it, and
// reports whether it did: the caller then forgets it. A nil pool parks nothing.
func (p *Pool) Park(stamp uint64, give func()) bool {
	if !p.Holding() {
		return false
	}
	h := &p.holds
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.park(parked{give: give, stamp: stamp})
}

// park gives x to the newest live Hold, when it covers it: the lock held.
func (h *holds) park(x parked) bool {
	if n := len(h.list); n > 0 && h.list[n-1].epoch > x.stamp {
		k := h.list[n-1]
		k.parked = append(k.parked, x)
		return true
	}
	return false
}

// Drop ends the Hold: the memory parked on it goes to the Hold that still covers it, or back
// for good. Safe for concurrent use; a Hold is dropped once.
func (k *Hold) Drop() {
	h := k.h
	h.mu.Lock()
	h.list = slices.DeleteFunc(h.list, func(x *Hold) bool { return x == k })
	h.live.Add(-1)
	var free []func()
	for _, x := range k.parked {
		if !h.park(x) {
			free = append(free, x.give)
		}
	}
	k.parked = nil
	h.mu.Unlock()
	for _, give := range free {
		give()
	}
}
