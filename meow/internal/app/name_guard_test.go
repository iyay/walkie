package app

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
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

// The daemon package stands above cmdline, so cmdline cannot name it. The root main.go hands
// the daemon in before the CLI runs, or the daemon command would find nothing to start.
func TestRootMainSetsTheDaemonBeforeTheCLI(t *testing.T) {
	data, err := os.ReadFile(meowFile("main.go"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	set := strings.Index(text, "cmdline.DaemonMain = app.ServeMain")
	run := strings.Index(text, "cmdline.RunCLI(")
	if set < 0 || run < 0 || set > run {
		t.Fatalf("the root main.go must set cmdline.DaemonMain = app.ServeMain before it calls cmdline.RunCLI")
	}
}

// The program is called walkie now. The old name may only stay where it names a real old
// thing on disk, because the cleanup code has to find those by their old names.
func TestNoOldNameOutsideOldThings(t *testing.T) {
	files := append(goFiles(t), "go.mod", filepath.Join("..", "SKILL.md"), filepath.Join("..", "README.md"))
	// The long parts of the README live in docs/, so the old name must stay out of them too.
	docs, err := filepath.Glob(meowFile(filepath.Join("..", "docs", "*.md")))
	if err != nil || len(docs) == 0 {
		t.Fatalf("no docs found: %v", err)
	}
	for _, d := range docs {
		files = append(files, filepath.Join("..", "docs", filepath.Base(d)))
	}
	oldThings := []string{"state/bin/walkie-meow", "walkie-meow.service"}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(meowFile(f))
		if err != nil {
			t.Fatal(err)
		}
		checked++
	lines:
		for i, line := range strings.Split(string(data), "\n") {
			if !strings.Contains(line, "walkie-meow") {
				continue
			}
			for _, keep := range oldThings {
				if strings.Contains(line, keep) {
					continue lines
				}
			}
			t.Errorf("%s:%d still says walkie-meow: %s", f, i+1, strings.TrimSpace(line))
		}
	}
	if checked < 4 {
		t.Fatalf("checked only %d files", checked)
	}
}
