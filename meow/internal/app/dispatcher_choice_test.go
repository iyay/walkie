package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/installer"
	"walkie/internal/launcher"
	"walkie/internal/ownership"
	"walkie/internal/parking"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// coordRig is a By project repository whose workspace is ready, with OMP saved as its
// dispatcher and a fake terminal backend, so a start can be checked without a real agent.
type coordRig struct {
	dir string
	w   workspaces.Workspace
	rec *launchRecorder
}

func newCoordRig(t *testing.T, provisionedWorkspace bool) coordRig {
	t.Helper()
	s, wa, dir := workspaceCLI(t)
	describeAnnouncement(wa)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	t.Setenv("WALKIE_WORKSPACE", "")
	t.Setenv("WALKIE_ROLE", "")
	statedir.WriteFile(installer.LayoutPath(dir), installer.LayoutByProject+"\n")
	statedir.WriteFile(workspaces.DispatcherPath(dir), "OMP\n")
	// The fake launch never runs a dispatcher, so a stand-in binds when the worker waits.
	bindDispatcherOnWait(t, dir)
	rec := &launchRecorder{}
	for _, name := range []string{"tmux", "terminal"} {
		old := terminals.Factories[name]
		terminals.Factories[name] = func(terminals.TermRun) terminals.Backend { return rec }
		t.Cleanup(func() { terminals.Factories[name] = old })
	}
	cwd, _ := os.Getwd()
	w, err := workspaces.For(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if provisionedWorkspace {
		w.Dispatcher = "OMP"
		w.Backend = "terminal"
		c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "shop-api"})
		w.Community, w.Announcement, w.Stage = c.ID, makeGroup(t, s, "Announcement"), wsops.StageAnnouncement
		if err := workspaces.SaveIn(dir, w); err != nil {
			t.Fatal(err)
		}
	}
	return coordRig{dir: dir, w: w, rec: rec}
}

// noSession says session 1 was never made, so no number was reserved.
func noSession(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
		t.Fatalf("a session folder was made: %v", err)
	}
}

