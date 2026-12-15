package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/phonestart"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// replaceBackend is a fake terminal that sees the dispatcher until it is stopped. stillSees
// and readyErr play a backend that, after the stop, still sees the terminal or cannot answer.
type replaceBackend struct {
	stopRecorder
	stillSees bool
	readyErr  error
}

func (b *replaceBackend) Ready(_ context.Context, _ workspaces.TerminalPlace, terminal string) (bool, error) {
	if !slices.Contains(b.stopped, terminal) {
		return true, nil
	}
	if b.readyErr != nil {
		return false, b.readyErr
	}
	return b.stillSees, nil
}

// newReplaceRig is a ready workspace whose OMP dispatcher runs as session 1 in terminal term-c.
func newReplaceRig(t *testing.T) (coordRig, *replaceBackend) {
	t.Helper()
	r := newCoordRig(t, true)
	b := &replaceBackend{}
	old := terminals.Factories["terminal"]
	terminals.Factories["terminal"] = func(terminals.TermRun) terminals.Backend { return b }
	t.Cleanup(func() { terminals.Factories["terminal"] = old })
	place := workspaces.TerminalPlace{Workspace: r.w.ID, Root: r.w.Root, Backend: "terminal", Container: "fake-1"}
	if err := terminals.SavePlaceIn(r.dir, place); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(r.dir, "sessions", "1")
	os.MkdirAll(d, 0700)
	statedir.WriteFile(filepath.Join(d, "workspace"), r.w.ID+"\n")
	statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n")
	statedir.WriteFile(filepath.Join(d, "harness"), "OMP\n")
	statedir.WriteFile(filepath.Join(d, "group"), r.w.Announcement+"\n")
	w, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) {
		w.DispatcherSession, w.DispatcherTerminal, w.DispatcherStage = 1, "term-c", "registered"
		w.DispatcherPlace = place
		// A worker the replace must leave alone on every path.
		w.Workers = []workspaces.WorkerEntry{{Launch: "w1", Terminal: "term-w", Session: 9, Stage: "registered", Harness: "Codex"}}
	})
	if err != nil {
		t.Fatal(err)
	}
	r.w = w
	return r, b
}

// keepsWorkers says the worker the rig made is still on record as it was.
func keepsWorkers(t *testing.T, r coordRig) {
	t.Helper()
	saved, _ := workspaces.LoadIn(r.dir, r.w.ID)
	// A start that joins adds its own entry; the one already there must stay as it was.
	i := saved.WorkerIndex("w1")
	if i < 0 || saved.Workers[i].Terminal != "term-w" || saved.Workers[i].Session != 9 {
		t.Fatalf("the worker binding changed: %+v", saved.Workers)
	}
	if saved.Announcement != r.w.Announcement || saved.Community != r.w.Community {
		t.Fatalf("the Announcement changed: %+v", saved)
	}
}

func TestDispatcherReplaceNeedsConfirmation(t *testing.T) {
	for name, extra := range map[string][]string{
		"no confirmation":   nil,
		"a wrong number":    {"--replace-dispatcher", "7"},
		"not a number":      {"--replace-dispatcher", "x"},
		"a negative number": {"--replace-dispatcher", "-1"},
	} {
		t.Run(name, func(t *testing.T) {
			r, b := newReplaceRig(t)
			before := stateSnapshot(t, r.dir)
			args := append([]string{"start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "Codex"}, extra...)
			code, out, errOut := runTestCLI(t, r.dir, args...)
			if out != "" || len(b.stopped) != 0 || len(b.launched) != 0 {
				t.Fatalf("exit %d %q %q stopped %v launched %d", code, out, errOut, b.stopped, len(b.launched))
			}
			if extra == nil || extra[1] == "7" {
				if code != 4 || !strings.HasPrefix(errOut, "DISPATCHER REPLACE NEEDS CONFIRMATION") || !strings.Contains(errOut, "#1") || !strings.Contains(errOut, "OMP") {
					t.Fatalf("exit %d %q", code, errOut)
				}
			} else if code != 2 {
				t.Fatalf("a bad number: exit %d %q", code, errOut)
			}
			if changed := stateChanges(before, stateSnapshot(t, r.dir)); len(changed) != 0 {
				t.Fatalf("a refused start changed %v", changed)
			}
			if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "OMP" || saved.DispatcherSession != 1 || saved.DispatcherTerminal != "term-c" {
				t.Fatalf("record %+v", saved)
			}
		})
	}
}

func TestDispatcherReplaceConfirmed(t *testing.T) {
	r, b := newReplaceRig(t)
	code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "Codex", "--replace-dispatcher", "1")
	if code != 0 || strings.TrimSpace(out) != "1" {
		t.Fatalf("start: exit %d %q %q", code, out, errOut)
	}
	if len(b.stopped) != 1 || b.stopped[0] != "term-c" {
		t.Fatalf("stopped %v", b.stopped)
	}
	// The old dispatcher session was closed, so its freed number went to this worker.
	if role := strings.TrimSpace(readSessionFile(t, r.dir, 1, "role")); role != "worker" {
		t.Fatalf("session 1 is still %q", role)
	}
	saved, _ := workspaces.LoadIn(r.dir, r.w.ID)
	if saved.Dispatcher != "Codex" || saved.Announcement != r.w.Announcement || saved.Community != r.w.Community {
		t.Fatalf("record %+v", saved)
	}
	if len(b.launched) != 1 || b.launched[0].Env["WALKIE_HARNESS"] != "Codex" {
		t.Fatalf("launched %+v", b.launched)
	}
	keepsWorkers(t, r)
	// A second start that names the new harness finds it chosen and stops nothing more.
	code, out, errOut = runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "Codex", "--replace-dispatcher", "1")
	if code != 0 || strings.TrimSpace(out) != "1" || len(b.stopped) != 1 || len(b.launched) != 1 {
		t.Fatalf("repeat: exit %d %q %q stopped %v launched %d", code, out, errOut, b.stopped, len(b.launched))
	}
}

