package main

import (
	"encoding/csv"
	"fmt"
	"strings"
	"testing"
)

func TestScanSameOnBothFormats(t *testing.T) {
	pq, vtx := pair(t, makeRecs(2500), 1000)
	for _, c := range []struct{ name, columns, where string }{
		{"everything", "", ""},
		{"projection", "id,name,price", ""},
		{"range on id", "id,name", "id >= 1100 and id < 1130"},
		{"string", "id,name,opt_name", "name = 'n7' and id < 100"},
		{"bool", "id,flag", "flag = true and id < 40"},
		{"decimal", "id,price", "price > 3.5 and price <= 4.0"},
		{"date", "id,day", "day >= '2020-01-05' and day < '2020-01-08'"},
		{"timestamp", "id,ts", "ts >= '2020-09-13T12:26:40Z' and ts < '2020-09-13T12:26:50Z'"},
		{"nullable", "id,opt,opt_f64", "opt != 3 and id < 60"},
		{"floats", "id,f32,f64", "f64 <= 2.5"},
		{"unsigned", "id,u8,u64", "u64 >= 8589934592 and u16 < 5"},
		{"small ints", "id,i8,i16,i32", "i8 > 90 and i16 != 0 and i32 < 0"},
		{"binary", "id,bin", "id < 5"},
		{"filter column not returned", "name", "id = 77"},
		{"nothing matches", "id,name", "id > 100000"},
	} {
		for _, format := range []string{"csv", "json"} {
			t.Run(c.name+"/"+format, func(t *testing.T) {
				args := []string{"scan", "--format", format}
				if c.columns != "" {
					args = append(args, "--columns", c.columns)
				}
				if c.where != "" {
					args = append(args, "--where", c.where)
				}
				a, _, err := govtx(t, append(args, pq)...)
				if err != nil {
					t.Fatal(err)
				}
				b, _, err := govtx(t, append(args, vtx)...)
				if err != nil {
					t.Fatal(err)
				}
				if a != b {
					t.Fatalf("parquet and vortex differ\nparquet: %.300s\nvortex:  %.300s", a, b)
				}
				if c.name == "nothing matches" {
					want := "id,name\n"
					if format == "json" {
						want = ""
					}
					if a != want {
						t.Errorf("output %q, want only the header", a)
					}
				}
			})
		}
	}
}

func TestScanOutput(t *testing.T) {
	pq, vtx := pair(t, makeRecs(30), 10)
	for _, path := range []string{pq, vtx} {
		out, _, err := govtx(t, "scan", "--columns", "id,opt,name,day,ts,price,bin,f32", "--limit", "2", path)
		if err != nil {
			t.Fatal(err)
		}
		want := "id,opt,name,day,ts,price,bin,f32\n" +
			"0,,n0,2019-04-14,2020-09-13T12:26:40Z,0.00,00ff00,0\n" +
			"1,1,n1,2019-04-15,2020-09-13T12:26:41Z,0.25,01ff00,0.125\n"
		if out != want {
			t.Errorf("%s: csv\n%s\nwant\n%s", path, out, want)
		}
		out, _, err = govtx(t, "scan", "--format", "json", "--columns", "id,opt,day,price,bin,flag,name", "--limit", "2", path)
		if err != nil {
			t.Fatal(err)
		}
		want = `{"id":0,"opt":null,"day":"2019-04-14","price":"0.00","bin":"AP8A","flag":true,"name":"n0"}` + "\n" +
			`{"id":1,"opt":1,"day":"2019-04-15","price":"0.25","bin":"Af8A","flag":false,"name":"n1"}` + "\n"
		if out != want {
			t.Errorf("%s: json\n%s\nwant\n%s", path, out, want)
		}
		// --limit stops early, and CSV rows are as many as asked.
		out, _, err = govtx(t, "scan", "--columns", "id", "--limit", "7", path)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(out, "\n"); n != 8 {
			t.Errorf("%s: %d lines, want 8", path, n)
		}
		// Flags may come after the file.
		out2, _, err := govtx(t, "scan", path, "--columns", "id", "--limit", "7")
		if err != nil || out2 != out {
			t.Errorf("%s: flags after the file: %v", path, err)
		}
	}
}