func TestStartDispatcherChoiceRequired(t *testing.T) {
	// selfBound checks a start that made its own session the dispatcher: no question, no
	// launch, the role file, the record and the Announcement all name session 1.
	selfBound := func(t *testing.T, r coordRig, code int, out, errOut string) workspaces.Workspace {
		t.Helper()
		if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") {
			t.Fatalf("start: exit %d %q %q, want session 1 bound as dispatcher", code, out, errOut)
		}
		if len(r.rec.launched) != 0 {
			t.Fatalf("launched %+v, want no launch", r.rec.launched)
		}
		d := filepath.Join(r.dir, "sessions", "1")
		if !statedir.IsDispatcherRole(d) {
			t.Fatal("session 1 has no dispatcher role")
		}
		saved, err := workspaces.LoadIn(r.dir, r.w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.DispatcherSession != 1 || saved.Dispatcher != "Claude Code" || saved.DispatcherStage != "registered" {
			t.Fatalf("record %+v, want session 1 running Claude Code", saved)
		}
		if got := strings.TrimSpace(statedir.SessionFile(d, "group")); got == "" || got != saved.Announcement {
			t.Fatalf("group %q, want the Announcement %q", got, saved.Announcement)
		}
		return saved
	}
	// selfStart runs a plain start and checks it bound the caller.
	selfStart := func(t *testing.T, r coordRig) workspaces.Workspace {
		t.Helper()
		code, out, errOut := runTestCLI(t, r.dir, "start")
		return selfBound(t, r, code, out, errOut)
	}
	// worker checks a start that joined as a worker and left the dispatcher record alone.
	worker := func(t *testing.T, r coordRig, code int, out, errOut string) {
		t.Helper()
		if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") {
			t.Fatalf("start: exit %d %q %q, want a worker", code, out, errOut)
		}
		if statedir.IsDispatcherRole(filepath.Join(r.dir, "sessions", "1")) {
			t.Fatal("session 1 became the dispatcher")
		}
	}
	t.Run("a down dispatcher on record is taken over by the caller", func(t *testing.T) {
		r := newCoordRig(t, true)
		selfStart(t, r)
	})
	t.Run("a new workspace is made with the caller as its dispatcher", func(t *testing.T) {
		r := newCoordRig(t, false)
		selfStart(t, r)
	})
	t.Run("a new workspace inside tmux keeps tmux as its terminal", func(t *testing.T) {
		r := newCoordRig(t, false)
		t.Setenv("TMUX_PANE", "%3")
		t.Setenv("TMUX", "/tmp/walkie-test-tmux/default,100,0")
		if saved := selfStart(t, r); saved.Backend != "tmux" {
			t.Fatalf("backend %q, want tmux", saved.Backend)
		}
	})
	t.Run("an already-bound caller keeps its session with no question", func(t *testing.T) {
		r := newCoordRig(t, true)
		if code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "OMP"); code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("first start: exit %d %q %q", code, out, errOut)
		}
		code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1")
		if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") {
			t.Fatalf("repeat start: exit %d %q %q", code, out, errOut)
		}
	})
	t.Run("a bound worker whose dispatcher is down takes over and parks its group", func(t *testing.T) {
		r := newCoordRig(t, true)
		if code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "OMP"); code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("first start: exit %d %q %q", code, out, errOut)
		}
		d := filepath.Join(r.dir, "sessions", "1")
		old := strings.TrimSpace(statedir.SessionFile(d, "group"))
		if old == "" || statedir.IsDispatcherRole(d) {
			t.Fatalf("first start made no worker group: %q", old)
		}
		// The launched OMP never came up, so the dispatcher on record is down.
		if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) { w.DispatcherSession, w.DispatcherStage = 0, "detached" }); err != nil {
			t.Fatal(err)
		}
		r.rec.launched = nil
		code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1")
		selfBound(t, r, code, out, errOut)
		if parked, err := parking.HasParked(r.dir, old); err != nil || !parked {
			t.Fatalf("old worker group %s parked %v %v, want parked", old, parked, err)
		}
	})
	t.Run("a bound worker whose take over fails after the park drops the parked group", func(t *testing.T) {
		r := newCoordRig(t, true)
		if code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "OMP"); code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("first start: exit %d %q %q", code, out, errOut)
		}
		d := filepath.Join(r.dir, "sessions", "1")
		if strings.TrimSpace(statedir.SessionFile(d, "group")) == "" {
			t.Fatal("first start made no worker group")
		}
		if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) { w.DispatcherSession, w.DispatcherStage = 0, "detached" }); err != nil {
			t.Fatal(err)
		}
		// A full folder in place of the role file makes the take over fail after the park.
		if err := os.Remove(filepath.Join(d, statedir.RoleFile)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(d, statedir.RoleFile, "block"), 0o700); err != nil {
			t.Fatal(err)
		}
		r.rec.launched = nil
		code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1")
		if code == 0 || !strings.Contains(errOut, "cannot become the dispatcher") {
			t.Fatalf("start: exit %d %q %q, want a failed take over", code, out, errOut)
		}
		// The group now waits parked for another start, so the session must not point at it.
		if _, err := os.Stat(filepath.Join(d, "group")); !os.IsNotExist(err) {
			t.Fatalf("group file still there: %v", err)
		}
	})
	t.Run("a bound worker started from another workspace leaves its own workspace alone", func(t *testing.T) {
		r := newCoordRig(t, true)
		if code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1", "--dispatcher", "OMP"); code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("first start: exit %d %q %q", code, out, errOut)
		}
		d := filepath.Join(r.dir, "sessions", "1")
		old := strings.TrimSpace(statedir.SessionFile(d, "group"))
		before, err := workspaces.LoadIn(r.dir, r.w.ID)
		if err != nil || old == "" {
			t.Fatalf("first start: group %q, record %v", old, err)
		}
		// The same agent now runs start from a folder of another workspace, which has no
		// dispatcher. Its own workspace must keep its dispatcher and its group.
		enterTestRepo(t, "billing-agent")
		r.rec.launched = nil
		code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "h1")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("second start: exit %d %q %q", code, out, errOut)
		}
		// The agent asked for a dispatcher here, so it must hear why none was taken.
		if !strings.Contains(errOut, "stays a worker of its own workspace") {
			t.Fatalf("second start stderr %q, want the skipped rebind line", errOut)
		}
		after, err := workspaces.LoadIn(r.dir, r.w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.DispatcherSession != before.DispatcherSession || after.Dispatcher != before.Dispatcher {
			t.Fatalf("own workspace dispatcher %s #%d, want %s #%d", after.Dispatcher, after.DispatcherSession, before.Dispatcher, before.DispatcherSession)
		}
		if statedir.IsDispatcherRole(d) {
			t.Fatal("session 1 became a dispatcher")
		}
		if parked, err := parking.HasParked(r.dir, old); err != nil || parked {
			t.Fatalf("worker group %s parked %v %v, want it kept", old, parked, err)
		}
	})
	t.Run("a self bound start keeps its model and runs-in for the pin", func(t *testing.T) {
		r := newCoordRig(t, true)
		code, out, errOut := runTestCLI(t, r.dir, "start", "--model", "opus-test")
		selfBound(t, r, code, out, errOut)
		d := filepath.Join(r.dir, "sessions", "1")
		if got := strings.TrimSpace(statedir.SessionFile(d, "model")); got != "opus-test" {
			t.Fatalf("model %q, want opus-test", got)
		}
		if strings.TrimSpace(statedir.SessionFile(d, "runs-in")) == "" {
			t.Fatal("runs-in was not saved")
		}
	})
	t.Run("a folder with no workspace starts as before", func(t *testing.T) {
		r := newCoordRig(t, false)
		statedir.WriteFile(installer.LayoutPath(r.dir), installer.LayoutSimple+"\n")
		code, out, errOut := runTestCLI(t, r.dir, "start")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
	})
	// The rig's start runs in a plain terminal; these records say the dispatcher ran elsewhere.
	recorded := func(t *testing.T, r coordRig, edit func(w *workspaces.Workspace)) {
		t.Helper()
		if _, err := workspaces.Update(r.dir, r.w.ID, edit); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("a down dispatcher of another terminal is taken over with no question", func(t *testing.T) {
		r := newCoordRig(t, true)
		recorded(t, r, func(w *workspaces.Workspace) { w.Backend = "tmux" })
		selfStart(t, r)
	})
	t.Run("a down dispatcher of another harness is replaced by the caller", func(t *testing.T) {
		r := newCoordRig(t, true)
		recorded(t, r, func(w *workspaces.Workspace) { w.Dispatcher = "Codex" })
		selfStart(t, r)
	})
	t.Run("a stuck launch is taken over by the caller", func(t *testing.T) {
		r := newCoordRig(t, true)
		recorded(t, r, func(w *workspaces.Workspace) { w.DispatcherStage, w.DispatcherTerminal = "uncertain", "%9" })
		if saved := selfStart(t, r); saved.DispatcherTerminal == "%9" {
			t.Fatalf("the stuck terminal stayed on record: %+v", saved)
		}
	})
	t.Run("a record with no harness is taken over by the caller", func(t *testing.T) {
		r := newCoordRig(t, true)
		recorded(t, r, func(w *workspaces.Workspace) { w.Dispatcher = "" })
		selfStart(t, r)
	})
	t.Run("another harness for a down dispatcher still launches that harness", func(t *testing.T) {
		r := newCoordRig(t, true)
		recorded(t, r, func(w *workspaces.Workspace) { w.Backend = "tmux" })
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Codex")
		worker(t, r, code, out, errOut)
		if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "Codex" {
			t.Fatalf("record %+v", saved)
		}
	})
	t.Run("a live dispatcher keeps its place", func(t *testing.T) {
		r := newCoordRig(t, true)
		d := filepath.Join(r.dir, "sessions", "5")
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n")
		clienv.TouchSeen(d)
		recorded(t, r, func(w *workspaces.Workspace) { w.Backend, w.DispatcherSession = "tmux", 5 })
		code, out, errOut := runTestCLI(t, r.dir, "start")
		worker(t, r, code, out, errOut)
		if !strings.Contains(errOut, "dispatcher OMP is live as session #5") {
			t.Fatalf("stderr %q does not name the live dispatcher", errOut)
		}
		if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.DispatcherSession != 5 || saved.Dispatcher != "OMP" {
			t.Fatalf("record changed: %+v", saved)
		}
	})
	t.Run("a workspace saved as none stays none", func(t *testing.T) {
		r := newCoordRig(t, true)
		recorded(t, r, func(w *workspaces.Workspace) { w.Dispatcher = statedir.NoDispatcher })
		code, out, errOut := runTestCLI(t, r.dir, "start")
		worker(t, r, code, out, errOut)
		if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != statedir.NoDispatcher || saved.DispatcherSession != 0 {
			t.Fatalf("record changed: %+v", saved)
		}
	})
	t.Run("a new workspace with an install default of none is made with none", func(t *testing.T) {
		r := newCoordRig(t, false)
		statedir.WriteFile(workspaces.DispatcherPath(r.dir), statedir.NoDispatcher+"\n")
		code, out, errOut := runTestCLI(t, r.dir, "start")
		worker(t, r, code, out, errOut)
		if saved, err := workspaces.LoadIn(r.dir, r.w.ID); err != nil || saved.Dispatcher != statedir.NoDispatcher || saved.DispatcherSession != 0 {
			t.Fatalf("record %+v %v, want none", saved, err)
		}
	})
}

