package vortexarrow_test

import (
	"os"
	"strings"
	"testing"
)

// block returns the lines of s between the begin and end markers, trimmed, without blanks.
func block(t *testing.T, s, begin, end string) []string {
	t.Helper()
	_, rest, ok := strings.Cut(s, begin)
	if !ok {
		t.Fatalf("marker %q not found", begin)
	}
	body, _, ok := strings.Cut(rest, end)
	if !ok {
		t.Fatalf("marker %q not found", end)
	}
	var lines []string
	for l := range strings.SplitSeq(body, "\n") {
		if l = strings.TrimSpace(l); l != "" && l != "```go" && l != "```" {
			lines = append(lines, l)
		}
	}
	return lines
}

// TestReadmeExample checks that the Arrow example of the README, which cannot be compiled where
// it is, is the compiled one of example_test.go, except that its `&out` is `out`.
func TestReadmeExample(t *testing.T) {
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("example_test.go")
	if err != nil {
		t.Fatal(err)
	}
	want := block(t, string(src), "// example:begin", "// example:end")
	got := block(t, string(readme), "<!-- arrow-example:begin -->", "<!-- arrow-example:end -->")
	for i := range want {
		want[i] = strings.ReplaceAll(want[i], "&out", "out")
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the README example is not the one of example_test.go:\n%s\n---\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
