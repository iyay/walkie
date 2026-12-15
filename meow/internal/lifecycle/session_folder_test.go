package lifecycle

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/clienv"
)

func TestResumeFreeDeadLeavesNoOldFolder(t *testing.T) {
	// A freed session folder is removed whole, so no .old folders pile up under sessions/.
	dir := t.TempDir()
	d := filepath.Join(dir, "sessions", "3")
	os.MkdirAll(d, 0700)
	for _, name := range []string{"harness", "harness-id", "label", "seen", "watch.log", "watch.lock", "watch.pid", "watch.lease", "stop", "status-id", "status-mark", "status-repo", "status-task", "thinking-from", "watch.err"} {
		os.WriteFile(filepath.Join(d, name), []byte("x\n"), 0600)
	}
	if err := FreeDead(&clienv.Env{Dir: dir}, context.Background(), 3); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "sessions"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".old-") {
			t.Fatalf("%s was left behind", e.Name())
		}
	}
}
