package terminals

import (
	"context"
	"errors"
	"testing"

	"walkie/internal/workspaces"
)

// Terminal.app that cannot be asked is an error, never "not running": a caller clears a launch
// record on "not running", and that would start a second agent next to a live one. Only a
// window that is truly gone reads as not running.
func TestNativeReadyErrorOnOsascriptFailure(t *testing.T) {
	ask := func(err error) (bool, error) {
		run := func(context.Context, []string, string) (string, error) { return "", err }
		backend, _ := BackendFor("terminal", run)
		return backend.Ready(context.Background(), workspaces.TerminalPlace{Container: "42"}, "/dev/ttys004")
	}
	if ready, err := ask(errors.New("osascript: timed out")); err == nil || ready {
		t.Fatalf("a timeout answered ready=%v err=%v", ready, err)
	}
	if ready, err := ask(errors.New("execution error: Terminal got an error: Can’t get window id 42. (-1728)")); err != nil || ready {
		t.Fatalf("a closed window answered ready=%v err=%v", ready, err)
	}
}