func TestDispatcherReplaceFailuresKeepTheChoice(t *testing.T) {
	cases := map[string]func(b *replaceBackend){
		"the stop is refused":        func(b *replaceBackend) { b.refuse = true },
		"the terminal is still seen": func(b *replaceBackend) { b.stillSees = true },
		"the backend cannot say":     func(b *replaceBackend) { b.readyErr = errors.New("backend down") },
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			r, b := newReplaceRig(t)
			set(b)
			code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "Codex", "--replace-dispatcher", "1")
			if code != 1 || out != "" || !strings.Contains(errOut, "not replaced") {
				t.Fatalf("start: exit %d %q %q", code, out, errOut)
			}
			if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "OMP" {
				t.Fatalf("the choice changed: %+v", saved)
			}
			if len(b.launched) != 0 {
				t.Fatalf("launched %+v", b.launched)
			}
			keepsWorkers(t, r)
		})
	}
}

func TestDispatcherReplaceClosesBeforeTheChoice(t *testing.T) {
	r, b := newReplaceRig(t)
	// The sessions folder takes no removal, so the stopped dispatcher's session cannot close.
	sessions := filepath.Join(r.dir, "sessions")
	if err := os.Chmod(sessions, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(sessions, 0700) })
	code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "Codex", "--replace-dispatcher", "1")
	if code != 1 || out != "" || !strings.Contains(errOut, "did not close") {
		t.Fatalf("start: exit %d %q %q", code, out, errOut)
	}
	if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "OMP" || len(b.launched) != 0 {
		t.Fatalf("record %+v launched %d", saved, len(b.launched))
	}
}

func TestDispatcherReplaceRechecksUnderTheLock(t *testing.T) {
	r, b := newReplaceRig(t)
	// Another start replaced the dispatcher while this one waited for the lock: session 5
	// coordinates now, so the confirmation for session 1 no longer holds.
	if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) {
		w.Dispatcher, w.DispatcherSession, w.DispatcherTerminal = "pi", 5, "term-9"
	}); err != nil {
		t.Fatal(err)
	}
	var errOut strings.Builder
	c := &cli{Env: clienv.Env{Dir: r.dir, Out: &strings.Builder{}, Err: &errOut}}
	if code := phonestart.ReplaceLiveDispatcher(&c.Env, context.Background(), r.w.ID, "Codex", 1); code != 4 {
		t.Fatalf("exit %d %q", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "#5") || len(b.stopped) != 0 {
		t.Fatalf("stderr %q stopped %v", errOut.String(), b.stopped)
	}
	if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "pi" || saved.DispatcherSession != 5 {
		t.Fatalf("record %+v", saved)
	}
}

func TestDispatcherReplaceRefusesWithNoTerminal(t *testing.T) {
	r, b := newReplaceRig(t)
	// A dispatcher bound by hand has a live session but no terminal walkie could stop.
	if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) {
		w.DispatcherTerminal, w.DispatcherPlace = "", workspaces.TerminalPlace{}
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1000, 0)
	statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "harness-pid"), `{"pid":9800901,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
	useFakeProcs(t, map[int]fakeProc{9800901: {ppid: 1, command: "omp", start: lstart(at)}})
	code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "Codex", "--replace-dispatcher", "1")
	if code != 1 || out != "" || !strings.Contains(errOut, "not replaced") {
		t.Fatalf("start: exit %d %q %q", code, out, errOut)
	}
	if len(b.stopped) != 0 || len(b.launched) != 0 {
		t.Fatalf("stopped %v launched %d", b.stopped, len(b.launched))
	}
	if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "OMP" || saved.DispatcherSession != 1 {
		t.Fatalf("record %+v", saved)
	}
	if strings.TrimSpace(readSessionFile(t, r.dir, 1, "role")) != "dispatcher" {
		t.Fatal("the old dispatcher session was closed")
	}
	keepsWorkers(t, r)
}

func TestDispatcherReplaceRaceStopsOnce(t *testing.T) {
	r, b := newReplaceRig(t)
	args := func(id string) []string {
		return []string{"start", "--harness", "Claude Code", "--harness-id", id, "--dispatcher", "Codex", "--replace-dispatcher", "1"}
	}
	// The second start runs while the first one holds the launch lock and is stopping the old
	// dispatcher, so it can only go on once the first is done.
	second := make(chan int, 1)
	b.onStop = func() {
		b.onStop = nil
		go func() {
			code, _, _ := runTestCLI(t, r.dir, args("h2")...)
			second <- code
		}()
	}
	if code, out, errOut := runTestCLI(t, r.dir, args("h1")...); code != 0 {
		t.Fatalf("first: exit %d %q %q", code, out, errOut)
	}
	// A regression that never reaches the stop would never start the second one, so the wait
	// has an end.
	select {
	case code := <-second:
		if code != 0 {
			t.Fatalf("second: exit %d", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the second start never ran")
	}
	if len(b.stopped) != 1 || len(b.launched) != 1 {
		t.Fatalf("stopped %v launched %d, want one of each", b.stopped, len(b.launched))
	}
	keepsWorkers(t, r)
}
