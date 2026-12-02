// Package vortexarrow converts between Vortex and Apache Arrow: the types of a schema, in
// both directions. Import it under its name, the last element of the path being "arrow":
//
//	import vortexarrow "github.com/fclairamb/vortex-go/arrow"
//
// NewRecordReader reads a scan as Arrow records, NewWriter and WriteRecords write Arrow records
// into a Vortex file.
//
// A Vortex type with no Arrow equivalent, and an Arrow type with no Vortex equivalent, is an
// error naming the field, never a silent conversion. The module has no cgo and imports only
// the pure Go packages of arrow-go, not its extensions package.
package vortexarrow

//go:generate sh -c "go doc -all . > api.txt"
