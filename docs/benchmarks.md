# Benchmarks

Speed is measured, not gated (see [testing.md](testing.md) section 5). There is no table of
numbers here: a table made by hand on one machine, on one day, is not a measure. The numbers
are recorded on every merge to `main`, with the Rust reference measured on the same machine,
and the ratio to it is published whatever it is (`docs/goals.md`, goal 4).

## What is measured

One list of cases, [`bench/cases.json`](../bench/cases.json), run by three harnesses on the
same files:

| Harness | Where | Runs |
|---|---|---|
| vortex-go | `bench_cases_test.go` (root module), `BenchmarkCases/<case>`, and `BenchmarkCases/<case>/mapped` for a case that reads | `go test -bench` |
| bench/ | `bench/bench_test.go` (module `bench/`), `BenchmarkCases/<case>/vortex-go`, `/vortex-go-mapped` and `/parquet-go` | the cases parquet-go has (full scan, 3 columns, filter): the same rows, in a Vortex file and in a Parquet file, read into the same structs with each library |
| Rust | `tools/bench-rust/`, a Cargo project, the `vortex` crate pinned to the newest published release, not newer than `.vortex-version` | release build, native |

The data, a case is `<data>/<operation>`:

- `gen16`: 16 columns, 10 million rows, generated from a seed (`bench_test.go`), written once
  into `.cache/bench/`;
- `tpch_lineitem`: the TPC-H `lineitem` file of the pinned release (60,175 rows);
- `clickbench_hits`: the ClickBench `hits` file of the pinned release (5,000 rows);
- `dbbat_wide`: 100,000 rows of an archive of captured result rows (three uuids, two integers
  and a JSON text of about 165 bytes, `dbbat_test.go`), written once into `.cache/bench/`; only
  its `write_default` and `write_compact` cases are listed, for the `file-bytes` they report.

The operations: `open`, `scan_full`, `scan_3col` (3 columns of the table), `scan_filter` (a
filter that keeps about 1% of the rows, on the 3 columns), `scan_range` (10% of the rows, from
the middle), and `write_default`, `write_none`, `write_compact`, which write the first 1,048,576
rows of the file again, decoded once outside the timed loop, with each compression mode. For
Rust, `none` is a compressor with no scheme and `compact` is the compact preset of BtrBlocks.

Every case is run with 1 thread and with all cores: one `go test -cpu 1`, then one
`go test -cpu <cores>`, for Go, a Tokio runtime with that many workers and a scan concurrency
of that many for Rust. Not one `-cpu 1,<cores>`: the sub-benchmarks of `BenchmarkCases` then
run once before `-cpu` is applied, on every core, and that run counted as a run at 1 thread. One thread shows the
decoders, all cores show the scan pipeline. Each harness reads the file from disk with a warm
page cache (one warm-up run for Rust, the file written by the first benchmark for Go). The Rust
scans decode every chunk to canonical arrays, like the Go scans decode every batch: a scan that
only builds the compressed arrays would not be the same work. They decode them in the tasks the
scan spawns (`ScanBuilder::map`), so on every worker. Until 2026-12-23 the harness decoded them
in the loop that receives the chunks, one after the other: its scans of `gen16` took the same time
on 4 threads as on 1 (`scan_full` in a cloud container: 52 ms on both, now 57 and 24), so the
ratios on several threads of the older lines of `history.jsonl` flatter vortex-go. `mb_per_s` is the decoded size
of the values, counted by each harness its own way: compare times, not MB/s, across languages.

## Size of an archive of captured rows

The schema of `dbbat_test.go` (one row per captured result row: a constant uuid, a uuid that
runs for a query, a random uuid, two integers and the row as JSON text) against parquet-go 0.32.1
with zstd (row groups of 50,000 rows), file sizes in KB:

