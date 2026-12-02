---
model: opus
effort: high
---

# Hand a batch's buffers over to the Arrow adapter instead of copying them

GitHub Issue: https://github.com/fclairamb/vortex-go/issues/105

## Source

#105 (Florent), follow-up of #101, decided on the measurements of the Arrow adapter (#103).
`NewRecordReader` copies every value into Arrow buffers. On 1M rows (M2 Pro, median of 6 runs,
`docs/benchmarks.md` § Arrow adapter), against a plain column scan: full scan 3.22x the time and
41x the bytes, 3 of 16 columns 2.80x and 109x, filter (1% of rows) 1.07x and 2.7x. The threshold
of #101 (more than 25% of the scan time, or more than twice its bytes) is exceeded. Proposal: a
core API that lets the adapter take ownership of a batch's buffers (a lifetime-extending handover
instead of returning them to the pool), the Arrow records wrapping those buffers and releasing
them through the Arrow refcount.

The report is right on the numbers and on the threshold. It does not say where the copy's time
goes, which decides how much a handover can save (see Problem, point 4).

## Problem

The memory of a batch is recycled as soon as the consumer moves on, so the adapter can only copy:

1. **Lifetime.** A `*Batch` and its `*Column`s are valid for one loop iteration (`column.go:18-19`).
   Their arrays live in `array.Arena`s of the scan's `array.Pool` (`internal/array/arena.go:19-56`):
   an arena is `Retire`d when its last batch is returned (`layout.go:219-222`) and the pool's
   `Recycle` releases every retired arena when the consumer asks for the next batch
   (`pipeline.go:330-338`) or when the scan ends (`pipeline.go:180-183`, `putMem`). The buffers then
   go back to the pool's free lists and are overwritten by the next decode. An arena can span
   several batches (`r.sel`, one per segment, `layout.go:197-199`), and some decoders keep values for
   the whole reader (`zoned.go:193`, `zoned.go:268`: the dictionary values live in `varena`).
2. **Mapped files.** With a mapped file, `Data` can be a view of the mapping
   (`mapped.go:33-34`), which `File.Close` unmaps once no scan reads it (`mapped.go:36-72`). A
   handed-over view must hold the mapping like a running scan does (`begin`/`end`).
3. **The adapter copies.** `arrow/convert.go:170-186` (`prim`) copies `Values[T]` into a buffer of
   the allocator; `validity` (`arrow/convert.go:142-160`) rebuilds the bitmap with one `Null(i)` per
   row; `boolean` (`:202-212`) one `Bool(i)` per row; `varlen` (`:214-237`) two passes of `Bytes(i)`
   per row, since Vortex holds `Starts`/`Ends` as `[]int` (`internal/array/array.go:55-57`) where
   Arrow wants `int32` offsets that never decrease.
