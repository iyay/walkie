package cmdline

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/buildinfo"
	"walkie/internal/installer"
	"walkie/internal/releases"
	"walkie/internal/wiring"
)

// updateGolden rewrites the install golden files from the current output. Read the diff of
// every file it changes before you commit it: a golden is the spec's screen, not a snapshot.
var updateGolden = flag.Bool("update-install-golden", false, "rewrite testdata/install/*.golden")

// goldenRun is one whole wizard run with every seam fixed, so the output is the same on any
// machine. The platform is replaced with a placeholder, since it is the one fact a test host
// decides.
type goldenRun struct {
	name    string
	answers string
	// agents are the folders that make a harness show as installed.
	agents []string
	tune   func(rec *wizardHarness)
}

func (g goldenRun) output(t *testing.T) (string, error) {
	t.Helper()
	old := buildinfo.TelemetryEndpoint
	buildinfo.TelemetryEndpoint = ""
	t.Cleanup(func() { buildinfo.TelemetryEndpoint = old })
	home := t.TempDir()
	for _, rel := range g.agents {
		if err := os.MkdirAll(filepath.Join(home, rel), 0700); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	rec := (&wizardH{home: home, in: strings.NewReader(g.answers), out: &out, dir: filepath.Join(home, ".local", "state", "walkie")}).wizard()
	// The real integration writer, so the guide sees the skill and hook files on disk.
	rec.wizard.ApplyIntegrations = wiring.InstallIntegrations
	if g.tune != nil {
		g.tune(rec)
	}
	_, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
	return strings.ReplaceAll(out.String(), releases.CurrentTarget(), "<platform>"), err
}

var goldenRuns = []goldenRun{
	{name: "fresh", answers: "y\n\n\n3\ny\ny\ny\n", agents: []string{".claude", ".codex"}},
	{name: "by-project", answers: "y\n2\n\n1\n\n3\ny\ny\ny\n", agents: []string{".claude", ".codex"}},
	{name: "pairing-new", answers: "y\n\n1\ny\n62812345678\n3\ny\ny\ny\n", agents: []string{".claude", ".codex"},
		tune: func(rec *wizardHarness) {
			rec.wizard.StartPairing = func(context.Context, string, string) (installer.PairResult, error) {
				return installer.PairResult{Code: "ABCD-EFGH"}, nil
			}
		}},
	{name: "apply-failure", answers: "y\n\n\n3\ny\ny\ny\n", agents: []string{".claude", ".codex"},
		tune: func(rec *wizardHarness) {
			rec.wizard.InstallPackage = func(string, string, string) error { return errors.New("the bundle digest does not match") }
		}},
	{name: "declined", answers: "y\n\n\n3\ny\ny\nn\n", agents: []string{".claude", ".codex"}},
}

// Each whole run matches its golden file, no line passes 80 columns, and every home path
// prints with ~.
func TestInstallGoldenRuns(t *testing.T) {
	for _, g := range goldenRuns {
		t.Run(g.name, func(t *testing.T) {
			got, err := g.output(t)
			if (err != nil) != (g.name == "apply-failure") {
				t.Fatalf("run error %v", err)
			}
			path := filepath.Join("testdata", "install", g.name+".golden")
			if *updateGolden {
				if err := os.WriteFile(path, []byte(got), 0644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("no golden file: %v", err)
			}
			if got != string(want) {
				t.Errorf("output differs from %s\n--- got ---\n%s", path, got)
			}
			// A piped answer is not echoed, so questions can share a line here.
			shown := strings.NewReplacer("[Y/n] ", "[Y/n]\n", "[y/N] ", "[y/N]\n", "]: ", "]:\n", "back] ", "back]\n").Replace(got)
			for _, line := range strings.Split(shown, "\n") {
				if n := len([]rune(line)); n > installer.LineWidth {
					t.Errorf("line of %d columns: %q", n, line)
				}
				if strings.Contains(line, os.TempDir()) {
					t.Errorf("a home path printed in full: %q", line)
				}
			}
		})
	}
}