func TestStartDispatcherChoiceValidates(t *testing.T) {
	// Agent is the one name with no launch command; the rest are not harnesses at all.
	for _, bad := range []string{"Nobody", "Agent", "-x", "--new", "OMP; rm", "$(id)"} {
		t.Run(bad, func(t *testing.T) {
			r := newCoordRig(t, true)
			code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", bad)
			if code != 2 || out != "" {
				t.Fatalf("start: exit %d %q %q", code, out, errOut)
			}
			if !strings.Contains(errOut, strconv.Quote(bad)+" is not a dispatcher walkie can launch") || !strings.Contains(errOut, "Claude Code, Codex, OMP, pi, OpenCode") {
				t.Fatalf("stderr does not name the value and the choices: %q", errOut)
			}
			noSession(t, r.dir)
			if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "OMP" {
				t.Fatalf("record changed: %+v", saved)
			}
		})
	}
	t.Run("an empty answer is no answer", func(t *testing.T) {
		r := newCoordRig(t, true)
		// A record with a harness would answer for it, so this one names none.
		if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) { w.Dispatcher = "" }); err != nil {
			t.Fatal(err)
		}
		// With no answer the caller takes the role itself, so nothing is asked.
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "")
		if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if !statedir.IsDispatcherRole(filepath.Join(r.dir, "sessions", "1")) {
			t.Fatal("session 1 is not the dispatcher")
		}
	})
}

func TestStartDispatcherChoiceAnswered(t *testing.T) {
	t.Run("the saved harness is kept, in any case", func(t *testing.T) {
		r := newCoordRig(t, true)
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "omp")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if len(r.rec.launched) != 1 || r.rec.launched[0].Env["WALKIE_HARNESS"] != "OMP" {
			t.Fatalf("launched %+v", r.rec.launched)
		}
	})
	t.Run("a missing dispatcher takes the answer before its launch", func(t *testing.T) {
		r := newCoordRig(t, true)
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Codex")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "Codex" {
			t.Fatalf("record %+v", saved)
		}
		if len(r.rec.launched) != 1 || r.rec.launched[0].Env["WALKIE_HARNESS"] != "Codex" {
			t.Fatalf("launched %+v", r.rec.launched)
		}
	})
	t.Run("a new workspace takes the answer, not the install default", func(t *testing.T) {
		r := newCoordRig(t, false)
		// A new workspace runs its dispatcher in tmux, so tmux is found here, whatever this
		// machine has.
		oldLook := platform.LookProgram
		platform.LookProgram = func(name string) (string, error) { return "/bin/" + name, nil }
		t.Cleanup(func() { platform.LookProgram = oldLook })
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Codex")
		if code != 0 {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if saved, err := workspaces.LoadIn(r.dir, r.w.ID); err != nil || saved.Dispatcher != "Codex" {
			t.Fatalf("record %+v %v", saved, err)
		}
	})
}