4. **Not every buffer can be shared.** Layouts that match Arrow byte for byte, and can be wrapped:
   the values of primitive columns (`Array.Data`, little-endian, aligned by the arena,
   `arena.go:84-90`), dates, times, timestamps, `decimal` of width 16 or 32, `fixed_size_binary` of
   UUIDs (`Elems.Data`), and the validity and bool bitmaps when `Bitmap.Off` (`array.go:5-8`) is a
   multiple of 8. Layouts that must still be built: `utf8`/`binary` offsets (int to int32, and the
   data shared only when the ranges are contiguous and in order), views, lists (ranges may overlap,
   `array.go:56`), decimals stored narrower than Arrow's 128 bits, `f16` read as float32, bitmaps at
   an unaligned offset, and any filtered batch whose selection is not dense (`sel.idx`, the batch
   is already dense after the filter, so this is the batch's rows only). How much of the 3.22x is
   in the shareable buffers, and how much in the per-row loops and the allocator, is not measured.

## Why a spec

- A new public API in the core (ownership of a batch's memory), `api.txt` and `docs/interface.md`.
- Correctness hinges on concurrency and lifetimes: arenas shared across batches, a pool used by the
  loader's goroutines, a mapping unmapped on `Close`, an Arrow refcount released from any goroutine.
  A mistake is a use-after-recycle that corrupts records silently.
- Over ~4 source files: `internal/array/arena.go`, `layout.go`, `pipeline.go`, `mapped.go`,
  `column.go`, `arrow/convert.go`, `arrow/reader.go`.

## Proposal

### 0. Measure where the copy goes (before any API)

Profile `BenchmarkRecordReader` (`make arrow-bench`, `-cpuprofile`/`-memprofile`) on the full and
3-column cases and write the split in `docs/perf-attempts.md`: allocator bytes and time, per-row
`Null`/`Bool`/`Bytes` loops, `copy` of shareable buffers. Then apply the cheap wins that need no
ownership change, each measured on its own:

- a bulk validity accessor in the core (`func (c *Column) Validity() (bits []byte, off int, ok bool)`,
  ok false when every row is valid) so that `validity` and `boolean` copy or wrap a bitmap instead
  of calling `Null(i)`/`Bool(i)` per row;
- `varlen` built from the raw ranges in one pass (a core accessor for `Starts`/`Ends` and `Data` of a
  utf8/binary column, or `Bytes(i)` once per row instead of twice).

If these alone bring the full and 3-column cases under the threshold (time under 1.25x, bytes under
2x of the column scan), stop there: record the result in `docs/benchmarks.md` and
`docs/goals.md` (Decisions taken), and archive this spec without the handover. Otherwise go on.

### 1. Core: a batch whose memory outlives the iteration

```go
// Keep extends the life of the batch's memory past the loop iteration: its columns, and the
// slices Values, Bytes, Validity return for them, stay valid until release is called.
// The scan goes on: the next batch is decoded into other memory. release may be called from
// any goroutine, once. Keep must be called during the iteration that returns the batch.
func (b *Batch) Keep() (release func())
```

- Every arena a batch reads from (the batch's own, and the shared ones it reads: segment
  arenas, `varena`s) gets a reference count. `Keep` adds one per arena and pins the batch's
  `array.Array` tree (the `unit` slot of `pipeline.go:333` is reset on recycle: `Keep` must keep its
  own copy of the tree). `Recycle` releases an arena only when its count drops to zero; the
  release function decrements, and the last one gives the buffers back to the pool (or drops
  them when the scan has ended and its `scanMem` went back to `File.mem`: a kept arena is detached
  from the pool, so `putMem` never recycles it under a record).
- With a mapped file, `Keep` calls the mapping's `begin` and the release its `end`, so `Close`
  unmaps only when the last kept batch is released.
- A kept batch takes its buffers out of the pool's reuse: a reader that keeps every batch
  allocates as a copying one would, minus the copies. Document it.
- `api.txt` and `docs/interface.md` updated; `Batch` doc (`column.go:18-19`) says "valid for one
  iteration, or until the release of Keep".

### 2. Adapter: wrap the shareable buffers

- `arrow/reader.go` `record` calls `b.Keep()` and wraps the shareable buffers (Problem point 4) in
  `memory.Buffer`s whose release decrements one shared counter per record; the last one calls the
  batch's release. The non-shareable buffers are built as today, in the allocator.
- `ReadOptions` gets no new switch unless the measurements of step 3 show a case where copying is
  faster (then `Copy bool`, default false). Recommended: no switch.
- `arrow/api.txt` regenerated if the exported surface changes.

### 3. Benchmarks

Re-run `make arrow-bench` for real (Apple M2 Pro, `-count 6`, benchstat) and replace the table of
`docs/benchmarks.md` § Arrow adapter with the before/after, the commit and the Go version. Update
`docs/goals.md` (Decisions taken) with the outcome.

## Tests

- Core: a kept batch's values are unchanged after the scan moved on, after the scan ended, and after
  many later batches that reuse the pool (compare with a copy taken during the iteration); a batch
  not kept is recycled as before (the pool's allocation count of an existing benchmark does not
  grow); release twice panics or is a no-op (decide and test); `Keep` on a mapped file then `Close`
  then read then release works and unmaps after the release; a release from another goroutine under
  `-race`; a kept batch of a zoned (dictionary) column and of a segment shared by several batches.
- Adapter: every existing `arrow/` test stays green (the fixtures hashed against the reference, both
  `ViewTypes` modes); records retained after `Next` keep their values when the reader has moved on
  and when it has been released; `memory.NewCheckedAllocator` reports no leak; a test that the
  primitive buffers of a record share the batch's memory (no copy), on a non-mapped and a mapped
  file.
- `make check` (100% coverage, race, nocgo, deps) and `make arrow-check` green; lint in both modules.

## Open questions

1. **Do the cheap wins of step 0 come first, with the handover only if they fall short?**
   Recommended: yes. The per-row loops are likely a large part of the 3.22x and fixing them needs
   only read-only accessors; the handover adds a lifetime contract to the core that is hard to take
   back before v1. Trade-off: two rounds of benchmarks instead of one.
2. **API shape: `Batch.Keep() func()` or a scan option (`Query.Keep`, every batch kept and
   released by the caller)?** Recommended: `Batch.Keep`, per batch: a consumer that keeps nothing
   pays nothing, and the default stays "valid for one iteration". Trade-off: the adapter must call
   it on every batch.
3. **Release twice: panic or no-op?** Recommended: no-op (a `sync.Once`), as Arrow's own
   `Release` past zero is tolerated by the adapter's callers. Trade-off: hides a double release.

## Resolved open questions

1. Do the cheap wins of step 0 first (bulk read-only accessors, no per-row loops); add the handover only if the threshold is still exceeded after them. (autopilot: recommended answer)
2. The API is per batch: `Batch.Keep() (release func())`, not a scan option. (autopilot: recommended answer)
3. Releasing twice is a no-op (`sync.Once`). (autopilot: recommended answer)

## Closing the issue

This spec closes #105. The implementing PR body **must** carry `Closes #105` so the squash-merge
closes it. When the spec is archived to `specs/done/`, verify the issue is closed and, if the merge
did not close it, close it by hand:

    gh issue close 105 --comment "Implemented by <PR or commit>; spec: <archived spec path>"
