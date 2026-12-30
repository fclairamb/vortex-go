# Changelog

## [0.5.2](https://github.com/fclairamb/vortex-go/compare/v0.5.1...v0.5.2) (2026-12-30)


### Bug Fixes

* **deps:** update module github.com/parquet-go/parquet-go to v0.34.2 ([#160](https://github.com/fclairamb/vortex-go/issues/160)) ([c8563a7](https://github.com/fclairamb/vortex-go/commit/c8563a7ab3944969e33afc1ea46278d87d6ccc4c))

## [0.5.1](https://github.com/fclairamb/vortex-go/compare/v0.5.0...v0.5.1) (2026-12-28)


### Performance Improvements

* **scan:** `Query.Rows` decodes only the rows it is asked for, on all the threads of the scan: 29 to 45% less time on gen16 and tpch_lineitem ([#155](https://github.com/fclairamb/vortex-go/issues/155)) ([975d87a](https://github.com/fclairamb/vortex-go/commit/975d87abea95cd2d6fb2f37dc6d2f3ade4f7068a))
* **scan:** `Query.Rows` on a local file reads only the bytes of these rows when that saves at least 64 KiB of a segment, for a further 7 to 41% less time; remote files are read as before ([#156](https://github.com/fclairamb/vortex-go/issues/156)) ([fcee205](https://github.com/fclairamb/vortex-go/commit/fcee205f61fb3723a1afe04eee6c47b4f7938667))
* **scan:** full scans decode fewer segments ahead and share them better between the threads: on 4 threads, gen16 takes 13% less time (48% memory-mapped) and tpch_lineitem 17 to 20% ([#158](https://github.com/fclairamb/vortex-go/issues/158)) ([8e12f71](https://github.com/fclairamb/vortex-go/commit/8e12f715a168772a5fc273e9412bbd4659401f6e))
* **writer:** the memory of the encoders and of the row buffers is reused from one write to the next: clickbench_hits is written 21 to 25% faster in `Compact` and a 3-row file 21 to 32% faster, with 25% less memory allocated; up to two seconds after the last `Close`, that memory is still held ([#150](https://github.com/fclairamb/vortex-go/issues/150)) ([935eb1f](https://github.com/fclairamb/vortex-go/commit/935eb1f8233c3ec31de9f582f1762864bcc20c2d))
* **writer:** `Compact` writes are 13 to 32% faster on 4 threads (tpch_lineitem -32%, gen16 -24%), with a Pco encoder that does less work; a few hard columns can take 0.4% more space ([#151](https://github.com/fclairamb/vortex-go/issues/151)) ([f534e74](https://github.com/fclairamb/vortex-go/commit/f534e74307e086f8733bf13d017af02171513c8d))
* **writer:** the checks and statistics made before compression read 8 bytes at a time: uncompressed writes are 18 to 27% faster on 4 threads and 27 to 48% on one, default writes of tpch_lineitem 10 to 16%; finding the smallest of strings that start the same, such as URLs, is slower ([#154](https://github.com/fclairamb/vortex-go/issues/154)) ([c044b85](https://github.com/fclairamb/vortex-go/commit/c044b8533a80689f8714706e8d6d28ba24ad31a1))
* **writer:** integers are bit-packed by words of 64 bits: default writes are 4 to 18% faster (dbbat_narrow -9 to -18%, gen16 -6%), and the bytes written are the same ([#153](https://github.com/fclairamb/vortex-go/issues/153)) ([692a9ee](https://github.com/fclairamb/vortex-go/commit/692a9eee1210ffb73e31977b05294230479e0b0a))
* **writer:** OnPair text is encoded with 21% fewer processor cycles to parse and 30% fewer to train, and the bytes written are the same ([#152](https://github.com/fclairamb/vortex-go/issues/152)) ([72af4f4](https://github.com/fclairamb/vortex-go/commit/72af4f49dc6f94f820c762f75ae40239d7326b28))

## [0.5.0](https://github.com/fclairamb/vortex-go/compare/v0.4.5...v0.5.0) (2026-12-23)


### Features

* `Column.Dict` gives the codes and the values of a column stored as a dictionary, so grouping or comparing strings works once per value instead of once per row (counting the rows per value over 1M strings with 1,000 distinct values: 16-18 ms → 3-4 ms); it works for every type, with a filter and on a kept batch, and `Column.Len` gives the number of values. The idea comes from [LaurieRhodes/vortex-go](https://github.com/LaurieRhodes/vortex-go) ([#146](https://github.com/fclairamb/vortex-go/issues/146)) ([31d8264](https://github.com/fclairamb/vortex-go/commit/31d8264af9443d57b2fb63aa2737019d0333592b))
* **deps:** the library follows the Vortex format 0.99.0: its files are read, including dictionaries with `u32` codes, and the default edition stays `core 2026.08.3` ([#144](https://github.com/fclairamb/vortex-go/issues/144)) ([0b851f9](https://github.com/fclairamb/vortex-go/commit/0b851f91eb567b1529102c96cc9f095b9206f47e))


### Bug Fixes

* **govtx:** `go install github.com/fclairamb/vortex-go/cmd/govtx@latest` compiles again ([#145](https://github.com/fclairamb/vortex-go/issues/145)) ([de28d22](https://github.com/fclairamb/vortex-go/commit/de28d222fa03d7cc23563f7209be35ab224f0a46))
* **bench:** the Rust benchmark decodes its scans on every core: the earlier ratios on several threads flattered vortex-go, and the README has the new ones ([#145](https://github.com/fclairamb/vortex-go/issues/145)) ([de28d22](https://github.com/fclairamb/vortex-go/commit/de28d222fa03d7cc23563f7209be35ab224f0a46))


### Performance Improvements

* **scan:** OnPair strings are decoded faster: full scans of memory-mapped files take 15 to 22% less time on text-heavy tables (gen16, tpch_lineitem), measured on amd64 ([#139](https://github.com/fclairamb/vortex-go/issues/139)) ([dd0691e](https://github.com/fclairamb/vortex-go/commit/dd0691ec5af4fb262954714dafd3eee876772475))
* **writer:** `Compact` writes are 6 to 13% faster (clickbench_hits -13%, tpch_lineitem -9%): the search of the Pco bins starts from 128 bins instead of 256 on small samples ([#136](https://github.com/fclairamb/vortex-go/issues/136)) ([f412abc](https://github.com/fclairamb/vortex-go/commit/f412abcb2c604d8b7c266d77ac04927944deee04))
* **writer:** tpch_lineitem is written faster on several cores (-7% default, -11% compact): the largest waiting chunk is compressed first ([#140](https://github.com/fclairamb/vortex-go/issues/140)) ([bb5d6ea](https://github.com/fclairamb/vortex-go/commit/bb5d6ea260a2337d14a66c432f281a381f797ba7))
* **writer:** default writes are 3 to 8% faster on tables with decimals or OnPair text (tpch_lineitem -8%), whose integers are read by words instead of byte by byte ([#142](https://github.com/fclairamb/vortex-go/issues/142)) ([2f19244](https://github.com/fclairamb/vortex-go/commit/2f19244d1d01ad17d854f9b58364b18805eb75a7))
* **writer:** tables with uuid columns are written 3 to 6% faster (dbbat_narrow -6%): the dictionary of a byte column no longer needs a hash table ([#141](https://github.com/fclairamb/vortex-go/issues/141)) ([5498e0e](https://github.com/fclairamb/vortex-go/commit/5498e0e34517dd72f3ee7ca765c650392b3fa8cf))

## [0.4.5](https://github.com/fclairamb/vortex-go/compare/v0.4.4...v0.4.5) (2026-12-18)


### Performance Improvements

* **writer:** tables with uuid columns are written up to 40% faster on several cores (dbbat_narrow -40% default, -27% compact): the bytes of a chunk of uuids are now compressed in parallel with the other waiting chunks instead of one column after the other at write time, and the files are byte-identical ([#130](https://github.com/fclairamb/vortex-go/issues/130)) ([72f7f76](https://github.com/fclairamb/vortex-go/commit/72f7f76073567b2e2cd09815e10e9409eaccdab0))

## [0.4.4](https://github.com/fclairamb/vortex-go/compare/v0.4.3...v0.4.4) (2026-12-18)


### Performance Improvements

* **writer:** writes are up to 31% faster on several cores (tpch_lineitem -31% default, -29% compact; `WriteRows` -14%): full chunks now wait for the next `Write` and are compressed four at a time instead of one by one, for up to 3 more chunks held in memory between two writes (peak heap 35 → 43 MB); rows reach the `io.Writer` when a few chunks are full rather than at each one, and the files read back the same ([#127](https://github.com/fclairamb/vortex-go/issues/127)) ([023e98f](https://github.com/fclairamb/vortex-go/commit/023e98f10c74a658aef4bc157c5d9bb10339532f))

## [0.4.3](https://github.com/fclairamb/vortex-go/compare/v0.4.2...v0.4.3) (2026-12-18)


### Performance Improvements

* writes are up to 27% faster (dbbat_wide -27%, clickbench_hits -16%, tpch_lineitem -8%): the OnPair string encoder finds the longest token in 1.3 lookups instead of 3.7, from three tables keyed on the first 8, 4 and 2 bytes; the files written are byte-identical ([#126](https://github.com/fclairamb/vortex-go/issues/126)) ([4a2777f](https://github.com/fclairamb/vortex-go/commit/4a2777f18a4a4d1650e335946f59ec261bd21aa0))


### Bug Fixes

* **deps:** follow the Vortex format v0.98.0 (files written by vortex-data 0.98.0 are read and checked against its fixtures), and update parquet-go to v0.34.0 and klauspost/compress to v1.21.0 ([#125](https://github.com/fclairamb/vortex-go/issues/125), [#124](https://github.com/fclairamb/vortex-go/issues/124), [#122](https://github.com/fclairamb/vortex-go/issues/122)) ([bf77eeb](https://github.com/fclairamb/vortex-go/commit/bf77eebb408a4f5214f3838b5b75fd807e45780f), [f1d1e59](https://github.com/fclairamb/vortex-go/commit/f1d1e590d8e4586697dbde08230dcb1e2cdb8ca8), [1c26418](https://github.com/fclairamb/vortex-go/commit/1c264185e038ba50342178e1f39384265730629f))

## [0.4.2](https://github.com/fclairamb/vortex-go/compare/v0.4.1...v0.4.2) (2026-12-10)


### Performance Improvements

* scans are 5 to 26% faster: each row of a FastLanes bit-packed block is unpacked by an unrolled function, with no loop index spilled to the stack, so a block of 1024 values takes about 40% less time ([#118](https://github.com/fclairamb/vortex-go/issues/118)) ([a476843](https://github.com/fclairamb/vortex-go/commit/a47684346165ad25c3074a9643489b0eff025f81))


### Bug Fixes

* **deps:** follow the Vortex format v0.97.0 (on a nullable array, the ALP encoder now picks its exponents from the valid rows only and fills null slots like upstream) and update parquet-go to v0.33.1 ([#115](https://github.com/fclairamb/vortex-go/issues/115), [#114](https://github.com/fclairamb/vortex-go/issues/114)) ([4f72684](https://github.com/fclairamb/vortex-go/commit/4f726843d1ae09ef0d83fc37a1187eb714b9838d), [de46612](https://github.com/fclairamb/vortex-go/commit/de466127e4e2e1be442dbbf15b107bab3d1a3aec))

## [0.4.1](https://github.com/fclairamb/vortex-go/compare/v0.4.0...v0.4.1) (2026-12-02)


### Performance Improvements

* **arrow:** Arrow records are built without copying most buffers: the new `Batch.Keep()` keeps a batch's memory (and the file mapping) alive past the loop until its `release` is called, and `Column` gains bulk read-only accessors (`Validity`, `Bits`, `Ranges`, `FixedBytes`); a full scan to Arrow goes from 3.57x to 1.38x the time of a plain column scan ([#108](https://github.com/fclairamb/vortex-go/issues/108)) ([f562b59](https://github.com/fclairamb/vortex-go/commit/f562b5960bbbed227db15de1ecfd652c19115e50))

## [0.4.0](https://github.com/fclairamb/vortex-go/compare/v0.3.0...v0.4.0) (2026-12-02)


### Features

* **arrow:** read Vortex files as Apache Arrow records and write any Arrow `RecordReader` to Vortex, with filters and projections, in the new `github.com/fclairamb/vortex-go/arrow` module (package `vortexarrow`), so the core module keeps no Arrow dependency; the core gains raw accessors for decimals, `f16` and variant columns ([#103](https://github.com/fclairamb/vortex-go/issues/103)) ([aed78ba](https://github.com/fclairamb/vortex-go/commit/aed78ba56b08c9483f602900fc88a9f219413b0d))


### Performance Improvements

* filters are up to 10x faster: each term of an `And` now runs on the rows the previous ones kept, and comparisons on `f32` / `f64` columns get the same fast path as integers (a 1% selective filter on 10 M rows: 117 ms → 12 ms) ([#102](https://github.com/fclairamb/vortex-go/issues/102)) ([70d5fb0](https://github.com/fclairamb/vortex-go/commit/70d5fb0fb48ef506967c3708b2079d00710e8909))

## [0.3.0](https://github.com/fclairamb/vortex-go/compare/v0.2.1...v0.3.0) (2026-12-01)


### Features

* **govtx:** command line tool to inspect, convert, scan and compare Vortex and Parquet files ([#97](https://github.com/fclairamb/vortex-go/issues/97)) ([ffa2326](https://github.com/fclairamb/vortex-go/commit/ffa2326c6d579a1c5a67d8a44a217831823319ab))

## [0.2.1](https://github.com/fclairamb/vortex-go/compare/v0.2.0...v0.2.1) (2026-11-28)


### Performance Improvements

* **open:** opening a file reads the layout tree in blocks, with 96 % fewer allocations ([#90](https://github.com/fclairamb/vortex-go/issues/90)) ([be3b09d](https://github.com/fclairamb/vortex-go/commit/be3b09d975ddbdc7cea8ef8f4051fda7f0b278ea))
* **scan:** OnPair strings decode faster: one word read per token gives its offset and its length ([#91](https://github.com/fclairamb/vortex-go/issues/91)) ([f76cb45](https://github.com/fclairamb/vortex-go/commit/f76cb451ca30a058413500a3456ae6303993a03f))
* **scan:** the rows of a part of a segment are listed once, in the memory of the batch ([#92](https://github.com/fclairamb/vortex-go/issues/92)) ([35b1b59](https://github.com/fclairamb/vortex-go/commit/35b1b5983346823d63f93a2e1c2290b114581f12))
* **writer:** the statistics and the histogram of byte columns count four bytes at a time ([#93](https://github.com/fclairamb/vortex-go/issues/93)) ([3fcb10c](https://github.com/fclairamb/vortex-go/commit/3fcb10cc1ec33ed34f9a6abb70191dc9c9cffcad))


### Bug Fixes

* **ci:** the benchmark module now references v0.2.0, and its `go.mod` no longer triggers a release loop ([#86](https://github.com/fclairamb/vortex-go/issues/86), [#88](https://github.com/fclairamb/vortex-go/issues/88)) ([01e5296](https://github.com/fclairamb/vortex-go/commit/01e5296), [cfd1434](https://github.com/fclairamb/vortex-go/commit/cfd14346cbede81eaa6736d9aee6817e26db1d41))

## [0.2.0](https://github.com/fclairamb/vortex-go/compare/v0.1.3...v0.2.0) (2026-11-26)


### Features

* files carry user-defined metadata ([#71](https://github.com/fclairamb/vortex-go/issues/71)) ([cbdc2ac](https://github.com/fclairamb/vortex-go/commit/cbdc2ac3bf622b901e603f99ee5f847c213e1f35))


### Performance Improvements

* **scan:** OnPair strings are decoded in one pass, and a range of rows reads only its codes ([#81](https://github.com/fclairamb/vortex-go/issues/81)) ([e2a18df](https://github.com/fclairamb/vortex-go/commit/e2a18df9cc7dc266cc20579460c7f0b9f233333f))
* **scan:** a filter scan reuses its small buffers, nodes and arrays, and gives the memory of its last batch back when the loop ends ([#66](https://github.com/fclairamb/vortex-go/issues/66), [#72](https://github.com/fclairamb/vortex-go/issues/72)) ([6adca93](https://github.com/fclairamb/vortex-go/commit/6adca933a71395a30b4783040c72050e19d5af46), [edbf7b3](https://github.com/fclairamb/vortex-go/commit/edbf7b36dcf4d75cf252d0303983605a9c1e3098))
* **writer:** a small file is no bigger than its Parquet twin ([#70](https://github.com/fclairamb/vortex-go/issues/70)) ([9a97476](https://github.com/fclairamb/vortex-go/commit/9a9747603f6611cecce6ef3d2119974a313b4c44))
* **writer:** a dictionary of numbers compares words, and the statistics of integers without nulls take one comparison per row ([#82](https://github.com/fclairamb/vortex-go/issues/82)) ([0308f7e](https://github.com/fclairamb/vortex-go/commit/0308f7e66668685c307219c3763253fde08ac95d))


### Bug Fixes

* **deps:** the module's own reference moves to v0.1.3; the lone vortex 0.94 cargo bumps were reverted and Renovate no longer proposes them ([#69](https://github.com/fclairamb/vortex-go/issues/69), [#75](https://github.com/fclairamb/vortex-go/issues/75)) ([fd2f884](https://github.com/fclairamb/vortex-go/commit/fd2f88435f4b255b4a75ac72f30ceb513c8dd290), [6b7fceb](https://github.com/fclairamb/vortex-go/commit/6b7fceb181c9ca0d765aeee7eaad7be1b9768894))

## [0.1.3](https://github.com/fclairamb/vortex-go/compare/v0.1.2...v0.1.3) (2026-11-22)


### Performance Improvements

* **writer:** faster, leaner writes: strings are no longer copied, decimals are held at their own width ([#60](https://github.com/fclairamb/vortex-go/issues/60)) ([2152598](https://github.com/fclairamb/vortex-go/commit/21525989b7d9b4f07561bb6a1253f1f6d37e4039)), and dictionary encoding looks its codes up in a dedicated table instead of a Go map ([#63](https://github.com/fclairamb/vortex-go/issues/63)) ([e070039](https://github.com/fclairamb/vortex-go/commit/e070039e56b3ad13592d7514fcb5a82d9096bb6c))
* **scan:** faster decoding: FastLanes rows no longer need a division, and the FoR, zigzag and ALP loops run without bounds checks ([#61](https://github.com/fclairamb/vortex-go/issues/61)) ([d776078](https://github.com/fclairamb/vortex-go/commit/d7760787221f31b943e6b888eb3afca6d533c5ed))


### Miscellaneous

* **deps:** the benchmark module now depends on vortex-go v0.1.2 ([#64](https://github.com/fclairamb/vortex-go/issues/64)) ([3ff7afb](https://github.com/fclairamb/vortex-go/commit/3ff7afb199c229a3224f7cfcbed0fe1fd08ee54d))

## [0.1.2](https://github.com/fclairamb/vortex-go/compare/v0.1.1...v0.1.2) (2026-11-22)


### Performance Improvements

* **writer:** smaller files under `Compact`: uuid columns are now compressed and single-zone zone-map tables are dropped, bringing the dbbat archive to parquet-go's size or below ([#57](https://github.com/fclairamb/vortex-go/issues/57)) ([26ce7b1](https://github.com/fclairamb/vortex-go/commit/26ce7b1c2e6caf5b5351ddc43e115cd4b0b51ac2))


### Miscellaneous

* **deps:** the benchmark module now depends on vortex-go v0.1.1 ([#59](https://github.com/fclairamb/vortex-go/issues/59)) ([debb723](https://github.com/fclairamb/vortex-go/commit/debb723226d640988fe7c8fbe0054d9917977a5a))

## [0.1.1](https://github.com/fclairamb/vortex-go/compare/v0.1.0...v0.1.1) (2026-11-22)


Faster scans and a faster writer, on the same format.


### Performance Improvements

* **Scan**: decoding does less work per row
  * a FoR over bit-packed integers adds its reference as the blocks are unpacked ([#50](https://github.com/fclairamb/vortex-go/issues/50)) ([bc6720a](https://github.com/fclairamb/vortex-go/commit/bc6720aa8c491de4f8e74f4e4dbfb088873d22d3))
  * FSST makes the ranges of its rows in one pass, checks 8 codes at once ([#47](https://github.com/fclairamb/vortex-go/issues/47)) ([f3b3534](https://github.com/fclairamb/vortex-go/commit/f3b3534d3816d710ec0c010a351fbfb0f2542b77)), and checks the offsets and lengths of its rows with no branch per row ([#56](https://github.com/fclairamb/vortex-go/issues/56)) ([bc792df](https://github.com/fclairamb/vortex-go/commit/bc792dff3014786c6aeb1063928e36ec6987a8af))
  * a node of an array allocates nothing for its children, and nodes are allocated 16 at a time ([#52](https://github.com/fclairamb/vortex-go/issues/52)) ([b7add87](https://github.com/fclairamb/vortex-go/commit/b7add877047299a1f2b8182b3a00773029b264dd))
* **Writer**: integers skip the encodings their reference rules out, and the trials only measure instead of encoding ([#54](https://github.com/fclairamb/vortex-go/issues/54)) ([554318c](https://github.com/fclairamb/vortex-go/commit/554318c928be18b929a7b4eac023cd2cd1a950d9))


### Bug Fixes

* **deps:** the benchmarks module uses vortex-go v0.1.0 ([#55](https://github.com/fclairamb/vortex-go/issues/55)) ([aefa112](https://github.com/fclairamb/vortex-go/commit/aefa112b486dd2567734af011edfaf491669132e))

## 0.1.0 (2026-11-22)

First release: a pure-Go reader and writer for the Vortex columnar format, benchmarked against the Rust reference.


### Features

* **Reader**: open, scan, filter and decode into `Rows[T]`, with every encoding of the edition ([#9](https://github.com/fclairamb/vortex-go/issues/9)) ([455c769](https://github.com/fclairamb/vortex-go/commit/455c7692f64b506ef9ebd3af158699b0e1ff6558)); `OpenMapped` reads a local file in place ([#31](https://github.com/fclairamb/vortex-go/issues/31)) ([7a85ff8](https://github.com/fclairamb/vortex-go/commit/7a85ff8b2581de6a9df51e370de55dcbcfea55cc))
* **Writer**: `NewWriter`, `RowWriter[T]` and every encoder, with a compressor within 10% of the reference ([#10](https://github.com/fclairamb/vortex-go/issues/10)) ([3c7da41](https://github.com/fclairamb/vortex-go/commit/3c7da41625d6deb2022a8d81b68e47dc13fe3b9b)); masked, list, varbin, bytebool, chunked and Variant arrays, older editions, OnPair and Pco encoders ([#15](https://github.com/fclairamb/vortex-go/issues/15)) ([d5cb350](https://github.com/fclairamb/vortex-go/commit/d5cb3501116faa1cebc5d787eb3bfb709683eb55))
* **Benchmarks**: history next to the Rust reference, a GitHub Pages site and README badges ([#12](https://github.com/fclairamb/vortex-go/issues/12)) ([eb4687b](https://github.com/fclairamb/vortex-go/commit/eb4687bba0a591d184f43e8d41083e96b8588adf)); the site compares with parquet-go, on its own page, every read measured with and without a mapped file ([#34](https://github.com/fclairamb/vortex-go/issues/34)) ([b2317c4](https://github.com/fclairamb/vortex-go/commit/b2317c4f56547094eaeaf3f91015415b7037e4d5)) ([#36](https://github.com/fclairamb/vortex-go/issues/36)) ([114b98a](https://github.com/fclairamb/vortex-go/commit/114b98a2d175b3c27d1b0f8311cdf10cea6e3dab)); one benchmark comment per PR, with interleaved runs and tables ([#18](https://github.com/fclairamb/vortex-go/issues/18)) ([068c961](https://github.com/fclairamb/vortex-go/commit/068c961091bd30af49fa60b5d103e0986913a629))


### Performance Improvements

* **Scan**: 3 to 10 times faster, on par with the Rust reader on the generated file ([#21](https://github.com/fclairamb/vortex-go/issues/21)) ([c4d49e6](https://github.com/fclairamb/vortex-go/commit/c4d49e66f08408f740cad1b362c6eaf06f234a2c))
  * a filter that keeps few rows, or a scan of part of a segment, decodes only those rows ([#23](https://github.com/fclairamb/vortex-go/issues/23)) ([93a380d](https://github.com/fclairamb/vortex-go/commit/93a380deb293837e44ca7898cc0580e756c970df)) ([#24](https://github.com/fclairamb/vortex-go/issues/24)) ([4d51323](https://github.com/fclairamb/vortex-go/commit/4d5132360b4a6354e8fe0125cc47928b4c54142c))
  * a filter on an integer column is one branchless comparison per row ([#49](https://github.com/fclairamb/vortex-go/issues/49)) ([b5864d5](https://github.com/fclairamb/vortex-go/commit/b5864d55808f02ae1ef70705ca7eab0ad43c58dd))
  * FSST in one pass, FastLanes 8 bytes at a time, dictionary validity with no per-row test ([#33](https://github.com/fclairamb/vortex-go/issues/33)) ([d140a98](https://github.com/fclairamb/vortex-go/commit/d140a98687d5a1a80d86e1aaceecc1f64c61b966)); a dictionary checks its codes once and builds a row in one lookup ([#46](https://github.com/fclairamb/vortex-go/issues/46)) ([56dac6f](https://github.com/fclairamb/vortex-go/commit/56dac6f9dcfc9b0f525c865971dedfe704be2b0f))
  * a scan reuses the memory of the previous one ([#32](https://github.com/fclairamb/vortex-go/issues/32)) ([b0d9e2b](https://github.com/fclairamb/vortex-go/commit/b0d9e2bd160a021915346e3c227ace746606f718)); a small file allocates only a quarter more than it decodes ([#48](https://github.com/fclairamb/vortex-go/issues/48)) ([b0a5d63](https://github.com/fclairamb/vortex-go/commit/b0a5d631a08b12827512355d937eaee787cdae00))
  * `Rows`: the strings of a field share one block per batch ([#42](https://github.com/fclairamb/vortex-go/issues/42)) ([805b2d7](https://github.com/fclairamb/vortex-go/commit/805b2d70b6ca7091ecdc04e9c2fcc5ca00c4213e))
* **Writer**: columns and chunks are compressed on every core, writes stay in order, and `WriteOptions.Buffer` bounds the memory ([#22](https://github.com/fclairamb/vortex-go/issues/22)) ([621568b](https://github.com/fclairamb/vortex-go/commit/621568b6e5c955a40d039fdcab7998f67950aae1)) ([#29](https://github.com/fclairamb/vortex-go/issues/29)) ([48b7e49](https://github.com/fclairamb/vortex-go/commit/48b7e499f54a5f64631c3950801be74d05bd3aa1)) ([#41](https://github.com/fclairamb/vortex-go/issues/41)) ([76457bb](https://github.com/fclairamb/vortex-go/commit/76457bbd141b00a585652af1bff16fb5f21f20fc))
  * Pco codes a chunk 2 to 4 times faster ([#38](https://github.com/fclairamb/vortex-go/issues/38)) ([5ac8183](https://github.com/fclairamb/vortex-go/commit/5ac8183927fcca100707a942e2338fb44becf8f5))
  * small files, numeric dictionaries and sized reserves ([#30](https://github.com/fclairamb/vortex-go/issues/30)) ([3c55217](https://github.com/fclairamb/vortex-go/commit/3c552179bd3cbe8209e12e5a1aadf5e49e632eed)); strings skip the dictionary the reference skips, and the probe stops early ([#43](https://github.com/fclairamb/vortex-go/issues/43)) ([e6d29f5](https://github.com/fclairamb/vortex-go/commit/e6d29f51f24fa2604593dfb3891a56cf898c084d))
  * encoders keep their memory and share their trainings ([#44](https://github.com/fclairamb/vortex-go/issues/44)) ([89b4ea7](https://github.com/fclairamb/vortex-go/commit/89b4ea77ae9b6ee9e059349b3f798d7219375e51)); zstd buffers are no longer zeroed before being written ([#37](https://github.com/fclairamb/vortex-go/issues/37)) ([4dd8729](https://github.com/fclairamb/vortex-go/commit/4dd87295b9ccf60cdcb65a094e1a818d8a705a61))


### Bug Fixes

* **bench:** a 1-thread run really uses 1 thread, and PRs are compared on TPC-H and ClickBench ([#45](https://github.com/fclairamb/vortex-go/issues/45)) ([a58ce9a](https://github.com/fclairamb/vortex-go/commit/a58ce9ab5c79a00f5d6c306d93beca209df481c7)); the `Rows` harness no longer allocates a row per row ([#40](https://github.com/fclairamb/vortex-go/issues/40)) ([9c9c15a](https://github.com/fclairamb/vortex-go/commit/9c9c15a1e95970ce7a53d68ec2c62201a4ee219c))
* **deps:** arrow-rs back to 59 in variantjson, the version vortex 0.93 uses ([#25](https://github.com/fclairamb/vortex-go/issues/25)) ([1f4b635](https://github.com/fclairamb/vortex-go/commit/1f4b6350524068f0cee7ef60ed5e35acd95f6b64)) (after a bump to v60 ([#20](https://github.com/fclairamb/vortex-go/issues/20)) ([27b29bb](https://github.com/fclairamb/vortex-go/commit/27b29bbadadb8d1d6333ad7ab17d8662c81bdbee))); klauspost/compress 1.20.5 ([#16](https://github.com/fclairamb/vortex-go/issues/16)) ([59ed085](https://github.com/fclairamb/vortex-go/commit/59ed085d529d7e316aa6aab8a7776f11482dd702)); renovate group names without "(major)" ([#7](https://github.com/fclairamb/vortex-go/issues/7)) ([8e187b2](https://github.com/fclairamb/vortex-go/commit/8e187b2a14904e89e3a696cc40718026c5030444))
