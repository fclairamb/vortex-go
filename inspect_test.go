package vortex

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/fclairamb/vortex-go/internal/testutil"
)

// manyChunks writes a file of n sorted rows, which the writer cuts into several chunks, with
// a nullable struct and a string column.
func manyChunks(t *testing.T, n int) []byte {
	t.Helper()
	ids := make([]int64, n)
	names := make([]string, n)
	in := make([]int32, n)
	for i := range ids {
		ids[i] = int64(i)
		names[i] = []string{"paris", "lyon", "nantes"}[i%3]
		in[i] = int32(i % 10)
	}
	s := NewSchema(Field{"id", Int64Type()}, Field{"city", Utf8Type()},
		Field{"s", StructOf(Field{"x", Int32Type()}).AsNullable()})
	var buf bytes.Buffer
	w := NewWriter(&buf, s, WriteOptions{})
	if err := w.Write(Of(ids), OfStrings(names), OfStruct(Of(in)).Nulls(make([]bool, n))); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// walk calls fn on every node of the tree.
func walk(n *LayoutNode, fn func(*LayoutNode)) {
	fn(n)
	for _, c := range n.Children {
		walk(c, fn)
	}
}

func TestLayout(t *testing.T) {
	const rows = 400000
	f := reopen(t, manyChunks(t, rows), plain)
	root, err := f.Layout()
	if err != nil {
		t.Fatal(err)
	}
	if root.ID != layoutStruct || root.Rows != rows || root.Name != "" {
		t.Fatalf("root = %+v", root)
	}
	var names []string
	for _, c := range root.Children {
		names = append(names, c.Name)
		if c.Rows != rows {
			t.Errorf("%s has %d rows", c.Name, c.Rows)
		}
	}
	if want := []string{"id", "city", "s"}; !slices.Equal(names, want) {
		t.Fatalf("children = %v, want %v", names, want)
	}
	// The nullable struct holds its validity, then its field.
	var inner []string
	for _, c := range root.Children[2].Children {
		inner = append(inner, c.Name)
	}
	if want := []string{"validity", "x"}; !slices.Equal(inner, want) {
		t.Fatalf("inner children = %v, want %v", inner, want)
	}
	seen := map[string]bool{}
	flats, total := 0, int64(0)
	walk(root, func(n *LayoutNode) {
		seen[n.ID] = true
		if n.ID != layoutFlat {
			if n.Bytes != 0 || n.Offset != 0 || n.Encoding != "" {
				t.Errorf("%s has a segment: %+v", n.ID, n)
			}
			return
		}
		flats++
		total += n.Bytes
		if n.Bytes == 0 || n.Offset == 0 || !strings.Contains(n.Encoding, ".") || len(n.Children) != 0 {
			t.Errorf("flat = %+v", n)
		}
	})
	if !seen[layoutChunked] || !seen[layoutZoned] || flats < 6 || total >= int64(f.size) {
		t.Errorf("layouts %v, %d flats, %d bytes of %d", seen, flats, total, f.size)
	}
	// The zoned layout names its children.
	var zoned *LayoutNode
	walk(root, func(n *LayoutNode) {
		if n.ID == layoutZoned && zoned == nil {
			zoned = n
		}
	})
	if len(zoned.Children) != 2 || zoned.Children[0].Name != "data" || zoned.Children[1].Name != "zones" {
		t.Errorf("zoned = %+v", zoned)
	}
	// The tree is a copy: changing it does not change the next one.
	root.Children[0].ID = "x"
	if again, _ := f.Layout(); again.Children[0].ID == "x" {
		t.Error("Layout shares its tree")
	}
}

func TestLayoutFixtures(t *testing.T) {
	// Every fixture has a tree that can be described.
	for _, path := range corpus(t) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f := reopen(t, raw, plain)
		if _, err := f.Layout(); err != nil {
			t.Errorf("%s: %v", fixtureName(path), err)
		}
	}
}

func TestLayoutReadErrors(t *testing.T) {
	raw := manyChunks(t, 1000)
	f := reopen(t, raw, plain)
	boom := errors.New("boom")
	count := &testutil.FailAt{R: f.r}
	f.r = count
	if _, err := f.Layout(); err != nil {
		t.Fatal(err)
	}
	for n := int64(1); n <= count.Calls(); n++ {
		f.r = &testutil.FailAt{R: count.R, N: n, Err: boom}
		if _, err := f.Layout(); !errors.Is(err, boom) {
			t.Fatalf("call %d: %v", n, err)
		}
	}
}

func TestRootEncodingErrors(t *testing.T) {
	huge := []byte{0xff, 0xff, 0xff, 0x7f}
	garbage := append([]byte("not a flatbuffer"), 16, 0, 0, 0)
	for name, c := range map[string]struct {
		seg  []byte
		want string
	}{
		"too short":  {[]byte{1, 2}, "no flatbuffer length"},
		"too long":   {huge, "flatbuffer of"},
		"no array":   {garbage, "array at offset"},
		"empty tail": {[]byte{0, 0, 0, 0}, "array at offset"},
	} {
		f := &File{r: bytes.NewReader(c.seg)}
		if _, err := f.rootEncoding(0, int64(len(c.seg))); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

func TestScanStats(t *testing.T) {
	const rows = 400000
	f := reopen(t, manyChunks(t, rows), plain)
	run := func(q Query, cols ...string) {
		t.Helper()
		for _, err := range f.Scan(context.Background(), q, cols...) {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	var full ScanStats
	run(Query{Stats: &full}, "id")
	if full.Chunks < 2 || full.ChunksSkipped != 0 || full.RowsRead != rows || full.RowsKept != rows {
		t.Fatalf("full scan: %+v", full)
	}
	// The ids are sorted: the zones rule the chunks before the last ones out.
	filtered := ScanStats{Chunks: 99, RowsRead: 99} // reset by the scan
	run(Query{Filter: Col("id").Ge(rows - 100), Stats: &filtered}, "id")
	if filtered.Chunks != full.Chunks || filtered.ChunksSkipped < 1 || filtered.ChunksSkipped >= filtered.Chunks ||
		filtered.RowsKept != 100 || filtered.RowsRead < 100 || filtered.RowsRead >= rows {
		t.Fatalf("filtered scan: %+v", filtered)
	}
	// A filter that rules out everything reads nothing.
	var none ScanStats
	run(Query{Filter: Col("id").Gt(rows * 2), Stats: &none}, "id")
	if none.ChunksSkipped != none.Chunks || none.RowsRead != 0 || none.RowsKept != 0 {
		t.Fatalf("scan of nothing: %+v", none)
	}
	// Nil Stats is fine, with and without a filter.
	run(Query{}, "id")
	run(Query{Filter: Col("id").Ge(rows - 100)}, "id")
}
