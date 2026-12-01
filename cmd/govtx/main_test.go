package main

import (
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	out, _, err := govtx(t, "help")
	if err != nil || !strings.Contains(out, "not the official vx") || !strings.Contains(out, "govtx compare") {
		t.Fatalf("help: %v, %q", err, out)
	}
	for _, args := range [][]string{{}, {"nope"}} {
		_, errOut, err := govtx(t, args...)
		if err == nil || !strings.Contains(errOut, "Usage:") {
			t.Errorf("%v: err = %v, usage = %q", args, err, errOut)
		}
	}
	_, _, err = govtx(t, "scan", "-h")
	if err == nil {
		t.Error("scan -h is not an error exit")
	}
}
