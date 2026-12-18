package vortex

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/fclairamb/vortex-go/internal/testutil"
)

// batchDigest is the canonical hash of every row of every column of a batch.
func batchDigest(b *Batch) string {
	var sb strings.Builder
	for k := range b.cols {
		h := testutil.NewHasher()
		for i := range b.Len() {
			hashRow(h, b.Col(k), i)
		}
		sb.WriteString(h.Sum())
	}
	return sb.String()
}

// keptBatch is a batch kept past its iteration, and its digest during the iteration.
type keptBatch struct {
	b       *Batch
	release func()
	digest  string
}

// keepAll keeps every batch of a scan.
func keepAll(t *testing.T, f *File, q Query, batchRows int) []keptBatch {
	t.Helper()
	var out []keptBatch
	for b, err := range f.scan(context.Background(), &scanOptions{batchRows: batchRows, q: q}) {
		if err != nil {
			t.Fatal(err)
		}
		d := batchDigest(b)
		out = append(out, keptBatch{b: b, release: b.Keep(), digest: d})
	}
	return out
}

// checkKept checks that the kept batches have the rows they had during their iteration.
func checkKept(t *testing.T, name string, kept []keptBatch) {
	t.Helper()
	for i, k := range kept {
		if got := batchDigest(k.b); got != k.digest {
			t.Fatalf("%s: batch %d changed after its iteration", name, i)
		}
	}
}

// TestKeepOutlivesTheIteration keeps every batch of scans of the fixtures and of a file of
// many types and encodings (dictionaries, segments shared by several batches, filters that
// pick rows): their rows stay the same after the scan moved on, after it ended, and after
// other scans of the file worked in the memory it gave back.
func TestKeepOutlivesTheIteration(t *testing.T) {
	type source struct {
		name string
		open func() (*File, error)
	}
	var sources []source
	for _, comp := range []Compression{Default, None, Compact} {
		path := writeSelFile(t, comp)
		sources = append(sources,
			source{"sel", func() (*File, error) { return OpenFile(path) }},
			source{"sel mapped", func() (*File, error) { return OpenMapped(path) }})
	}
	paths, err := filepath.Glob(filepath.Join("testdata", "fixtures", "*", "*.vortex"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixture: %v", err)
	}
	for _, p := range paths {
		sources = append(sources, source{fixtureName(p), func() (*File, error) { return OpenFile(p) }})
	}
	for _, s := range sources {
		f, err := s.open()
		if err != nil {
			t.Fatal(err)
		}
		queries := []Query{{}}
		if strings.HasPrefix(s.name, "sel") {
			queries = append(queries, Query{Filter: Col("f").Lt(int32(10))}, Query{Filter: Col("f").Lt(int32(5000))})
		}
		for _, q := range queries {
			kept := keepAll(t, f, q, 1000)
			checkKept(t, s.name, kept)
			for range 3 { // scans that reuse the memory of the first one
				for range f.scan(context.Background(), &scanOptions{batchRows: 700, q: q}) {
				}
			}
			checkKept(t, s.name+", after other scans", kept)
			for _, k := range kept {
				k.release()
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// minScanAllocs is the fewest allocations of a scan over several measures. A garbage collection
// empties the pool of scan memory (a sync.Pool), and the next scan then allocates it again: that
// only adds allocations to a measure, so the smallest one is the cost of the scan itself, which
// a real extra allocation raises in every measure.
func minScanAllocs(t *testing.T, f *File, batchRows int) float64 {
	t.Helper()
	least := math.MaxFloat64
	for range 5 {
		a, _ := scanAllocs(t, f, Query{}, batchRows)
		least = min(least, a)
	}
	return least
}

// TestKeepSomeBatches keeps one batch in three: the scan goes on reusing its memory for the
// others, which a test of every batch would not see.
func TestKeepSomeBatches(t *testing.T) {
	f, err := OpenFile(writeSelFile(t, Default))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	before := minScanAllocs(t, f, 500)
	var kept []keptBatch
	i := 0
	for b, err := range f.scan(context.Background(), &scanOptions{batchRows: 500}) {
		if err != nil {
			t.Fatal(err)
		}
		if i++; i%3 == 0 {
			kept = append(kept, keptBatch{b: b, release: b.Keep(), digest: batchDigest(b)})
		}
	}
	checkKept(t, "one in three", kept)
	pool := kept[0].b.pool
	for _, k := range kept {
		k.release()
		k.release() // a no-op
	}
	if pool.Park(0, func() {}) {
		t.Fatal("a Hold is left after every release")
	}
	// A Keep that leaked its memory would cost allocations on every batch, tens of them; one
	// or two more come from the runtime (a GC emptying a sync.Pool) and failed main once.
	if after := minScanAllocs(t, f, 500); after > before+2 && !raceEnabled { // unreliable under it
		t.Errorf("a scan that keeps nothing allocates %v times, %v before any Keep", after, before)
	}
}

// TestKeepTwice keeps a batch twice: its memory stays until both releases.
func TestKeepTwice(t *testing.T) {
	f, err := OpenFile(writeSelFile(t, None))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var k1, k2 keptBatch
	for b, err := range f.scan(context.Background(), &scanOptions{batchRows: 1000}) {
		if err != nil {
			t.Fatal(err)
		}
		if k1.b == nil {
			k1 = keptBatch{b: b, release: b.Keep(), digest: batchDigest(b)}
			k2 = keptBatch{b: b, release: b.Keep(), digest: k1.digest}
		}
	}
	k1.release()
	for range f.scan(context.Background(), &scanOptions{batchRows: 1000}) {
	}
	checkKept(t, "kept twice, released once", []keptBatch{k2})
	k2.release()
}

// TestKeepMappedClose keeps a batch of a mapped file, closes the file: the mapping stays until
// the release, and goes with it.
func TestKeepMappedClose(t *testing.T) {
	m, err := OpenMapped(writeSelFile(t, None))
	if err != nil {
		t.Fatal(err)
	}
	if m.mapped == nil {
		t.Skip("the platform does not map files")
	}
	var k keptBatch
	for b, err := range m.scan(context.Background(), &scanOptions{batchRows: 1000}) {
		if err != nil {
			t.Fatal(err)
		}
		k = keptBatch{b: b, release: b.Keep(), digest: batchDigest(b)}
		break
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if m.mapped.data == nil {
		t.Fatal("the mapping went while a kept batch reads it")
	}
	checkKept(t, "mapped, closed", []keptBatch{k})
	k.release()
	if m.mapped.data != nil {
		t.Fatal("the mapping stays after the release")
	}
	k.release()
	if m.mapped.scans != 0 {
		t.Fatalf("%d readers after a second release", m.mapped.scans)
	}
}

// TestKeepReleaseFromOtherGoroutines releases kept batches from other goroutines while scans
// of the file run: the race detector checks the hand-over.
func TestKeepReleaseFromOtherGoroutines(t *testing.T) {
	f, err := OpenFile(writeSelFile(t, Default))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var wg sync.WaitGroup
	for range 3 {
		ch := make(chan keptBatch, 4)
		wg.Go(func() {
			for k := range ch {
				if got := batchDigest(k.b); got != k.digest {
					t.Error("a kept batch changed")
				}
				k.release()
			}
		})
		for b, err := range f.scan(context.Background(), &scanOptions{batchRows: 800}) {
			if err != nil {
				t.Fatal(err)
			}
			ch <- keptBatch{b: b, digest: batchDigest(b), release: b.Keep()}
		}
		close(ch)
	}
	wg.Wait()
}
