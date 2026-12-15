package wsops

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// SessionLive says a session is live the way routing reads it: no stop mark, seen recently.
func SessionLive(dir string, now time.Time) bool {
	if _, err := os.Stat(filepath.Join(dir, "stop")); err == nil {
		return false
	}
	return now.Sub(delivery.LastSeen(dir)) < delivery.LiveFor
}

// TakeOverDispatcher makes session n the workspace's dispatcher, whatever the record held
// before. It writes the caller's harness, backend, process and pane, so resume brings it back
// like a launched dispatcher and a stuck launch no longer matches the record.
func TakeOverDispatcher(ctx context.Context, run terminals.TermRun, dir, workspaceID string, n int) (string, error) {
	d := filepath.Join(dir, "sessions", strconv.Itoa(n))
	if strings.TrimSpace(statedir.SessionFile(d, "workspace")) != workspaceID {
		return "", fmt.Errorf("session #%d is not bound to workspace %s", n, workspaceID)
	}
	// A missing harness-pid or pane leaves those fields empty, which only means no process or
	// pane is on record. It never keeps the stuck launch's values.
	var owner ownership.Record
	_ = json.Unmarshal([]byte(statedir.SessionFile(d, "harness-pid")), &owner)
	pane, _ := terminals.SessionPane(d)
	if err := statedir.WriteFile(filepath.Join(d, statedir.RoleFile), "dispatcher\n"); err != nil {
		return "", err
	}
	// agent stop and later starts find the dispatcher's terminal through this saved place. A
	// caller with no pane has nothing to save, so the record keeps what it had.
	place, warn := callerPlace(ctx, run, workspaceID, pane)
	if place.Container != "" {
		if err := terminals.SavePlaceIn(dir, place); err != nil {
			place, warn = workspaces.TerminalPlace{}, fmt.Sprintf("cannot save the dispatcher terminal: %v", err)
		}
	}
	_, err := workspaces.UpdateCheck(dir, workspaceID, func(w *workspaces.Workspace) error {
		w.Dispatcher = strings.TrimSpace(statedir.SessionFile(d, "harness"))
		// A caller with no pane walkie knows keeps the terminal on record, so the record
		// never loses its backend.
		if pane.Backend != "" {
			w.Backend = pane.Backend
		}
		w.DispatcherSession = n
		w.DispatcherStage = "registered"
		w.DispatcherPID, w.DispatcherStart = owner.Pid, owner.Start
		w.DispatcherTerminal = pane.Pane
		if place.Container != "" {
			w.DispatcherPlace = place
		}
		return nil
	})
	return warn, err
}

// callerPlace builds the terminal place of the caller's pane. tmux and herdr keep no container
// in the pane record, so the backend is asked which one holds the pane. A backend that cannot
// answer gives an empty place and a warning, and the record stays as it was.
func callerPlace(ctx context.Context, run terminals.TermRun, workspaceID string, pane terminals.PaneRecord) (workspaces.TerminalPlace, string) {
	if pane.Backend == "" {
		return workspaces.TerminalPlace{}, ""
	}
	place := terminals.SessionPanePlace(pane)
	place.Workspace = workspaceID
	switch pane.Backend {
	case "tmux":
		out, err := terminals.TmuxResult(ctx, run, pane.Socket, "", "display-message", "-p", "-t", pane.Pane, "#S")
		if err != nil {
			return workspaces.TerminalPlace{}, fmt.Sprintf("cannot find the tmux session of pane %s: %v", pane.Pane, err)
		}
		place.Container = strings.TrimSpace(out)
	case "herdr":
		got, err := terminals.HerdrCall[struct {
			Pane struct {
				WorkspaceID string `json:"workspace_id"`
			} `json:"pane"`
		}](ctx, run, "", "herdr", "pane", "get", pane.Pane)
		if err != nil {
			return workspaces.TerminalPlace{}, fmt.Sprintf("cannot find the herdr workspace of pane %s: %v", pane.Pane, err)
		}
		place.Container = got.Pane.WorkspaceID
	case "herdr-app":
		// herdr-app keeps the space of each terminal in a label, so the core is asked for it.
		t, err := (&terminals.HerdrAppTerm{Run: run}).Get(ctx, pane.Pane)
		if err != nil {
			return workspaces.TerminalPlace{}, fmt.Sprintf("cannot find the herdr-app space of pane %s: %v", pane.Pane, err)
		}
		place.Container = t.Labels["herdr.space"]
	}
	if !terminals.ValidContainer(place.Container) {
		return workspaces.TerminalPlace{}, fmt.Sprintf("cannot find the terminal that holds pane %s", pane.Pane)
	}
	return place, ""
}
