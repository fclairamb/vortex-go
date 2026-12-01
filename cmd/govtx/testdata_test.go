package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/compress/zstd"
)

// rec has a column of every type the command supports, some of them nullable.
type rec struct {
	Opt   *int64   `parquet:"opt,optional"`
	OptS  *string  `parquet:"opt_name,optional"`
	OptF  *float64 `parquet:"opt_f64,optional"`
	Name  string   `parquet:"name"`
	Bin   []byte   `parquet:"bin"`
	ID    int64    `parquet:"id"`
	TS    int64    `parquet:"ts,timestamp(microsecond)"`
	Price int64    `parquet:"price,decimal(2:10)"`
	U64   uint64   `parquet:"u64"`
	F64   float64  `parquet:"f64"`
	I32   int32    `parquet:"i32"`
	Day   int32    `parquet:"day,date"`
	U32   uint32   `parquet:"u32"`
	F32   float32  `parquet:"f32"`
	I16   int16    `parquet:"i16"`
	U16   uint16   `parquet:"u16"`
	I8    int8     `parquet:"i8"`
	U8    uint8    `parquet:"u8"`
	Flag  bool     `parquet:"flag"`
}

// makeRecs makes n rows sorted on id, where every 7th optional value is null.
func makeRecs(n int) []rec {
	out := make([]rec, n)
	for i := range out {
		r := rec{
			ID: int64(i), Name: fmt.Sprintf("n%d", i%13), Bin: []byte{byte(i), 0xff, byte(i >> 8)},
			Flag: i%3 == 0, I8: int8(i%200 - 100), I16: int16(i%60000 - 30000), I32: int32(i) - 1000,
			U8: uint8(i), U16: uint16(i), U32: uint32(i) * 3, U64: uint64(i) << 33,
			F32: float32(i) / 8, F64: float64(i) / 4, Day: int32(18000 + i%400),
			TS: 1_600_000_000_000_000 + int64(i)*1_000_000, Price: int64(i%1000) * 25,
		}
		if i%7 != 0 {
			v, s, f := int64(i%11), fmt.Sprintf("o%d", i%5), float64(i)/3
			r.Opt, r.OptS, r.OptF = &v, &s, &f
		}
		out[i] = r
	}
	return out
}

// writeParquet writes the rows to a Parquet file of row groups of groupRows rows, whose pages
// are small so that the file has many, with page indexes.
func writeParquet(t testing.TB, path string, recs []rec, groupRows int64) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := parquet.NewGenericWriter[rec](f, parquet.MaxRowsPerRowGroup(groupRows), parquet.PageBufferSize(2048),
		parquet.Compression(&zstd.Codec{}))
	if _, err := w.Write(recs); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// pair makes the same rows as a Parquet file and as a Vortex file (converted by govtx).
func pair(t testing.TB, recs []rec, groupRows int64) (pq, vtx string) {
	t.Helper()
	dir := t.TempDir()
	pq, vtx = filepath.Join(dir, "data.parquet"), filepath.Join(dir, "data.vortex")
	writeParquet(t, pq, recs, groupRows)
	var out, errOut bytes.Buffer
	if err := run([]string{"convert", pq, vtx}, &out, &errOut); err != nil {
		t.Fatalf("convert: %v\n%s", err, errOut.String())
	}
	return pq, vtx
}

// govtx runs a command and returns what it printed on stdout and on stderr.
func govtx(t testing.TB, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := run(args, &out, &errOut)
	return out.String(), errOut.String(), err
}
