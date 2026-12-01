package vortex

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/fclairamb/vortex-go/internal/array"
	"github.com/fclairamb/vortex-go/internal/edition"
	"github.com/fclairamb/vortex-go/internal/testutil"
)

// pending lists what the corpus harness cannot check yet, each with the identifier it waits
// for. A key is a fixture ("alp"), or a fixture and a column ("struct_nested/inner.b"); the
// value must appear in the error. A fixture with an entry fails as a whole when the scan
// itself fails with that identifier. An entry that no error matches makes the test fail: the
// list can only shrink.
var pending = map[string]string{}

// fixtureName is the key of a fixture in pending.
func fixtureName(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".vortex")
}

// acc accumulates the canonical hash and the null count of one column path.
type acc struct {
	h       *testutil.Hasher
	nulls   int64
	skipped bool // a field of it is pending: its hash cannot be checked
}

// hashRow adds row i of c to h. It returns false when c holds a pending field.
func hashRow(h *testutil.Hasher, c *Column, i int) bool {
	if c.arr.Skipped != nil {
		return false
	}
	if c.Null(i) {
		h.Null()
		return true
	}
	h.Valid()
	switch c.arr.Type.Kind {
	case array.Bool:
		h.Bool(c.Bool(i))
	case array.Prim:
		w := c.arr.Type.PType.Width()
		h.Raw(c.arr.Data[i*w : (i+1)*w])
	case array.FixedSizeList:
		if c.typ.kind == UUID {
			h.Raw(c.Bytes(i))
			return true
		}
		return hashList(h, c, i)
	case array.Struct:
		for k := range c.arr.Fields {
			if !hashRow(h, c.Field(k), i) {
				return false
			}
		}
	case array.Utf8, array.Binary:
		b := c.Bytes(i)
		h.Len(len(b))
		h.Raw(b)
	case array.Decimal:
		b := c.Decimal(i).le()
		h.Raw(b[:decimalHashBytes(c.typ.Precision())])
	case array.List, array.Map:
		return hashList(h, c, i)
	case array.Variant:
		hashVariant(h, c, i)
	}
	return true
}

// hashVariant hashes the canonical JSON of row i of a Variant column like a string. A value
// that cannot be decoded hashes its error, which the oracle's hash will not match.
func hashVariant(h *testutil.Hasher, c *Column, i int) {
	v, err := c.Variant(i)
	text := ""
	if err == nil {
		text, err = testutil.CanonicalJSON(v)
	}
	if err != nil {
		text = "error: " + err.Error()
	}
	h.Len(len(text))
	h.Raw([]byte(text))
}

// decimalHashBytes is the size of a decimal in the hash: 16 bytes up to precision 38.
func decimalHashBytes(precision int) int {
	if precision <= 38 {
		return 16
	}
	return 32
}

// hashList hashes row i of a list, a fixed-size list or a map: each element is a row.
func hashList(h *testutil.Hasher, c *Column, i int) bool {
	start, end := c.List(i)
	if c.typ.kind != FixedSizeList {
		h.Len(end - start)
	}
	elems := c.Elems()
	for j := start; j < end; j++ {
		if !hashRow(h, elems, j) {
			return false
		}
	}
	return true
}

// addPath adds the n rows of a column to its path and, for a struct, to its fields' paths,
// where a row is null when a parent is.
func addPath(accs map[string]*acc, path string, c *Column, n int, parentNull func(int) bool) {
	a := accs[path]
	if c.arr.Skipped != nil {
		a.skipped = true
		return
	}
	for i := range n {
		switch {
		case parentNull(i):
			a.h.Null()
			a.nulls++
		case !hashRow(a.h, c, i):
			a.skipped = true
		case c.Null(i):
			a.nulls++
		}
	}
	if c.arr.Type.Kind != array.Struct {
		return
	}
	for k, f := range c.typ.fields {
		child := path + "." + f.Name
		addPath(accs, child, c.Field(k), n, func(i int) bool { return parentNull(i) || c.Null(i) })
	}
	for k := range c.typ.fields {
		if accs[path+"."+c.typ.fields[k].Name].skipped {
			a.skipped = true
		}
	}
}

// checkFixture scans the fixture and compares it with the oracle, with batches of batchRows:
// the schema, the rows of each column, and the array encodings the reference met. It records
// in hit the pending entries it used.
func checkFixture(path string, batchRows int, hit map[string]bool) error {
	exp, err := testutil.LoadExpected(path + ".expected.json")
	if err != nil {
		return err
	}
	f, err := OpenFile(path)
	if err != nil {
		return err
	}
	defer f.Close()
	want, err := typeFromExpected(&exp.Schema)
	if err != nil {
		return err
	}
	if !f.Schema().root.Equal(want) {
		return fmt.Errorf("schema %s, want %s", f.Schema(), want)
	}
	var mu sync.Mutex
	met := map[string]bool{}
	edition.Observe(func(kind, id string) {
		if kind == edition.KindArray || kind == edition.KindLayout {
			mu.Lock()
			met[id] = true
			mu.Unlock()
		}
	})
	defer edition.Observe(nil)
	name := fixtureName(path)
	opt := scanOptions{batchRows: batchRows, array: array.Options{
		Tolerate: func(col string, err error) bool {
			for _, key := range []string{name, name + "/" + col} {
				if id, ok := pending[key]; ok && strings.Contains(err.Error(), id) {
					hit[key] = true
					return true
				}
			}
			return false
		},
	}}
	accs := map[string]*acc{}
	for _, p := range exp.Schema.Paths("") {
		accs[p] = &acc{h: testutil.NewHasher()}
	}
	var rows int64
	for b, err := range f.scan(context.Background(), &opt) {
		if err != nil {
			if id, ok := pending[name]; ok && strings.Contains(err.Error(), id) {
				hit[name] = true
				return nil
			}
			return err
		}
		rows += int64(b.Len())
		if b.Len() > batchRows {
			return fmt.Errorf("a batch of %d rows, at most %d", b.Len(), batchRows)
		}
		for k, fld := range f.Schema().Fields() {
			addPath(accs, fld.Name, b.Col(k), b.Len(), func(int) bool { return false })
		}
	}
	if err := compare(exp, accs, rows); err != nil {
		return err
	}
	if ids := unmet(exp, met); len(ids) > 0 {
		return fmt.Errorf("encodings %v: the reference met them, our reader did not", ids)
	}
	return nil
}

