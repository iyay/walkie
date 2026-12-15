package harnessrt

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestCodexRuntimeThreadIDs(t *testing.T) {
	for id, ok := range map[string]bool{
		"01a18325-042f-7521-8efa-5e41eebc7842": true,
		"thread-1":                             true,
		"":                                     false,
		"..":                                   false,
		"../x":                                 false,
		"a/b":                                  false,
		"a\x00b":                               false,
		"a\nb":                                 false,
		" lead":                                false,
		strings.Repeat("a", 200):               false,
	} {
		if err := CheckThreadID(id); (err == nil) != ok {
			t.Errorf("CheckThreadID(%q) = %v, want ok %v", id, err, ok)
		}
	}
}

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
