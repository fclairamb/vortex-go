---
model: sonnet
effort: medium
pr: own
automerge: false
---

# Release the `arrow/` module on its own tags, document it, and measure the cost of the copy

GitHub Issue: https://github.com/fclairamb/vortex-go/issues/101

Part 5 of 5 of the Arrow adapter (#101), the last one. Needs parts 1 to 4.

## Source

#101, the last three to-do items and decision 2: the module is tagged `arrow/vX.Y.Z` and is its own
release-please component (an importable library cannot be excluded from releases the way
`cmd/govtx` is); `docs/goals.md` and `docs/interface.md` updated, a README example; a benchmark of
the copy against the plain column scan, to decide on the zero-copy follow-up (decision 1).

## Problem

- `release-please-config.json` has one package, `"."`, with `include-component-in-tag: false` and
  `exclude-paths: ["bench", "cmd/govtx"]`; its tags are `vX.Y.Z`. A Go module in `arrow/` is
  resolved by the tag `arrow/vX.Y.Z`. Without a component, the root package's changelog and
  version would also move on every `arrow/` change.
- `arrow/go.mod` requires a released root version, and the module builds against the checkout
  through `arrow/go.work` (part 2). A released `arrow/vX` whose `go.mod` names a root release that
  lacks an API it uses does not build for its users, and nothing checks that today.
- `docs/goals.md:156` lists "Arrow in the core module" as a non-goal, "an adapter can live in a
  separate module later"; `README.md:187` says "No Arrow in the core module". Neither points at the
  adapter. `docs/interface.md` has no section on it.
- `docs/benchmarks.md` has no number for the adapter, so the zero-copy follow-up cannot be decided.

## Why a spec

- Release configuration of a new component (tags, changelog, release PR flow).
- Documentation in four places, and a measurement whose result is a decision.

## Proposal

1. **release-please** (`release-please-config.json`):
   - `"."`: add `"arrow"` to `exclude-paths`.
   - a package `"arrow"`: `"release-type": "go"`, `"component": "arrow"`,
     `"include-component-in-tag": true`, `"tag-separator": "/"` (tags `arrow/v0.1.0`),
     `"changelog-path": "CHANGELOG.md"` (that is `arrow/CHANGELOG.md`), the same changelog sections.
   - `"separate-pull-requests": true` at the top, see open question 1.
   - `.release-please-manifest.json` is not edited by hand (`CLAUDE.md`): the new component starts
     at `initial-version` 0.1.0 (see To verify).
2. **The arrow module follows the root releases.** A CI step in `build.yml`,
   `GOWORK=off go -C arrow build ./...`, that runs on the release PR of the `arrow` component only
   (its head branch is the release-please branch of the component): a release whose `go.mod` names
   a root release without the API it needs fails there. When it fails, `arrow/go.mod` is bumped to
   the root release that has the API (`go -C arrow get github.com/fclairamb/vortex-go@vX.Y.Z`), which
   needs the root released first. Document the order in `CLAUDE.md`, "Releases": root release
   first, then the bump in `arrow/go.mod`, then the arrow release.
3. **Docs.**
   - `docs/goals.md`: the non-goal line becomes "Arrow in the core module: the adapter is the
     nested module `arrow/`", and "Decisions taken" gets the decisions of #101 (nested module, copy
     first, own tags, same gates, the answers to the open questions of parts 2 and 4).
   - `docs/interface.md`: a section "Arrow" with the reader and writer signatures, the type mapping
     table of part 2, the lifetime rules (records are reference counted and independent of the
     scan), and why the package is a separate module.
   - `README.md`: an "Arrow" section with a short example (read a filtered scan into Arrow records,
     write records into a file), the install line `go get github.com/fclairamb/vortex-go/arrow`, and
     line 187 rewritten. If the root README's example is generated (`readme_test.go`), the Arrow
     example comes from `arrow/example_test.go` the same way, or is plain text checked by a test.
   - `CLAUDE.md`: `arrow/` in the "modules of their own" rule, with its gates (`make arrow-check`)
     and lint (`cd arrow && ~/go/bin/golangci-lint run ./...`).
4. **Benchmark**, `arrow/bench_test.go`: on the file the root benchmarks generate
   (`../.cache/bench/gen16-<rows>.vortex`, `bench_test.go:109-113`; skip when absent), with the same
   projections as `bench/cases.json` (all columns, 3 columns, a filtered scan):
   - `BenchmarkColumnScan`: `File.Scan` touching every value through the column API;
   - `BenchmarkRecordReader`: `NewRecordReader`, every record released;
   - `-benchmem`. Run with `count 6` and `benchstat`, and record in `docs/benchmarks.md` (section
     "Arrow adapter") the time and allocation ratios, the machine and the commit.
   - The decision, in `docs/goals.md` "Decisions taken": the zero-copy follow-up is worth a core API
     when the copy costs more than 25% of the scan time on the 3-column or full scan (threshold
     recommended here, see open question 2); otherwise "not now", with the numbers.
5. **Make targets**: `make arrow-bench` runs the benchmark (not part of `check`).

## Tests

- `release-please-config.json` is valid against its schema (the `$schema` it names), checked once by
  hand with the release-please CLI dry run if available (`npx release-please release-pr --dry-run`),
  result in the PR description.
- The CI step of item 2 runs on a PR branch named like the component's release branch (checked by
  reading the workflow condition; it cannot be tested before the first release PR).
- `go -C arrow test -run '^$' -bench . -benchtime 1x ./...` runs (skips without the file, runs with it).
- The README and `docs/interface.md` examples compile (an `Example` in `arrow/example_test.go`).
- `make check` green.

## To verify

- release-please's behaviour for a package missing from `.release-please-manifest.json`: it should
  start at `initial-version`; if it does not, the first arrow release PR needs the manifest entry,
  which release-please itself adds when the config has `"bootstrap-sha"` or on its first run.
- The tag produced with `component: arrow`, `include-component-in-tag: true`, `tag-separator: "/"`
  is exactly `arrow/v0.1.0` (and not `arrow/arrow-v0.1.0`), and the release PR title format with
  `separate-pull-requests`.
- The name of the release-please branch for the `arrow` component (for the CI condition).

## Resolved open questions

Decisions:

1. Release PRs: `separate-pull-requests: true`. (autopilot: recommended answer)
2. Zero-copy follow-up: opened when the copy adds more than 25% to scan time (3-column or full scan) or allocates more than twice the scan's bytes. (autopilot: recommended answer)

Original questions and trade-offs:

1. **One release PR or one per component.** With two packages, release-please opens one combined
   release PR by default, titled `chore: release main`, instead of today's
   `chore(main): release 0.3.0`.
   *Recommended:* `separate-pull-requests: true`: the root's release PR keeps its current title and
   flow (`/merge-and-release`, autopilot's release PR handling), and the arrow release is decided on
   its own. Trade-off: two release PRs to merge when both moved.
2. **Threshold for the zero-copy follow-up.** *Recommended:* open the follow-up when the copy adds
   more than 25% to the scan time of the 3-column or the full scan, or allocates more than twice the
   scan's bytes. Trade-off: a lower threshold triggers a core API change (handing over a batch's
   buffers) for a small gain.

## Closing the issue

This spec closes #101. The implementing PR body **must** carry a `Closes #101` line so the
squash-merge closes it. The issue was already closed when it was converted to these five specs;
when this spec is archived to `specs/done/`, verify it is closed and, if not, close it by hand:

    gh issue close 101 --comment "Implemented by <PR or commit>; specs: specs/done/2026/12/2026-12-02-0[1-5]-*.md"
