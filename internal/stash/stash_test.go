package stash

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestPool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		made := 0
		p := Pool[int]{New: func() int { made++; return made }}
		held := func() (free []int, armed bool) {
			p.mu.Lock()
			defer p.mu.Unlock()
			return slices.Clone(p.free), p.armed
		}
		if a, b := p.Get(), p.Get(); a != 1 || b != 2 {
			t.Fatalf("the first values are %d and %d", a, b)
		}
		for i := range 4 {
			p.Put(10 + i)
		}
		if x := p.Get(); x != 13 {
			t.Errorf("Get returned %d, not the last value given back", x)
		}
		p.Put(13)

		// of the four values, two are used at once in each second: the others are dropped
		half := func() {
			time.Sleep(Idle / 2)
			synctest.Wait()
		}
		half()
		half() // the first sweep keeps them all, they were given back since the start
		if free, _ := held(); len(free) != 4 {
			t.Fatalf("%v are left after a second, want the four values", free)
		}
		half()
		a, b := p.Get(), p.Get()
		p.Put(b)
		p.Put(a)
		half()
		if free, _ := held(); !slices.Equal(free, []int{12, 13}) {
			t.Fatalf("%v are left, want the two values that were used", free)
		}

		// nothing uses them: they go, and no sweep comes any more
		time.Sleep(2 * Idle)
		synctest.Wait()
		if free, armed := held(); len(free) != 0 || armed {
			t.Fatalf("%v are left after two seconds with no use", free)
		}
		if x := p.Get(); x != 3 {
			t.Errorf("Get returned %d from an empty pool", x)
		}
		p.Put(3) // the pool starts again, with the memory it had
		if n := testing.AllocsPerRun(1, func() {
			x := p.Get()
			time.Sleep(3 * Idle) // the value is in use when the sweep comes
			p.Put(x)
		}); n != 0 {
			t.Errorf("a value in use at the time of a sweep costs %v allocations", n)
		}
		time.Sleep(2 * Idle)
		synctest.Wait()
		if free, armed := held(); len(free) != 0 || armed {
			t.Errorf("%v are left, no sweep came", free)
		}
	})
}

func TestPoolZero(t *testing.T) {
	var p Pool[*int]
	if x := p.Get(); x != nil {
		t.Errorf("Get returned %v from a pool with no New", x)
	}
}
