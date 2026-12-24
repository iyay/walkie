package harnessrt

import (
	"context"
	"os"
	"testing"
)

func TestCodexRuntimeRunsInTheBoundHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", "/parent/home")
	out, err := RunInCodexHome(context.Background(), home, "sh", "-c", `printf %s "$CODEX_HOME"`)
	if err != nil || out != home {
		t.Fatalf("child saw %q (%v), want %q", out, err, home)
	}
	if got := os.Getenv("CODEX_HOME"); got != "/parent/home" {
		t.Fatalf("the parent's CODEX_HOME changed to %q", got)
	}
}
