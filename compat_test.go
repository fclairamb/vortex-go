//go:build compat

package vortex

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/fclairamb/vortex-go/internal/testutil"
)

// passedFile lists, one per line, the releases whose files all matched the oracle. `make
// compat` turns it into testdata/compat-releases.txt and the README line.
const passedFile = ".cache/compat-passed.txt"

// TestCompat reads every file of every release upstream publishes: the releases of
// .cache/versions.json and the files of each release's manifest.json, both fetched by `make
// fixtures` into .cache/. A release or a file missing from .cache/ fails, so none is skipped
// without a word. It scans every column and compares the schema, each canonical hash and the
// encodings with the oracle's. One subtest per release and file.
func TestCompat(t *testing.T) {
	var versions []string
	if err := readJSON(".cache/versions.json", &versions); err != nil || len(versions) == 0 {
		t.Fatalf("no release list (%v): run make compat", err)
	}
	sort.Slice(versions, func(i, j int) bool { return versionLess(versions[i], versions[j]) })
	var passed []string
	var files, columns int
	for _, version := range versions {
		dir := filepath.Join(".cache", "fixtures", version)
		var m manifest
		if err := readJSON(filepath.Join(dir, "manifest.json"), &m); err != nil {
			t.Errorf("%s: %v", version, err)
			continue
		}
		var paths []string
		for _, f := range m.Fixtures {
			paths = append(paths, filepath.Join(dir, f.Name))
		}
		ok := len(paths) > 0
		t.Run(version, func(t *testing.T) {
			if !ok {
				t.Error("the manifest lists no file")
			}
			for _, path := range paths {
				t.Run(fixtureName(path), func(t *testing.T) {
					if err := checkFixture(path, maxBatchRows, map[string]bool{}); err != nil {
						t.Error(err)
						ok = false
						return
					}
					exp, err := testutil.LoadExpected(path + ".expected.json")
					if err != nil {
						t.Fatal(err)
					}
					files++
					columns += len(exp.Schema.Paths(""))
				})
			}
		})
		if ok {
			passed = append(passed, version)
		}
	}
	t.Logf("%d releases, %d files, %d columns compared", len(passed), files, columns)
	if err := os.WriteFile(passedFile, []byte(strings.Join(passed, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// readJSON parses the JSON file at path into v.
func readJSON(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// versionLess orders x.y.z version strings numerically.
func versionLess(a, b string) bool {
	var pa, pb [3]int
	fmt.Sscanf(a, "%d.%d.%d", &pa[0], &pa[1], &pa[2])
	fmt.Sscanf(b, "%d.%d.%d", &pb[0], &pb[1], &pb[2])
	return pa[0] < pb[0] || pa[0] == pb[0] && (pa[1] < pb[1] || pa[1] == pb[1] && pa[2] < pb[2])
}
