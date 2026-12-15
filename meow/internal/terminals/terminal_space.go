package terminals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// A workspace that started inside Rex keeps the address of its first Rex session here, so a
// later launch opens one more tab in that same session instead of a new one. The file sits
// next to the terminal places, not inside the workspace record, and has its own lock: a start
// records it while a launch may hold the workspace's launch lock for a long time.

// RexSpaceLock is the lock file that guards one workspace's Rex destination. A launch holds it
// from the choice until the destination is saved, so two choices never cross. A start takes
// only this lock, never the launch lock its own parent launch may hold.
const RexSpaceLock = ".rex-space.lock"

// RexSpaceDest is the saved address of a workspace's Rex session: the server plus the
// session id. Never a focused space or a session number; those prove nothing.
type RexSpaceDest struct {
	// Workspace owns this record. A file that names another workspace is refused.
	Workspace string `json:"workspace"`
	// Socket and Program are how the daemon reaches the Rex server this session lives on.
	Socket  string `json:"socket"`
	Program string `json:"program,omitempty"`
	// Session is the Rex session id every launch opens its tab in.
	Session string `json:"session"`
}

// RexSpacePath is the file one workspace's destination lives in.
func RexSpacePath(dir, workspaceID string) (string, error) {
	path, err := PlacePathIn(dir, workspaceID)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(path, ".json") + ".rex-space.json", nil
}

// checkRexSpace refuses a destination that cannot name this workspace's Rex session.
func checkRexSpace(dest RexSpaceDest, workspaceID string) error {
	if dest.Workspace != workspaceID {
		return fmt.Errorf("%w: %q, not %q", ErrForeign, dest.Workspace, workspaceID)
	}
	if !ValidContainer(dest.Session) {
		return fmt.Errorf("%w: bad Rex session %q", ErrBadRecord, dest.Session)
	}
	if dest.Socket == "" {
		return fmt.Errorf("%w: a Rex destination needs its server address", ErrBadRecord)
	}
	return nil
}

