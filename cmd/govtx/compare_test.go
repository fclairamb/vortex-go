package main

import (
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	pq, vtx := pair(t, makeRecs(3000), 1000)
	out, _, err := govtx(t, "compare", pq, vtx, "--runs", "1", "--columns", "id,name", "--where", "id < 500")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{pq, vtx, "file size", "scan time (median)", "bytes read (median)", "allocated (median)",
		"rows kept", "500", "b / a", "Measured warm", "median of 1 runs"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	// Flags first, and every column.
	out, _, err = govtx(t, "compare", "--runs", "2", pq, vtx)
	if err != nil || !strings.Contains(out, "median of 2 runs") || !strings.Contains(out, "3000") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestCompareErrors(t *testing.T) {
	pq, vtx := pair(t, makeRecs(200), 100)
	_, otherVtx := pair(t, makeRecs(150), 100)
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"different rows", []string{"compare", pq, otherVtx, "--runs", "1"}, "do not hold the same rows"},
		{"one file", []string{"compare", pq}, "takes two files"},
		{"no run", []string{"compare", pq, vtx, "--runs", "0"}, "at least one run"},
		{"unknown column", []string{"compare", pq, vtx, "--columns", "zz"}, `unknown column "zz"`},
		{"bad where", []string{"compare", pq, vtx, "--where", "id ~ 1"}, "--where"},
		{"missing file", []string{"compare", pq, "missing.vortex"}, "no such file"},
		{"unknown extension", []string{"compare", "x.csv", vtx}, "unknown format"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := govtx(t, c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}
