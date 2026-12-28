// Package stash holds memory that is large, slow to make and used again soon.
package stash

import (
	"sync"
	"time"
)

// Pool holds values between two uses, like a sync.Pool, but by the clock: a value that nothing
// took for Idle, or for twice that at most, is dropped. A sync.Pool drops what two collections
// find in it, and a writer of files runs that many by itself, between the start of a file and its
// end, or between two files: it would make the same megabytes again each time, which costs their
// zeroes, their page faults, and the next collections.
//
// The zero value is an empty pool whose Get returns zero values. A Pool must not be copied.
type Pool[T any] struct {
	// New makes the value of a Get that finds none.
	New func() T

	timer *time.Timer // the next sweep, nil before the first Put
	free  []T         // the last one is the last one given back
	spare int         // the fewest values that were free since the last sweep: none of them was needed
	armed bool        // a sweep will come
	mu    sync.Mutex
}

// Idle is the time between two sweeps of a Pool. It is long enough for a program that writes a
// file after the other: for one that writes fewer than one a second, making the memory again is
// not what takes its time.
const Idle = time.Second

// Get takes a value of the pool, the last one given back, or makes one.
func (p *Pool[T]) Get() T {
	p.mu.Lock()
	if n := len(p.free) - 1; n >= 0 {
		x := p.free[n]
		clear(p.free[n:])
		p.free = p.free[:n]
		p.spare = min(p.spare, n)
		p.mu.Unlock()
		return x
	}
	p.mu.Unlock()
	if p.New == nil {
		var zero T
		return zero
	}
	return p.New()
}

// Put gives back a value, which the caller must not use any more.
func (p *Pool[T]) Put(x T) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.free = append(p.free, x)
	if p.armed {
		return
	}
	p.armed, p.spare = true, 0
	if p.timer == nil {
		p.timer = time.AfterFunc(Idle, p.sweep)
	} else {
		p.timer.Reset(Idle)
	}
}

// sweep drops the values that nothing needed since the last sweep. There is another one later as
// long as the pool holds some. The timer and the list stay: when the values are all in use at the time
// of a sweep, giving them back allocates nothing.
func (p *Pool[T]) sweep() {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := copy(p.free, p.free[p.spare:])
	clear(p.free[n:])
	p.free, p.spare = p.free[:n], n
	if p.armed = n > 0; p.armed {
		p.timer.Reset(Idle)
	}
}
