package launcher

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// opencode can answer in full and leave a helper holding the pipes. The answer still counts.
func TestOpencodeAPIKeepsACompleteAnswer(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf answer\nsleep 5 &\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	if err := os.WriteFile(LoginPath(state), []byte(bin+":/bin:/usr/bin"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runOpencodeAPI(context.Background(), state, t.TempDir(), []string{"GET", "/api/x"}, 100*time.Millisecond)
	if err != nil || out != "answer" {
		t.Fatalf("got %q, %v", out, err)
	}
}
