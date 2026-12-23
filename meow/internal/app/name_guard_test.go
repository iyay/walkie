package app

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// goFiles lists every Go file of walkie/meow, the root main.go and every package below it, by
// its path from walkie/meow. A test that keeps a rule for all the code reads this list, so a
// file that moves into a package stays under the rule. Open a path with meowFile.
func goFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(meowRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Go builds nothing under testdata, so no rule for the code holds there.
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") {
			rel, err := filepath.Rel(meowRoot, path)
			if err != nil {
				return err
			}
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// meowRoot is walkie/meow, seen from this package's folder, where its tests run.
const meowRoot = "../.."

// meowFile turns a path goFiles returns into one this test can open.
func meowFile(f string) string {
	return filepath.Join(meowRoot, f)
}

// goFiles must see the whole module, not only the folder of the tests. If it saw less, every
// guard that reads it would still pass while it looks at a part. Only main may import app, so
// app stays above every other package, and only the tests of app may import cmdline.
func TestGoFilesSeeTheWholeTree(t *testing.T) {
	files := goFiles(t)
	seen := map[string]bool{}
	for _, f := range files {
		seen[filepath.ToSlash(f)] = true
	}
	for _, want := range []string{"main.go", "internal/app/server.go", "internal/delivery/router.go"} {
		if !seen[want] {
			t.Errorf("goFiles misses %s", want)
		}
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if filepath.ToSlash(f) == "main.go" {
			continue
		}
		file, err := parser.ParseFile(fset, meowFile(f), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range file.Imports {
			if imp.Path.Value == `"walkie/internal/app"` {
				t.Errorf("%s imports walkie/internal/app; only the root main.go may", f)
			}
			// The CLI stands below the daemon. Only the tests of app may reach down to it, so the
			// daemon code never leans on the CLI.
			slash := filepath.ToSlash(f)
			if imp.Path.Value == `"walkie/internal/cmdline"` && strings.HasPrefix(slash, "internal/app/") && !strings.HasSuffix(slash, "_test.go") {
				t.Errorf("%s imports walkie/internal/cmdline; only test files of app may", f)
			}
		}
	}
}