func TestStartDispatcherChoiceAfterReuse(t *testing.T) {
	r := newTakeoverRig(t)
	enterTestRepo(t, "shop-api")
	statedir.WriteFile(installer.LayoutPath(r.dir), installer.LayoutByProject+"\n")
	cwd, _ := os.Getwd()
	w, err := workspaces.For(cwd)
	if err != nil {
		t.Fatal(err)
	}
	w.Dispatcher, w.Backend = "OMP", "terminal"
	w.Community, w.Announcement, w.Stage = "120363000000000001@g.us", "120363000000000002@g.us", wsops.StageAnnouncement
	// A live dispatcher keeps its place, so the later starts here are workers and stay on offer.
	live := filepath.Join(r.dir, "sessions", "9")
	if err := os.MkdirAll(live, 0o700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(live, "role"), "dispatcher\n")
	clienv.TouchSeen(live)
	w.DispatcherSession = 9
	if err := workspaces.SaveIn(r.dir, w); err != nil {
		t.Fatal(err)
	}
	// Only a session of this same workspace is offered. Two of them are listed, not taken.
	r.addStoppedSession(t)
	for _, n := range []string{"1", "2"} {
		statedir.WriteFile(filepath.Join(r.dir, "sessions", n, workspaces.File), w.ID+"\n")
	}
	// The reuse offer is the first question; the dispatcher one waits for the next step.
	code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", "thread-2")
	if code != 3 || !strings.HasPrefix(out, "REUSE AVAILABLE\n") || strings.Contains(errOut, "DISPATCHER") {
		t.Fatalf("start: exit %d %q %q, want the reuse offer alone", code, out, errOut)
	}
	// Starting again with --new goes on with the saved dispatcher and asks nothing.
	code, out, errOut = runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", "thread-2", "--new")
	if code != 0 || strings.TrimSpace(out) != "3" || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") {
		t.Fatalf("start --new: exit %d %q %q", code, out, errOut)
	}
}

// Callers from before the rename still pass the old flag names and the old role.
func TestStartDispatcherChoiceOldNames(t *testing.T) {
	r := newCoordRig(t, true)
	code, out, errOut := runTestCLI(t, r.dir, "start", "--coordinator", "Codex")
	if code != 0 || strings.TrimSpace(out) != "1" {
		t.Fatalf("start: exit %d %q %q", code, out, errOut)
	}
	if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "Codex" {
		t.Fatalf("record %+v", saved)
	}
	r = newCoordRig(t, true)
	if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) {
		w.DispatcherTerminal, w.DispatcherStage = "/dev/ttys005", "started"
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WALKIE_WORKSPACE", r.w.ID)
	t.Setenv("WALKIE_ROLE", "coordinator")
	t.Setenv("WALKIE_HARNESS", "OMP")
	if code, out, errOut := runTestCLI(t, r.dir, "start"); code != 0 || strings.Contains(errOut, "DISPATCHER") {
		t.Fatalf("an old-role launch was asked: exit %d %q %q", code, out, errOut)
	}
}

// noneRig is a By project repository where the install saved the given text in the dispatcher
// file (no file when file is empty). PATH holds git, and tmux only when asked, so the machine's
// own tmux never decides a test.
func noneRig(t *testing.T, file string, tmux bool) coordRig {
	t.Helper()
	r := newCoordRig(t, false)
	os.Remove(workspaces.DispatcherPath(r.dir))
	if file != "" {
		statedir.WriteFile(workspaces.DispatcherPath(r.dir), file)
	}
	bin := t.TempDir()
	if git, err := exec.LookPath("git"); err == nil {
		os.Symlink(git, filepath.Join(bin, "git"))
	}
	if tmux {
		os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 0\n"), 0700)
	}
	t.Setenv("PATH", bin)
	return r
}

// noDispatcherQuiet checks a start under none said nothing about a dispatcher.
func noDispatcherQuiet(t *testing.T, errOut string) {
	t.Helper()
	for _, bad := range []string{"DISPATCHER", "dispatcher missing", "dispatcher starting", "launch pending", "stays legacy"} {
		if strings.Contains(errOut, bad) {
			t.Fatalf("stderr mentions %q: %q", bad, errOut)
		}
	}
}

