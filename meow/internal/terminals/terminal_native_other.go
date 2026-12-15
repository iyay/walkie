//go:build !darwin

package terminals

import (
	"context"
	"fmt"

	"walkie/internal/ownership"
	"walkie/internal/workspaces"
)

// nativeTerm refuses on every platform whose terminal has no adapter here: the caller gets one
// clear answer, and never a silent choice of another backend.
type nativeTerm struct {
	run TermRun
}

func init() {
	registerTerminalBackend("terminal", func(run TermRun) Backend { return &nativeTerm{run: run} })
}

// Name is the backend name a record carries.
func (n *nativeTerm) Name() string { return "terminal" }

func (n *nativeTerm) Ensure(context.Context, workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	return workspaces.TerminalPlace{}, fmt.Errorf("%w: no terminal window adapter on this platform", ErrUnsupported)
}

func (n *nativeTerm) Launch(context.Context, workspaces.TerminalPlace, LaunchSpec) (LaunchResult, error) {
	return LaunchResult{}, fmt.Errorf("%w: no terminal window adapter on this platform", ErrUnsupported)
}

func (n *nativeTerm) Stop(context.Context, workspaces.TerminalPlace, string, ownership.Record) (int, error) {
	return 0, fmt.Errorf("%w: no terminal window adapter on this platform", ErrUnsupported)
}

func (n *nativeTerm) Ready(context.Context, workspaces.TerminalPlace, string) (bool, error) {
	return false, fmt.Errorf("%w: no terminal window adapter on this platform", ErrUnsupported)
}

// terminalAppPane has no Terminal.app to ask here, so the record stays as it came.
func terminalAppPane(_ context.Context, _ TermRun, rec PaneRecord, _ int) PaneRecord {
	return rec
}

// Attach has no Terminal.app to open here.
func Attach(context.Context, TermRun, []string) error {
	return fmt.Errorf("%w: no terminal window adapter on this platform", ErrUnsupported)
}