| Capture | parquet-go, zstd | `Default`, plain uuids | `Compact`, plain uuids | `Default`, compressed uuids | `Compact`, compressed uuids | `Default` now | `Compact` now |
|---|---|---|---|---|---|---|---|
| 3 rows | 2 (2,068 bytes) | 8 | 8 | 8 (8,480 bytes) | 5 (5,408 bytes) | 7 (7,552 bytes) | **1.9 (1,968 bytes)** |
| 100k rows, narrow JSON | 2,240 | 5,643 | 4,981 | 4,373 | 1,877 | 4,372 | 1,874 |
| 100k rows, wide JSON | 5,455 | 9,055 | 8,264 | 7,774 | 5,159 | 7,772 | 5,153 |
| 1M rows, wide JSON | 54,572 | 90,582 | 82,635 | 76,830 | 51,590 | 76,822 | 51,549 |

The text was not the gap: under `Compact` the `row_data` column alone is within 3% of
`zstd.EncodeAll` (same level, same chunks) on the wide case, and `TestDBBatSize` holds it under
10%. The gap was the uuids: a uuid column was written as 16 plain bytes a row, so the constant
and the runs of a file cost as much as the random uuid. The bytes now go through the compressor
like any `u8` array (`Compact` makes them a few KB with zstd), and a column of a single zone of
a `Compact` file has no zone table, since the statistics of the file hold the same two values.
The parquet numbers are the ones measured on 2026-11-22; ours come from
`dbbatRows` (seeded: the uuids differ from dbbat's `uuid.New`, the sizes do not).

### The 3-row file

Once the uuids were compressed, the 3-row file was structure: about 270 bytes of values in
5,408 bytes. Where its bytes go under `Compact`, at each step of
`specs/done/2026/11/2026-11-23-02-small-files.md`:

| Part | Before | One vtable per shape | One dtype per type | No chunk statistics | No file statistics (now) |
|---|---|---|---|---|---|
| Magic and padding | 36 | 32 | 32 | 16 | 16 |
| Column segments (6) | 1,856 | 1,856 | 1,856 | 848 | 848 |
| DType | 708 | 552 | 376 | 376 | 376 |
| Layout | 304 | 224 | 224 | 224 | 224 |
| File statistics | 1,912 | 1,808 | 1,808 | 1,808 | none |
| Footer | 416 | 376 | 376 | 376 | 376 |
| Postscript and trailer | 176 | 168 | 168 | 168 | 128 |
| **Total** | **5,408** | **5,016** | **4,840** | **3,816** | **1,968** |

- A flatbuffer table points to a vtable already written with the same bytes, as the reference
  builder does (every mode).
- The fields of equal types point to one dtype table: the three uuids share theirs (every mode).
- Under `Compact`, the root array of a chunk carries no statistics: a uuid's min and max were 77
  bytes each. The zones table and the file statistics hold the values a reader prunes with, and
  the flat layout of the reference prunes nothing with an array's statistics.
- Under `Compact`, a file that the reader's first read (64 KiB from the end) holds whole has no
  statistics segment, which the postscript allows: they could save it no read. They were the
  legacy `field_stats` and the aggregates, the same values twice. A larger file keeps them.

`TestDBBatTiny` holds the 3-row file at 2,068 bytes at most.

## Where the numbers are

`.github/workflows/bench.yml` runs `make bench-json` on one runner, on every push to `main`
and on `workflow_dispatch`, so that Go and Rust come from the same machine. It appends one line
to `history.jsonl` on the `bench-data` branch (an orphan branch with `history.jsonl` and the
latest `bench.json`), and uploads `bench.json` as an artifact. On a pull request that touches
the benchmarks it runs without the push. It is never a required check. The job is capped at 15
minutes and has no schedule.

A line is:

```json
{"commit", "date", "vortex_version", "go_version", "rust_version",
 "machine": {"os", "cpu", "cores"},
 "cases": [{"name", "threads", "go", "go_mapped", "rust", "go_rows", "go_rows_mapped", "parquet_go",
            "ratio_to_rust", "ratio_to_rust_mapped", "ratio_to_parquet_go",
            "ratio_to_parquet_go_mapped"}]}
```

`go`, `rust`, `go_rows` and `parquet_go` hold `ns_per_op`, `rows_per_s` and `mb_per_s`, the
median of the runs (5, 3 for the ones of `bench/`), not the mean. `rust` is absent for a case
that harness does not run. `ratio_to_rust` is the Go time over the Rust time: above 1, vortex-go
is slower.

`go_rows` and `parquet_go` are the two harnesses of `bench/`, for the cases it runs: vortex-go
and parquet-go reading the same rows into the same structs. `go` is not the number to put next
to `parquet_go`: it is a scan of batches, with no struct. `ratio_to_parquet_go` is `go_rows`
over `parquet_go`. `make bench-json` fails when `bench/` gives no parquet-go result.

Every case that reads is measured twice by vortex-go: on a file `OpenFile` opened, and on a
file `OpenMapped` mapped in memory. `go_mapped` and `go_rows_mapped` are the second, with
their ratios `ratio_to_rust_mapped` and `ratio_to_parquet_go_mapped`. A case that writes has
none. The Rust harness (`open_path`) and parquet-go read the file: they have one time, which
both of ours are compared with. The history of the ratio to Rust is the one of `OpenFile`.

The website has a page for each comparison, `rust.html` and `parquet.html`, filled by
`bench/cmd/benchsite` from the same `bench.json`.

`benchstat` on a pull request (`make bench-compare`) compares one commit with `main`. The
history is for what it cannot see: ten small slow-downs that each pass. On a pull request,
CI runs every benchmark on all the cores of the runner, with the TPC-H and ClickBench files
of the pinned release (`make fixtures`), so the cases of the small files are compared too.

## Run it locally

```bash
make bench          # the Go benchmarks, with their allocations
make bench-compare  # this tree against main, with benchstat
make bench-rust     # builds the Rust harness (cargo, network, a few minutes the first time)
make bench-json     # the three harnesses, merged into bench.json (about 10 minutes)
```

`make bench-rust` and `make bench-json` are not part of `make check`: `go test ./...` stays
offline, with no Rust. `VORTEX_BENCH_ROWS` lowers the size of the generated file. `bench.json`
is made by `bench/cmd/benchjson`, which reads the three outputs and matches them by case name.

The crates of a release reach crates.io after the `vortex-data` wheel (0.98.0: the wheel was out,
the crates were not, and `make bench-rust` could not resolve `=0.98.0`). So `tools/bench-rust/Cargo.toml`
pins the newest published crate, which may be older than `.vortex-version`, never newer
(`TestBenchRustPinFollowsVortexVersion`). Renovate moves the pins of the Rust tools in their own PR,
from crates.io (`.github/renovate.json`). The comparison is unchanged: both sides read and write the
same rows, only the Rust release can lag the format release by a few days.

## Arrow adapter

`make arrow-bench` runs `arrow/bench_test.go` on the file the root benchmarks generate
(`.cache/bench/gen16-<rows>.vortex`), with the projections of `bench/cases.json`:
`BenchmarkColumnScan` is `File.Scan` touching every value through the column API,
`BenchmarkRecordReader` is `NewRecordReader` with every record released (the `-views` cases
read the strings as `string_view`). It is not part of `make check`, and it skips without the
file. The threshold of #101: the adapter should add less than 25% to the scan time of the
3-column or full scan, and allocate less than twice the scan's bytes.

Apple M2 Pro, Go 1.27.4, 1,000,000 rows (`make arrow-bench` sets `VORTEX_BENCH_ROWS=1000000`),
`-benchmem`, 6 runs of each build interleaved (base, step 0, handover, one run of each in turn,
the machine being shared), medians compared with benchstat (p=0.002 for every reader
difference quoted). Base is `7861da6` (every value copied, per-row calls), step 0 is `f7a09de`
(bulk accessors, still a copy), handover is `12ef853` (records wrap the buffers of a kept
batch, #105). The column scan is the same code in the three (no significant difference in a
second run of 8 interleaved pairs); its base medians are the reference:

| Case | Column scan | Base | Step 0 | Handover | Handover / scan |
|---|---|---|---|---|---|
| full (16 columns) | 27.9 ms, 3.8 MiB | 99.9 ms, 141.7 MiB | 60.4 ms, 138.9 MiB | 38.7 ms, 55.2 MiB | 1.38x time, 14.6x bytes |
| 3 of 16 | 4.88 ms, 256 KiB | 13.5 ms, 27.2 MiB | 11.7 ms, 27.3 MiB | 8.48 ms, 10.2 MiB | 1.74x time, 41x bytes |
| filter (1% of the rows) | 1.16 ms, 239 KiB | 1.14 ms, 649 KiB | 1.26 ms, 663 KiB | 1.23 ms, 989 KiB | 1.06x time, 4.1x bytes |

Allocations of the handover against the base: 25.4k against 21.4k (full), 5.1k against 3.8k (3
of 16), 5.8k against 3.6k (filter): a kept batch takes copies of the headers the scanner reuses
(and, filtered, of its picked rows). With `ViewTypes` (handover, 6 runs): full 37.2 ms and
71.2 MiB, 3 of 16 6.93 ms and 16.8 MiB, filter 1.22 ms and 985 KiB: the bytes of every string
column are wrapped, but a view is 16 bytes a row where an offset is 4.

The handover takes the full scan from 3.57x to 1.38x the scan time and from 37x to 15x its
bytes, the 3-column scan from 2.78x to 1.74x and from 109x to 41x. The threshold is still
exceeded: what is left is built, not copied from a shareable buffer. On the 3-column scan
(`id`, `price`, `city`), the 32-bit offsets of `city` (4 MB for 1M rows) and its bytes, whose
ranges a dictionary gives out of order, so they are gathered; on the full scan the same for
its 4 string columns. The split is in
[perf-attempts.md](perf-attempts.md#where-the-time-actually-goes-profiles-2026-11-242526-m2-pro).
The filtered scan stays dominated by the cost of a record per batch.

## One encoder and one decoder per encoding

`BenchmarkEncode/<encoding>` runs one encoder on 65,536 values, into the buffers of an
encoder that has already done the same work: 0 allocation each. `BenchmarkDecode/<encoding>`
scans the fixture of the encoding (`testdata/fixtures/`), which is a few thousand rows, so it
measures the fixed cost of a scan as much as the decoder. Run `make bench` to see all of them.

## The run-to-run spread

The spread on the hosted runner is not measured yet: it needs the workflow to have run 3 times
on `main`. Until it is written here, read a difference under 10% as noise. Above 10% between
two runs of the same commit, raise the run count (`BENCH_RUNS`) before anything else.

## Finding where the time goes

Traps that cost time on a Mac (2026-11-21 and 2026-11-22):

- **A CPU profile on macOS blames the system calls.** `go tool pprof` showed 40 to 70% of a
  scan in `pread`, where a clock around the read gave 2%. Read the profile for the share of
  one Go function against another, never for the share of the reads. For the split between
  the reads and the decoding, put a clock around them, or read `getrusage` (user and system
  time) around a scan.
- **A loaded machine moves every number, Rust's too.** Take the best of several runs
  (`-count 5`), run the two harnesses one after the other, and compare one column at a time: a
  copy of `bench/cases.json` whose `project` is one column gives the time of that column in
  both languages, which says which decoder to look at.
- **`-bench 'BenchmarkCases/<case>/mapped$'` also runs `<case>`.** `go test` matches a
  pattern level by level, and `<case>` matches the levels it has: its run, which reads the
  file with `pread`, lands in the profile of the mapped one. Read the `mapped` lines of the
  output, and the share of a decoder in the profile, not the share of the reads. A pattern
  with a `/` inside parentheses matches nothing: write `(gen16|tpch_lineitem)/scan_full`,
  not `(gen16/scan_full|tpch_lineitem/scan_full)`.
- **`runtime.madvise` under `mheap.allocSpan` is the cost of new memory on macOS** (10 to 20%
  of a write with a fresh writer per run). Linux does no system call there: allocate less
  rather than chase it.

What the reader does to stay close to the reference, so that a change does not undo it:

- the buffers of the decoded arrays come from a pool of the scan (`internal/array/arena.go`)
  and go back to it when the batch that reads them is done: a scan works in the same memory
  from one batch to the next, and a batch is valid until the next one;
- a segment is read to the same alignment it has in the file, and the decoders read and write
  numbers where they are (`unsafex.Slice`), with no copy to a slice of bytes and back;
- a FastLanes row finds its word and its shift by adding the width to those of the row before,
  not by a division per row, and the loops over the values of FoR, zigzag, ALP and ALP-RD
  slice their output to the length of their input first, so that no value is bounds-checked;
- FoR, zigzag and ALP write over the integers their child just unpacked; a FoR over
  bit-packed integers adds its reference as each block is unpacked, as the reference reader
  does, 8 bytes at a time: a value is under the high bit of its lane, so the low bits of the
  reference add to all the lanes of the word with no carry between them;
- the rows of a dictionary layout are made a batch at a time, from the codes of the batch;
- a comparison of an integer column with one literal is a test of range on the values of the
  batch (`expr_fast.go`), not a walk of the filter per row: the value minus the low end of the
  range, as an unsigned integer of its width, against the width of the range, one comparison
  and no branch;
- FSST decodes the codes of all the rows in one pass, 8 codes at a time, as the reference does:
  a word of 8 codes with no escape is 8 stores with no test in between (`unsafex.Store64`).
  The rows are the declared lengths, their sum is checked, and the rows are decoded one by
  one only to say which one is wrong. A code with no symbol is found for the 8 codes of a word
  at once, from the carry out of each byte of the word plus 256 minus the symbols. The ranges
  of the rows are made in one pass over the lengths and the offsets of the codes, where their
  children decoded them, which checks them too, in the sign of one or, with no branch per row;
- a FastLanes block is unpacked 8 bytes at a time, which is 8, 4 or 2 lanes for words of 8, 16
  or 32 bits: one shift and one mask for all of them (`unpackBlock`). The 16 words of a row
  are unpacked by a function of its own, with no loop (`rowIn` and the three beside it): keep
  them out of `unpackBlock`, where the compiler has no register left for a loop index;
- the validity of the rows of a dictionary is made a byte at a time, with no test per row;
  with at most 256 values, no more than rows, the bit of each value is first put in a byte of
  its own, and a row is one load (`gatherValidity`);
- the codes of a dictionary are checked against its values once, 4 at a time with no branch,
  before the rows are made, and not at all when they come unpacked from fewer bits than the
  values need (`Array.bound`): the rows are then made with no clamp of the code;
- the rows of a dictionary of strings of at most 256 values, no more than rows, read the start
  and the end of their value in one lookup, from a table of pairs made for the batch;
- the buffers of a pool are in classes a quarter of a power of two apart, not powers of two: a
  scan of a file of few rows, whose memory the next scan of the file takes, holds at most a
  quarter more than it decodes, not up to twice;
- an arena keeps its small buffers, under 512 elements, from one Release to the next, in
  place of sharing them through the pool: a filter that keeps few rows decodes into the same
  memory from one batch to the next, and a buffer too small for what the arena decodes now
  is dropped, not kept for ever;
- a range of rows is decoded without the rest of its segments: the blocks of integers and the
  codes of the strings that it touches, by the decoders of a whole segment, ahead of the scan;
  a local file is read the same way, the bytes of these blocks and codes only, when that
  leaves at least 64 KiB of a segment unread;
- the buffer a segment was read into, and the ones its decoding worked in, go back to their pool as
  soon as it is decoded when its rows are not read from them: the next segment works in memory
  that is still in the cache;
- the segments of one read are decoded one after the other by one thread, so a local file merges
  its reads up to 256 KiB only, and a mapped file, which reads nothing, hands out its segments by
  64 KiB at most; and on one core a scan decodes two segments ahead, not two rows of chunks;
- the rows path of a segment, the one a filter that keeps few rows reads them through,
  opens its nodes once and gives its arrays from a slab the context keeps: a segment
  decoded batch after batch allocates no node and no array once it is running. The
  reference of a FoR and the base of a sequence are read as the bits of a 64-bit integer,
  with no byte slice made and padded;
- runs of numbers fill their rows run by run (`fillRuns`), a take of numbers copies a word per
  row, not a slice, and a constant number is a doubling copy: no copy call per row;
- a node of the tree of an array allocates nothing for its children (`fbs.List` is a value),
  the nodes of a decode come 16 at a time, and their buffer indices are in the node: the kept
  rows of a sparse filter walk the tree again at every batch.

What the writer does with its memory, for the same reason:

- the compressors of a closed writer go to a pool (`wcompress.go`), and the next writer takes
  them with their memory;
- an `Encoder` keeps the blocks of its arena from one `Reset` to the next, so the same calls
  take no new memory, and the first block is small: a writer has two encoders per column;
- the memory of the FSST and OnPair trainings, of the Pco coder and of the tables of a
  dictionary is taken from a pool for one call and given back at its end, so that the
  columns share as many as there are calls at once;
- `allocDirty` gives a buffer the encoder writes whole, with no clearing first. `alloc` clears
  only what an earlier use wrote: the rest of a block is still zero. In the tests of
  `internal/encode` a new block is full of a pattern, so that a byte read and never written
  makes other bytes than the reference;
- the buffer of a column keeps the bytes of the strings of `OfStrings` where they are (a Go
  string never changes) and copies only the ones of `OfBytes`;
- the buffer holds a decimal at the width of its precision, 1 to 32 bytes, not as a 32-byte
  `Decimal`: the encoders and the statistics read it there, as the integers of its width;
- the codes of a dictionary and the count of the distinct values of a first block are found
  in a table of the writer (`wtable.go`), not a Go map: a hash, compared first, then the
  values of the run where they are.

What the writer does to choose the encodings of strings with no more work than the reference:

- a dictionary of strings is not tried when more than half of the valid rows have distinct
  heads, the length and the first 4 bytes, as the reference's `StringDictScheme` does: a
  column of free text is not made a dictionary on the sample, with its values compressed, only
  to lose;
- the probe of the dictionary layout stops as soon as it knows: it applies the best scheme of
  the sample only when it is the dictionary, and compresses the values and the codes of that
  dictionary only when the dictionary does not already beat the plain array without them;
- the training of FSST takes the best candidates from a heap, as the crate does, not from a
  sort of all of them: a round keeps 255 symbols out of thousands of candidates.

What the writer does to choose the encodings of numbers with no more work than the reference:

- in a trial (the sample, and the children of its candidates), integers are not tried as a
  dictionary when more than half of their valid values are distinct, nor as a sparse array
  when their most frequent value is under nine tenths of them, and floats are not tried as a
  dictionary when more than half are distinct, as the estimates of the reference rule them
  out (`IntDictScheme`, `SparseScheme`, `FloatDictScheme`). The count stops as soon as it
  knows, and its table is taken from a pool and grows with the values: a column of unique
  values costs half of its rows, not a table of all of them in each compressor;
- a scheme is never twice in a chain of parents, and the exclusion rules of the reference
  leave out more under some children (no dictionary, run-end nor sparse under a zigzag, no
  dictionary, run-end, RLE nor sparse on the ends of a run-end, no dictionary, frame of
  reference, zigzag nor sequence on the codes of a dictionary, and so on: `excl*` in
  `internal/compress`). The trees of the trials were most of the work of the writer on
  ClickBench;
- the values of a frame of reference are bit-packed, with no other candidate, as the reference
  does (`FoRScheme`): a frame of reference and a dictionary of its values was a dictionary
  with its values framed, tried a second time;
- the encoder of the trials only measures: bit-packing gives buffers of the right sizes and
  does not write them (`Encoder.Measure`). A trial only reads the sizes of its arrays;
- the probe of the dictionary layout keeps the scheme its sample chose, with the number and a
  hash of its rows: when the first chunk is the rows of the probe, it is not sampled again.
  The hash holds no reference to the rows, so the probe does not keep a buffer alive.
