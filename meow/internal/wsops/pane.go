package wsops

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"walkie/internal/ownership"
	"walkie/internal/terminals"
)

// StopSessionPane closes the one pane or tab a session's pane record names, and nothing else:
// never its window, its tmux session or another tab. It acts only while that pane still runs the
// old agent, since a pane the user reused may hold their own work. A refusal runs no close.
func StopSessionPane(ctx context.Context, run terminals.TermRun, pane terminals.PaneRecord, want ownership.Record) error {
	if pane.Backend == "" || pane.Pane == "" {
		return fmt.Errorf("%w: no pane is recorded", terminals.ErrUnsupported)
	}
	backend, err := terminals.BackendFor(pane.Backend, run)
	if err != nil {
		return err
	}
	if alive, why := ownership.State(want); !alive || why != "" {
		return fmt.Errorf("%w: the old agent no longer runs; it was left open", terminals.ErrPaneReplaced)
	}
	holder, err := paneHolder(ctx, run, pane, want)
	if err != nil {
		return err
	}
	// The recorded pane is a hand-made one, so the agent may run below its shell. The backend
	// then proves the shell, the process the pane holds, and the close ends both.
	_, err = backend.Stop(ctx, terminals.SessionPanePlace(pane), pane.Pane, holder)
	return err
}

// paneHolder is the process the pane itself holds, proven to be the old agent or its parent.
// A pane that holds neither is terminals.ErrPaneReplaced.
func paneHolder(ctx context.Context, run terminals.TermRun, pane terminals.PaneRecord, want ownership.Record) (ownership.Record, error) {
	replaced := fmt.Errorf("%w; it was left open", terminals.ErrPaneReplaced)
	if pane.Backend == "terminal" {
		// Terminal.app shows no process of a tab, so the agent's own tty stands in for it.
		out, err := run(ctx, []string{"ps", "-o", "tty=", "-p", strconv.Itoa(want.Pid)}, "")
		if err != nil || strings.TrimSpace(out) == "" || "/dev/"+strings.TrimSpace(out) != pane.Pane {
			return ownership.Record{}, replaced
		}
		return want, nil
	}
	for _, pid := range terminals.PanePIDs(ctx, run, pane) {
		if pid > 0 && terminals.RunsBelow(want.Pid, pid) {
			if holder, err := ownership.Of(pid); err == nil {
				return holder, nil
			}
		}
	}
	return ownership.Record{}, replaced
}