func TestScanErrors(t *testing.T) {
	pq, vtx := pair(t, makeRecs(10), 10)
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown column", []string{"scan", "--columns", "id,zz", vtx}, `unknown column "zz"`},
		{"bad where", []string{"scan", "--where", "id = 'x'", pq}, "position 5"},
		{"or", []string{"scan", "--where", "id = 1 or id = 2", vtx}, "`or` is not supported"},
		{"bad format", []string{"scan", "--format", "xml", vtx}, `unknown format "xml"`},
		{"negative limit", []string{"scan", "--limit", "-1", vtx}, "negative"},
		{"no file", []string{"scan"}, "takes one file"},
		{"two files", []string{"scan", pq, vtx}, "takes one file"},
		{"unknown extension", []string{"scan", "data.csv"}, "unknown format"},
		{"missing file", []string{"scan", "missing.vortex"}, "no such file"},
		{"unknown flag", []string{"scan", "--nope", vtx}, "flag provided but not defined"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := govtx(t, c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// statsOf runs a scan and returns its statistics.
func statsOf(t *testing.T, path string, columns []string, where string) scanStats {
	t.Helper()
	src, err := openSource(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.close()
	spec, err := plan(src, columns, where, 0)
	if err != nil {
		t.Fatal(err)
	}
	st, err := measure(src, spec)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// TestScanSkipsWhatTheFilterRulesOut is the proof that the Parquet read is not naive: the
// rows are sorted on id, so a filter on id keeps one row group and a few pages of it, and the
// bytes read follow.
func TestScanSkipsWhatTheFilterRulesOut(t *testing.T) {
	const n = 300000
	recs := makeRecs(n)
	for i := range recs { // wide rows that do not compress, so that a Vortex file has several big chunks
		recs[i].Name = fmt.Sprintf("%016x%016x", uint64(i)*0x9E3779B97F4A7C15, uint64(i)*0xC2B2AE3D27D4EB4F)
	}
	pq, vtx := pair(t, recs, 50000)
	cols := []string{"id", "name"}
	where := "id >= 133000 and id < 133100"
	for _, path := range []string{pq, vtx} {
		full := statsOf(t, path, cols, "")
		part := statsOf(t, path, cols, where)
		if part.rowsKept != 100 || full.rowsKept != n {
			t.Errorf("%s: kept %d and %d rows", path, part.rowsKept, full.rowsKept)
		}
		if part.bytes >= full.bytes/2 {
			t.Errorf("%s: %d bytes read for the filtered scan, %d for the full one", path, part.bytes, full.bytes)
		}
		if part.rowsRead >= full.rowsRead/2 {
			t.Errorf("%s: %d rows read for the filtered scan, %d for the full one", path, part.rowsRead, full.rowsRead)
		}
		if strings.HasSuffix(path, ".parquet") {
			if part.groups != 6 || part.groupsSkipped != 5 || part.pagesSkipped == 0 || part.pagesSkipped >= part.pages {
				t.Errorf("parquet: %+v", part)
			}
			if full.groupsSkipped != 0 || full.pagesSkipped != 0 {
				t.Errorf("parquet full scan: %+v", full)
			}
		} else if part.chunksSkipped == 0 || part.chunksSkipped >= part.chunks || full.chunksSkipped != 0 {
			t.Errorf("vortex: %+v, full %+v", part, full)
		}
	}
	// The same through the command.
	for _, path := range []string{pq, vtx} {
		_, errOut, err := govtx(t, "scan", "--stats", "--columns", "id", "--where", where, path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(errOut, "bytes read:") || !strings.Contains(errOut, "rows:        ") {
			t.Errorf("stats = %q", errOut)
		}
		if strings.HasSuffix(path, ".parquet") != strings.Contains(errOut, "row groups:") {
			t.Errorf("stats of %s = %q", path, errOut)
		}
	}
}

func TestScanCSVIsValid(t *testing.T) {
	pq, _ := pair(t, makeRecs(50), 25)
	out, _, err := govtx(t, "scan", "--columns", "name,bin,opt_name", pq)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := csv.NewReader(strings.NewReader(out)).ReadAll()
	if err != nil || len(recs) != 51 {
		t.Fatalf("%d records, %v", len(recs), err)
	}
}

func TestHuman(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 3 << 20: "3.0 MiB", 5 << 30: "5.0 GiB"} {
		if got := human(n); got != want {
			t.Errorf("human(%d) = %q, want %q", n, got, want)
		}
	}
}
