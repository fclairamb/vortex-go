---
model: sonnet
effort: high
pr: own
automerge: false
---

# The `arrow/` module, its gates, and the type mapping between Vortex and Arrow

GitHub Issue: https://github.com/fclairamb/vortex-go/issues/101

Part 2 of 5 of the Arrow adapter (#101). Needs part 1
(`2026-12-02-01-core-raw-accessors-for-arrow.md`).

## Source

#101 asks for `github.com/fclairamb/vortex-go/arrow`, in `arrow/`, with its own `go.mod`, held to
the rules of the core: 100% statement coverage with no exclusion, expected values from the Rust
reference, `go test ./...` offline, no cgo (the pure Go parts of `arrow-go` only, `make nocgo`
checking this module too), and `make deps` with its own allowed list. The type mapping covers
every type the core supports, in both directions; a type with no equivalent is an error, never a
silent conversion.

## Problem

There is no module and no mapping. What exists to build on:

- Two nested modules already: `bench/go.mod` (`replace => ../`) and `cmd/govtx/go.mod`, which
  requires a released root and builds against the checkout through a committed
  `cmd/govtx/go.work` (`use (. ../..)`). CI checks govtx in `.github/workflows/build.yml:47-61`
  (`mod tidy -diff`, `vet`, `test`, a golangci-lint step with `working-directory`). The root
  gates (`Makefile:4-34`: `check: nocgo deps cover race`) only see the root module.
- `make deps` checks `go list -m all` (`Makefile:30`). For `arrow-go` that is useless: its module
  graph has about 70 modules (measured with `github.com/apache/arrow-go/v18 v18.9.0`), most of
  them never linked. The modules of the packages actually built are few. Measured on a probe
  that imports `arrow`, `arrow/array` and `arrow/memory`: `apache/arrow-go/v18`,
  `goccy/go-json`, `google/flatbuffers`, `zeebo/xxh3`, `golang.org/x/exp`, `golang.org/x/sys`.
  Importing `arrow/extensions` adds `parquet/variant` and with it `andybalholm/brotli`,
  `apache/thrift`, `google/uuid`, `klauspost/compress`, `pierrec/lz4/v4`: the adapter must not
  import `arrow/extensions`.
- `arrow-go` has assembly in `arrow/memory` and `internal/utils` (and `golang.org/x/sys/cpu`), no
  cgo in those packages (`CGO_ENABLED=1 go list -deps` reports none). The "no assembly" rule of
  `CLAUDE.md` is about this repository's code: `klauspost/compress`, allowed in the core, has
  assembly too.
- The reference's own mapping, the one its Python package uses (`to_arrow_table`, what the oracle
  reads, `tools/oracle/oracle.py:346`), is `to_data_type_naive` and `ArrowSession::to_arrow_field`
  (`~/code/other/vortex/vortex-arrow/src/dtype.rs:206`, `session.rs:404-485`), and
  `from_arrow_data_type` for the way back (`dtype.rs:91-184`).

## Why a spec

