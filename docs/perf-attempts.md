# Performance attempts that did not pay

What was tried on the writer and the reader to get closer to the Rust reference, how it was
measured, what it gave, and why it was dropped. It exists so that the effort can be continued —
by this AI or another — without repeating the attempts below, and with the measurement habits
that they cost to learn.

The successes are not the subject of this file: they are in `git log --grep '^perf'` (PR #72 is
the one of 2026-11-24) and in the numbers of [benchmarks.md](benchmarks.md). The session of
2026-11-26 added a third kind: the **candidates**, measured with a consistent direction but
not yet pushed, saved as patches and listed below the attempts. A second session the same day
found that the scans had lost a factor 2 on `main` the day before, which no local measurement
showed: it is told in [the regression of 0.94](#the-regression-of-094-found-in-the-ci-history-2026-11-26),
with the leads it opened.

Everything here was measured on the same machine (M2 Pro) with the protocol of the next
section; the ratios quoted against Rust come from the CI bench (`bench.json` on the
`bench-data` branch), where Go and Rust run on the same EPYC runner.

## How to measure, and how not to

- **Never compare across sessions or processes.** The benchmark's own `B/op` for the *same*
  `main` code moved from 358 to 425 MiB between two `go test` runs (a `sync.Pool` and the GC
  feed each other), and wall times drift ±5 % between sessions. The protocol that works is:
  change the code, run the bench, `git stash`, run the same bench, `git stash pop`, compare
  within that one session, `min` of 3 to 5 runs.
- **On a loaded machine, interleave prebuilt binaries.** On 2026-11-26 another project's
  tests held the load average between 7 and 30 for the whole session: consecutive runs of the
  *same* binary swung 2× (387 µs then 831 µs for `gen16/open`), and even the min-of-5 protocol
  misled. What worked: `go test -c` one binary per variant, then run them **alternately**
  (`base, new, base, new, …`), `-benchtime 2x` for the slow cases, and judge by the direction
  of the pairs, not by absolute times. A gain that shows in 4 of 5 pairs under that load is
  real direction; the CI benchstat on an idle runner decides the number.
- **Read the CI history before choosing a target.** `history.jsonl` on the `bench-data` branch
  has the Go and the Rust `ns/op` of every case for every commit of `main`. Print one case
  across the last commits: a step in the *Go* column on the same runner CPU is a regression
  of ours, whatever the ratio did. This is how the factor 2 of #73 was found, after a whole
  session of local A/B that could not see it.
- **The generated bench file is written once, by the writer of that day.**
  `.cache/bench/gen16-<rows>.vortex` is reused as long as it exists, so after a change of the
  writer the local scans read a file that `main` no longer writes. On 2026-11-26 the file was
  of 2026-11-21: FSST strings, where the writer had picked OnPair since #73, and every local
  scan number of the first session was measured on it. Delete it after any writer change (it
  is rewritten in 7 seconds), and fetch the fixtures of the pinned version (`make fixtures`):
  without them the `tpch_lineitem` and `clickbench_hits` cases skip in silence. The CI
  regenerates both on every run.
- **A case of less than a millisecond needs hundreds of iterations.** With `-benchtime 5x`,
  `clickbench_hits/scan_filter` gave 0.18 ms for one binary and 0.44 to 0.58 ms for another
  that ran the same code on that path; with `-benchtime 500x` both gave 0.17 to 0.18 ms.
- `-bench` splits its pattern on `/` before it compiles each part: an alternation that spans
  a slash (`Cases/(gen16/scan_full|tpch_lineitem/scan_full)$`) matches nothing, and prints
  nothing. Write `Cases/(gen16|tpch_lineitem)/scan_full$`.
- **Remove the instrumentation before measuring.** A counter added to `canRows` (a
  `sync.Map.Store` per call) alone moved `gen16/scan_filter` 1 thread from 15.61 to 16.78 ms.
- **A profiled run is about twice as slow**: compare percentages inside a profile, never its
  `ns/op` against an unprofiled run.
- `-bench 'Cases/<name>$'` runs the parent *and* its `/mapped` child, so such a profile mixes
  the mapped and the unmapped paths. Use `Cases/<name>/mapped$` for the mapped one.
- On macOS, `syscall.rawsyscalln` in a scan profile is the kernel copy — and, for a mapped
  file, the page faults — not an application call count. `runtime.madvise ←
  runtime.sysUsedOS` (up to 23 % of a profile) is the reclaim of recycled spans, i.e.
  allocation churn, not a bug (see [benchmarks.md](benchmarks.md), the traps section). It is
  also **darwin only**: `sysUsedOS` does nothing of the kind on Linux, where the ratios
  against Rust are measured. Do not spend a change on that share.
- **On darwin, the CPU profile understates the goroutine of the scan.** The filter of
  `govtx compare` (2026-12-02) took 117 ms a scan, of which 100 ms were `(*node).eval` row by
  row: the profile gave it 35 ms and put 56 % of the samples in `pthread_cond_signal`. What
  found it was a timing of the same scan with and without the suspect (a bare comparison
  against the same one in an `And`: 8 ms against 113 ms), not the profile.
- **Read the assembly of a kernel before calling it done.** `unpackBlock` had no bounds check
  in its loops and was listed here as finished, short of SIMD. `go tool objdump -s` showed
  its loop index stored to the stack and loaded back at every word (on amd64 a shift takes
  its count in CX, and the function had more live values than registers): the loop waited for
  that store. A micro-benchmark of the kernel (`BenchmarkUnpackBlock`) and the listing found
  in ten minutes what three sessions of profiles did not.
- Small cases are noisy: `tpch_lineitem/write_compact` 4 threads swings 26.8-29.5 ms between
  runs (±10 %). Act on nothing under 5 %, and use `count ≥ 5` for anything below 10 %.
- Gates before every push: `make check` (nocgo, deps, 100 % of the blocks, race detector,
  about 7 minutes) and `~/go/bin/golangci-lint run ./...`. One change per PR, merged only with
  a measured gain on the PR's own benchstat against `main`.

## The attempts

### 1. Row-wise decoding for the encodings that have no path (2026-11-24/25)

The rows path (`internal/array/rows.go`) decodes only the rows a filter or a range keeps, but
`canRows` has no case for every encoding. Implemented the missing `vortex.dict` path (codes row
by row through `childRows`, the values decoded whole, `TakeDict` for the rest); all tests
passed, including the end-to-end range and filter tests added with PR #24.

First find, with a counter in `canRows`, which encodings actually block a path, per file:

| file | no rows path |
|---|---|
| `gen16` | `vortex.dict`, `vortex.bool` (`vortex.alprd` for a filter) |
| `tpch_lineitem` | none |
| `clickbench_hits` | `vortex.runend`, `vortex.sparse`, `vortex.datetimeparts` |

Same-session A/B (`gen16`, min of 5): `scan_filter` 1 thread −3.2 %, 4 threads +4.4 %, mapped
1 thread −7.7 %, mapped 4 threads +7.0 %; `scan_range` 1 thread −0.3 %, 4 threads −6.0 %,
mapped ±1.4 %: **no stable direction** → reverted.

Why it cannot pay, in hindsight: TPC-H has no fallback at all; the ClickBench file is 5,000
rows, so a fallback decodes at most 5,000 rows of a few columns; and on `gen16` the loss of
`scan_range` is 47 % kernel copy and 23 % page reclaim (profiles below), not the fallback
decodes. *Lesson: count the blocked encodings first — ten minutes — before writing a path.*

### 2. Caches for the zstd compressors (2026-11-24)

A writer creates one compressor per column and queue slot (40 or more for a wide file) and the
`sync.Pool` they went into is emptied by the collections that the writer's own allocation
(~350 MiB per `gen16` write) triggers.

- **Package-level, unbounded**: same-session A/B gave −1.1 to −1.6 % of time and **−18 % of
  B/op** on the four `gen16` write cases. Rejected anyway: it keeps 40 compressors
  (≈60-80 MiB) for the life of the process, which no caller can release.
- **On the `*Schema`, bounded by `compKeep` per kind of data** (no package state; the caller
  already holds the schema, and `f.Schema()` returns the same pointer, so the CI bench would
  have seen the reuse): time ±2 %; `B/op` inconclusive (+6 to +27 % in bench runs against
  `main`, while a controlled test of four writes through one schema gave −9 % with ±10 %
  noise); residency 28 compressors (30-100 MiB) at `compKeep = 16`. Written, tested
  (`TestCompressorCache`), then reverted: no measurable gain, real memory held.
- **A cache of `weak.Pointer`** (proposal from Florent): a weak-only cache is emptied by the
  first collection, because nothing holds the compressors after `Close` — strictly worse than
  the `sync.Pool` in place, which keeps one victim generation. Weak pointers only make sense
  *on top of* a strong owner; the owner experiment is the one just above.

What paid is a pool that forgets by the clock instead of at the second collection, of fewer and
smaller things: see [the memory between two files](#the-memory-between-two-files-2026-12-28).

### 3. A persistent reader pool for scans (2026-11-25)

`pipeline.go` read each extent with a goroutine of its own and a semaphore token. Profile of
`gen16/scan_filter` 4 threads (after PR #72): `goready→wakep` 45 %,
`notewakeup→startm→pthread_cond_signal` 48 %, syscalls 20 %, GC 6 % — two thirds of the profile
in wakeups.

Replaced it with readers that live for the whole scan (one per core, a mutex queue and a
`cond`, a `stopped` flag broadcast by `close`), so a reader takes the next extent without a
goroutine started, woken and parked. All the scan, rows, filter and range tests passed.

Same-session A/B (`gen16`, min of 5):

| case | pool | base | delta |
|---|---|---|---|
| `scan_filter` 1 thread | 14.15 ms | 14.72 ms | −3.9 % |
| `scan_filter` 4 threads | 9.50 ms | 9.56 ms | −0.7 % |
| `scan_filter` mapped 1 thread | 13.73 ms | 11.84 ms | **+16 %** |
| `scan_range`, four variants | | | ±1 % |

Neutral exactly where it was meant to win (4 threads) and slower where the reads are
instantaneous (mapped), where the queue and the condition cost more than the goroutines they
replaced. Reverted.

*Lesson: the wakeups a profile attributes are mostly waiting time, not reclaimable CPU, and
the gap between the ideal parallel time and the measured one (9.5 ms against an ideal 3.7)
is not a budget that can be spent: converting one synchronisation into another moved nothing.*

### 4. A bigger compression queue (2026-11-24)

`minQueue` 16 → 64, to have fewer `drain()` barriers in the writer: ±5 % over the eight write
cases, i.e. noise. The barriers were therefore not the bottleneck, and the "compress the queue
while the rows of the next chunk are filled" refactor that this had motivated was **designed
but never written** — a risky refactor avoided by a two-line experiment.

### 5. `Compression = None` with no dictionary (2026-11-24)

`column.decide` chooses a dictionary even when the chunks are not compressed, which Rust's
`none` does not ("the compressor has no scheme, every column as it is"). Removing that branch,
same session, min of 5:

| case | 1 thread | 4 threads | file size |
|---|---|---|---|
| `tpch/write_none` | 19.56 → 16.90 ms (−11 %) | 7.27 → 9.73 ms (**+34 %**) | 6.27 → 11.20 MB (**+79 %**) |
| `clickbench/write_none` | 17.12 → 7.82 ms (−54 %) | 6.16 → 5.65 ms (−8 %) | 2.12 → 5.44 MB (**+157 %**) |
| `gen16/write_none` | 249.8 → 228.8 ms (−8 %) | 119.1 → 131.2 ms (**+10 %**) | 141.1 → 172.8 MB (+22 %) |

Rejected: the dictionary nearly halves a TPC-H file, it is pinned by
`TestDictionaryOfNumbersAndStrings` (« the probe without a compressor »), and the worst case
(2.09×) only improved by 11 % while the four-thread writes regressed. This is one of the two
open decisions below.

### 6. Micro-optimisations of the Pco coder (2026-11-24)

`internal/pco` is 21-31 % of a `write_compact` (on `tpch`: `sortLatents` 11.5 %, `train` 9.9 %,
`page`+`symbols` 15 %; on `gen16`: 5.9 %, 4.5 %, 11.4 %). Hoisted the slices of the training
dynamic program and of `bin`'s binary search — outputs byte-identical (golden tests green) —
and the end-to-end A/B was 64.41/64.56, 27.07/26.96, 40.11/40.43, 21.85/21.68 ms: **±1 %, below
the noise floor**. Reverted.

*Lesson: the win is not inside those kernels but in how many times they run — see the
time-aware encoding choice below.*

*Later: these kernels did pay once their algorithms changed and not their loops, see [the
kernels of Pco](#the-kernels-of-pco-2026-12-28).*

### 7. The memory of the scans in a slot instead of a pool (2026-11-24)

`File.mem` was a `sync.Pool`, which a collection empties (its victim set is dropped at the
second collection), so repeated scans of one file can each start cold. Replaced with an
`atomic.Pointer` slot: `gen16` scan times ±3 %, `B/op` unchanged (11.9 → 12.3 MiB for
`scan_full`) — the pool was not the problem for a file whose scan already reuses its memory
from batch to batch (the small files were the problem, and PR #72 fixed them). Reverted.

### 8. Larger read merging (2026-11-24)

`localGap`/`localMaxRead` 4 KiB / 1 MiB → 64 KiB / 4 MiB → 1 MiB / 16 MiB: ±3 %, and at
1 MiB `gen16/scan_range` 4 threads got 7.5 % *worse* (more bytes copied). Reverted. (Smaller
is what pays: [2026-12-28](#the-segments-decoded-ahead-2026-12-28).)

Merging is already effective — counted with a wrapping `io.ReaderAt`: `gen16/scan_3col` is
98 preads of 510 KiB for 50 MiB, `scan_filter` 112 of 447 KiB, a whole `scan_full` 1,016 of
501 KiB. The syscall share of a profile is therefore the copy, not the number of calls.

### 9. The `close()` of darwin, and the kqueue hypothesis (2026-11-26)

The profile of `gen16/open` (1 thread, `OpenFile` + `Close` in the loop) put **58 % of the
time in `syscall.Close`** and 16 % in `runtime.kevent` under `netpoll` at the start-the-world
of a GC. On darwin `os.Open` registers a regular file with the kqueue netpoller (on Linux
epoll refuses it), and a `close()` of a watched fd is known to be costly; the hypothesis was
that opening through `syscall.Open` + `os.NewFile` (which does not register a blocking fd)
would skip it.

Micro-benchmark of the three fd handlings, same session: `os.Open`+`Stat`+`Close` 12.6-15.4 µs,
`syscall.Open`+`Fstat`+`syscall.Close` 13.1-19.2 µs, `syscall.Open`+`os.NewFile`+`Close`
12.5-14.1 µs: **no difference**. The registration alone costs nothing measurable. The close
of the profile is slow only when the open's own allocation churn (380 KiB, 3,494 allocs per
open) drives GC after GC, each start-the-world calling `kevent`: with the layout arena below
(69 allocs per open) the close share fell from 58 % to 26 % of the profile without touching
the fd handling. *Lesson: a syscall's share of a profile can be the churn around it, not the
syscall; test the hypothesis alone before rewriting the path.* No fd change was made.

### 10. `MADV_WILLNEED` when mapping (2026-11-26)

An uncommitted edit in `mapped_unix.go` called `syscall.Madvise(data, MADV_WILLNEED)` after
`Mmap`. It does not compile on darwin (`syscall.Madvise` is Linux-only; it would take
`syscall.Syscall(SYS_MADVISE, …)` there), and it cannot pay on the bench anyway: every case
reads with a **warm page cache**, where the pages are already present and `WILLNEED` does
nothing — the minor faults that remain are PTE installs, which only `MAP_POPULATE` (Linux
only) would skip. On a cold cache it would read the whole file ahead, helping `scan_full`
and hurting the selective scans. Left in `git stash` (`wip: madvise willneed`), not pursued.

### 11. A profile-guided build (2026-11-26)

PGO cannot ship with a library (the profile belongs to the build of the main package), but
it tells how much inlining and devirtualisation the compiler leaves on the table. A profile
of six cases (`gen16` and `tpch_lineitem`, scans and `write_default`), then
`go test -c -pgo=<profile>`, interleaved with the plain binary, 3 pairs:
`gen16/scan_full` 355/359/367 against 416/358/368 ms, `scan_3col` 24.5/22.2/22.5 against
22.5/22.5/23.7, `scan_filter` 17.0/16.0/16.4 against 15.5/15.7/16.1, `gen16/write_default`
956/970/997 against 1067/979/1031, `tpch/write_default` 53.7/52.6/52.3 against
52.4/52.6/51.8: **±2 %, no direction**. The hot paths are kernels over slices, already
generic-specialised and free of interface calls: there is nothing for PGO to inline.
*Lesson: no need to tell users to build with a profile of ours.*

### 12. The verdict of the reference on a dictionary of bytes (2026-11-26)

The reference makes no trial of a dictionary of integers: `IntDictScheme` returns a ratio
computed from the exact distinct count of the whole array (the values, plus codes of the
bits of their number, bit-packed or in runs of 32 more bits). We measure the dictionary on
the sample, and build it on all the rows when the sample says it wins. The hypothesis for
the UUID columns of the dbbat archive: a sample of a few UUIDs shows a few byte values, so
the dictionary wins there, is built over 1.6 M bytes, comes out no smaller, and is dropped.
A synthetic column agreed (random bytes, and 50 UUIDs in runs, both end `plain`).

Prototype: at the top of a chunk, for 8-bit integers, count the distinct values in a table
of 256 and leave the dictionary out of the candidates when the estimate of the reference
says it cannot be smaller (`.cache/perf2/attempt-byte-dict-verdict.patch`). Every test
passed, the files did not change, and **the time did not either**: `dbbat_narrow/write_default`
60.7 and 57.7 ms against 59.7 and 55.7 without it. The profile showed why: `Dict[uint8]` was
still there (11 %), and the new count cost 9 %. On the real rows the dictionary is
legitimate for the UUIDs that repeat (the connection and the query): their bytes come in
long runs and the estimate is above 1. Only the random row UUID was a dictionary built for
nothing, and counting its values costs what building it did.

*Lesson: a synthetic column is not the rows of the bench. Print the tree of the real file
first.* What may still pay is the reference's whole rule, not this prune: with the exact
count, no trial of the dictionary on the sample either, for every width (lead 1).

### 13. Around the OnPair matcher: rows side by side, no branch, the last bytes (2026-12-17)

The matcher itself was rewritten that day (see [the writes on linux](#the-writes-on-linuxamd64-2026-12-17)):
twice as fast on its kernel. Three more changes were then measured on the parse of the JSON
column of `dbbat_wide` (100,000 rows, 2.4 M tokens, interleaved binaries, a cloud container),
and none paid:

- **Four rows parsed side by side**, each with its own position, their codes gathered in a
  buffer and copied in order: 62 → 57 to 64 ms, no direction. The length of a token is known
  from the filters before the lookup that confirms it, and the processor already runs ahead on
  that guess: the next token does not wait for the lookup. What costs is the guess that is
  wrong (the first candidate is not a token, 1 time in 4), and a wrong guess in one row throws
  away the work in flight for the three others.
- **The two longest candidates looked up at once, the answer picked with no branch** (the
  listing had its three `CMOV`): 61 to 64 ms alone or with the four rows. The length now
  waits for two loads that are not in the first-level cache (the tables of a full dictionary
  are 150 KB), where the guess did not wait.
- **The last 8 bytes of a row read as one word and shifted**, instead of `wordAt`'s loop over
  the bytes left: 60 to 62 ms against 60 to 63, nothing. One token in ten is there, and the
  loop is short.

*Lesson: a kernel that follows a chain from one item to the next is not always waiting for
that chain. Count what the branch predictor has to guess (here: is the longest candidate a
token) before trying to overlap the chains.* What is left there is the guess: with exact
tables the first candidate is the token for 79% of the positions of that file, and with
tables by the first 2, 3, 4, 6, 8 and 12 bytes for 92% (simulated with maps, not written):
three more loads a token for about 10% of the parse, 2% of the write.

*Later: one table for all the starts, and one more start, paid 21% of the parse, see [the
cycles of a token](#the-cycles-of-a-token-2026-12-28).*

### 14. Four small ideas around the writes and the scans (2026-12-22)

In a cloud container so noisy that the same binary swung by 20 to 50%: what is compared is the
share of the changed function in the CPU profile, against the rest of the same profile, three
profiles of each binary taken in turn.

- **The first 8 bytes of a string as a number**, to find the smallest and the largest string of
  a zone (`scanBytes`) with no call to `bytes.Compare` for most rows. `scanBytes` is 10 to 14%
  of `tpch_lineitem/write_none`: 10.4 → 10.1% of the rest there, 6.2 → 6.6% on
  `dbbat_narrow/write_default`. The cost is to load the first bytes of each string, which the
  comparison did too.
- **To stop the search of the delta order of Pco at the first order that does not pay**, as the
  crate does ("it's almost always convex"): 59 → 58% of the rest on `tpch_lineitem/write_compact`,
  and `TestWriteModes` fails, a column of prices that climb losing its delta: an order has to be
  1% smaller to win here, which the crate does not ask. (Done on 2026-12-28: an order is
  compared with the one before it for the stop, and with the 1% for the choice.)
- **To leave the search of the bins of Pco early**, going from the shortest last bin to the
  longest until its offset bits alone cost more than the best cut: it skips 2 to 6% of the steps
  on the three compact files. The bins of a real column cost about the same per number.
- **`GOAMD64=v3`** (lead 8 below): the scans of `gen16` and of `tpch_lineitem` have no direction
  against the same code built for v1. Nothing to tell the users.

### 15. Five ideas around the scans (2026-12-28)

Pairs in turn, container.

- **To compare the rows of a filter where they are decoded.** At 4 threads, half of the time of
  `gen16/scan_filter` is the thread of the scan comparing rows that another one decoded. With the
  comparison done by the loader, segment by segment, it takes 11 % less, and 9 % less mapped, for a
  second path through the filters that has to agree with the first. Too much code for that gain.
  To decode the filter column on the thread of the scan instead, so that it compares rows of its own
  cache: +13 %. With 2 or 3 workers, or none, the scan takes what it takes with 4: the comparison and
  the rows kept are one thread's work, and only a loader that does both would share them. It is the
  one case of the 60 still over Rust in the container (1.18 times it, 0.43 on average).
- **`fillSequence` with four running sums** (what lead 2 below left to try): the kernel takes 15 to
  45 % less, and `gen16/scan_3col` about 2 %, inside its noise.
- **The rows path for a range that covers most of a segment**, up to 3/4 then 9/10 of its rows: no
  direction. What paid is to decode the range [in the loader](#a-range-of-the-rows-of-a-segment-2026-12-28).
- **To hand the segments of one read out to the threads that are free**, in place of smaller reads:
  `tpch_lineitem/scan_full` −9 % where the smaller reads gain 19 %, `gen16/scan_range` mapped +38 %
  against no merging.
- **To give the memory of a decode back as soon as it ends** (#157), not when the scan is done with
  the rows: the next segment then works in memory that is still in the cache. `Arena.Trim` found by
  address the buffers that the rows are not read from. With 32 segments decoded ahead,
  `gen16/scan_full` took 21 % less at 1 thread and 13 % less at 4 (8 to 9 % on the CI). With
  [fewer segments ahead](#the-segments-decoded-ahead-2026-12-28) there is nothing left to gain: +2 %
  and −3 %, `clickbench_hits/scan_full` −6 %, `gen16/scan_range` mapped +6 %. Both keep a segment from
  leaving the cache, and the shorter read-ahead does it with fewer lines.

## Candidates of 2026-11-26, measured, waiting for a PR

> **Read with the second session in mind.** The scan numbers of this section (candidate C,
> and the `open` of candidate A) were measured on the bench file of 2026-11-21, written before
> #73: its strings were FSST, where `main` writes OnPair. Candidate C must be measured again
> on a fresh file before it is believed, and after #81: the batch is the granularity of the
> string decode too, which was the slow part. The fresh file has 2,647 allocations per open,
> not 3,494. Candidate B (a write) does not read that file and stands.

Three changes came out of the session with a consistent direction under the load. Each is
saved as a patch in `.cache/perf/` (the tree was left clean), each kept the root package at
100 % statement coverage, and each needs its own PR and the CI benchstat against `main`
before it is believed. The numbers below are interleaved pairs on the loaded M2 Pro, not
the protocol's clean min-of-5.

### A. An arena for the layout tree at open (`candidate-layout-arena.patch`): pushed

The allocation profile of `gen16/open`: `layoutNode` was **85 % of the objects** (3,494
allocs, 380 KiB per open) — one heap node, one `[]uint32` of segment indices and one
`append` growth of the children per node, 1,562 nodes for 16 columns × 10 M rows. The patch
adds `AppendUint32s`/`AppendSegments` beside the existing `AppendUint16s`, and a
`layoutArena` in `footer.go`: the nodes, the child lists and the segment indices come from a
few doubling blocks (64, 128, …), never moved, kept alive by the tree; the sub-slices are
capped so no list can append into the next.

- allocs **3,494 → 69** (−98 %), `B/op` 380 → 403 KiB (+6 %, the rounding of the last block);
- time: 5/5 then 4/5 interleaved pairs faster, −5 to −20 % (one +35 % outlier at load 18);
- the GC churn it removes also cut the `close()` share of the profile from 58 % to 26 %
  (attempt 9);
- what remains in the profile is the flatbuffer walk itself (`Children`, `List.At`, the
  field accessors): ~48 % of the open, the irreducible parse.

**Pushed on 2026-11-28**, written again rather than from the patch: the blocks are of 64
elements, and a list of 16 or more is allocated on its own, so that what is left of a block
is not lost (the doubling blocks cost +6 % of bytes). Interleaved, 12 runs each, on the file
of after #73: `gen16/open` 381 → 300 µs (**−21 %**, p=0.000), mapped 488 → 398 µs (−18 %),
243 → 213 KiB (−12.5 %), 2,643 → 92 allocations. `TestOpenAllocatesByBlocks` pins it.


### B. zstd at level 1 for the trials only (`candidate-zstd-trial-fast.patch`)

Decision 4 measured, in three variants (gen16 `write_compact`, 1 thread, interleaved pairs;
the size gate run against the 0.93.0 fixtures — the pinned 0.94.0 ones were not on this
machine, the source data is the same):

| variant | time (pairs) | B/op | gen16 file | size gate |
|---|---|---|---|---|
| `SpeedFastest` everywhere | 3/4 faster, −10 % | **−19 %** | −0.15 % | **FAIL**: clickbench compact 0.894 > 0.881 (+3.6 %) |
| fast for numbers, level 3 for strings | ±3 %, noise | −0.25 % | identical | pass |
| fast when `e.measure` (the trial encoder), level 3 for the frames kept | 3/4 faster, −7 to −10 % | −3.4 % | +0.25 % | pass (clickbench 0.862) |

The middle variant is the diagnosis: **the zstd time of `gen16` is string trials that lose** —
the file bytes are identical when only the numbers change level, and the whole-fast variant
changes the gen16 file by only 0.15 % while cutting 19 % of the memory. The compressor
already measures the candidates on a sample in a separate encoder marked `Measure()`; the
patch gives that encoder `SpeedFastest` (one `if e.measure` in `zstdEncoder`), so the ranking
is cheaper and every frame that is kept is still cut at level 3 as the reference cuts them.
The ranking sees slightly larger zstd samples, so zstd wins marginally less often: the gen16
file grew 0.25 %, the gate datasets did not move (tpch identical, clickbench −80 bytes).
`TestDBBatSize` passes in all three variants (the whole-fast file was even 2.1 % smaller).

Measured again on 2026-11-28, on `main` after #82 (interleaved, 6 runs each, 1 thread, a
loaded machine): only `write_compact` changes, as expected; `gen16/write_compact` **−8.4 % of
`B/op`** (862 → 790 MiB), the file +0.25 %, and **no direction on the time** (1.61 against
1.76 s, ±8 to ±19 %, p=0.24); the dbbat files are byte-identical and their times noise. Not
pushed: the gain of time is still to be shown on a quiet machine or on the CI runner.

### C. Batches of 32,768 rows instead of 8,192 (one line: `maxBatchRows`)

The scanner decodes through the rows path a batch at a time, so the batch is the granularity
of the decode kernels: 4× fewer calls, 4× longer loops. Interleaved pairs, gen16:

| case | 1 thread | 4 threads | mapped 1 thread |
|---|---|---|---|
| `scan_full` | 2/2 faster, −4 to −13 % | 2/3 faster, −15 to −18 % | ±3 % |
| `scan_3col` | 2/2 faster, −2.5 to −34 % | 2/2 faster, −4 to −49 % | not run |
| `scan_filter` | ±2 %, but `B/op` +60 to +90 % | not run | not run |
| `scan_range` | mixed (−25 %, +3 %) | not run | mixed, `B/op` +130 % |

65,536 was also built and measured: **worse than 8,192 everywhere** (scan_full +2 to +10 %,
scan_3col +8 to +11 %, more bytes) — the working set of a batch (64 Ki rows × 16 columns)
leaves the cache. 32,768 is the sweet spot of the three. All scan, rows, query and range
tests pass at 32,768.

The catch is not technical: **8,192 is public** — `api.txt`, `docs/interface.md` and the
`Scan` doc comment promise it, and the filter/range paths pay for the larger batches in
memory (the selection buffers, +0.6 to +6 MiB per scan, still small). It is the owner's
call, and the docs change with the constant.

## The regression of 0.94, found in the CI history (2026-11-26)

The question of the second session was "what other approaches are there". The answer came
from the CI history, not from a profile: printing a few cases across the last commits of
`history.jsonl` showed the **Go** side stepping up at `df838b7` (#73, the update to vortex
0.94.0), on the same EPYC 7763 runner as the commit before it.

| case | `884b840` (0.93) | `df838b7` (0.94) | Rust, both |
|---|---|---|---|
| `gen16/scan_full` 1 thread | 516 ms | 1,022 ms | 430 ms |
| `gen16/scan_range` 1 thread | 58 ms | 111 ms | 46 ms |
| `tpch_lineitem/scan_range` 1 thread | 1.0 ms | 3.6 ms | 1.0 ms |
| `gen16/write_default` 1 thread | 1,141 ms | 1,546 ms | 1,115 → 1,139 ms |
| `tpch_lineitem/write_compact` 4 threads | 78 ms | 128 ms | 42 → 50 ms |
| `dbbat_narrow/write_default` 4 threads | 147 ms | 144 ms | **300 → 39 ms** |

Three different things are in that table.

1. **The scans read OnPair, and the OnPair decoder was the first draft.** #73 made the writer
   rank the string schemes as 0.94 does, and OnPair now wins most string columns (the
   reference writes it too: the TPC-H fixture has it). FSST had three pull requests of
   decoding work (#33, #47, #56); `decodeOnPair` had none: it allocated its bytes and its
   ranges outside the arena (**794 MB per `gen16/scan_full`**, against 12 MiB), widened its
   four integer children to `[]int`, tested every token, and had no rows path, so a range of
   10 % of the rows decoded every chunk whole (`tpch/scan_range` took as long as
   `scan_full`). **Fixed by #81**: one pass over the codes with a 16-byte copy per token, as
   `onpair::decompress_into` does, the arena, and a rows path.
2. **The writes do more, as the reference's do** (OnPair trains on half of a sample, and a
   dictionary is measured on the whole chunk): the commit message of #73 says so, 25 to 70 %.
   This one is the price of the format, and it is where the time-aware choice (decision 2)
   would act.
3. **The reference got 7.5 times faster on `dbbat_narrow/write_default`** between 0.93 and
   0.94, and we did not move: 3.8× at 4 threads, the worst ratio of the table. Its profile
   on our side led to the second pull request below. What the reference stopped doing is
   still to be found (lead 1 below).

### Pushed

**#81, the OnPair decoder.** Interleaved pairs, 1 thread, 3 of 3 in the same direction:

| case | `main` | #81 |
|---|---|---|
| `gen16/scan_full` | 580 ms, 794 MB/op | 340 ms, 11 MB/op |
| `gen16/scan_range` | 65 ms, 89 MB/op | 41 ms, 7 MB/op |
| `tpch_lineitem/scan_full` | 2.7 ms | 1.1 ms |
| `tpch_lineitem/scan_range` | 2.6 ms | 0.7 ms (1.1 ms without the rows path) |
| `clickbench_hits/scan_3col`, `scan_filter` | 0.33 ms | 0.17 ms |
| `clickbench_hits/scan_full` | 2.0 ms | 1.5 ms |

The file of before #73 (FSST strings) still scans faster with the same binary: 295 ms
against 340 to 370 for `scan_full`, 35 against 41 ms for `scan_range`. That is what is left
between the two encodings on this machine (lead 3).

**#82, the dictionaries of numbers and the statistics of integers.** The profile of
`dbbat_narrow/write_default` had **53 % of the write in the bytes of the three UUID
columns**, compressed as 8-bit integers (1.6 M values a column): `statsOfInts[uint8]` 19 %
(three null tests and two guarded comparisons per value), and `encode.Dict[uint8]` 22 %,
whose `classify` hashed every one-byte value with `maphash.Bytes` and compared it with
`bytes.Equal`, the path of the strings. Three changes, the files **byte-identical**:

- `classify` of numbers reads them as words: one multiplication for the slot, one integer
  comparison, and integers of 8 or 16 bits that have fewer values than the table has slots
  get a slot each (a table of 256 or 65,536, no probing);
- `statsOfInts` without nulls is one comparison with the row before, a `min` and a `max`;
- the codes of a dictionary are written by `storeWords`, and `putWidth` is one store of the
  width instead of a loop over the bytes (it is called per row by FoR, zigzag, run-end,
  sparse and the children of OnPair).

| case, 1 thread | `main` | first two | all three |
|---|---|---|---|
| `dbbat_narrow/write_default` | 97-103 ms | 61-64 ms | 57-59 ms (**−41 %**) |
| `dbbat_wide/write_default` | 261-300 ms | 222-254 ms | 224-241 ms (−14 %) |
| `dbbat_narrow/write_compact` | 57-61 ms | 52-54 ms | 54-57 ms (−8 %) |
| `tpch_lineitem/write_default` | 53-58 ms | 48-54 ms | 47-53 ms (−9 %) |
| `tpch_lineitem/write_compact` | 97-110 ms | 91-104 ms | 92-99 ms (−6 %, noisy) |
| `clickbench_hits/write_default` | 100-112 ms | 95-96 ms | not run |
| `gen16/write_default`, `write_compact` | 966-1004, 1127-1150 ms | ±5 % | ±5 %: no direction |

**The rows of a part of a segment (2026-11-28).** The profile of `gen16/scan_range` had 11 %
in `(*flat).take`: the list of the rows of a batch, `append`ed one by one to a slice of the
reader (64 KiB for each segment the range reaches), before knowing whether the segment was
decoded ahead, in which case the list is thrown away. `decodeRows` makes it now, after that
test, in the arena of the batch: one loop for `take` and `takeSel` instead of two, a field
less. `scan_range`: **−60 to −71 % of `B/op`** (4.8 → 1.9 MiB), −8 % of allocations; the
times of that session (load 12) only show `scan_range/mapped` −24.5 % (p=0.003), the CI
bench of the pull request is the judge.

**The fast path of a filter, for an `And` and for floats (2026-12-02).** `selectFast` was
taken by a filter that is one comparison of integers and by nothing else: `govtx` builds its
filter as an `And` of its terms, even of one, so every row went through `(*node).eval`, about
10 ns a row. `selectRows` now runs the terms of an `And` one after the other, each on the rows
the ones before keep, and a comparison of `f32` or `f64` has the fast path of the integers.
`govtx compare` on `gen16`, 3 columns, `user < 1000` (1 % of the rows): 117 → 12 ms;
`id >= 9000000`: 18 → 6 ms; `price < 10`, a float, 20 ms with its fast path (not measured
before). Against Parquet, at a load of 13 to 18, three times 25 runs: 0.11 to 0.13 and 0.22
to 0.24, where it was 1.09 and 0.73. Still row by row:
`Or`, `Not`, an `In` of several literals, `IsNull`, the strings, the booleans, the decimals
and `f16`. No case of `bench/cases.json` has such a filter: add the case before the path.

### Leads it opened, not yet tried, by expected value

1. **What the reference stopped doing on the dbbat archive.** 300 → 39 ms between two
   releases is not a kernel, it is a path not taken any more. After #82 our
   `dbbat_narrow/write_default` is still 39 % UUID bytes (`BitPackBest` 16 %, of which
   `Histogram` 7 %; `Dict` 16 %), 24 % OnPair, 13 % filling the rows. Read so far: the
   `Canonical::FixedSizeList` arm of `vortex-compressor/src/compressor/cascade.rs` sends the
   elements through the generic `compress`, as we do, so the reference does not skip the
   UUID bytes; and its `IntDictScheme` decides from the exact distinct count with no trial
   (attempt 12 tried the narrow version of that rule, for nothing). To do, in this order:
   write the same rows with both (`tools/bench-rust` has the generator), print the encoding
   tree of each column of the two files, and time the reference per column. Then the choice
   is between its whole rule for the dictionaries of integers (a change of what we write,
   judged by the size gate and the vectors) and whatever the trees show on the JSON column.
2. **A CPU profile from the CI runner.** Everything here is profiled on darwin/arm64 and
   judged on linux/amd64. Two shares that dominate the Mac profiles do not exist there in
   that form: `runtime.madvise` (22 % of `gen16/scan_full` after #81) is darwin only, and
   `pread` (37 %) is a different kernel. `bench.yml` could run the five worst cases once
   more with `-cpuprofile` and upload the profiles as an artifact: until then the ranking of
   the scan leads below is a guess.
   **Done once on 2026-12-10, from a cloud container (linux/amd64, a Xeon at 2.1 GHz, 4
   cores), `gen16` of 1 M rows, 1 thread.** The reads are 9 to 16 % there, not 37 to 49 %,
   and the first line of every scan was `unpackBlock`: 41 % of `scan_3col` (then
   `gatherRanges` 15 %, `fillSequence` 13 %, `alpFloats` 12 %, the reads 9 %), 37 % of
   `scan_full` (then `onPairBulk` 24 %, the reads 12 %, `fsstRows` 6 %), 25 % of `scan_range`
   (then `onPairBulk` 17 %, the reads 16 %, `joinRD` 9 %). Its loops kept their index on the
   stack: each row is now unpacked by a function with no loop (`rowIn`, `rowAcross` and
   their two variants with a reference). `BenchmarkUnpackBlock`: 1,328 → 709 ns for a block
   of 64-bit words, 645 → 346 ns for 32-bit ones (−40 to −47 %). End to end, interleaved with
   `main`, 10 pairs, 1 thread, medians: `gen16/scan_3col` 6.00 → 4.44 ms (−26 %),
   `scan_full` 94.2 → 82.5 ms (−12 %), `scan_range` 18.2 → 16.9 ms (−7 %), `scan_filter`
   −5 %; `tpch_lineitem/scan_full` 2.52 → 2.16 ms (−14 %), `scan_3col` −14 %, `scan_filter`
   −24 %; the mapped cases −9 to −22 %. Not measured on arm64, which has more registers and
   no CX rule: expect less there. What that profile leaves to try: `fillSequence` adds the
   step to the value before it, one value a cycle (several running sums would not wait for
   each other), and the listings of `gatherRanges`, `fsstRows` and `joinRD`
   have not been read for the same fault (`onPairBulk` had it: its loop over a batch is a
   function of its own since 2026-12-22, −46 to −49 % a token in `BenchmarkOnPairBulk`). The writes are not there: `tpch/write_compact` is
   Pco (`train` 16 %, `sortLatents` 10 %, `symbols` 9 %) and OnPair `match` 11 %, as on the
   Mac.
3. **The OnPair decode, what is left.** The table of `offset<<5 | length` was **pushed on
   2026-11-28**: one load for a token where the offsets table was two, and one slice of 16
   bytes of the dictionary. `BenchmarkOnPairBulk` (the kernel, per token): 1.49 → 1.13 ns
   (−24 %, p=0.000). End to end, interleaved with `main`, 12 runs each, 1 thread:
   `gen16/scan_full` 367 → 336 ms (−8.4 %), mapped 285 → 260 ms (−8.8 %), `scan_range`
   41.9 → 38.7 ms (−7.6 %), mapped 33.4 → 29.7 ms (−11.1 %); `scan_3col` does not move (its
   string is a dictionary). Still to try: the rows path reads the dictionary offsets, and
   now builds the table, again at every batch (they could stay on the node, like
   `rowKids`); and codes of a width other than 8 or 16 bits fall to the row-by-row path.
   The micro-benchmark of the kernel is what made a 24 % visible: measure there first.
4. **Filters on strings in the compressed domain.** The reference compares and matches
   `LIKE` on OnPair without decoding (`encodings/onpair/src/compute/compare.rs`, `like.rs`):
   an equality is a search of the token sequence of the literal. We decode every row of the
   column, then compare. No bench case filters on a string today, so it would need its case
   first (`bench/cases.json`, on the three harnesses).
5. **The layout tree on demand at open.** Candidate A removes the allocations of
   `gen16/open`; the 48 % that remain are the walk of 1,562 flatbuffer nodes, of which a
   scan of 3 columns needs 3 subtrees. The reference builds the children of a layout when
   they are asked for. Cost: a malformed layout is then reported by the scan that reaches
   it, not by `OpenFile`, and `open_test.go` pins the errors of a malformed layout at open:
   it is a decision before it is a patch.
6. **One pass for the statistics and the histogram of integers.** Done for the bytes on
   2026-11-28, as two fast passes rather than one: after #82, `statsOfInts[uint8]` was still
   11.6 % of `dbbat_narrow/write_default` and `Histogram[uint8]` 7.5 % (one increment per
   byte waits for the one before when the values repeat, and the test of the runs is a
   branch that random bytes mispredict). Bytes with no null now go through
   `encode.ByteCounts` (four tables of 256 counters, filled in turn: the minimum, the
   maximum and the histogram come from it) and `runsOfBytes` (8 bytes compared with the 8
   before in one exclusive or). The kernels: statistics 1.35 → 0.60 ns per byte, histogram
   1.80 → 0.45. The files are byte-identical. End to end (interleaved, 9 runs, load 9):
   `dbbat_narrow/write_default` 81.0 → 57.7 ms (−29 %, p=0.031), `dbbat_wide/write_default`
   271 → 240 ms (−11 %, p=0.019), the others without direction. Not done: `spread`
   (distinct, top) could read the same counts.
7. **The ranges of the strings as 32 bits.** A decoded string column is `Data` plus
   `Starts` and `Ends`, two `[]int`: 16 bytes of ranges per row, more than the bytes of a
   short string (the `city` of `gen16`). One `[]uint32` of `rows + 1` offsets is 4 bytes per
   row when the rows follow each other, which is every decode but `take`. It touches
   `Column.Bytes` and every string decoder: large, and to be measured first on a prototype
   of one decoder.
8. **Measured on 2026-12-22, nothing: attempt 14.** `GOAMD64=v3` on the bench runner, as an information: it lets the compiler use BMI2
   and the three-operand forms in the bit-unpacking and the shifts. It is the user's build
   flag, not ours, but if it gives 5 % on the scans it belongs in the README next to
   `OpenMapped`.

## The cycles of a token (2026-12-28)

The OnPair encoder is 45 % of `dbbat_wide/write_default` and 25 % of `gen16`. The chunks that these
writes give it were dumped to files, 279 of them, and it was timed on six of them **in processor
cycles**: a chain of 20,000 multiplications, 60,000 cycles whatever the frequency, is timed just
before and just after. The frequency of the container changes by 20 % from a second to the next,
and with this three runs agree to 1 %. The crate (0.4.1), called on the same files:

| cycles | parse, a token: before | after | the crate | the crate, no AVX-512 | training: before | after | the crate |
|---|---|---|---|---|---|---|---|
| JSON (`dbbat_wide`) | 75 | 60 | 42 | 97 | 6.3 M | 4.1 M | 7.0 M |
| its sample | 67 | 50 | 31 | 76 | 0.92 M | 0.51 M | 1.4 M |
| `dbbat_narrow` | 51 | 48 | 49 | 106 | 2.7 M | 2.2 M | 3.6 M |
| comments of `tpch_lineitem` | 109 | 78 | 43 | 53 | 5.9 M | 3.9 M | 6.1 M |
| `gen16` | 71 | 56 | 46 | 53 | 8.0 M | 6.7 M | 8.2 M |
| `clickbench_hits` | 73 | 54 | 37 | 46 | 2.4 M | 1.7 M | 3.2 M |

What a token costs, on the JSON: 12 cycles for the guess of its length and 18 to look it up, when
the positions and the lengths are known; 35 when each position waits for the length before it;
and 40 more for the wrong guesses, **about 60 cycles each**, because the processor learns that a
guess is wrong at the end of four loads that wait for each other. So:

- **The guess is right more often**: the tokens of 3 bytes have their own start, instead of the
  first 2 bytes, and the ones of 12 to 16 theirs, instead of the first 8. Right first: 60 → 80 %
  on the JSON, 69 → 92 % on `gen16`.
- **A token is nearly always in its first slot**: twice the slots, 64 KB.
- **The end of a string is read once**, as two words that are shifted, and not byte by byte: 80 %
  of the tokens of `gen16` are in the last 16 bytes of a string.
  A string under 16 bytes is read in two parts that overlap: copied to a buffer and read back as two words,
  it cost about 20 ns more, a store that the next load waits for, and `BenchmarkEncode/onpair`, 65,536
  strings of 11 bytes, took twice the time. The CI found it, no file of the benchmark did.
- **The training** sorted the tokens by comparing their bytes, 39 % of its time: it sorts numbers
  of 6 bytes of each. And the counts of the pairs are in 4 bytes, in a table made for the sample.

The bytes are the same on the 279 chunks. What did not pay:

- **Eight tables**, for a guess that is right 95 % of the time: 175 instructions a token, slower
  than the five.
- **Tags**, four slots read at once: no gain on twice the slots.
- **The strings copied end to end** in a buffer, to read 16 bytes past the end of each: 8 cycles
  a token slower, of which the copy itself is half.
- **The search of the crate**, a sorted dictionary and no guess: it is what its AVX-512 makes
  fast, and without it the crate is slower than ours on three of the six.

## The writes on linux/amd64 (2026-12-17)

The CI table of that day (`bf77eeb`, EPYC 7763): the scans are at or under the reference
(the worst are `gen16/scan_range` 1.40 and `scan_full` 1.20 at 1 thread), and **the 19 worst
ratios but two are writes**: `tpch_lineitem/write_compact` 2.97 at 4 threads and 1.72 at 1,
`dbbat_narrow/write_default` 2.09 and 1.51, `tpch_lineitem/write_default` 1.92 and 1.37,
`dbbat_wide/write_default` 1.65 and 1.68, `tpch_lineitem/write_none` 1.60 and 1.68. Profiles of
the five, 1 thread, in a cloud container (a Xeon at 2.1 GHz, Go 1.27.5):

- `dbbat_wide/write_default`: **`(*onPairState).match` 50%** (with `onPairHash` 9% inside),
  then `cmpbody` 4% (the sort of the tokens), `classifyWords[uint8]` 3.6%;
- `tpch_lineitem/write_default`: `match` 21%, the training of OnPair 8%, `getWidth` 6%,
  `utf8.ValidString` 5%, `scanBytes` 6%;
- `dbbat_narrow/write_default`: the UUID bytes 34% (`classifyWords[uint8]` 12%, `ByteCounts`
  7%, `BitPack[uint8]` 10%), `match` 16%, `memmove` 6%;
- `tpch_lineitem/write_compact`: Pco 45% (`train` 16%, `sortLatents` 14%, `symbols` 9%, `bin`
  4.5%), `match` 10%;
- `tpch_lineitem/write_none`: `(*dictEnc).codeRows` 29%, `utf8.ValidString` 10%, `memmove` 9%.

**`getWidth`, pushed on 2026-12-22.** It reads an integer one byte at a time, whatever its
width, and two loops called it for every value of a column: `NarrowOnPair`, twice a value (the
largest one, then the copy), and `decimalInt64`, which then compared the 8 bytes above one by
one. The first now reads a slice of the type of the integers, the second whole words. The
files are byte-identical. Share of the two in the profile, against the rest of it, 1 thread:
12.6% to 3.9% of `tpch_lineitem/write_default`, 4.8% to 0.9% of `gen16/write_default`, so
about −8% and −4% of the time of the write.

**The matcher of OnPair, pushed.** `match` is the longest token at a position: 2.4 million
times for the 100,000 rows of `dbbat_wide`, 57 ns each. It read the lengths of the tokens
that start with the same **two** bytes (4,096 slots), and looked each length up in the table
of the tokens, the longest first: counted on that file, **3.7 lookups a token**, each a hash
of three multiplications and a mix, a slot, then the length and the two words of the token in
three other arrays. Now:

- three tables of lengths instead of one, read at once: the tokens of 8 to 16 bytes by their
  first 8 bytes, of 4 to 7 by their first 4, of 2 or 3 by their first 2. **1.3 lookups a
  token** (1.27 if the tables had no collision);
- a slot holds the length with the id, and the two words of a token are side by side: a
  lookup that finds reads two cache lines, not four;
- the slot is the top bits of the three products, with no mix after, and the two masks of a
  length come from a table: no branch on the length;
- a token of one byte is not in the table: `single` finds it.

The files are byte-identical (the longest token is the longest token). `BenchmarkOnPair`
(internal/encode, 100,000 rows of JSON, interleaved with `main`, 6 runs): the parse 122 → 61 ms,
50 → 25 ns a token (**−50%**, p=0.002); the training 22.8 → 16.8 ms (−26%, p=0.002). End to
end, interleaved with `main`, 8 runs, 1 thread: `dbbat_wide/write_default` 350 → 254 ms
(**−27%**, p=0.000), `clickbench_hits/write_default` 154 → 130 ms (−16%, p=0.000),
`tpch_lineitem/write_default` 76.4 → 70.1 ms (−8%, p=0.002), `tpch_lineitem/write_compact`
−2.4% (p=0.050), the four others without direction. The sizes of the tables were swept on the
JSON of `dbbat_wide` (13/12/12 bits to 15/16/14): 61 → 52 ms from the smallest to the largest,
14/14/12 is in between (52 KB, cleared at each training). What did not pay around it is
[attempt 13](#13-around-the-onpair-matcher-rows-side-by-side-no-branch-the-last-bytes-2026-12-17).

## The kernels of Pco (2026-12-28)

With [the memory](#the-memory-between-two-files-2026-12-28) out of the way, `(*Coder).Compress` was
35 to 45 % of the compact writes of `tpch_lineitem` and `clickbench_hits`, spread over all its
steps. **Pushed: each step does less**, with the same bins and the same bits as before:

- **The histogram does not sort.** It needs the latents at the bounds of its bins, and the
  smallest and the largest between two bounds. A small range (128 K values, or 4 times the
  latents) is counted by value; the others are split on their high bits, 11 at a time, and only
  the parts that hold a bound are split again.
- **The cut of the bins** reads the logarithms of the counts up to 4,096 in a table, and
  interpolates the others.
- **The bin of a latent** is read in a table when the range is under 8,192, and else found by a
  search with no branch, of the same number of steps for all.
- **The tANS coder** writes the bits of a symbol from one addition and one shift, `(x+nb)>>16`,
  instead of a loop on the state.
- **The bits** are packed with an unaligned write of 64 bits for each latent.
- **The sample is measured, not written**: the compressor needs the number of its bytes.
- **The search of the delta order stops** at the first one that is not smaller than the one
  before, which is what the crate does. This is the only change of the bytes: 70 of 6,000 random
  columns, made to be hard, are coded otherwise and take 0.4 % more; without it none is. The
  five files of the benchmark have the same size.

`BenchmarkCompress` (internal/pco): −48 % over its cases, from −32 % for a sample of 1,024
numbers to −76 % for a sorted chunk.
The whole of `BenchmarkCases`, container of 4 cores, the two binaries in turn, every file of the
same size:

| case | 4 threads | 1 thread |
|---|---|---|
| `gen16/write_compact` | 559 → 422 ms (−24 %) | −17 % |
| `tpch_lineitem/write_compact` | 44.3 → 30.3 ms (−32 %) | −17 % |
| `clickbench_hits/write_compact` | 66.2 → 52.4 ms (−21 %) | −7 % |
| `dbbat_wide/write_compact` | 115 → 91 ms (−21 %) | −29 % |
| `dbbat_narrow/write_compact` | 31.6 → 27.6 ms (−13 %) | too noisy |

*Lesson: attempt 6 hoisted slices out of these loops and found nothing. What a step computes that
nobody reads (a whole order, a state searched bit by bit, the bytes of a sample) is found by
reading what its caller uses.*

## The histogram of Pco (2026-12-22)

On the CI table of `7ec3e53`, `tpch_lineitem/write_compact` was still the worst ratio, 1.93 at 4
threads and 1.64 at 1. `(*Coder).train` was 17% of its profile (20% of `clickbench_hits`),
nearly all in the search of the bins, which is quadratic in the bins of the histogram: 256,
whatever the numbers. Counted, most of its runs were not for a chunk but for **a sample of about
1,000 rows**, one for each delta order of each candidate of each column: 4 numbers a bin.

**Pushed: the histogram starts from as many bins as the crate's** (`choose_unoptimized_bins_log`),
128 for 1,024 numbers, 256 from 4,096, and the tANS table is built for the chunk only, not for
the plans that are compared. `BenchmarkCompress` (internal/pco, 6 runs, interleaved): a sample of
1,024 numbers takes 47 to 58% less time (p=0.002), a chunk of 65,536 does not move. End to end, 1
thread, 10 interleaved pairs, medians: `tpch_lineitem/write_compact` −11%, `clickbench_hits` −11%.
The files: `clickbench_hits` 56 bytes smaller, the four others byte-identical.

*Lesson: attempt 6 said that the win was in how many times these kernels run. It was also in the
size they run at: print the sizes before the profile of a quadratic loop.*

## The memory between two files (2026-12-28)

The CI table has the writes at 4 threads further from Rust than the ones at 1, and a second run of
the same write in one process was faster than the first: what the first one makes, the megabytes
of the states of the encoders, was made again by most writes. They were in `sync.Pool`s, which drop
what two collections find unused, and a write of 30 ms runs three or four by itself. What
`GODEBUG=gctrace=1` showed: `tpch_lineitem/write_compact`, a file of 1.1 MB, allocated 141 MB.

**Pushed: `internal/stash`, a pool that forgets by the clock.** Every second it drops the values
that nothing took during that second. All of the states are in one: the compressors of the
columns, the tables of the dictionaries, FSST, OnPair, Pco. With it, two things that every
compressor had of its own, so twice per column and more in a queue:

- the **encoder of zstd**, 1.3 MB of tables, and 16 MB of history from the first frame of more
  than 128 KiB. They are taken for a frame, and a frame of up to 1 MiB takes one whose window is
  1 MiB, which holds 2 MB: the bytes are the same, a match cannot start before the frame.
- the **encoder of the trials**, whose arrays are dropped after each choice.

The whole of `BenchmarkCases` as the CI runs it (`-benchtime 1x -count 5`), container of 4 cores,
runs of the two binaries in turn, the files byte for byte of the same size:

| case | 4 threads | allocated |
|---|---|---|
| `gen16/write_default` | 412 → 374 ms (−9 %) | 391 → 292 MB |
| `gen16/write_compact` | 572 → 492 ms (−14 %) | 1,048 → 298 MB |
| `tpch_lineitem/write_default` | 28.1 → 23.2 ms (−17 %) | 36 → 10 MB |
| `tpch_lineitem/write_compact` | 63.5 → 41.0 ms (−35 %) | 140 → 9 MB |
| `clickbench_hits/write_default` | 40.1 → 32.7 ms (−19 %) | 53 → 19 MB |
| `clickbench_hits/write_compact` | 139 → 66 ms (−52 %) | 91 → 18 MB |
| `dbbat_wide`, `dbbat_narrow` | −9 % to nothing | 52 to 61 → 45 to 53 MB |

At 1 thread the writes of `tpch_lineitem` gain 6 to 14 %, the others do not move. The price: up to
two seconds after the last `Close`, what one writer needed is still held, 95 MB after the
million rows of `gen16` under `Default` and 190 MB under `Compact`; then it is gone.

What did not work on the way:

- **The zstd encoders alone in a `sync.Pool`**: −65 % for a process that writes one file, but the
  same benchmark in the order of the CI was 10 to 30 % slower on the small files.
- **The states owned by the writer, given to `sync.Pool`s at `Close`**: the same.

*Lesson: a `sync.Pool` that holds a lot looks good because it holds a lot. In the runs of `main`,
500 MB of dead compressors raised the goal of the collector, which then did not run at all during
the next small writes. Any change that held less ran more collections and lost. Compare the whole
suite in the order the CI runs it, and read the live heap of `gctrace`, before believing a case
measured alone.*

## The rows between two files (2026-12-28)

With the encoders in `internal/stash`, most of what a write still allocated was the buffers of its
rows, and 10 % of `dbbat_narrow/write_default` at 1 thread was `memclr` on them. **They are in the
same pool now**, one per kind of data, but for the nested columns and the columns of wide rows. The
writes allocate 36 to 93 % less.

Pairs of runs in turn, container of 4 cores, median of the ratios and its quartiles:

| case | 4 threads | 1 thread |
|---|---|---|
| `dbbat_narrow/write_default` | −11 % (−18 to −9) | −12 % (−18 to −10) |
| `dbbat_narrow/write_compact` | −16 % (−20 to −10) | −16 % (−21 to −13) |
| `tpch_lineitem/write_default` | −3 % (−5 to 0) | −2 % (−3 to −1) |
| `tpch_lineitem/write_compact` | −3 % (−5 to −1) | −6 % (−19 to −4) |
| `tpch_lineitem/write_none` | −3 % (−5 to −1) | −16 % (−16 to −12) |
| `clickbench_hits/write_compact` | −5 % (−6 to −4) | −2 % (−4 to 0) |
| `clickbench_hits/write_none` | −21 % (−23 to −20) | −12 % (−22 to −11) |
| `dbbat_wide`, `clickbench_hits/write_default` | nothing | nothing |

The whole suite in the order of the CI, ten runs at 4 threads: `gen16/write_default` 352 → 309 ms
(−12 %) and `gen16/write_compact` 399 → 356 ms (−11 %); `gen16/write_none` does not move. In that
order `tpch_lineitem/write_compact` and `clickbench_hits/write_compact` came out 4 and 5 % slower,
which the pairs do not show: see the lesson above on the goal of the collector.

**A file of three rows is where it matters most.** On the CI the encoders in the stash alone made
`dbbat_3rows` 39 to 42 % slower, 0.41 → 0.58 ms: each write still allocated 1.4 MB, of which 1.1 was
the room for 8,192 rows of each column, and with 8 MB of live heap in place of 24 the collector ran
275 times a second in place of 120. With the row buffers, and with the arenas of the strings (the
bounds of the zones, the values of a dictionary) that start at 1 KiB and double instead of starting
at 64, it allocates 0.06 to 0.19 MB, and takes 0.47 ms here where `main` takes 0.8 to 1.1.

The price: after the `Close` of the million rows of `gen16`, 200 MB is held under `Default`, 298
under `Compact` and 23 under `None`, where the encoders alone were 95 and 190; two seconds later,
nothing.

## Where the time actually goes (profiles, 2026-11-24/25/26, M2 Pro)

- `gen16/scan_range` 1 thread (1.88× against Rust locally): 47 % `pread` (kernel copy),
  23 % `sysUsedOS` (page reclaim), about 30 % decode.
- `gen16/scan_3col` 1 thread (1.84×): 49 % `pread`, then `gatherRanges` 12.9 %,
  `unpackBlock` 12.9 %, `alpFloats` 8.6 %, `dict.take` 15.8 %.
- `gen16/scan_filter` 4 threads: wakeups 45 % + 48 % (attempt 3: measured not recoverable).
- `tpch/write_compact` 1 thread (1.78×): Pco ≈31 %, zstd ≈13 %, statistics and UTF-8 ≈15 %,
  GC ≈5 %.
- `gen16/write_compact` 1 thread: zstd ≈19 %, `memmove` 10.4 % (of which `growslice` 32 %,
  `appendRows` 27 %, zstd `encodeAll` 23 %), Pco ≈22 %, GC ≈10 %.
- `gen16/write_compact` allocations: `(*column).reserve` (the row buffers) about half, zstd
  `ensureHist` and encoder creation about a fifth.
- `gen16/scan_full` 1 thread on the file `main` writes since #73, before #81: `pread` 44 %,
  `onPairDict.decode` 23 %, the widening of its children to ints 10 %, `madvise` 6 %. After
  #81: `pread` 37 %, `madvise` 22 % (darwin only), `onPairBulk` 14 %, the first read of each
  segment (`array.open`, a cache miss) 6 %, `unpackBlock` 6 %.
- `tpch_lineitem/scan_range` before #81: `pread` 39 % and `kevent` under a start-the-world
  36 %, the collections that 4 MB of garbage per scan trigger.
- `dbbat_narrow/write_default` 1 thread: the bytes of the UUID columns as 8-bit integers
  53 % (after #82: 39 %), OnPair 16 % (24 %), filling the rows 8 % (13 %).
- `gen16/open` 1 thread (2026-11-26): `syscall.Close` 58 % and `kevent` 16 % — both the GC
  churn of the open's 3,494 allocs, not the fd handling (attempt 9); `layoutNode` 13 % of the
  time but 85 % of the objects. With the arena (candidate A): the flatbuffer walk ~48 %,
  close 26 %, the rest the reads.

- Arrow adapter, `BenchmarkRecordReader` (2026-12-02, #105, 1M rows): before, at `7861da6`, the
  `full` case spent 37 ms a scan in the adapter's code (the profile of the reading goroutine is
  `convert` only): the strings 25 ms (two passes of `Column.Bytes(i)` per row 6 ms, a
  `Column.Null(i)` per row 4 ms, the rest the loops and the copy), the bools 6 ms (a `Bool(i)`
  per row), the validity 3 ms (a `Null(i)` per row), the allocator 3 ms; and 96% of the bytes
  allocated were the allocator's, 148 MB a scan. Step 0 (`f7a09de`: the bitmaps copied as
  blocks with `Column.Validity` and `Column.Bits`, the strings from `Column.Ranges` in one pass)
  took the scan from 99.9 to 60.4 ms without changing the bytes: the per-row loops were about
  40 ms of the gap. The handover (`12ef853`, records wrapping the buffers of a kept batch) took
  it to 38.7 ms and 55 MB, by allocating and touching 84 MB less. After it (profiled one commit
  before `12ef853`, which only reads the validity of the gathered strings as a bitmap), the
  adapter's code is 14 ms a scan of `full`, all of it the strings: the 32-bit offsets of the 4
  string columns, and the bytes of those whose ranges are out of order (a dictionary),
  gathered. The allocator still gives 87% of the bytes, 48 MB a scan; the headers that a kept
  batch copies, and its picked rows, about 2 MB.

## A range of the rows of a segment (2026-12-28)

`gen16/scan_range` was the worst ratio to the reference of the scans, 1.5 to 1.8 at 1 thread. What the
scan read, segment by segment: 100,000 rows of 16 columns, in segments of 32,768 to 1,000,000 rows.

- `vortex.alprd`, the encoding of two columns of floats, had no way to decode some rows only: 786,000 rows
  were decoded for the 200,000 read.
- A segment of which more than half was read (`partRatio`) was decoded whole.
- The others were decoded by the rows path, which is made for the few rows a filter keeps: a list
  of the rows, the validity bit by bit, the codes of the strings gathered one by one, the dictionary read
  again for each batch. And by the goroutine of the scan, one segment after the other, whatever
  the number of threads.

A decoder is now asked for a range (`Node.lo`, `Node.cnt`, `array.DecodeRange`), and it is the
same decoder and the same loops as for the whole segment: the blocks of 1,024 integers that the range
touches, the codes between the first and the last string. The ones that do not know about it
(Pco, zstd, run-end…) decode every row, and the range is cut from it, at any level of the tree. The loader does it
ahead, in parallel, as it does for the whole segments. `partRatio` is gone: the range is always the
cheapest. The rows path stays for the filters, and has ALP-RD.

Pairs in turn, container, medians, files read then mapped:

| case | 1 thread | 4 threads |
|---|---|---|
| `gen16/scan_range` | 9.6 → 6.8 ms (−29 %) | 3.9 → 2.1 ms (−44 %) |
| `gen16/scan_range`, mapped | 6.7 → 3.8 ms (−44 %) | 6.0 → 3.7 ms (−38 %) |
| `tpch_lineitem/scan_range` | 0.78 → 0.53 ms (−32 %) | 0.91 → 0.58 ms (−36 %) |
| `tpch_lineitem/scan_range`, mapped | 0.52 → 0.31 ms (−40 %) | 0.72 → 0.40 ms (−45 %) |

ALP-RD in the rows path alone was −17 % at 1 thread and **+6 to +9 % at 4**: the whole segments it
no longer decoded were decoded by the 4 threads, its rows by one.

*Lesson: the table of the encodings that block a path (attempt 1) said `vortex.alprd` "for a filter"
only. It blocked the range too: count the rows decoded against the rows read, not only the encodings.*

Still whole for a range: Pco (its pages could be skipped), zstd (its frames), delta and run-end.

## The bytes of a range (2026-12-28)

With the decoding of a range in place, reading the file was a third of `gen16/scan_range` at 1 thread:
15 MB read, in whole segments of about 1 MB, for the 5.5 MB that hold the rows. And on the first
scan of a file the memory that these bytes go to is new, a page fault every 4 KiB: the range decoding
alone gained nothing there (12.5 and 12.3 ms).

A segment of a **local** file of which the scan does not need 64 KiB (`partSkip`) is now read by its
decoding: its last 1 KiB, which holds its tree, then for each buffer the bytes of the rows
(`array.Options.Fetch`; `Node.view` gives a buffer whose bytes are not there yet, `Node.load` reads
them). A buffer that a decoder asks for as a whole is read whole. A remote file is read as before, whole
segments merged: there a read is a round trip, and the tree has to come before the rest.

Pairs in turn, container, against the range decoding alone:

| case | 1 thread | 4 threads |
|---|---|---|
| `gen16/scan_range`, 30 to 50 scans | 7.6 → 5.5 ms (−28 to −41 %) | 2.6 → 2.3 ms (−7 to −10 %) |
| `gen16/scan_range`, the first scan | 12.3 → 7.9 ms (−35 %) | |
| `tpch_lineitem/scan_range` | 0.58 → 0.44 ms (−19 to −37 %) | 0.85 → 0.60 ms (−31 %) |

The two changes together: `gen16/scan_range` takes 0.44 times what it took at 1 thread, 0.49 at 4.
`clickbench_hits`, whose segments are small, has nothing to skip and does not move.

A test decodes every array of the tests of `internal/array` from a segment filled with another
byte until its decoding asks for the real ones, then makes each of these reads fail.

## The segments decoded ahead (2026-12-28)

The loader decoded two rows of chunks ahead, 32 segments of `gen16`, and gave each worker a read of
up to 1 MiB, whose segments it decoded one after the other. Three rules changed:

- **On one core, two segments ahead.** Nothing runs beside the scan, so a segment decoded 30 segments
  before its rows are read has only left the cache since. A reader that is not local keeps two rows of
  chunks: there the reads are what is waited for.
- **A mapped file merges up to 64 KiB.** It has no read to save, and a merged extent of 1 MiB is one
  worker busy with the segments of several columns while the scan waits for the last of them. To merge
  nothing is as fast on `gen16`, and 5 % slower on `clickbench_hits`, whose small segments then take a
  goroutine each: the CI showed it.
- **A local file merges up to 256 KiB**, not 1 MiB, for the same reason. 64, 128, 256 and 512 KiB gave
  −20, −19, −22 and −17 % on `tpch_lineitem/scan_full`.

Pairs in turn, container, median of the ratios:

| case | 1 thread | 4 threads |
|---|---|---|
| `gen16/scan_full` | −16 % | −13 % |
| `gen16/scan_full`, mapped | no direction | −48 % |
| `gen16/scan_range`, mapped | no direction | −57 % |
| `tpch_lineitem/scan_full` | no direction | −17 % |
| `tpch_lineitem/scan_full`, mapped | no direction | −20 % |
| `gen16/scan_3col`, `scan_filter`, `clickbench_hits/scan_full` | no direction | no direction |

Decoding nothing ahead on one core, only reading, gives the same as two segments ahead.
`width + workers` segments ahead at 4 threads is worse with reads (`gen16/scan_range` +19 %).

## The cores of a small write (2026-12-17)

On the CI table of that day (`bf77eeb`), the worst ratio was `tpch_lineitem/write_compact`
at 4 threads, 2.97, and the write barely gained from the cores: 168 ms at 1 thread, 143 ms at
4, where the reference went from 98 to 48. In a cloud container the CPU profile at 4 threads
said the same another way: 179% of a core used, of 400%. A profile does not say who waits:
what did is **a `time.Now` around `drain`, `compressWaiting` and `finishAlone`**, printed for
one write (removed after).

```
  compress utf8         rows=32768 28.6ms     <- the end of Write: one chunk, alone
drain 1 chunks 28.7ms
Write 45.3ms
  compress i64 ... date ... (11 chunks) 1 to 10 ms each
  compress utf8         rows=27407 23.8ms
drain 12 chunks 35.2ms                        <- Close: every core
```

`l_comment` is the only column of the file that fills a chunk (1 MiB) before the end, and
`writeRows` ended with a `drain`: that chunk was compressed alone, three cores idle, a third of
the write. It is the general case, not one file: **a `RowWriter` writes 8,192 rows at a
time**, so each chunk that fills is compressed alone at the end of its `Write`, and so is any
writer fed in small batches. The queue of chunks only ever held several of them inside one
large `Write`.

**Pushed: the chunks that are full wait for the next `Write`, or for `Close`, unless four of
them wait** (`writeQueue`, a constant and not the number of cores: the file must not depend
on it). Interleaved with `main`, 8 runs, 4 threads: `tpch_lineitem/write_default` 47.2 →
30.4 ms (**−36%**, p=0.000), `write_compact` 93.3 → 65.2 ms (**−30%**, p=0.000),
`BenchmarkWriteRows` (a `RowWriter`, 1 M rows of 4 columns) 133.7 → 120.4 ms (−10%, p=0.001),
`clickbench_hits/write_compact` −5% (p=0.050), the 13 others without direction; at 1 thread
nothing moves. The files hold the same chunks, their segments in another order (8 and 96
bytes less for the two files of TPC-H).

The cost is memory, and it is what chose the number. `TestPeakHeapWhileWriting` (5 M rows of
4 columns, 100,000 a `Write`, a bound of 64 MB) and, in another session where the container
was slower, the three variants interleaved, 10 runs, 4 threads:

| at the end of a `Write` | peak heap | `tpch_lineitem/write_default` | `BenchmarkWriteRows` |
|---|---|---|---|
| every chunk that waits is compressed (`main`) | 35 MB | 55.5 ms | 158.6 ms, 36 MiB/op |
| four or more are (pushed) | 43 MB | 37.6 ms (−32%) | 147.0 ms (−7%, p=0.015), 46 MiB/op |
| none is, the queue fills (16 chunks) | **81 MB** | 36.5 ms (−34%) | 142.8 ms (−10%, p=0.007), 96 MiB/op |

The whole queue gives 3% more at most on 4 cores, inside the noise, and breaks the bound of
the test: not kept. On a machine of 16 cores it would use more of them for a `RowWriter`,
which `writeQueue = 4` does not: to measure there before raising it.

**Pushed on 2026-12-22: a drain starts with its largest chunk** (`costliestFirst`, by the bytes
of the rows, `chunkBytes` at most). It took the chunks in the order of the columns, and
`l_comment`, by far the longest to compress, is the last column of TPC-H: it started when the
others were done and ran alone. The chunks are still written in the order they came, so the
files are byte-identical.

The first version had no `chunkBytes` at most, and CI said (4 threads, EPYC 9V74):
`tpch_lineitem/write_default` −8.7%, `write_compact` −11.8%, but `dbbat_narrow/write_default`
**+8.3%** (p=0.002 on the three). Its full chunks are 1.38 MB of text, which take 8 ms, and
1.05 MB of uuids, which take 13: the text went first and two uuids ran at the end. The
bytes tell a full chunk from a small one, not two full ones of different types. The time of
each chunk, measured on one thread, and the end of the last of 4 workers that take them in an
order, in ms:

| order | `tpch` default | `tpch` compact | `dbbat_narrow` default | `dbbat_wide` default | `gen16` default |
|---|---:|---:|---:|---:|---:|
| of the columns (`main`) | 16.0 | 37.4 | 22.2 | 60.9 | 264 |
| the most bytes first | 14.1 | 29.3 | **26.5** | 61.1 | 248 |
| the same, `chunkBytes` at most (pushed) | 14.1 | 29.3 | 22.2 | 62.0 | 266 |
| the slowest first (needs the future) | 14.1 | 29.3 | 20.6 | 58.7 | 236 |

What is left between the last two lines needs a cost by type, measured: not tried.

*Lesson: when a case does not gain from the cores, time the steps of one run before reading a
profile. The profile of 4 threads had the same functions in the same order as the one of 1.*

## Bytes eight at a time: the integers (2026-12-28)

The encoders of the integers went one value at a time where the values of a chunk are side by side
in memory. Per call, in nanoseconds, container (one block is 1,024 values):

| kernel | before | after |
|---|---|---|
| pack a block of `u8` in 4 bits, in 5 | 870, 1,337 | 93, 117 |
| pack a block of `u16` in 9 bits, in 12 | 1,868, 1,962 | 292, 314 |
| pack a block of `u32` in 17 bits | 2,087 | 603 |
| pack a block of `u64` in 21 bits, in 45 | 1,504, 2,228 | 1,071, 1,365 |

- **Bit-packing**: a row of a block is 16 words of 64 bits whatever the type, so a shift moves 8
  bytes, 4 `u16` or 2 `u32` at once, once the bits that would go to the next value are masked.
  The words are written where they go, not in a table that is then copied. A register for each lane, which spares
  the reads and writes of the row, was three times slower than that: the loop has a branch a value.
- **The values that do not fit** are counted by the histogram that chose the width, not again.
- **The histogram of the widths** fills four tables in turn, like the one of the bytes: −30 %.
- **The runs** only have to be long enough: the count stops at the run that is one too many, which on the
  bytes of a uuid is after a quarter of them.
- **A dictionary of bytes** knows its values first (which bytes there are), so the rows only go
  through a table of 256: no branch, and the codes are written in one byte at once.

Whole files, pairs in turn, the bytes of the 18 files (6 files, 3 modes) the same:
`dbbat_narrow/write_default` −18 % at 1 thread and −9 % at 4, `gen16/write_default` −6 % and −6 %,
`tpch_lineitem/write_default` −5 % and −4 %, the others under the noise.

## The uuids of a file, compressed a column after the other (2026-12-18)

`dbbat_narrow/write_default` was the second worst ratio of the CI table of `bf77eeb` at 4
threads (2.09, 66 ms against 91 at 1 thread). A `time.Now` around the steps of `drain`, for one
write at 4 threads (removed after), in a container that also ran the race detector:

```
  compress uuid         rows=65536 0.8ms      <- three of them: only their statistics
  compress utf8         rows=24576 12 to 28ms <- four of them
 compressed in 28.4ms                         <- every core
drain 7 chunks 61.4ms                         <- then 33 ms to write them, one core
```

The 33 ms were not writes. The storage of a uuid is a fixed-size list of bytes, which is not
an array of the compressor, so `compressData` made nothing of the chunk, and `encodeUUID`
compressed its bytes when the chunk was written: after the parallel step, a column after the
other. The profile at 1 thread had those bytes at 34% of the write (`classifyWords[uint8]`,
`ByteCounts`, `BitPack[uint8]`): a third of the work of the file was outside the queue.

**Pushed: `compressWaiting` makes the bytes of a chunk of uuids and compresses them**, with
the compressor of the chunk as before, and `encodeUUID` writes the array it is handed. The
files are byte-identical. Interleaved with `main`, 8 runs, 4 threads:
`dbbat_narrow/write_default` 62.6 → 38.4 ms (**−39%**, p=0.000), `write_compact` 51.5 →
35.5 ms (−31%, p=0.000), `dbbat_wide/write_default` 136.8 → 118.7 ms (−13%, p=0.000),
`write_compact` −11% (p=0.000); nothing moves at 1 thread. The bytes of a chunk that waits
are in a buffer of its own (1 MiB for 65,536 rows), not in the blocks of the writer: +2 MiB
of `B/op` for these files of three uuid columns.

**The dictionary of those bytes, pushed on 2026-12-22.** `classifyWords[uint8]` went through a
hash table, a comparison with the first row of the value and a counter in memory for each
byte. Bytes with no null have a table of 256 codes instead (`classifyBytes`), and are counted
apart by `ByteCounts`. The files are byte-identical. In a cloud container, 1 thread,
`classify` goes from 15.0% to 4.2% of the rest of the profile of `dbbat_narrow/write_default`:
about −9% of the write.

Still compressed as they are written, on one core: the children of a list, of a map and of a
fixed-size list (a uuid inside one too), the offsets of a list, and the chunks of a
dictionary layout but for its last run. No case of `bench/cases.json` has a nested column:
add the case before the path.

*Lesson: "compressed in" and "drain" were 33 ms apart. When the parallel step of a pipeline
is fast, time the step after it.*

## The checks, the statistics and the codes of a write, by words (2026-12-28)

What a write does before any compression, all there is under `None`: check the rows of the caller, find the
smallest and the largest value of each zone, choose a dictionary and code its rows. For strings each
was a call of the runtime a row, for the others a switch on the type a row.

- **UTF-8**: a string is first looked at 8 bytes at a time for a byte over 127, its end with the 8 bytes
  before it. 4 to 8 ns a string in place of 15 to 26 for 6 to 30 bytes; `utf8.Valid` only sees the others.
- **The smallest and the largest string**: the first 8 bytes as one big-endian number, then the 8 next ones,
  then `bytes.Compare`. Random strings 7.4 → 2.6 ns a row; the ones that start the same (URLs) go from 7
  to 13.
- **The code of a string**: a string of up to 8 bytes is that same number, so its code is found without
  a hash of the runtime nor a comparison of bytes; up to 16 bytes the hash is two products by secret numbers.
- **The code of a number**: a loop per type, and 64 rows equal to the one before are seen at once:
  half of the columns of `clickbench_hits` are constant.
- **Booleans**: the range stops when both are met. It compared every row through a switch, 11 %
  of `gen16/write_none`.
- **Decimals** of up to 18 digits: the words over the value are checked for all the rows, with no branch.

Pairs in turn, container, the bytes of the 18 files the same:

| case | 1 thread | 4 threads |
|---|---|---|
| `gen16/write_none` | 398 → 206 ms | 218 → 160 ms |
| `tpch_lineitem/write_none` | −27 % | −18 % |
| `clickbench_hits/write_none` | −39 % | −20 % |
| `tpch_lineitem/write_default` | −16 % | −10 % |
| `gen16/write_default` | nothing to −6 % | −7 % |
| the others under `Default` | nothing to −4 % | −3 to −5 % |

What did not pay, for the strings that start the same: to keep how many bytes the smallest and
the largest share, which a sorted column changes at every row, and to guess it from three rows,
which made the random ones slower.

*Lesson: comparing the hash of all the files with the ones `main` writes found what no test did, the
bytes a caller leaves in a null row going to the values of the dictionary. There is a test now.*

## Open decisions, waiting on the owner

1. **What `None` promises.** Keeping dictionaries and zone statistics (small files) or dropping
   them for speed: `tpch/write_none` is 2.0× Rust and Rust writes plain. Attempt 5 measured the
   cost of dropping them.
2. **A time-aware encoding choice.** The choice optimises size only; a rule like "among the
   schemes within N % of the smallest, take the cheapest to encode" could touch every
   `write_*` case (1.1 to 2.15×), at the cost of file size — there is headroom today (0.98 to
   1.05 of the reference size).
3. **What the site leads with.** `rust.html` leads with the `OpenFile` ratios: 20 cases above
   1. With `OpenMapped` it is 7, because the Rust reader reads mapped.
4. **The zstd level of `Default`** (`SpeedFastest` instead of `SpeedDefault`): **measured on
   2026-11-26, see candidate B.** Everywhere-fast fails the size gate (clickbench +3.6 %);
   fast for the trials only passes it and keeps most of the time and memory gain. What
   remains for the owner is whether +0.25 % of gen16 file size is worth −7 to −10 % of
   `write_compact`.

## Queued, not yet tried

The leads of the second session are [above](#leads-it-opened-not-yet-tried-by-expected-value);
these two are the ones of the first.

- **The single-thread decode kernels of `gen16`** (ALP `alpFloats`, `gatherRanges`,
  `unpackBlock`): this is the 1.4-1.6× of the five scan cases still above 1 (`scan_filter`
  4 threads 1.51×, `scan_3col` 1.41×, `scan_filter` 1.28×, `scan_range` 1.13×, `scan_full`
  1.10×). Read on 2026-11-26: the levers named here are **already in place** — `alpFloats`
  reslices once so the loop has no bounds check, `gatherRanges` looks up a stack table of
  pairs for a small dictionary, `unpackBlock` works 8 bytes at a time with one shift and one
  mask per lane, `gatherValidity` builds a byte from 8 codes with no test. What is left is
  the SIMD the reference has and we cannot (no assembly) — and what the compiler made of
  those loops, which nobody had read: `unpackBlock` lost 40 % of its time on 2026-12-10 with
  the same operations (lead 2 above). The structural lever found instead
  is the batch size (candidate C): fewer, longer calls to these same kernels.
- `gen16/open` is the worst ratio of the published table (2.25× at 1 thread, 2.0× at 4
  threads): candidate A removes 98 % of its allocations; what remains is the flatbuffer
  walk, which is the same work the reference does.

## Standing of the table (bench of `main` at `3bf77a5`, 2026-11-25 13:00, vortex 0.94.0)

60 cases are measured against Rust on the same runner: **33 are slower with `OpenFile`**,
where it was 20 the day before, at `edbf7b3` on 0.93.0 (and 29 before the pull requests of
2026-11-24). The ten worst, before #81 and #82:

| case | threads | Go | Rust | ratio |
|---|---|---|---|---|
| `dbbat_narrow/write_default` | 4 | 131 ms | 35 ms | 3.79 |
| `tpch_lineitem/scan_range` | 1 | 4.1 ms | 1.2 ms | 3.27 |
| `gen16/scan_full` | 1 | 1,206 ms | 440 ms | 2.74 |
| `tpch_lineitem/scan_range` | 4 | 3.9 ms | 1.4 ms | 2.74 |
| `gen16/scan_range` | 1 | 135 ms | 50 ms | 2.68 |
| `dbbat_wide/write_default` | 4 | 227 ms | 91 ms | 2.50 |
| `tpch_lineitem/write_compact` | 4 | 126 ms | 53 ms | 2.40 |
| `gen16/open` | 4 | 0.42 ms | 0.19 ms | 2.29 |
| `dbbat_wide/write_default` | 1 | 423 ms | 189 ms | 2.24 |
| `tpch_lineitem/write_default` | 4 | 61 ms | 29 ms | 2.11 |

Rows 2 to 5 are the OnPair decoder (#81), rows 1, 6 and 9 the UUID bytes (#82 and lead
1). The runner changes from one run to the next (EPYC 7763, EPYC 9V45, Xeon 6975P, Xeon
8573C in two days): compare the Go column of two commits only when the CPU is the same.
