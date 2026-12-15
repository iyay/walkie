package terminals

import (
	"context"
	"errors"
	"strings"
	"testing"

	"walkie/internal/ownership"
	"walkie/internal/workspaces"
)

// The guard must refuse a real quote, newline or carriage return in a tty name, and must not
// refuse a name only because it holds the letters n or r, or a backslash.
func TestNativeTermGuard(t *testing.T) {
	refused := []string{"/dev/ttys\"1", "/dev/ttys\n1", "/dev/ttys\r1"}
	accepted := []string{"/dev/ttys001", "/dev/ttyrn", `/dev/tty\s1`}

	// The fake run records every script and never starts osascript.
	newBackend := func(scripts *[]string, answer string) Backend {
		run := func(_ context.Context, argv []string, _ string) (string, error) {
			*scripts = append(*scripts, argv[2])
			return answer, nil
		}
		backend, err := BackendFor("terminal", run)
		if err != nil {
			t.Fatal(err)
		}
		return backend
	}
	place := workspaces.TerminalPlace{Container: "42"}

	for _, name := range refused {
		var scripts []string
		backend := newBackend(&scripts, name)
		if _, err := backend.Stop(context.Background(), place, name, ownership.Record{}); !errors.Is(err, ErrBadRecord) {
			t.Errorf("Stop(%q) err = %v, want a bad-record error", name, err)
		}
		if ready, err := backend.Ready(context.Background(), place, name); !errors.Is(err, ErrBadRecord) || ready {
			t.Errorf("Ready(%q) = %v, %v, want a bad-record error", name, ready, err)
		}
		if len(scripts) != 0 {
			t.Errorf("a refused name %q still ran %d script(s)", name, len(scripts))
		}
	}

	for _, name := range accepted {
		var scripts []string
		backend := newBackend(&scripts, name)
		if _, err := backend.Stop(context.Background(), place, name, ownership.Record{}); err != nil {
			t.Errorf("Stop(%q) err = %v, want nil", name, err)
		}
		if ready, err := backend.Ready(context.Background(), place, name); err != nil || !ready {
			t.Errorf("Ready(%q) = %v, %v, want true, nil", name, ready, err)
		}
	}
}

// Stop puts the tty name inside an AppleScript string, so a backslash in it must be doubled.
func TestNativeTermStopQuotesName(t *testing.T) {
	var script string
	run := func(_ context.Context, argv []string, _ string) (string, error) {
		script = argv[2]
		return "", nil
	}
	backend, err := BackendFor("terminal", run)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Stop(context.Background(), workspaces.TerminalPlace{Container: "42"}, `/dev/tty\s1`, ownership.Record{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, `is "/dev/tty\\s1" then`) {
		t.Fatalf("the tty name was not quoted in the script:\n%s", script)
	}
}

// A Terminal.app tab takes the name only through its recorded tty inside its recorded window,
// never through the front window or the selected tab.
func TestNativeRenameTabAimsAtTheRecordedTab(t *testing.T) {
	var scripts []string
	run := func(_ context.Context, argv []string, _ string) (string, error) {
		scripts = append(scripts, argv[len(argv)-1])
		return "", nil
	}
	pane := PaneRecord{Backend: "terminal", Pane: "/dev/ttys003", Window: "42", TermProgram: "Apple_Terminal"}
	if err := RenameTab(context.Background(), run, pane, "#4 ouranos", nil); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if len(scripts) != 1 {
		t.Fatalf("scripts %q, want one", scripts)
	}
	s := scripts[0]
	for _, want := range []string{"window id 42", `"/dev/ttys003"`, "custom title", `"#4 ouranos"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("script %q is missing %q", s, want)
		}
	}
	if strings.Contains(s, "front window") || strings.Contains(s, "selected tab") {
		t.Fatalf("script %q must not aim at the front window or selected tab", s)
	}
}

// A name with a line break would end the quoted AppleScript string, so it runs no script.
func TestNativeRenameTabRefusesANameWithALineBreak(t *testing.T) {
	var calls int
	run := func(context.Context, []string, string) (string, error) { calls++; return "", nil }
	pane := PaneRecord{Backend: "terminal", Pane: "/dev/ttys003", Window: "42"}
	for _, name := range []string{"#4\nouranos", "#4\rouranos"} {
		if err := RenameTab(context.Background(), run, pane, name, nil); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("name %q: err %v, want ErrUnsupported", name, err)
		}
	}
	if calls != 0 {
		t.Fatalf("%d scripts ran, want none", calls)
	}
}

// A record without a tty or a window runs no script at all.
func TestNativeRenameTabNeedsTTYAndWindow(t *testing.T) {
	for name, pane := range map[string]PaneRecord{
		"no window":  {Backend: "terminal", Pane: "/dev/ttys003"},
		"no tty":     {Backend: "terminal", Window: "42"},
		"bad tty":    {Backend: "terminal", Pane: "w1", Window: "42"},
		"bad window": {Backend: "terminal", Pane: "/dev/ttys003", Window: "front"},
		"quoted tty": {Backend: "terminal", Pane: "/dev/ttys\"1", Window: "42"},
	} {
		t.Run(name, func(t *testing.T) {
			var calls int
			run := func(context.Context, []string, string) (string, error) { calls++; return "", nil }
			if err := RenameTab(context.Background(), run, pane, "#4 ouranos", nil); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("err %v, want ErrUnsupported", err)
			}
			if calls != 0 {
				t.Fatalf("%d scripts ran, want none", calls)
			}
		})
	}
}
