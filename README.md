# vortex-go

[![Build](https://img.shields.io/github/actions/workflow/status/fclairamb/vortex-go/build.yml?branch=main&label=build&logo=github)](https://github.com/fclairamb/vortex-go/actions/workflows/build.yml)
[![Coverage](https://codecov.io/gh/fclairamb/vortex-go/graph/badge.svg)](https://codecov.io/gh/fclairamb/vortex-go)
[![Go Reference](https://pkg.go.dev/badge/github.com/fclairamb/vortex-go.svg)](https://pkg.go.dev/github.com/fclairamb/vortex-go)
[![Go](https://img.shields.io/github/go-mod/go-version/fclairamb/vortex-go?logo=go)](go.mod)
[![License](https://img.shields.io/github/license/fclairamb/vortex-go?color=blue)](LICENSE)
[![Site](https://img.shields.io/github/actions/workflow/status/fclairamb/vortex-go/pages.yml?branch=main&label=site&logo=github)](https://fclairamb.github.io/vortex-go/)

A pure Go reader and writer for the [Vortex](https://vortex.dev) columnar file format.

The site, with how to use it and how it compares with the Rust implementation: <https://fclairamb.github.io/vortex-go/>.

## Vortex or Parquet, measured

`govtx compare` runs the same scan on a Parquet file and on a Vortex file of the same rows. Median of 5 runs on
10 million rows, 16 columns (the file of `make bench-parquet`), the files in the page cache, an Apple M2 Pro
with 10 cores. The Parquet file is made by `govtx convert` (zstd, row groups of 1,048,576 rows, page indexes),
read by parquet-go v0.33.0 with the same care as the Vortex file: only the columns asked for, the row groups
skipped by their statistics, the pages by their column index, the row groups read in parallel.

| | Parquet | Vortex | Vortex / Parquet |
|---|---|---|---|
| File size | 519.2 MiB | 505.7 MiB | 0.97x |
| Full scan, 16 columns | 651 ms, 519.0 MiB read | 221 ms, 568.4 MiB read | 0.34x |
| 3 columns out of 16 (`id,price,city`) | 146 ms, 60.6 MiB read | 41 ms, 29.4 MiB read | 0.28x |
| Filter keeping 1% (`user < 1000`, 3 columns) | 110 ms, 86.6 MiB read | 11.9 ms, 49.4 MiB read | 0.11x |
| Filter on the sorted key (`id >= 9000000`, 3 columns) | 25.9 ms, 8.8 MiB read | 5.8 ms, 6.3 MiB read | 0.22x |

The filter on `user`, uniform random, rules out no page nor zone: both read every row of the column and filter
it. Vortex then decodes the rows kept of the other columns only. The two filters were measured again with
`--runs 25` after the filter of an `And` got its fast path. Rebuild it:

```bash
go install github.com/fclairamb/vortex-go/cmd/govtx@latest
go test -run '^$' -bench '^BenchmarkOpen$' -benchtime 1x .   # writes .cache/bench/gen16-10000000.vortex
govtx convert .cache/bench/gen16-10000000.vortex gen16.parquet
govtx compare gen16.parquet .cache/bench/gen16-10000000.vortex
govtx compare gen16.parquet .cache/bench/gen16-10000000.vortex --columns id,price,city
govtx compare gen16.parquet .cache/bench/gen16-10000000.vortex --columns id,user,price --where "user < 1000"
govtx compare gen16.parquet .cache/bench/gen16-10000000.vortex --columns id,user,price --where "id >= 9000000"
```

## Command line

`govtx` looks into Vortex and Parquet files. It is a tool of its own, built on this library, and is not the
official `vx`. It is a module of its own, [cmd/govtx](cmd/govtx), so that parquet-go is not a dependency of the
library. The format of a file is its extension, `.vortex` or `.parquet`.

```bash
go install github.com/fclairamb/vortex-go/cmd/govtx@latest   # or, from a clone: go -C cmd/govtx install .
```

| Command | What it does |
|---|---|
| `govtx info <file.vortex>` (alias `inspect`) | Size, rows, schema, metadata, the layout tree with the rows, bytes and encoding of each segment, and the bytes of each column. |
| `govtx convert <in> <out>` | `.parquet` to `.vortex`, or `.vortex` to `.parquet` (flat columns only: integers, floats, bool, text, binary, date, timestamp, decimals up to 18 digits). |
| `govtx scan <file> [--columns a,b] [--where "a > 1 and b = 'x'"] [--format csv\|json] [--limit N] [--stats]` | Prints the rows as CSV or JSON lines. `--where` is `col OP literal` joined by `and`, `OP` in `= != < <= > >=`. `--stats` tells on stderr the bytes read, and the chunks, row groups and pages skipped. |
| `govtx compare <a.parquet> <b.vortex> [--columns a,b] [--where "..."] [--runs N]` | The same scan on both, alternately, after one that is not timed: size, time, bytes read, memory allocated. |

## Goals

Ranked. The details and the "done when" lists are in [docs/goals.md](docs/goals.md).

1. **Easy to use.** A file to Go structs, or Go structs to a file, in a few lines and no configuration.
2. **Correct.** The Rust implementation is the judge, for what we read and for what we write.
3. **Complete.** Every encoding, layout and type of the upstream `core` edition.
4. **Fast, without allocation.** A running scan or writer allocates nothing.
5. **Self-contained.** No cgo. The standard library, plus `klauspost/compress` for zstd.
6. **100% statement coverage.** No exclusion.

## Install

```bash
go get github.com/fclairamb/vortex-go
```

Go 1.26 or later. The only dependency is `klauspost/compress`, for zstd.

## Example

Read the rows of a file into structs. This block is copied from `ExampleRows` in
[example_test.go](example_test.go) by `go generate`, and a test keeps it at 10 lines or fewer.

<!-- example:begin -->
```go
f, err := vortex.OpenFile("testdata/fixtures/0.96.0/extra/default_ints.vortex")
if err != nil {
    log.Fatal(err)
}
defer f.Close()
type Row struct {
    Sorted sql.Null[int64] `vortex:"sorted"`
}
for r, err := range vortex.Rows[Row](context.Background(), f, vortex.Query{Rows: vortex.Range{End: 3}}) {
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(r.Sorted.V)
}
```
<!-- example:end -->

Columns, filters, and writing (`NewWriter` for columns, `NewRowWriter` for structs) have an
`Example` function each. The API is in [api.txt](api.txt), the reasons for its shape in
[docs/interface.md](docs/interface.md).

## Releases read

The files of every published release are read, and checked against the reference reader.

<!-- compat:begin -->
Reads the fixtures of every published release, 31 of them, from 0.64.0 to 0.96.0, checked every night against the reference reader.
<!-- compat:end -->

## Support matrix

What the target edition of the pinned release contains, and what this package reads and
writes. Generated from the decoder and encoder registries, never written by hand.

<!-- matrix:begin -->
| Kind | Identifier | Read | Written |
|---|---|---|---|
| aggregate | `vortex.bounded_max` | yes | yes |
| aggregate | `vortex.bounded_min` | yes | yes |
| aggregate | `vortex.max` | yes | yes |
| aggregate | `vortex.min` | yes | yes |
| aggregate | `vortex.nan_count` | yes | yes |
| aggregate | `vortex.null_count` | yes | yes |
| array | `fastlanes.bitpacked` | yes | yes |
| array | `fastlanes.for` | yes | yes |
| array | `fastlanes.rle` | yes | yes |
| array | `vortex.alp` | yes | yes |
| array | `vortex.alprd` | yes | yes |
| array | `vortex.bool` | yes | yes |
| array | `vortex.bytebool` | yes | yes |
| array | `vortex.chunked` | yes | yes |
| array | `vortex.constant` | yes | yes |
| array | `vortex.datetimeparts` | yes | yes |
| array | `vortex.decimal` | yes | yes |
| array | `vortex.decimal_byte_parts` | yes | yes |
| array | `vortex.dict` | yes | yes |
| array | `vortex.ext` | yes | yes |
| array | `vortex.fixed_size_list` | yes | yes |
| array | `vortex.fsst` | yes | yes |
| array | `vortex.list` | yes | yes |
| array | `vortex.listview` | yes | yes |
| array | `vortex.map` | yes | yes |
| array | `vortex.masked` | yes | yes |
| array | `vortex.null` | yes | yes |
| array | `vortex.onpair` | yes | yes |
| array | `vortex.parquet.variant` | yes | yes |
| array | `vortex.pco` | yes | yes |
| array | `vortex.primitive` | yes | yes |
| array | `vortex.runend` | yes | yes |
| array | `vortex.sequence` | yes | yes |
| array | `vortex.sparse` | yes | yes |
| array | `vortex.struct` | yes | yes |
| array | `vortex.varbin` | yes | yes |
| array | `vortex.varbinview` | yes | yes |
| array | `vortex.variant` | yes | yes |
| array | `vortex.zigzag` | yes | yes |
| array | `vortex.zstd` | yes | yes |
| dtype | `vortex.date` | yes | yes |
| dtype | `vortex.time` | yes | yes |
| dtype | `vortex.timestamp` | yes | yes |
| dtype | `vortex.uuid` | yes | yes |
| layout | `vortex.chunked` | yes | yes |
| layout | `vortex.dict` | yes | yes |
| layout | `vortex.flat` | yes | yes |
| layout | `vortex.stats` | yes | yes |
| layout | `vortex.struct` | yes | yes |
| layout | `vortex.zoned` | yes | yes |
<!-- matrix:end -->

Some identifiers are read and never written, each for a reason: see the writer section of
[docs/goals.md](docs/goals.md#3-complete).

## Speed

[docs/benchmarks.md](docs/benchmarks.md) says how the numbers are made. They are recorded on
every merge to `main`, with the Rust reference measured on the same machine, in the
`bench-data` branch. `make bench` runs the Go benchmarks, `make bench-json` all three harnesses.

## Arrow

The adapter is a module of its own, so that arrow-go stays out of the dependencies above:

```bash
go get github.com/fclairamb/vortex-go/arrow
```

Read a filtered scan as Arrow records, here straight into a new file (`ExampleNewRecordReader_toWriter`
in `arrow/example_test.go`; `NewWriter` takes records one by one):

<!-- arrow-example:begin -->
```go
r, err := vortexarrow.NewRecordReader(ctx, f, vortexarrow.ReadOptions{
    Query:   vortex.Query{Filter: vortex.Col("id").Gt(int64(2))},
    Columns: []string{"name"},
})
if err != nil {
    log.Fatal(err)
}
defer r.Release()
// r is an array.RecordReader: it goes straight into WriteRecords.
err = vortexarrow.WriteRecords(out, r, vortex.WriteOptions{})
```
<!-- arrow-example:end -->

Records are reference counted and independent of the scan. See
[docs/interface.md](docs/interface.md#arrow).

## Limits

- No query engine: projection and filters only, no joins, no aggregations.
- No Arrow in the core module (the nested module `arrow/` has the adapter), no `preview` or `unstable` edition, no third-party encodings.
- Our files are not byte-identical to the Rust writer's: the format leaves the choice of
  encodings to the writer. They are at most 10% larger on TPC-H and ClickBench.

See the non-goals in [docs/goals.md](docs/goals.md#non-goals).

## How it is tested

[docs/testing.md](docs/testing.md) says how each goal is checked: the corpus of files
written by the reference implementation, the oracle that gives the expected values, the
check of our writer by the reference reader, the allocation tests and the gates.

```bash
make check
```

## Following upstream

`.vortex-version` pins the upstream release we follow. Renovate opens a PR on each new
release. See [docs/upstream-update.md](docs/upstream-update.md).

## Other Go implementations

- [LaurieRhodes/vortex-go](https://github.com/LaurieRhodes/vortex-go): reader and writer, CLI
  tools for inspection and Parquet conversion.
- [mprammer/vortex-go](https://github.com/mprammer/vortex-go): reader returning Apache Arrow
  record batches.

## License

MIT, see [LICENSE](LICENSE).
