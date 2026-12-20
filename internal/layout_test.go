// Package internal holds only this test: the rules for how EdgeGrid's packages fit together.
package internal

import (
	"bufio"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/edgegrid/edgegrid/"

// every package, lowest first; a package may import only packages before it
// a folder not listed here fails the test, so a new package has to pick its place
var layers = []string{
	"internal/profile",
	"internal/disk",
	"internal/python",
	"internal/acl",
	"internal/db",
	"internal/discovery",
	"internal/tailscaleapi",
	"internal/sysstat",
	"internal/node", // imports no feature: blob and job register with node.Handle
	"internal/blob",
	"internal/job/wire",
	"internal/job",
	"internal/tui", // and every folder under it; they may import each other
	"cmd/edgegrid",
}

// the biggest a non-test file may get, in lines; past it, split the file by what its parts do
const maxLines = 400

// files allowed past maxLines, with the most they may have; they may shrink, never grow
// the UI is left as it is for now
var bigFiles = map[string]int{
	"internal/tui/app/welcome.go":     1518,
	"internal/tui/dashboard/peers.go": 716,
}

// the layer a folder belongs to, e.g. internal/tui/app → index of internal/tui; -1 if none
func layerOf(dir string) int {
	for i, l := range layers {
		if dir == l || (l == "internal/tui" && strings.HasPrefix(dir, l+"/")) {
			return i
		}
	}
	return -1
}

// every folder in the repo holding non-test Go files, relative to the repo root, e.g. internal/job/wire
func goFiles(t *testing.T) map[string][]string {
	t.Helper()
	byDir := map[string][]string{}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != ".." && strings.HasPrefix(d.Name(), ".") { // .git, .claude worktrees
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel("..", path)
		rel = filepath.ToSlash(rel)
		byDir[filepath.ToSlash(filepath.Dir(rel))] = append(byDir[filepath.ToSlash(filepath.Dir(rel))], rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return byDir
}

func TestPackagesImportOnlyLowerLayers(t *testing.T) {
	for dir, files := range goFiles(t) {
		mine := layerOf(dir)
		if mine < 0 {
			t.Errorf("%s is not in layers; add it where it fits", dir)
			continue
		}
		for _, f := range files {
			parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", f), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range parsed.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				if !strings.HasPrefix(path, module) {
					continue
				}
				target := strings.TrimPrefix(path, module)
				theirs := layerOf(target)
				sameUI := mine == theirs && layers[mine] == "internal/tui"
				if theirs < 0 || (theirs >= mine && !sameUI) {
					t.Errorf("%s imports %s, which is not below it", f, target)
				}
			}
		}
	}
}

func TestFilesStaySmall(t *testing.T) {
	for _, files := range goFiles(t) {
		for _, f := range files {
			n := countLines(t, filepath.Join("..", f))
			limit, ok := bigFiles[f]
			if !ok {
				limit = maxLines
			}
			if n > limit {
				t.Errorf("%s has %d lines, the limit is %d; split it by what its parts do", f, n, limit)
			}
		}
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		n++
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return n
}