func TestStartWithNoDispatcher(t *testing.T) {
	for _, tmux := range []bool{false, true} {
		for _, file := range []string{"none\n", "none", "  none \n", "\nnone\n\n"} {
			name := strings.NewReplacer("\n", "\\n", " ", "_").Replace(file) + "/tmux=" + strconv.FormatBool(tmux)
			t.Run("a fresh start makes the workspace with none: "+name, func(t *testing.T) {
				r := noneRig(t, file, tmux)
				code, out, errOut := runTestCLI(t, r.dir, "start")
				if code != 0 || strings.TrimSpace(out) != "1" {
					t.Fatalf("start: exit %d %q %q", code, out, errOut)
				}
				noDispatcherQuiet(t, errOut)
				saved, err := workspaces.LoadIn(r.dir, r.w.ID)
				if err != nil || saved.Dispatcher != "none" || saved.Backend != "" || !wsops.Provisioned(saved) {
					t.Fatalf("record %+v %v", saved, err)
				}
				if saved.DispatcherSession != 0 || saved.DispatcherTerminal != "" || saved.DispatcherStage != "" {
					t.Fatalf("a dispatcher was recorded: %+v", saved)
				}
				if len(r.rec.launched) != 0 || r.rec.ensured != 0 {
					t.Fatalf("something was launched: %+v ensured %d", r.rec.launched, r.rec.ensured)
				}
				if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "workspace")); got != r.w.ID {
					t.Fatalf("the session joined %q, want %s", got, r.w.ID)
				}
				if !strings.Contains(errOut, "dispatcher none") {
					t.Fatalf("the join line does not say dispatcher none: %q", errOut)
				}
				code, out, errOut = runTestCLI(t, r.dir, "workspace", "status")
				if code != 0 || !strings.Contains(out, "dispatcher none\n") || strings.Contains(out, "backend") || strings.Contains(out, "launch: pending") || errOut != "" {
					t.Fatalf("status: exit %d %q %q", code, out, errOut)
				}
			})
		}
	}

	t.Run("a later start launches nothing and says nothing about a dispatcher", func(t *testing.T) {
		r := noneRig(t, "none\n", false)
		if code, out, errOut := runTestCLI(t, r.dir, "start"); code != 0 {
			t.Fatalf("first start: exit %d %q %q", code, out, errOut)
		}
		code, out, errOut := runTestCLI(t, r.dir, "start", "--new")
		if code != 0 || strings.TrimSpace(out) != "2" {
			t.Fatalf("second start: exit %d %q %q", code, out, errOut)
		}
		noDispatcherQuiet(t, errOut)
		if len(r.rec.launched) != 0 || r.rec.ensured != 0 {
			t.Fatalf("something was launched: %+v ensured %d", r.rec.launched, r.rec.ensured)
		}
	})

	t.Run("the file turning into a harness does not change a none workspace", func(t *testing.T) {
		r := noneRig(t, "none\n", true)
		if code, out, errOut := runTestCLI(t, r.dir, "start"); code != 0 {
			t.Fatalf("first start: exit %d %q %q", code, out, errOut)
		}
		statedir.WriteFile(workspaces.DispatcherPath(r.dir), "OMP\n")
		code, out, errOut := runTestCLI(t, r.dir, "start", "--new")
		if code != 0 || strings.TrimSpace(out) != "2" {
			t.Fatalf("second start: exit %d %q %q", code, out, errOut)
		}
		noDispatcherQuiet(t, errOut)
		if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "none" || len(r.rec.launched) != 0 {
			t.Fatalf("record %+v launched %+v", saved, r.rec.launched)
		}
	})

	t.Run("the file turning into none does not drop a dispatcher", func(t *testing.T) {
		r := newCoordRig(t, true)
		statedir.WriteFile(workspaces.DispatcherPath(r.dir), "none\n")
		code, out, errOut := runTestCLI(t, r.dir, "start")
		if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		// The down OMP is taken over by the caller, never turned into none.
		if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "Claude Code" || saved.DispatcherSession != 1 || len(r.rec.launched) != 0 {
			t.Fatalf("record %+v launched %+v, want the caller as dispatcher", saved, r.rec.launched)
		}
	})

	t.Run("a record with no dispatcher field takes the caller, never none", func(t *testing.T) {
		r := newCoordRig(t, true)
		statedir.WriteFile(workspaces.DispatcherPath(r.dir), "none\n")
		if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) { w.Dispatcher, w.Backend = "", "" }); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runTestCLI(t, r.dir, "start")
		if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "Claude Code" {
			t.Fatalf("record %+v, want the caller", saved)
		}
	})

	// Anything but the word none is a harness name or nothing, so the caller becomes the
	// dispatcher of the new workspace.
	for _, file := range []string{"", "\n", "None\n", "NONE", "none OMP", "nonexistent", "OMP\n"} {
		t.Run("a fresh start binds the caller when the file holds "+strings.ReplaceAll(strconv.Quote(file), " ", "_"), func(t *testing.T) {
			r := noneRig(t, file, true)
			code, out, errOut := runTestCLI(t, r.dir, "start")
			if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") {
				t.Fatalf("start: exit %d %q %q", code, out, errOut)
			}
			if saved, err := workspaces.LoadIn(r.dir, r.w.ID); err != nil || saved.Dispatcher != "Claude Code" || saved.DispatcherSession != 1 {
				t.Fatalf("record %+v %v, want the caller", saved, err)
			}
		})
	}
	t.Run("a fresh start with no file binds the caller", func(t *testing.T) {
		r := newCoordRig(t, false)
		os.Remove(workspaces.DispatcherPath(r.dir))
		code, _, errOut := runTestCLI(t, r.dir, "start")
		if code != 0 || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") || !strings.Contains(errOut, "is the dispatcher") {
			t.Fatalf("start: exit %d %q", code, errOut)
		}
	})

	t.Run("none is not a harness a person can answer with", func(t *testing.T) {
		r := noneRig(t, "none\n", true)
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "none")
		if code != 2 || out != "" || !strings.Contains(errOut, `"none" is not a dispatcher walkie can launch`) {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if _, err := workspaces.LoadIn(r.dir, r.w.ID); !os.IsNotExist(err) {
			t.Fatalf("a workspace record was made: %v", err)
		}
	})
}