- A new module, new gates, a new dependency (`arrow-go`, allowed by #101 for this module only).
- A design decision: the type mapping, with choices the reference made differently (below).

## Proposal

1. **Module.** `arrow/go.mod`: `module github.com/fclairamb/vortex-go/arrow`, `go 1.26.0`,
   requires `github.com/apache/arrow-go/v18` (latest, v18.9.0 at the time of writing) and the
   last released `github.com/fclairamb/vortex-go`. `arrow/go.work` (`use (. ..)`), committed, as
   in `cmd/govtx`, so that the module builds against the checkout (part 1's API is not released
   yet). Package name: see open question 1 (recommended `vortexarrow`). `arrow/doc.go` with the
   package comment and a `//go:generate` that writes `arrow/api.txt` (`go doc -all`), like the
   root's `doc.go:13`.
2. **Gates** in the root `Makefile`, one target per gate, run with `go -C arrow`:
   - `arrow-nocgo`: the `nocgo` command on `./...` of `arrow/`.
   - `arrow-deps`: the modules of the packages built, not the module graph:
     `go -C arrow list -deps -test -f '{{with .Module}}{{.Path}}{{end}}' ./... | sort -u`, minus an
     allowed list written in the Makefile: the module itself, `github.com/fclairamb/vortex-go`,
     `github.com/klauspost/compress`, and the arrow-go set above (`apache/arrow-go/v18`,
     `goccy/go-json`, `google/flatbuffers`, `zeebo/xxh3`, `golang.org/x/exp`, `golang.org/x/sys`).
     A comment says that a new entry is Florent's decision, as for `deps`.
   - `arrow-cover`: `CGO_ENABLED=0 go -C arrow test -coverpkg=./... -coverprofile=coverage.txt ./...`
     then `awk -f ../scripts/coverage.awk`, 100% with no exclusion.
   - `arrow-race`: `go -C arrow test -race ./...`.
   - `arrow-check: arrow-nocgo arrow-deps arrow-cover arrow-race`, and `check` depends on it, so
     "run `make check` before every push" covers both modules.
   - `api` also regenerates `arrow/api.txt` (`go -C arrow generate ./...`).
   `.gitignore` gets `arrow/coverage.txt` if the root's `coverage.txt` is ignored the same way.
3. **CI** (`.github/workflows/build.yml`), next to the govtx steps: `go -C arrow mod tidy -diff`,
   `go -C arrow vet ./...`, golangci-lint with `working-directory: arrow`. `make check` already
   runs the rest. The "generated files are up to date" step covers `arrow/api.txt` through
   `make api`.
4. **Type mapping**, `arrow/schema.go`, in the reader's direction (Vortex → Arrow) and the
   writer's (Arrow → Vortex):

   ```go
   // Options of the mapping, shared by the reader and the writer.
   type TypeOptions struct {
       // ViewTypes maps utf8 and binary to string_view and binary_view, as the reference does,
       // instead of string and binary.
       ViewTypes bool
   }
   func ToArrowSchema(s *vortex.Schema, o TypeOptions) (*arrow.Schema, error)
   func ToArrowField(name string, t vortex.Type, o TypeOptions) (arrow.Field, error)
   func FromArrowSchema(s *arrow.Schema) (*vortex.Schema, error)
   func FromArrowField(f arrow.Field) (vortex.Type, error)
   ```

   | Vortex | Arrow, read | Arrow accepted on write |
   |---|---|---|
   | `null` | `null` | `null` |
   | `bool` | `bool` | `bool` |
   | `i8` … `u64` | `int8` … `uint64` | the same |
   | `f16`, `f32`, `f64` | `float16`, `float32`, `float64` | the same |
   | `decimal(p, s)`, p ≤ 38 | `decimal128(p, s)` | `decimal32`, `decimal64`, `decimal128` |
   | `decimal(p, s)`, p > 38 | `decimal256(p, s)` | `decimal256` |
   | `utf8` | `utf8` (`string_view` with `ViewTypes`) | `utf8`, `large_utf8`, `string_view` |
   | `binary` | `binary` (`binary_view` with `ViewTypes`) | `binary`, `large_binary`, `binary_view` |
   | `list<T>` | `list<item: T>` | `list`, `large_list`, `list_view`, `large_list_view` |
   | `fixed_size_list<T>[n]` | `fixed_size_list<item: T>[n]` | `fixed_size_list` |
   | `map<K, V>` | `map<K, V>`, entries `key` / `value`, `keys_sorted` false | `map`, `keys_sorted` ignored (a hint, the core has no such flag) |
   | `struct{…}` | `struct<…>` | `struct` |
   | `date[days]`, `date[ms]` | `date32`, `date64` | the same |
   | `time[s]`, `time[ms]` | `time32[s]`, `time32[ms]` | the same |
   | `time[us]`, `time[ns]` | `time64[us]`, `time64[ns]` | the same |
   | `timestamp[u, tz]` | `timestamp[u, tz]` (no zone ↔ empty) | the same |
   | `uuid` | extension `arrow.uuid`, storage `fixed_size_binary(16)` | any extension type named `arrow.uuid` with that storage |
   | `variant` | extension `arrow.parquet.variant`, storage `struct<metadata: binary, value: binary>` | any extension type named `arrow.parquet.variant` with a struct of `metadata` and `value` binaries (a shredded one, with `typed_value`, is an error) |
   | none | | `dictionary<K, V>` and `run_end_encoded<R, V>`: the type of `V`, the values are materialized by the writer |
   | none | | an error naming the field and the type: `duration`, `interval`, `month_day_nano_interval`, the unions, `fixed_size_binary` outside `arrow.uuid`, any other extension type |

   - Nullability: the Arrow field's `Nullable` is the Vortex type's `Nullable()`, at every level
     (list items, struct fields, map values). A map key is never nullable on either side. Arrow's
     `null` field is always nullable.
   - The two extension types are defined in the adapter (`arrow/ext.go`), not taken from
     `arrow/extensions` (its dependencies, see above): types implementing `arrow.ExtensionType`
     with the canonical names and storage. They are not registered in arrow-go's global registry
     by the package (a program that also imports `arrow/extensions` would get a duplicate): the
     writer recognizes an extension by its `ExtensionName()` and storage type, so arrow-go's own
     `extensions.UUIDType` is accepted too. Exported: `UUIDType()` and `VariantType()`, to build a
     schema by hand.
   - A type error names the path of the field (`a.b.item`) and both types.
   - The default is `utf8` / `binary` and not the view types of the reference: see open
     question 2.
5. **Oracle**: the reference's Arrow schema of every fixture, so the mapping is checked against
   the reference and not against our own table. A subcommand `oracle.py arrow-schemas FILE...` reads
   `vx.open(path).dtype.to_arrow_schema()` and writes, for each file, a small structured JSON (name,
   nullable, Arrow type name and parameters, children, extension name), sorted keys, into one
   committed file `testdata/arrow/<version>.schemas.json`. `make oracle` calls it on the fixtures of
   the pinned version and `testdata/fixtures/compat`. Variant fields too, when `to_arrow_schema`
   handles them (the Python package cannot read a Variant column, its dtype may still convert).

## Tests

All in `arrow/` (`go -C arrow test ./...`), offline:

- `schema_test.go`:
  - For every fixture in `../testdata/fixtures/<version>/` and `../testdata/fixtures/compat/`
    (`../.vortex-version` names the version), `ToArrowSchema(f.Schema(), TypeOptions{ViewTypes: true})`
    in the oracle's JSON form equals the reference's entry of `testdata/arrow/<version>.schemas.json`.
    With `ViewTypes: false`, the same once `string_view`/`binary_view` are read as `utf8`/`binary`.
  - Every row of the table, both ways: `FromArrowField(ToArrowField(t))` is `t` for every core type,
    nested ones and nullability at every level included (a generated list of types, seeded, plus
    the hand-written edge cases: decimal 38 and 39, timestamp with and without zone, map of list of
    struct).
  - Every Arrow type of the "accepted on write" column maps to the expected Vortex type; every type
    of the error row is an error that names the field path.
  - `arrow.uuid` from the adapter and a hand-made extension type with the same name and storage
    are both accepted; a `uuid` name over the wrong storage is an error.
- `make arrow-check` green: nocgo, deps (the allowed list), 100% coverage, race.
- A negative check of the deps gate, by hand once (in the PR description): importing
  `arrow/extensions` in a test file makes `make arrow-deps` fail and name the new modules.

## To verify

- The pinned arrow-go version's names: `arrow.BinaryTypes.StringView`, `arrow.Float16`,
  `arrow.Decimal32Type`/`Decimal64Type` (present in v18), `arrow.ExtensionBase`, and that
  `arrow.RecordBatch` / `RecordReader.RecordBatch()` are the current names (`Record` is deprecated
  in v18.9.0, `arrow/array/record.go:43`).
- The reference's mapping at the pinned tag (0.96.0; the local clone is 0.94.0): the list element
  name (`item`), the map entry names, and how a Variant dtype converts in `to_arrow_schema`.
- Whether `go list -deps -test` with `{{.Module}}` also lists the test-only modules (they belong to
  the allowed list too, or the gate runs without `-test`: pick one and say it in the comment).

## Resolved open questions

Decisions:

1. Package name: `package vortexarrow`, import path unchanged. (autopilot: recommended answer)
2. Reader string/binary types: `utf8` / `binary` by default, `TypeOptions.ViewTypes` for the view types. (autopilot: recommended answer)

Original questions and trade-offs:

1. **Package name.** The import path is set by #101 (`.../vortex-go/arrow`). A package named `arrow`
   collides with `github.com/apache/arrow-go/v18/arrow`, which every caller imports too, so every
   caller would alias one of them.
   *Recommended:* `package vortexarrow`, with the import path unchanged and the package comment
   showing `import vortexarrow "github.com/fclairamb/vortex-go/arrow"`. Trade-off: the name differs
   from the last element of the path, which some linters and readers dislike; the alternative,
   `package arrow`, forces an alias at every call site.
2. **Default string and binary types of the reader.** The reference exports `utf8` as
   `string_view` and `binary` as `binary_view`.
   *Recommended:* `utf8` / `binary` by default (every Arrow consumer reads them; a batch of 8,192
   rows only overflows the 32-bit offsets past 2 GiB of bytes, which is an error of the reader),
   and `TypeOptions.ViewTypes` for the view types. Trade-off: the default schema differs from the
   reference's for these two types; the tests compare both modes with the reference.
