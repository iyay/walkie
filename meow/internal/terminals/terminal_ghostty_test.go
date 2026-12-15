//go:build !darwin

package terminals

import (
	"context"
	"errors"
	"testing"

	"walkie/internal/ownership"
	"walkie/internal/workspaces"
)

// Ghostty has no scripting interface off macOS, so every call refuses and runs nothing.
func TestGhosttyRefusesOffMacOS(t *testing.T) {
	var calls int
	run := func(context.Context, []string, string) (string, error) { calls++; return "", nil }
	b, err := BackendFor("ghostty", run)
	if err != nil {
		t.Fatal(err)
	}
	ctx, place := context.Background(), workspaces.TerminalPlace{Container: "tab-group-7b9922fd40", Root: "/tmp/project"}
	if _, err := b.Ensure(ctx, place); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Ensure err %v, want ErrUnsupported", err)
	}
	if _, err := b.Launch(ctx, place, LaunchSpec{Dir: "/tmp/project", Argv: []string{"claude"}}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Launch err %v, want ErrUnsupported", err)
	}
	if ready, err := b.Ready(ctx, place, "terminal"); !errors.Is(err, ErrUnsupported) || ready {
		t.Errorf("Ready = %v, %v, want false and ErrUnsupported", ready, err)
	}
	if _, err := b.Stop(ctx, place, "terminal", ownership.Record{}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Stop err %v, want ErrUnsupported", err)
	}
	if ghosttyOnThisMac(run) {
		t.Error("ghosttyOnThisMac = true, want false off macOS")
	}
	if calls != 0 {
		t.Errorf("%d commands ran, want none", calls)
	}
}