// The explicit commands are the way to opt one repository in, whatever the install saved.
func TestDispatcherExplicitUnderNone(t *testing.T) {
	t.Run("start --dispatcher on a fresh repository makes a workspace with that dispatcher", func(t *testing.T) {
		r := noneRig(t, "none\n", true)
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Codex")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		saved, err := workspaces.LoadIn(r.dir, r.w.ID)
		if err != nil || saved.Dispatcher != "Codex" || saved.Backend != "tmux" {
			t.Fatalf("record %+v %v", saved, err)
		}
		if len(r.rec.launched) != 1 || r.rec.launched[0].Env["WALKIE_HARNESS"] != "Codex" {
			t.Fatalf("launched %+v", r.rec.launched)
		}
	})
	t.Run("start --dispatcher on a fresh repository still needs tmux", func(t *testing.T) {
		r := noneRig(t, "none\n", false)
		code, out, errOut := runTestCLI(t, r.dir, "start", "--dispatcher", "Codex")
		if code != 0 || strings.TrimSpace(out) != "1" || !strings.Contains(errOut, "tmux is not on PATH") {
			t.Fatalf("start: exit %d %q %q", code, out, errOut)
		}
		if _, err := workspaces.LoadIn(r.dir, r.w.ID); !os.IsNotExist(err) {
			t.Fatalf("a workspace record was made: %v", err)
		}
	})
	t.Run("workspace dispatcher on a none workspace records the harness and the next start launches it", func(t *testing.T) {
		r := noneRig(t, "none\n", true)
		if code, out, errOut := runTestCLI(t, r.dir, "start"); code != 0 {
			t.Fatalf("first start: exit %d %q %q", code, out, errOut)
		}
		code, out, errOut := runTestCLI(t, r.dir, "workspace", "dispatcher", "Codex")
		if code != 0 || out != "dispatcher Codex\n" {
			t.Fatalf("workspace dispatcher: exit %d %q %q", code, out, errOut)
		}
		saved, _ := workspaces.LoadIn(r.dir, r.w.ID)
		if saved.Dispatcher != "Codex" || saved.Backend != "tmux" {
			t.Fatalf("record %+v", saved)
		}
		if len(r.rec.launched) != 0 {
			t.Fatalf("the command itself launched %+v", r.rec.launched)
		}
		code, out, errOut = runTestCLI(t, r.dir, "start", "--new", "--dispatcher", "Codex")
		if code != 0 || strings.TrimSpace(out) != "2" {
			t.Fatalf("next start: exit %d %q %q", code, out, errOut)
		}
		if len(r.rec.launched) != 1 || r.rec.launched[0].Env["WALKIE_HARNESS"] != "Codex" {
			t.Fatalf("launched %+v", r.rec.launched)
		}
	})
	t.Run("start --dispatcher on a none workspace replaces none and launches it", func(t *testing.T) {
		r := noneRig(t, "none\n", true)
		if code, out, errOut := runTestCLI(t, r.dir, "start"); code != 0 {
			t.Fatalf("first start: exit %d %q %q", code, out, errOut)
		}
		code, out, errOut := runTestCLI(t, r.dir, "start", "--new", "--dispatcher", "Codex")
		if code != 0 || strings.TrimSpace(out) != "2" {
			t.Fatalf("second start: exit %d %q %q", code, out, errOut)
		}
		saved, _ := workspaces.LoadIn(r.dir, r.w.ID)
		if saved.Dispatcher != "Codex" || saved.Backend != "tmux" {
			t.Fatalf("record %+v", saved)
		}
		if len(r.rec.launched) != 1 || r.rec.launched[0].Env["WALKIE_HARNESS"] != "Codex" {
			t.Fatalf("launched %+v", r.rec.launched)
		}
	})
}

func TestWorkspaceInitWithNoDispatcher(t *testing.T) {
	t.Run("init with no --dispatcher makes the workspace with none when the install saved none", func(t *testing.T) {
		r := noneRig(t, "none\n", false)
		code, out, errOut := runTestCLI(t, r.dir, "workspace", "init")
		if code != 0 {
			t.Fatalf("init: exit %d %q %q", code, out, errOut)
		}
		noDispatcherQuiet(t, errOut)
		if !strings.Contains(out, "dispatcher none\n") || strings.Contains(out, "launch") || strings.Contains(out, "backend") {
			t.Fatalf("init printed %q", out)
		}
		saved, err := workspaces.LoadIn(r.dir, r.w.ID)
		if err != nil || saved.Dispatcher != "none" || saved.Backend != "" || !wsops.Provisioned(saved) {
			t.Fatalf("record %+v %v", saved, err)
		}
		if len(r.rec.launched) != 0 || r.rec.ensured != 0 {
			t.Fatalf("something was launched: %+v ensured %d", r.rec.launched, r.rec.ensured)
		}
		// A second init keeps the record, as it does for any workspace.
		if code, _, errOut := runTestCLI(t, r.dir, "workspace", "init"); code != 0 {
			t.Fatalf("second init: exit %d %q", code, errOut)
		}
	})
	for _, file := range []string{"", "None\n", "OMP\n", "\n"} {
		t.Run("init with no --dispatcher still refuses when the file holds "+strconv.Quote(file), func(t *testing.T) {
			r := noneRig(t, file, true)
			code, _, errOut := runTestCLI(t, r.dir, "workspace", "init")
			if code != 2 || !strings.Contains(errOut, "choose a dispatcher harness") {
				t.Fatalf("init: exit %d %q", code, errOut)
			}
			if _, err := workspaces.LoadIn(r.dir, r.w.ID); !os.IsNotExist(err) {
				t.Fatalf("a workspace record was made: %v", err)
			}
		})
	}
	t.Run("none is not a harness init accepts as an answer", func(t *testing.T) {
		r := noneRig(t, "none\n", true)
		code, _, errOut := runTestCLI(t, r.dir, "workspace", "init", "--dispatcher", "none")
		if code != 2 || !strings.Contains(errOut, `unknown harness "none"`) {
			t.Fatalf("init: exit %d %q", code, errOut)
		}
		if _, err := workspaces.LoadIn(r.dir, r.w.ID); !os.IsNotExist(err) {
			t.Fatalf("a workspace record was made: %v", err)
		}
	})
	t.Run("init under none keeps a backend that was asked for", func(t *testing.T) {
		r := noneRig(t, "none\n", true)
		if code, out, errOut := runTestCLI(t, r.dir, "workspace", "init", "--backend", "tmux"); code != 0 || !strings.Contains(out, "dispatcher none\n") {
			t.Fatalf("init: exit %d %q %q", code, out, errOut)
		}
		if saved, _ := workspaces.LoadIn(r.dir, r.w.ID); saved.Dispatcher != "none" || saved.Backend != "tmux" || len(r.rec.launched) != 0 {
			t.Fatalf("record %+v launched %+v", saved, r.rec.launched)
		}
	})
	t.Run("init --dispatcher under none makes a workspace with that dispatcher", func(t *testing.T) {
		r := noneRig(t, "none\n", true)
		// The fake terminal never registers an agent, so the wait for one is cut short.
		oldTimeout := launcher.LaunchTimeout
		launcher.LaunchTimeout = 50 * time.Millisecond
		t.Cleanup(func() { launcher.LaunchTimeout = oldTimeout })
		code, out, errOut := runTestCLI(t, r.dir, "workspace", "init", "--dispatcher", "Codex", "--backend", "tmux")
		if code != 0 {
			t.Fatalf("init: exit %d %q %q", code, out, errOut)
		}
		saved, _ := workspaces.LoadIn(r.dir, r.w.ID)
		if saved.Dispatcher != "Codex" || saved.Backend != "tmux" || len(r.rec.launched) != 1 {
			t.Fatalf("record %+v launched %+v", saved, r.rec.launched)
		}
	})
}

