package wsops

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/terminals"
)

// No test called WorkspaceCommand before, so this file is new. A bad call prints a usage line,
// and that line must name every terminal the code takes. The list comes from the code, so a new
// backend cannot ship missing from it.
func TestWorkspaceUsageNamesEveryBackend(t *testing.T) {
	var out bytes.Buffer
	c := &clienv.Env{Dir: t.TempDir(), Err: &out}
	if code := WorkspaceCommand(c, context.Background(), nil); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	for _, backend := range terminals.Backends {
		if !strings.Contains(out.String(), backend) {
			t.Errorf("the workspace usage does not name the backend %q: %q", backend, out.String())
		}
	}
}
