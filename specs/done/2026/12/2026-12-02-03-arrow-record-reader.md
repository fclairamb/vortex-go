---
model: sonnet
effort: high
pr: own
automerge: false
---

# Read a Vortex scan as an Arrow `RecordReader`

GitHub Issue: https://github.com/fclairamb/vortex-go/issues/101

Part 3 of 5 of the Arrow adapter (#101). Needs parts 1 and 2 (the core accessors, the module and
the type mapping).

## Source

#101, scope "Read": a scan becomes an Arrow record reader, its schema from the Vortex file, one
record per batch, with the projection and the filter passed through to the scan. Decision 1: the
adapter copies into Arrow buffers, since a batch is valid for one loop iteration only; zero-copy is
a follow-up decided on the benchmark of part 5.

## Problem

`File.Scan` (`api.txt`, `func (f *File) Scan(ctx, q Query, columns ...string) iter.Seq2[*Batch, error]`)
is a push iterator whose `*Batch` and `*Column` are valid for one iteration. Arrow's
`array.RecordReader` is a pull interface (`Next`, `RecordBatch`, `Err`, `Retain`, `Release`,
`Schema`; arrow-go v18.9.0 `arrow/array/record.go:35-46`) whose records are reference counted and
outlive the call. The column-level API gives per-row access (`Null(i)`, `Bool(i)`, `Bytes(i)`,
`Decimal(i)`, `List(i)`, `Field(i)`, `Elems()`) and bulk numbers (`Values[T]`), which is what the
copy is built from. List ranges of different rows may overlap (`Column.List` doc), so the elements
of an Arrow list (offsets that never decrease) are gathered, not copied in one block.

## Why a spec

- A new public API in the new module, with lifetime rules (reference counting, a pull iterator over
  a push one) that are easy to get wrong.

## Proposal

`arrow/reader.go`:

```go
// ReadOptions are the options of NewRecordReader.
type ReadOptions struct {
    Query     vortex.Query       // passed to File.Scan as it is: filter, rows, stats
    Columns   []string           // passed to File.Scan: the projection, every column when empty
    Allocator memory.Allocator   // nil is memory.DefaultAllocator
    Types     TypeOptions        // part 2: ViewTypes
}

func NewRecordReader(ctx context.Context, f *vortex.File, o ReadOptions) (array.RecordReader, error)
```

1. `NewRecordReader` builds the Arrow schema of the projected columns first (`ToArrowField` of
   part 2, metadata-free): an unknown column or a type with no mapping is its error, before any
   read. The schema's fields are the projected columns, in the order asked.
2. The scan is pulled with `iter.Pull2(f.Scan(ctx, o.Query, o.Columns...))`, which runs it on the
   caller's goroutine. `Next` pulls one batch, converts it into one `arrow.RecordBatch` of
   `b.Len()` rows, releases the previous record; it returns false at the end or on an error, which
   `Err` returns (a scan error, `ctx.Err()`, a 32-bit offset overflow). `Release` to zero calls the
   pull's `stop`, so a reader released before the end stops the scan. `Retain` / `Release` are
   atomic as arrow-go's own readers are; the reader itself is not safe for concurrent `Next`.
3. The copy, `arrow/convert.go`, one function per kind, recursive on the nested types:
   - numbers, dates, times, timestamps: `Values[T]` of the storage type copied into one buffer of
     the allocator, the validity bitmap built from `Null(i)` (none when the column has no null:
     check it once, not per row in the hot path when the column type is not nullable);
   - `f16`: `Values[uint16]` (part 1); decimals: `Decimal(i).Words()` (part 1), two words for
     `decimal128`, four for `decimal256`;
   - `bool`: bit-packed from `Bool(i)`;
   - `utf8`, `binary`: offsets and data built from `Bytes(i)` (or the view layout with
     `ViewTypes`); `uuid`: `fixed_size_binary(16)` from `Bytes(i)`, wrapped in the extension array;
   - `variant`: the struct of `metadata` and `value` binaries from `VariantBytes(i)` (part 1),
     wrapped in the extension array; an error of `VariantBytes` is the reader's error;
   - `list`, `map`: offsets from `List(i)`, and the elements of each row gathered from `Elems()` in
     row order (a recursive copy of the element ranges, so overlapping or unordered ranges come out
     right); `fixed_size_list`: the same without offsets; `struct`: one child per `Field(i)` plus the
     struct's own validity; `null`: an `array.Null` of the length.
   The conversion takes the batch's rows only: the filter already made the batch dense.
