package main

import (
	"os"
	"strings"
	"testing"

	vortex "github.com/fclairamb/vortex-go"
)

func TestInfo(t *testing.T) {
	recs := makeRecs(300000)
	for i := range recs {
		recs[i].Name = strings.Repeat("x", 60) + recs[i].Name
	}
	_, vtx := pair(t, recs, 100000)
	for _, name := range []string{"info", "inspect"} {
		out, _, err := govtx(t, name, vtx)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"rows:  300000", "schema:", "opt                      i64 (nullable)", "name                     utf8", "price", "day",
			"layout:", "vortex.struct rows=300000", "id: vortex.", "encoding=", "metadata:", "none",
			"columns (bytes of the segments):", "(footer and the rest)", "more nodes",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: no %q in\n%.1500s", name, want, out)
			}
		}
		for _, col := range []string{"opt", "opt_name", "opt_f64", "name", "bin", "id", "ts", "price", "u64", "f64", "i32", "day", "u32", "f32", "i16", "u16", "i8", "u8", "flag"} {
			if !strings.Contains(out, "\n  "+col+" ") {
				t.Errorf("%s: column %s is not listed", name, col)
			}
		}
		if !strings.Contains(out, "fastlanes.bitpacked") && !strings.Contains(out, "vortex.") {
			t.Errorf("no encoding in %.800s", out)
		}
	}
	// --max-children 0 shows every node.
	out, _, err := govtx(t, "info", "--max-children", "0", vtx)
	if err != nil || strings.Contains(out, "more nodes") {
		t.Errorf("max-children 0: %v, more nodes in the output: %v", err, strings.Contains(out, "more nodes"))
	}
}

func TestInfoMetadata(t *testing.T) {
	path := t.TempDir() + "/meta.vortex"
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := vortex.NewWriter(f, vortex.NewSchema(vortex.Field{Name: "x", Type: vortex.Int32Type().AsNullable()}),
		vortex.WriteOptions{Metadata: map[string][]byte{"origin": []byte("a test")}})
	if err := w.Write(vortex.Of([]int32{1, 2})); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	out, _, err := govtx(t, "info", path)
	if err != nil || !strings.Contains(out, "origin (6 bytes)") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestInfoErrors(t *testing.T) {
	pq, vtx := pair(t, makeRecs(5), 10)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"info", pq}, "not a Vortex file"},
		{[]string{"info", "missing.vortex"}, "no such file"},
		{[]string{"info"}, "takes one file"},
		{[]string{"info", vtx, vtx}, "takes one file"},
	} {
		_, _, err := govtx(t, c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: err = %v, want %q", c.args, err, c.want)
		}
	}
}
