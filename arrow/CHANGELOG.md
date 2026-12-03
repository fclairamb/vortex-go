# Changelog

## 0.1.0 (2026-12-02)

First release of `github.com/fclairamb/vortex-go/arrow`, an Apache Arrow adapter for vortex-go in its own Go module (pure Go, no cgo).

### Features

* **arrow:** convert schemas between Vortex and Arrow in both directions, read a scan as Arrow records (`NewRecordReader`) and write Arrow records into a Vortex file (`NewWriter`, `WriteRecords`); a type with no equivalent on the other side is an error naming the field, never a silent conversion ([#103](https://github.com/fclairamb/vortex-go/issues/103)) ([aed78ba](https://github.com/fclairamb/vortex-go/commit/aed78ba56b08c9483f602900fc88a9f219413b0d))


### Performance Improvements

* **arrow:** Arrow records share the scan's buffers instead of copying them, handed over through `Batch.Keep` ([#108](https://github.com/fclairamb/vortex-go/issues/108)) ([f562b59](https://github.com/fclairamb/vortex-go/commit/f562b5960bbbed227db15de1ecfd652c19115e50))
