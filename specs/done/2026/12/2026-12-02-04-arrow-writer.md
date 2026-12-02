---
model: sonnet
effort: high
pr: own
automerge: false
---

# Write Arrow records into a Vortex file

GitHub Issue: https://github.com/fclairamb/vortex-go/issues/101

Part 4 of 5 of the Arrow adapter (#101). Needs parts 1 to 3.

## Source

#101, scope "Write": Arrow records go into a Vortex writer, with the type mapping of part 2; a type
with no Vortex equivalent is an error, never a silent conversion.

## Problem

`vortex.NewWriter(w, s, o)` takes one `Data` per field per `Write` (`api.txt`, `Writer.Write`), and
`Write` copies what it needs and keeps no reference to the slices afterwards, except the bytes of
`OfStrings` (it keeps the Go strings until their chunk is written). So an Arrow array can be handed
over as views where the layouts agree, without a copy of ours:

- numbers, dates, times, timestamps: `Of(arr.Values())` on the Arrow values slice (sliced arrays
  start at their offset);
- `float16`: its 16-bit values as `Of[uint16]`;
- `utf8` / `binary` (any of the six Arrow layouts): `OfBytes([][]byte)`, slices pointing into the
  Arrow data buffer, never `OfStrings`;
- validity: `Data.Nulls([]bool)`, built from the bitmap.

Booleans (bit-packed in Arrow, `[]bool` in `OfBools`), decimals (`DecimalFromWords`, part 1),
list offsets (`int32`/`int64` in Arrow, `[]int` in `OfList`) and list views (offsets and sizes)
need a conversion.

## Why a spec

- A new public API, and conversions per Arrow layout (offsets, views, dictionaries, run-end) where
  a wrong offset silently writes wrong rows.

## Proposal

`arrow/writer.go`:

```go
// Writer writes Arrow records into a Vortex file.
type Writer struct{ /* the vortex.Writer, the schema, scratch buffers */ }

func NewWriter(w io.Writer, s *arrow.Schema, o vortex.WriteOptions) (*Writer, error)
func (w *Writer) Write(rec arrow.RecordBatch) error
func (w *Writer) SetMetadata(key string, value []byte) error // vortex.Writer.SetMetadata
func (w *Writer) Close() error

// WriteRecords writes every record of r, then closes the writer (not w).
func WriteRecords(w io.Writer, r array.RecordReader, o vortex.WriteOptions) error
```

1. `NewWriter` maps the schema with `FromArrowSchema` (part 2): a field with no mapping is its error,
   naming the field. The Arrow schema's metadata is not written (see open question 1).
2. `Write` checks the record's schema against the writer's (`Equal`, metadata ignored) and returns
   an error that names the first field that differs. Then one `Data` per column, recursively:
   - the layouts above, as views where possible;
   - `large_*` and view layouts of strings, binaries and lists are read through their own offsets
     (or offsets and sizes), and a `list_view` whose ranges overlap or are out of order is gathered
     into a dense element array first (`OfList` needs offsets that never decrease);
   - `dictionary` and `run_end_encoded` columns are materialized into their value type (arrow-go's
     `array.Dictionary` indices and run ends), then written as such: the Vortex writer picks its own
     dictionary encoding;
   - `struct`, `map` (`OfList(offsets, OfStruct(keys, values))`), `fixed_size_list` (regular
     offsets), `null` (`OfNulls`);
   - `arrow.uuid`: the 16-byte values as `OfBytes`; `arrow.parquet.variant`: `OfVariantBytes(metadata, value)` (part 1).
   - A null in a field the Arrow schema declares non-nullable is an error naming the field and the
     row (Arrow allows it in the buffers, Vortex does not).
   Scratch buffers (`[]bool`, `[]int`, `[][]byte`) are reused between `Write` calls: the core keeps
   no reference after `Write` returns.
3. Errors of the core writer come back as they are (wrapped with the field when the core does not
   name it). After an error the writer is closed for writing, as the core's.
4. `arrow/api.txt` regenerated, an `Example` that writes a record built with arrow-go builders and
   reads it back with the part 3 reader.

## Tests

Offline, in `arrow/`:

- `writer_test.go`, the reference as judge: for every fixture with an `.expected.json`, read it with
  the part 3 reader, write the records with `WriteRecords` into a buffer, open the result with
  `vortex.Open`, read it back with the part 3 reader, and compare the per-column canonical hashes
  with the fixture's expected file. Both `Default` and `None` compression.
- Round trip of generated data (seeded), every type of the mapping table, nested at least three
  levels, with nulls at every level, empty records, a record of one row, records of 1 to 20,000
  rows (across the 8,192-row chunks): `array.RecordEqual` after the round trip.
- Each accepted-on-write layout: `large_utf8`, `string_view` (inline and out-of-line values),
  `large_list`, `list_view` with overlapping and unordered ranges, `dictionary<int8, utf8>`,
  `run_end_encoded<int32, int64>`, sliced arrays (non-zero offset) of every kind, `decimal32`,
  `decimal64`: written, read back, equal to the logical values.
- Errors: a record whose schema differs (names the field); a null in a non-nullable field (names
  field and row); `duration` and a foreign extension type at `NewWriter`; an `io.Writer` that fails
  at call N, for every N (as the root's write fault test); `Write` after `Close`.
- `memory.NewCheckedAllocator` shows the writer releases what it materialized.
- `make interop`: one file written through the adapter from a generated record of every type, read
  by the reference (`oracle.py check`, with the hashes the Go test computed), so the adapter's
  conversions are checked by the reference reader too. The Go test lives in `arrow/` under the
  `interop` build tag and writes into `INTEROP_DIR`; the Makefile's `interop` target runs it with
  `go -C arrow test -tags interop`.
- `make arrow-check` green, 100% coverage.

## To verify

- How arrow-go v18.9.0 exposes the values of a `string_view` / `binary_view` (`ValueBytes`,
  `ValueStr` and the view headers) and of a `run_end_encoded` array, to read them without
  allocating per row.
- Whether `oracle.py check` reads a folder other than `.cache/interop` (the arrow interop files can
  go into a sub-folder of it).

## Resolved open questions

Decisions:

1. Arrow schema metadata: not written automatically; the caller uses `WriteOptions.Metadata` or `SetMetadata`. (autopilot: recommended answer)

Original questions and trade-offs:

1. **Arrow schema metadata.** Arrow schemas carry string key/value metadata (pandas and Spark put
   theirs there); a Vortex file holds at most 16 user metadata entries with keys of 64 bytes.
   *Recommended:* not written in this part; the caller passes `WriteOptions.Metadata` or calls
   `SetMetadata` explicitly. Trade-off: a round trip through Vortex drops the Arrow metadata;
   mapping it automatically would fail on schemas with more than 16 keys or long keys.