// Resume all brings back recorded sessions only, so a none workspace never gets a launch.
func TestResumeAllWithNoDispatcher(t *testing.T) {
	a := newAllRig(t)
	if _, err := workspaces.Update(a.state, recWorkspace, func(w *workspaces.Workspace) {
		w.Dispatcher, w.Backend, w.DispatcherSession = "none", "", 0
	}); err != nil {
		t.Fatal(err)
	}
	a.worker(t, 2, "worker")
	code, lines := a.run(t)
	want := []string{"#2 restored", "restored 1, already running 0, pending 0, failed 0"}
	if code != 0 || !slices.Equal(lines, want) {
		t.Fatalf("exit %d output %q, want %q", code, lines, want)
	}
	if !slices.Equal(a.restored, []int{2}) {
		t.Fatalf("restored %v", a.restored)
	}
	if saved, _ := workspaces.LoadIn(a.state, recWorkspace); saved.Dispatcher != "none" || saved.DispatcherTerminal != "" {
		t.Fatalf("record %+v", saved)
	}
}

// A start in a workspace whose record names its dispatcher never asks. A live one keeps its
// place, and so does a paused or quiet one that still runs. Any other, an uncertain launch
// included, is taken over by the caller.
func TestStartSkipsTheQuestionForASavedDispatcher(t *testing.T) {
	// running gives the dispatcher a terminal the fake backend still sees.
	running := func(w *workspaces.Workspace) { w.DispatcherStage, w.DispatcherTerminal = "registered", "term-d" }
	// ownProcess is a harness-pid record of this test process, so it reads as a harness that runs.
	ownProcess := func(t *testing.T) string {
		text, ok := ownership.StartTime(os.Getpid())
		if !ok {
			t.Skip("cannot read the start time of this process")
		}
		at, ok := ownership.StartUnix(text, time.Local)
		if !ok {
			t.Skip("cannot parse the start time of this process")
		}
		return `{"pid":` + strconv.Itoa(os.Getpid()) + `,"start":` + strconv.FormatInt(at, 10) + "}\n"
	}
	// want is live (joins next to a live dispatcher), kept (joins next to a paused one that still
	// runs) or taken (the caller becomes the dispatcher).
	cases := []struct {
		name  string
		setup func(t *testing.T, d string, w *workspaces.Workspace)
		want  string
	}{
		{"bound and live", func(*testing.T, string, *workspaces.Workspace) {}, "live"},
		{"bound but the folder is gone", func(t *testing.T, d string, _ *workspaces.Workspace) {
			if err := os.RemoveAll(d); err != nil {
				t.Fatal(err)
			}
		}, "taken"},
		{"bound but paused", func(t *testing.T, d string, _ *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "stop"), "")
		}, "taken"},
		{"bound but idle", func(t *testing.T, d string, _ *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "idle"), "")
		}, "taken"},
		{"bound but stale", func(t *testing.T, d string, _ *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "seen"), strconv.FormatInt(time.Now().Add(-48*time.Hour).Unix(), 10)+"\n")
		}, "taken"},
		{"bound to a worker", func(t *testing.T, d string, _ *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "role"), "worker\n")
		}, "taken"},
		{"no bound session", func(_ *testing.T, _ string, w *workspaces.Workspace) { w.DispatcherSession = 0 }, "taken"},
		{"an uncertain launch", func(_ *testing.T, _ string, w *workspaces.Workspace) { w.DispatcherStage = "uncertain" }, "taken"},
		{"paused, its terminal still runs", func(t *testing.T, d string, w *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "stop"), "")
			running(w)
		}, "kept"},
		{"idle, its terminal still runs", func(t *testing.T, d string, w *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "idle"), "")
			running(w)
		}, "kept"},
		{"stale, its terminal still runs", func(t *testing.T, d string, w *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "seen"), strconv.FormatInt(time.Now().Add(-48*time.Hour).Unix(), 10)+"\n")
			running(w)
		}, "kept"},
		{"paused, its harness still runs", func(t *testing.T, d string, w *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "stop"), "")
			statedir.WriteFile(filepath.Join(d, "harness-pid"), ownProcess(t))
			w.DispatcherStage = "registered"
		}, "kept"},
		{"idle, its harness still runs", func(t *testing.T, d string, w *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "idle"), "")
			statedir.WriteFile(filepath.Join(d, "harness-pid"), ownProcess(t))
			w.DispatcherStage = "registered"
		}, "kept"},
		{"stale, its harness still runs", func(t *testing.T, d string, w *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "seen"), strconv.FormatInt(time.Now().Add(-48*time.Hour).Unix(), 10)+"\n")
			statedir.WriteFile(filepath.Join(d, "harness-pid"), ownProcess(t))
			w.DispatcherStage = "registered"
		}, "kept"},
		{"paused, the process of its terminal is gone", func(t *testing.T, d string, w *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "stop"), "")
			running(w)
			// This process with a start time it never had reads as a process that ended.
			w.DispatcherPID, w.DispatcherStart = os.Getpid(), 1
		}, "taken"},
		{"paused, the terminal check fails", func(t *testing.T, d string, w *workspaces.Workspace) {
			statedir.WriteFile(filepath.Join(d, "stop"), "")
			running(w)
			old := wsops.StartDispatcher
			wsops.StartDispatcher = func(_ *clienv.Env, _ context.Context, w workspaces.Workspace) (workspaces.Workspace, error) {
				return w, errors.New("the backend cannot be read")
			}
			t.Cleanup(func() { wsops.StartDispatcher = old })
		}, "kept"},
		{"an uncertain launch with a terminal", func(_ *testing.T, _ string, w *workspaces.Workspace) {
			running(w)
			w.DispatcherStage = "uncertain"
		}, "taken"},
		{"a closed dispatcher whose terminal still runs", func(_ *testing.T, _ string, w *workspaces.Workspace) {
			running(w)
			w.DispatcherSession, w.DispatcherStage = 0, "detached"
		}, "taken"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newCoordRig(t, true)
			d := filepath.Join(r.dir, "sessions", "5")
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n")
			clienv.TouchSeen(d)
			w, err := workspaces.LoadIn(r.dir, r.w.ID)
			if err != nil {
				t.Fatal(err)
			}
			w.DispatcherSession = 5
			tc.setup(t, d, &w)
			if err := workspaces.SaveIn(r.dir, w); err != nil {
				t.Fatal(err)
			}
			// The terminal check reads the place of the workspace, so a recorded terminal can be found.
			if err := terminals.SavePlaceIn(r.dir, workspaces.TerminalPlace{Workspace: w.ID, Root: w.Root, Backend: "terminal", Container: "fake-1"}); err != nil {
				t.Fatal(err)
			}
			code, out, errOut := runTestCLI(t, r.dir, "start")
			switch tc.want {
			case "live":
				// The rest of the start is the one a start with --dispatcher OMP runs.
				if code != 0 || strings.TrimSpace(out) != "1" || !strings.Contains(errOut, "dispatcher OMP is live as session #5") || !strings.Contains(errOut, "joined workspace") {
					t.Fatalf("start: exit %d %q %q, want a join with the live line", code, out, errOut)
				}
				return
			case "kept":
				if code != 0 || strings.TrimSpace(out) != "1" || !strings.Contains(errOut, "dispatcher OMP is paused as session #5; walkie resume 5 wakes it") || !strings.Contains(errOut, "joined workspace") {
					t.Fatalf("start: exit %d %q %q, want a join with the paused line", code, out, errOut)
				}
				if statedir.IsDispatcherRole(filepath.Join(r.dir, "sessions", "1")) || len(r.rec.launched) != 0 {
					t.Fatalf("session 1 took the role or a dispatcher was launched: %+v", r.rec.launched)
				}
				if saved, err := workspaces.LoadIn(r.dir, r.w.ID); err != nil || saved.DispatcherSession != 5 || saved.Dispatcher != "OMP" {
					t.Fatalf("record %+v %v, want session 5 still the OMP dispatcher", saved, err)
				}
				return
			}
			if code != 0 || strings.TrimSpace(out) != "1" || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") || !statedir.IsDispatcherRole(filepath.Join(r.dir, "sessions", "1")) {
				t.Fatalf("start: exit %d %q %q, want the caller bound as dispatcher", code, out, errOut)
			}
		})
	}
}