// unmet lists the encodings of the oracle that our reader did not meet, as an array or a
// layout. The oracle reads them from the reference's array after the scan, so:
//   - "x.v2" is the in-memory array the reference builds from "x" or "x.v2" in the file
//     (fastlanes.bitpacked, fastlanes.for, vortex.decimal_byte_parts);
//   - struct, chunked and dict arrays may come from layouts of the same name;
//   - an identifier outside the edition (vortex.shared, vortex.widen) is never written;
//   - primitive and constant are what a reader may build while it decodes: the reference
//     readers of 0.64 to 0.88 list vortex.primitive for tpch_orders.compact, those of 0.87
//     and 0.88 vortex.constant for `for`, and neither file holds such a node;
//   - a file without rows has nothing to decode.
func unmet(exp *testutil.Expected, met map[string]bool) []string {
	if exp.Rows == 0 {
		return nil
	}
	var ids []string
	for _, id := range exp.Encodings {
		base := strings.TrimSuffix(id, ".v2")
		written := edition.Has(edition.KindArray, base) || edition.Has(edition.KindLayout, base)
		decoded := base == "vortex.primitive" || base == "vortex.constant"
		if written && !decoded && !met[id] && !met[base] {
			ids = append(ids, id)
		}
	}
	return ids
}

func compare(exp *testutil.Expected, accs map[string]*acc, rows int64) error {
	if rows != exp.Rows {
		return fmt.Errorf("%d rows, want %d", rows, exp.Rows)
	}
	for _, p := range exp.Schema.Paths("") {
		a, want := accs[p], exp.Columns[p]
		if a.skipped {
			continue
		}
		if a.nulls != want.Nulls {
			return fmt.Errorf("column %s: %d nulls, want %d", p, a.nulls, want.Nulls)
		}
		if got := a.h.Sum(); want.SHA256 == nil || got != *want.SHA256 {
			return fmt.Errorf("column %s: hash %s, want %v", p, got, want.SHA256)
		}
	}
	return nil
}

func corpus(t testing.TB) []string {
	t.Helper()
	paths := append(fixtures(t), mustGlob(t, "testdata/fixtures/*/extra/*.vortex")...)
	paths = append(paths, mustGlob(t, "testdata/fixtures/compat/*/*.vortex")...)
	slices.Sort(paths)
	return paths
}

func mustGlob(t testing.TB, pattern string) []string {
	t.Helper()
	paths, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestCorpus(t *testing.T) {
	for _, batchRows := range []int{maxBatchRows, 1, 7, 1024, 100000} {
		t.Run(fmt.Sprint(batchRows), func(t *testing.T) {
			hit := map[string]bool{}
			for _, path := range corpus(t) {
				if err := checkFixture(path, batchRows, hit); err != nil {
					t.Errorf("%s: %v", fixtureName(path), err)
				}
			}
			for key, id := range pending {
				if !hit[key] {
					t.Errorf("pending entry %q (%s) passes, remove it", key, id)
				}
			}
		})
	}
}

func TestPendingNamesExist(t *testing.T) {
	names := map[string]bool{}
	for _, path := range corpus(t) {
		names[fixtureName(path)] = true
	}
	for key := range pending {
		if name, _, _ := strings.Cut(key, "/"); !names[name] {
			t.Errorf("pending entry %q: no such fixture", key)
		}
	}
}

func TestHarnessCatchesWrongValues(t *testing.T) {
	exp, err := testutil.LoadExpected("testdata/fixtures/0.96.0/primitives.vortex.expected.json")
	if err != nil {
		t.Fatal(err)
	}
	accs := map[string]*acc{}
	for _, p := range exp.Schema.Paths("") {
		accs[p] = &acc{h: testutil.NewHasher()}
	}
	for _, a := range accs {
		a.nulls = 99
	}
	if err := compare(exp, accs, exp.Rows); err == nil || !strings.Contains(err.Error(), "nulls") {
		t.Fatalf("a null count off must be caught: %v", err)
	}
	for p, a := range accs {
		a.nulls = exp.Columns[p].Nulls
	}
	if err := compare(exp, accs, exp.Rows); err == nil || !strings.Contains(err.Error(), "hash") {
		t.Fatalf("a hash off must be caught: %v", err)
	}
	if err := compare(exp, accs, 1); err == nil || !strings.Contains(err.Error(), "rows") {
		t.Fatalf("a row count off must be caught: %v", err)
	}
	exp.Encodings = []string{"fastlanes.bitpacked.v2", "vortex.dict", "vortex.primitive", "vortex.shared"}
	if ids := unmet(exp, map[string]bool{"vortex.dict": true}); !slices.Equal(ids, []string{"fastlanes.bitpacked.v2"}) {
		t.Fatalf("a decoder the reference used and we did not must be caught: %v", ids)
	}
	if ids := unmet(exp, map[string]bool{"fastlanes.bitpacked": true, "vortex.dict": true}); len(ids) > 0 {
		t.Fatalf("fastlanes.bitpacked in the file is fastlanes.bitpacked.v2 in memory: %v", ids)
	}
}
