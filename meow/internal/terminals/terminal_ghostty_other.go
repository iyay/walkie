//go:build !darwin

package terminals

import (
	"context"
	"fmt"

	"walkie/internal/ownership"
	"walkie/internal/workspaces"
)

// ghosttyTerm refuses off macOS: Ghostty has no scripting interface there, and walkie never
// picks another terminal in its place.
type ghosttyTerm struct {
	run TermRun
}

func init() {
	registerTerminalBackend("ghostty", func(run TermRun) Backend { return &ghosttyTerm{run: run} })
}

// Name is the backend name a record carries.
func (g *ghosttyTerm) Name() string { return "ghostty" }

// ghosttyOnThisMac is always no off macOS, so the word is never offered there.
func ghosttyOnThisMac(TermRun) bool { return false }

func ghosttyRefused() error {
	return fmt.Errorf("%w: Ghostty can only be scripted on macOS", ErrUnsupported)
}

func (g *ghosttyTerm) Ensure(context.Context, workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	return workspaces.TerminalPlace{}, ghosttyRefused()
}

func (g *ghosttyTerm) Launch(context.Context, workspaces.TerminalPlace, LaunchSpec) (LaunchResult, error) {
	return LaunchResult{}, ghosttyRefused()
}

func (g *ghosttyTerm) Ready(context.Context, workspaces.TerminalPlace, string) (bool, error) {
	return false, ghosttyRefused()
}

func (g *ghosttyTerm) Stop(context.Context, workspaces.TerminalPlace, string, ownership.Record) (int, error) {
	return 0, ghosttyRefused()
}

// ghosttyPane has no Ghostty to ask here, so the record stays as it came.
func ghosttyPane(_ context.Context, _ TermRun, rec PaneRecord, _ int) PaneRecord {
	return rec
}

// ghosttyPanePID has no Ghostty to ask here.
func ghosttyPanePID(context.Context, TermRun, string) (int, bool) { return 0, false }

// GhosttyAttach has no Ghostty to open a tab in here.
func GhosttyAttach(context.Context, TermRun, []string) error { return ghosttyRefused() }