// A workspace made with no dispatcher never asks and never says one is live.
func TestStartWithNoDispatcherSaysNothingLive(t *testing.T) {
	r := newCoordRig(t, true)
	w, err := workspaces.LoadIn(r.dir, r.w.ID)
	if err != nil {
		t.Fatal(err)
	}
	w.Dispatcher = statedir.NoDispatcher
	if err := workspaces.SaveIn(r.dir, w); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, r.dir, "start")
	if code != 0 || strings.Contains(errOut, "is live as session") || strings.Contains(errOut, "DISPATCHER CHOICE REQUIRED") {
		t.Fatalf("start: exit %d %q %q, want a plain join", code, out, errOut)
	}
}

// bindDispatcherOnWait stands in for the dispatcher a test launch starts but never runs. The
// first time a worker start waits, every launching record in dir gets a bound dispatcher
// session, the one field the wait looks for. The clock is fake, so no test
// sleeps for real, and starts that run side by side share it safely.
func bindDispatcherOnWait(t *testing.T, dir string) {
	t.Helper()
	var mu sync.Mutex
	now := time.Unix(1000, 0)
	oldNow, oldSleep := workspaces.BindWaitNow, workspaces.BindWaitSleep
	workspaces.BindWaitNow = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	workspaces.BindWaitSleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
		paths, _ := filepath.Glob(filepath.Join(dir, workspaces.DirName, "*.json"))
		for _, p := range paths {
			id := strings.TrimSuffix(filepath.Base(p), ".json")
			if _, err := workspaces.Update(dir, id, func(w *workspaces.Workspace) {
				if w.DispatcherSession == 0 && workspaces.DispatcherMayBind(*w) {
					// Only the session is set: the launch stage stays as the launch left it, so
					// tests that check the launch still see what it wrote.
					w.DispatcherSession = fakeDispatcherSession
				}
			}); err != nil {
				t.Errorf("cannot bind the stand-in dispatcher of %s: %v", id, err)
			}
		}
		return ctx.Err()
	}
	t.Cleanup(func() { workspaces.BindWaitNow, workspaces.BindWaitSleep = oldNow, oldSleep })
}

// fakeDispatcherSession is the session number a stand-in dispatcher binds as. No real session
// folder has it, so nothing else mistakes it for a live agent.
const fakeDispatcherSession = 8
