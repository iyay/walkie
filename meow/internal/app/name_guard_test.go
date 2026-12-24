package app

import (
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
