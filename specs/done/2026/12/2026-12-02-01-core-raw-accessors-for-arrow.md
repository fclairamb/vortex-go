---
model: sonnet
effort: medium
pr: own
automerge: false
---

# The core API lacks the raw accessors an Arrow adapter needs (decimal words, float16 bits, variant bytes)

GitHub Issue: https://github.com/fclairamb/vortex-go/issues/101

Part 1 of 5 of the Arrow adapter (#101). The parts are implemented in file name order:

1. this spec: the additive core API the adapter needs;
2. `2026-12-02-02-arrow-module-and-type-mapping.md`: the `arrow/` module, its gates, the type mapping;
3. `2026-12-02-03-arrow-record-reader.md`: a scan as an Arrow record reader;
4. `2026-12-02-04-arrow-writer.md`: Arrow records into a Vortex file;
5. `2026-12-02-05-arrow-release-docs-bench.md`: release-please component, docs, README, benchmark.

## Source

#101 (Florent) asks for an Apache Arrow adapter in a nested module `arrow/`
(`github.com/fclairamb/vortex-go/arrow`, its own `go.mod`), reading a scan as an Arrow record
reader and writing Arrow records, with a type mapping in both directions for every type the core
supports. Decision 1 of the issue: copy first, zero-copy later. Decision 4 (start once the
performance work stops moving the column-level API) is met: the only active perf work, PR #102,
touches no public API.

## Problem

The adapter lives in another module, so it can use the public API only (importing
`github.com/fclairamb/vortex-go/internal/...` from `arrow/` compiles, the internal rule is
path-based, but it would tie each `arrow/vX` release to the internals of one root release: not
allowed). Three Arrow types cannot be filled, or filled without a per-value allocation, from the
public API of v0.3.0 (`api.txt`):

- **Decimals.** Arrow stores a `decimal128` as two `uint64` words and a `decimal256` as four,
  little-endian. `Decimal` holds exactly that (`decimal.go:14-17`, `w [4]uint64`, least
  significant word first), but the only ways out are `Int64()` (18 digits at most) and `Big()`
  (allocates a `*big.Int`), and the only ways in are `DecimalFromInt64` and `DecimalFromBig`
  (allocates). A copy of a `decimal(38, 2)` column would allocate twice per value.
- **Float16.** `Values[float32]` on a `f16` column converts the halves (`column.go:181-182`) and
  `Values[uint16]` is refused (`column.go:178`). Arrow's `float16` array holds the 16 bits. Going
  back from `float32` loses nothing for finite values but needs a conversion we would have to
  write and cover, and the canonical hash keeps NaN payloads (`docs/testing.md`, section 1).
- **Variant.** The reference exports a Variant column as the canonical Arrow extension
  `arrow.parquet.variant`, a struct of two binaries `metadata` and `value`
  (`~/code/other/vortex/vortex-arrow/src/session.rs`, `DType::Variant` in `to_arrow_field`).
  The public API only has `Column.Variant(i)`, which decodes to `any` (`column.go:152-158`), and
  `OfVariants([]any)` for writing. A shredded column (`internal/array/variant.go:172`) has no
  stored bytes for a row, so the bytes have to be re-encoded (`internal/variant/encode.go:57`,
  `Encoder.Encode`).

## Why a spec

- A new public API (four additions to `api.txt` and `docs/interface.md`).
- Part of a feature of several subsystems (#101), which needs ordered steps.

## Proposal

All additive, in the root module, with `api.txt` regenerated (`make api`) and a paragraph in
`docs/interface.md` (section "Types" for the decimal words, "Rules that go with it" for the
others):

1. `decimal.go`:
   - `func (d Decimal) Words() [4]uint64`: the 256 bits, least significant word first, two's
     complement. No allocation.
   - `func DecimalFromWords(w [4]uint64) Decimal`. Every value of `[4]uint64` is a valid 256-bit
     two's complement number, so it returns no error. A `decimal128` value is
     `DecimalFromWords([4]uint64{lo, hi, s, s})` with `s` the sign extension of `hi`: say so in
     the doc comment.
2. `column.go`, `Values`: `Values[uint16]` on a `f16` column returns the 16 bits of each value
   (a view, like the other numeric types). `Values[float32]` keeps working. The doc comment of
   `Values` says both.
3. `column.go`: `func (c *Column) VariantBytes(i int) (metadata, value []byte, err error)`: the
   Parquet Variant encoding of row i, `nil, nil, nil` for a null row. When the column stores the
   bytes of the row unshredded, they are a view, valid until the next batch; when it is shredded,
   or a part of a chunked variant, they are re-encoded (a copy). It panics on another type and on
   a row out of range, like `Variant`. An error means the value of the file is damaged.
4. `data.go`: `func OfVariantBytes(metadata, value [][]byte) Data`: the values of a Variant
   column given in the Parquet Variant encoding, one metadata and one value per row, both nil for
   a null row. `Write` checks each pair (the metadata parses, the value decodes against it, with
   the existing decoder) and returns an error naming the row otherwise. It stores the bytes as
   they are when the writer's variant path allows it, else decodes and re-encodes them: pick the
   simpler one that keeps the file valid for the reference reader.

## Tests

- `decimal_test.go`: `Words` / `DecimalFromWords` round trip on 0, 1, -1, the int64 limits, the
  128-bit limits, the 256-bit limits; `DecimalFromWords(x.Words()) == x`; the words of
  `DecimalFromInt64(-1)` are all ones; a `decimal128` built from `(lo, hi)` as the doc comment says
  equals `DecimalFromBig` of the same value. `testing.AllocsPerRun` is 0 for both.
- `column_test.go` (or the existing f16 test): on the `f16` fixture, `Values[uint16]` gives the
  bits whose `float32` conversion equals `Values[float32]`, NaN rows included; `Values[int16]`
  on it is still an error.
- `column_variant_test.go`: on the variant fixtures of `testdata/fixtures/` (shredded and not),
  `variant.Decode(VariantBytes(i))` equals `Variant(i)` for every row; a null row gives nil, nil;
  the panics on a wrong type and on an out-of-range row.
- Round trip: write a Variant column with `OfVariantBytes` (bytes taken from `VariantBytes` of a
  fixture), read it back, values equal to `Variant(i)` of the source. Errors: lengths that differ,
  a metadata that does not parse, a value that does not decode, each naming the row.
- `make interop`: one more file written with `OfVariantBytes`, read back by the reference
  (`tools/variantjson`, as `TestInteropVariants` does).
- `make check` stays green, 100% coverage.

## To verify

- Whether the stored form of an unshredded Variant row is exactly the Parquet Variant
  `metadata` / `value` pair (it is how the reference exports it to Arrow), and whether the writer
  can take those bytes without decoding them.
- That every `[4]uint64` is a valid `Decimal` for the rest of the API (`Cmp`, `Text`, the
  writer's precision check): a value outside the precision of the column is still an error of
  `Write`, as with `DecimalFromBig`.