4. Convenience: `func ReadTable(ctx, f, o ReadOptions) (arrow.Table, error)` reads every record
   into a table (for tests and small files). Keep it if it costs a few lines; drop it otherwise.
5. `arrow/api.txt` regenerated; an `Example` in `arrow/example_test.go` (open a fixture, read with
   a filter, print the record count and a column) that `go test` runs.

## Tests

All offline, in `arrow/`:

- `reader_test.go`, the reference as judge: for every fixture of `../testdata/fixtures/<version>/`
  and `../testdata/fixtures/compat/` with an `.expected.json`, read every record with
  `NewRecordReader`, and per column path compare the row count, the null count and the canonical
  SHA-256 with the expected file. The hash is computed on the Arrow arrays by a Go port of
  `row_bytes` (`tools/oracle/oracle.py:159-214`), which the oracle already defines over Arrow types:
  `arrow/hash_test.go`, with its own small cases (a list view, a sliced array, a dictionary are not
  needed: the reader never makes them). Both `ViewTypes` modes.
- Projection: `Columns` in another order and a subset give the same hashes for those columns and a
  schema of those fields only; an unknown column is the error of `NewRecordReader`, not of `Next`.
- Filter: with `Query.Filter` on a fixture, the records hold exactly the rows of the unfiltered
  read for which the predicate is true (the expected rows are selected in the test from the
  unfiltered Arrow records, then both are hashed; the unfiltered read is itself checked against
  the reference above); a filter that matches no row gives `Next() == false` and `Err() == nil`;
  `Query.Stats` is filled.
- Lifetimes: a record retained after `Next` keeps its values once the reader moved on (compare
  after the loop); `Release` in the middle stops the scan (no goroutine left, checked with a
  context or a counter) and a second `Release` does nothing; `memory.NewCheckedAllocator` reports
  no leak after every test (`AssertSize(t, 0)`).
- Errors: a canceled context ends with `Err() == context.Canceled`; a damaged fixture of
  `testdata/fuzz/` (or a truncated file) ends with the scan's error; an overlong batch for 32-bit
  offsets is hard to build, so the overflow check is a small function tested on its own.
- Overlapping and unordered list ranges: a fixture with list views (`listview.vortex`) hashes as the
  reference says.
- `make arrow-check` green, 100% coverage.

## To verify

- That `Values[T]` works on the date, time and timestamp columns with their storage type (the
  root's `Rows` reads them as their storage integer, so it should).
- Whether a Variant fixture exists in `testdata/fixtures/` with an expected hash (the Python
  package cannot read Variant columns, `tools/oracle/oracle.py:229`): if not, the Variant path is
  checked against `Column.Variant(i)` through `variant.Decode` of the Arrow bytes, and against the
  Variant interop files of `tools/variantjson`.
- The cheapest way to know a column has no null in a batch from the public API (a nullable column
  of a batch without nulls is the common case); if there is none, `Null(i)` per row is fine for
  the copy-first version, and part 5's benchmark says whether an API is worth it.

## Implementation notes

- Damaged files: `TestDamagedFile` (arrow/reader_test.go) reads `varbin.vortex` truncated at several
  lengths and with its data bytes overwritten; each ends with an error, none panics or leaks. There
  is no `testdata/fuzz/` corpus.
- List views: the `listview.vortex` fixture is read and hashed (`TestListViewFixtureRanges`), but its
  ranges are in order, and the Go writer cannot emit unordered or overlapping ones (`OfList` offsets
  never decrease). The gather of such ranges stays covered in memory by `TestElemSel`.
- Variant: no fixture has a Variant expected hash. `TestVariants` checks the Arrow bytes against
  `Column.Variant`; `TestInteropVariantFiles` reads the core's `variants_*.vortex` and compares
  each row with the `variants_*.jsonl` written by `TestInteropVariants`. It runs when `INTEROP_DIR`
  holds them (skipped otherwise, `go test` alone has no Rust tool), and was run here against
  freshly written files. The Rust `variantjson` side is checked by the core's `make interop`.