// LoadRexSpace reads one workspace's saved Rex destination. A missing file is no destination
// yet; a broken or foreign one is refused, so a launch never guesses where it belongs.
func LoadRexSpace(dir, workspaceID string) (RexSpaceDest, error) {
	path, err := RexSpacePath(dir, workspaceID)
	if err != nil {
		return RexSpaceDest{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return RexSpaceDest{}, err
	}
	var dest RexSpaceDest
	if err := json.Unmarshal(data, &dest); err != nil {
		return RexSpaceDest{}, fmt.Errorf("%w: %v", ErrBadRecord, err)
	}
	if err := checkRexSpace(dest, workspaceID); err != nil {
		return RexSpaceDest{}, err
	}
	return dest, nil
}

// SaveRexSpace writes one destination whole: a temp file renamed over the old one. A crash
// leaves the old record or the new one, never half of either.
func SaveRexSpace(dir string, dest RexSpaceDest) error {
	if err := checkRexSpace(dest, dest.Workspace); err != nil {
		return err
	}
	path, err := RexSpacePath(dir, dest.Workspace)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("cannot make the terminals folder: %w", err)
	}
	data, err := json.Marshal(dest)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "rex-space-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ClaimRexSpace makes session n's Rex space its workspace's destination, if the workspace has
// none yet. Only a session bound to a workspace whose pane still runs its own harness counts:
// a legacy session has no workspace, and an unproved pane may hold someone else's work. The
// first claim wins, and a later start in another space never replaces it.
func ClaimRexSpace(ctx context.Context, run TermRun, dir string, n int) error {
	d := statedir.SessionDir(dir, n)
	wsID := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
	if wsID == "" {
		return nil
	}
	pane, owned := PaneOwned(ctx, run, d)
	if !owned || pane.Backend != "rex" {
		return nil
	}
	dest := RexSpaceDest{Workspace: wsID, Socket: pane.Socket, Program: pane.Program, Session: pane.Session}
	if checkRexSpace(dest, wsID) != nil {
		return nil
	}
	unlock, err := workspaces.LockFileCtx(ctx, dir, wsID, RexSpaceLock)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := LoadRexSpace(dir, wsID); !os.IsNotExist(err) {
		// A destination is saved already, or its record is broken: either way this start
		// changes nothing, and a broken record is for a launch to report.
		return nil
	}
	return SaveRexSpace(dir, dest)
}

// rexSpaceSources are the distinct Rex spaces the user's own sessions of this workspace still
// run in. A managed agent runs where a launch put it, so it cannot choose the space a launch
// opens next: a worker has a launch token, and a dispatcher a launched terminal. A session
// with no proof of its own harness is no source. A session Rex or the process table cannot
// answer for is an error: skipping it could pick another space for good. Two sessions in one
// space are one source; the same session id on another server is another space.
func rexSpaceSources(ctx context.Context, run TermRun, dir string, w workspaces.Workspace) (spaces []RexSpaceDest, sessions []int, err error) {
	for n := 1; n <= statedir.MaxSession; n++ {
		d := statedir.SessionDir(dir, n)
		if strings.TrimSpace(statedir.SessionFile(d, workspaces.File)) != w.ID {
			continue
		}
		if strings.TrimSpace(statedir.SessionFile(d, workspaces.LaunchFile)) != "" {
			continue
		}
		if n == w.DispatcherSession && w.DispatcherTerminal != "" {
			continue
		}
		dest, ok, err := rexSourceOf(ctx, run, d, w.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("cannot tell whether session #%d still runs in its Rex space, so walkie cannot choose one: %w", n, err)
		}
		if !ok {
			continue
		}
		sessions = append(sessions, n)
		seen := false
		for _, s := range spaces {
			seen = seen || (s.Socket == dest.Socket && s.Session == dest.Session)
		}
		if !seen {
			spaces = append(spaces, dest)
		}
	}
	return spaces, sessions, nil
}

// rexSourceOf is the Rex space session d proves it runs in: its pane still runs its own
// harness, the same proof PaneOwned asks for. A missing record or a process that is gone is
// no source. An answer nobody can read is an error, never a quiet no.
func rexSourceOf(ctx context.Context, run TermRun, d, wsID string) (RexSpaceDest, bool, error) {
	pane, ok := SessionPane(d)
	if !ok || pane.Backend != "rex" || pane.Pane == "" {
		return RexSpaceDest{}, false, nil
	}
	dest := RexSpaceDest{Workspace: wsID, Socket: pane.Socket, Program: pane.Program, Session: pane.Session}
	if checkRexSpace(dest, wsID) != nil {
		return RexSpaceDest{}, false, nil
	}
	harness, ok := ownership.SessionHarnessPID(d)
	if !ok {
		return RexSpaceDest{}, false, nil
	}
	alive, why := ownership.State(harness)
	if why != "" {
		return RexSpaceDest{}, false, errors.New(why)
	}
	if !alive {
		return RexSpaceDest{}, false, nil
	}
	place := workspaces.TerminalPlace{Backend: "rex", Container: pane.Session, Socket: pane.Socket, Program: pane.Program}
	pid, err := (&RexTerm{Run: run}).pid(ctx, place, pane.Pane)
	if err != nil {
		if blockGone(err) {
			return RexSpaceDest{}, false, nil
		}
		return RexSpaceDest{}, false, err
	}
	if pid <= 0 || !RunsBelow(harness.Pid, pid) {
		return RexSpaceDest{}, false, nil
	}
	return dest, true, nil
}

// RexLaunchPlace is the Rex container one launch opens its tab in, made ready by the backend.
// The caller holds the workspace's launch lock and passes the place it loaded for Rex. A saved
// destination wins. Without one, a single space the user started in beats a recorded place a
// launch made, and with neither the recorded place, or a new one, is kept. The result is saved
// as the destination, so the next launch does not choose again.
//
// Before the destination can move, every older agent that still relies on the recorded place
// gets its own copy of it, so its Ready, stop and resume checks stay where it runs. Spaces
// that conflict, a foreign or broken record, or a session whose state Rex cannot answer all
// refuse without changing anything. Only a session Rex says is closed gets a replacement.
func RexLaunchPlace(ctx context.Context, run TermRun, dir string, w workspaces.Workspace, backend Backend, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	if err := ctx.Err(); err != nil {
		return workspaces.TerminalPlace{}, err
	}
	unlock, err := workspaces.LockFileCtx(ctx, dir, w.ID, RexSpaceLock)
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	defer unlock()
	if w, err = workspaces.LoadIn(dir, w.ID); err != nil {
		return workspaces.TerminalPlace{}, err
	}
	if w.Removing {
		return workspaces.TerminalPlace{}, workspaces.ErrRemoving(w.ID)
	}
	if place.Container != "" {
		if err := launchPlaceValid(place, w.ID); err != nil {
			return workspaces.TerminalPlace{}, err
		}
	}
	chosen := place
	dest, err := LoadRexSpace(dir, w.ID)
	saved := err == nil
	switch {
	case saved:
	case os.IsNotExist(err):
		spaces, sessions, err := rexSpaceSources(ctx, run, dir, w)
		if err != nil {
			return workspaces.TerminalPlace{}, err
		}
		if len(spaces) > 1 {
			names := make([]string, 0, len(sessions))
			for _, n := range sessions {
				names = append(names, "#"+strconv.Itoa(n))
			}
			return workspaces.TerminalPlace{}, fmt.Errorf("%w: sessions %s of workspace %s run in different Rex spaces, so walkie cannot choose one; close all but one of those spaces", ErrBadRecord, strings.Join(names, ", "), w.ID)
		}
		if len(spaces) == 1 {
			dest = spaces[0]
		}
	default:
		return workspaces.TerminalPlace{}, err
	}
	if dest.Session != "" {
		chosen = workspaces.TerminalPlace{Workspace: w.ID, Root: w.Root, Backend: "rex", Container: dest.Session, Socket: dest.Socket, Program: dest.Program}
	}
	if err := KeepOldLaunchPlaces(dir, w.ID, place); err != nil {
		return workspaces.TerminalPlace{}, err
	}
	ready, err := backend.Ensure(ctx, chosen)
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	if !saved || ready.Container != dest.Session || ready.Socket != dest.Socket {
		if err := SaveRexSpace(dir, RexSpaceDest{Workspace: w.ID, Socket: ready.Socket, Program: ready.Program, Session: ready.Container}); err != nil {
			return workspaces.TerminalPlace{}, err
		}
	}
	return ready, nil
}

// KeepOldLaunchPlaces gives every agent of this workspace that saved no place of its own the
// recorded place it relies on now. Such an agent is older than per-launch places, and its
// checks fall back to the record, so a record that moves would move them too. Agents on
// another backend, or with a place of their own, are left alone.
func KeepOldLaunchPlaces(dir, wsID string, old workspaces.TerminalPlace) error {
	if old.Container == "" {
		return nil
	}
	backendOf := func(w workspaces.Workspace, e workspaces.WorkerEntry) string {
		if e.Backend != "" {
			return e.Backend
		}
		return w.Backend
	}
	needs := func(w workspaces.Workspace) bool {
		for _, e := range w.Workers {
			if e.Place == (workspaces.TerminalPlace{}) && backendOf(w, e) == old.Backend {
				return true
			}
		}
		hasDispatcher := w.DispatcherStage != "" || w.DispatcherTerminal != ""
		return hasDispatcher && w.DispatcherPlace == (workspaces.TerminalPlace{}) && w.Backend == old.Backend
	}
	w, err := workspaces.LoadIn(dir, wsID)
	if err != nil {
		return err
	}
	if !needs(w) {
		return nil
	}
	_, err = workspaces.Update(dir, wsID, func(cur *workspaces.Workspace) {
		workers := make([]workspaces.WorkerEntry, len(cur.Workers))
		for i, e := range cur.Workers {
			if e.Place == (workspaces.TerminalPlace{}) && backendOf(*cur, e) == old.Backend {
				e.Place = old
			}
			workers[i] = e
		}
		cur.Workers = workers
		hasDispatcher := cur.DispatcherStage != "" || cur.DispatcherTerminal != ""
		if hasDispatcher && cur.DispatcherPlace == (workspaces.TerminalPlace{}) && cur.Backend == old.Backend {
			cur.DispatcherPlace = old
		}
	})
	if err != nil {
		return fmt.Errorf("cannot keep the old agents' terminal places, so nothing was launched: %w", err)
	}
	return nil
}
