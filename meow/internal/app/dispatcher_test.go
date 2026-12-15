package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/harnesskit"
	"walkie/internal/lifecycle"
	"walkie/internal/ownership"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

func dispatcherRig(t *testing.T) (string, workspaces.Workspace) {
	t.Helper()
	s, _, dir := newTestServer(t)
	_ = s
	const wsID = "ws_ab12cd34ef56ab78"
	ws := workspaces.Workspace{ID: wsID, Root: t.TempDir(), Name: "proj", Kind: "dir", Dispatcher: "Codex", Backend: "tmux", Stage: wsops.StageAnnouncement, DispatcherSession: 1, DispatcherTerminal: "term-c"}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "workspace"), wsID+"\n")
	statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n")
	statedir.WriteFile(filepath.Join(d, "harness"), "Codex\n")
	clienv.TouchSeen(d)
	return dir, ws
}

func TestDispatcherLifecycle(t *testing.T) {
	t.Run("closing a dispatcher detaches it and keeps the channel", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		if err := cmdline.DetachDispatcher(dir, 1); err != nil {
			t.Fatalf("detach: %v", err)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		// The binding is what a close ends. The launch record stays, because the harness keeps
		// running: losing it would let the next start put a second dispatcher in the container.
		if saved.DispatcherSession != 0 || saved.DispatcherTerminal != "term-c" || saved.Announcement != "" {
			t.Fatalf("record %+v", saved)
		}
		if saved.DispatcherStage != "detached" {
			t.Fatalf("stage %q", saved.DispatcherStage)
		}
	})

	t.Run("a detached dispatcher that still runs is never started twice", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		if err := cmdline.DetachDispatcher(dir, 1); err != nil {
			t.Fatal(err)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		rec := &launchRecorder{}
		l := &wsops.WorkspaceLaunch{State: dir, Backend: rec, Cfg: harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}},
			Bind: func(string, int) error { return nil },
			Wait: func(context.Context, string, string, string) (int, error) { return 9, nil },
		}
		if _, _, err := l.Run(context.Background(), saved); err == nil || !strings.Contains(err.Error(), "detached") {
			t.Fatalf("run: %v", err)
		}
		if len(rec.launched) != 0 {
			t.Fatalf("launched %d", len(rec.launched))
		}
	})

	t.Run("a closed dispatcher whose process is gone starts a new one", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		if err := cmdline.DetachDispatcher(dir, 1); err != nil {
			t.Fatal(err)
		}
		// The user ended the harness, so the backend no longer sees that terminal.
		rec := &launchRecorder{notReady: true}
		l := &wsops.WorkspaceLaunch{State: dir, Backend: rec, Cfg: harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}},
			Bind: func(string, int) error { return nil },
			Wait: func(context.Context, string, string, string) (int, error) { return 9, nil },
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, steps, err := l.Run(context.Background(), saved)
		if err != nil {
			t.Fatalf("run: %v (%v)", err, steps)
		}
		if len(rec.launched) != 2 {
			t.Fatalf("launched %d, want a dispatcher and a worker", len(rec.launched))
		}
		if got.DispatcherTerminal == "" || got.DispatcherSession != 9 {
			t.Fatalf("record %+v", got)
		}
	})

	t.Run("a gone dispatcher record no longer blocks a harness change", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		if err := cmdline.DetachDispatcher(dir, 1); err != nil {
			t.Fatal(err)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		cleared, err := wsops.ReconcileDispatcher(context.Background(), dir, saved, &launchRecorder{notReady: true}, workspaces.TerminalPlace{Workspace: ws.ID})
		if err != nil {
			t.Fatal(err)
		}
		if cleared.DispatcherTerminal != "" {
			t.Fatalf("record %+v", cleared)
		}
		if _, err := wsops.ReplaceDispatcher(dir, ws.ID, "Claude Code", time.Now()); err != nil {
			t.Fatalf("replace: %v", err)
		}
	})

	t.Run("a live dispatcher is not replaced", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		if _, err := wsops.ReplaceDispatcher(dir, ws.ID, "Claude Code", time.Now()); err == nil {
			t.Fatal("a live dispatcher was replaced")
		}
		saved, _ := workspaces.LoadIn(dir, ws.ID)
		if saved.Dispatcher != "Codex" {
			t.Fatalf("harness became %q", saved.Dispatcher)
		}
	})

	t.Run("a stopped dispatcher can be replaced once", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		statedir.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), "")
		// walkie agent stop clears the launch record with the process it stopped.
		ws.DispatcherTerminal = ""
		if err := workspaces.SaveIn(dir, ws); err != nil {
			t.Fatal(err)
		}
		got, err := wsops.ReplaceDispatcher(dir, ws.ID, "Claude Code", time.Now())
		if err != nil {
			t.Fatalf("replace: %v", err)
		}
		if got.Dispatcher != "Claude Code" || got.DispatcherSession != 0 {
			t.Fatalf("record %+v", got)
		}
	})

	t.Run("a recorded dispatcher process blocks a harness change", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		statedir.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), "")
		if _, err := wsops.ReplaceDispatcher(dir, ws.ID, "Claude Code", time.Now()); err == nil {
			t.Fatal("the harness changed while a dispatcher process was still recorded")
		}
	})

	t.Run("an unknown harness is refused", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		if _, err := wsops.ReplaceDispatcher(dir, ws.ID, "Nope", time.Now()); err == nil {
			t.Fatal("an unknown harness was recorded")
		}
	})

	t.Run("a dispatcher close keeps its group and community", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		_ = strconv.Itoa(1)
		// The detach path touches only the workspace record: the session's own group file and
		// the Announcement id stay where they were.
		statedir.WriteFile(filepath.Join(dir, "sessions", "1", "group"), "120363000000000005@g.us\n")
		ws.Announcement = "120363000000000003@g.us"
		workspaces.SaveIn(dir, ws)
		if err := cmdline.DetachDispatcher(dir, 1); err != nil {
			t.Fatal(err)
		}
		saved, _ := workspaces.LoadIn(dir, ws.ID)
		if saved.Announcement != "120363000000000003@g.us" {
			t.Fatalf("detach cleared Announcement: %+v", saved)
		}
		if got := statedir.SessionFile(filepath.Join(dir, "sessions", "1"), "group"); got == "" {
			t.Fatal("detach removed the session group file")
		}
	})
}

// A dispatcher whose session folder is gone keeps no Announcement binding, so a later session
// that gets the same number never inherits it.
func TestReplaceDispatcherClearsMissingSession(t *testing.T) {
	dir, ws := dispatcherRig(t)
	ws.DispatcherTerminal, ws.DispatcherPID, ws.DispatcherStart = "", 77, 5
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	// The folder is gone, the clearest sign the owner is gone too.
	if err := os.RemoveAll(filepath.Join(dir, "sessions", "1")); err != nil {
		t.Fatal(err)
	}
	got, err := wsops.ReplaceDispatcher(dir, ws.ID, "Claude Code", time.Now())
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if got.DispatcherSession != 0 || got.DispatcherPID != 0 || got.DispatcherStart != 0 {
		t.Fatalf("a gone dispatcher stayed bound: %+v", got)
	}
}

// No close, prune or freed number may leave a workspace's Announcement: every one of them asks
// the daemon to leave, so the daemon is where it is refused.
func TestCloseDispatcherKeepsAnnouncement(t *testing.T) {
	s, wa, dir := newTestServer(t)
	if c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "Claude"}); !c.OK {
		t.Fatalf("community %+v", c)
	}
	g := makeGroup(t, s, "@1 · ann")
	ws := workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: t.TempDir(), Name: "proj", Kind: "dir", Announcement: g, Stage: wsops.StageAnnouncement}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	if r := s.handle(wire.Request{Cmd: "leave", To: g}); r.OK || len(wa.left) != 0 {
		t.Fatalf("the Announcement was left: %+v left=%v", r, wa.left)
	}

	// The full close of a dispatcher whose group is the Announcement still finishes.
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
	statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n")
	statedir.WriteFile(filepath.Join(d, "group"), g+"\n")
	ws.DispatcherSession = 1
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runTestCLI(t, dir, "close", "1"); code != 0 || len(wa.left) != 0 {
		t.Fatalf("close: exit %d %q left=%v", code, out, wa.left)
	}
	if got, _ := workspaces.LoadIn(dir, ws.ID); got.DispatcherSession != 0 {
		t.Fatalf("close kept the dispatcher binding: %+v", got)
	}
}

// A dispatcher that started but never registered, or registered and then exited, is gone once
// the backend no longer sees it: init clears it and starts a new one instead of stopping cold.
func TestStartedDispatcherGoneIsReconciled(t *testing.T) {
	for _, stage := range []string{"started", "registered"} {
		t.Run(stage, func(t *testing.T) {
			dir, ws := dispatcherRig(t)
			ws.DispatcherStage = stage
			ws.DispatcherSession = 0
			if err := workspaces.SaveIn(dir, ws); err != nil {
				t.Fatal(err)
			}
			rec := &launchRecorder{notReady: true}
			l := &wsops.WorkspaceLaunch{State: dir, Backend: rec, Cfg: harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}},
				Bind: func(string, int) error { return nil },
				Wait: func(context.Context, string, string, string) (int, error) { return 9, nil },
			}
			if _, _, err := l.Run(context.Background(), ws); err != nil {
				t.Fatalf("init: %v", err)
			}
			if len(rec.launched) == 0 || rec.launched[0].Env["WALKIE_ROLE"] != "dispatcher" {
				t.Fatalf("launches %+v", rec.launched)
			}
		})
	}

	t.Run("a backend that cannot be reached still refuses", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		ws.DispatcherStage = "started"
		if err := workspaces.SaveIn(dir, ws); err != nil {
			t.Fatal(err)
		}
		if _, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, &readyFails{}, workspaces.TerminalPlace{Workspace: ws.ID}); err == nil {
			t.Fatal("an unreachable backend cleared the dispatcher")
		}
	})
}

// readyFails is a backend that cannot tell whether a terminal runs.
type readyFails struct{ launchRecorder }

func (*readyFails) Ready(context.Context, workspaces.TerminalPlace, string) (bool, error) {
	return false, errors.New("backend unreachable")
}

// A healed container restarts its ids, so the dispatcher's own process decides whether it runs.
func TestReconcileClearsADispatcherWhoseRecordedProcessIsGone(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	at := time.Unix(1000, 0)
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.DispatcherStage = "registered"
		cur.DispatcherTerminal = "%1"
		cur.DispatcherPID = 9800104
		cur.DispatcherStart = at.Unix()
	})
	if err != nil {
		t.Fatal(err)
	}
	useFakeProcs(t, nil)
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if got.DispatcherTerminal != "" || got.DispatcherStage != "" {
		t.Fatalf("dispatcher %+v, want it cleared", got)
	}
}

// A dispatcher that restarted in its container runs in a new process, so the session's own
// harness process decides; the pid the launch read is stale.
func TestReconcileKeepsADispatcherWhoseSessionRuns(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	at := time.Unix(1000, 0)
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.DispatcherStage = "registered"
		cur.DispatcherTerminal = "%1"
		cur.DispatcherPID = 9800301
		cur.DispatcherStart = at.Unix()
	})
	if err != nil {
		t.Fatal(err)
	}
	useFakeProcs(t, map[int]fakeProc{9800302: {ppid: 1, command: "codex", start: lstart(at)}})
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-pid"), `{"pid":9800302,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if got.DispatcherTerminal != "%1" {
		t.Fatalf("dispatcher %+v, want the live record kept", got)
	}
}

// A dispatcher resumed under a new process keeps that process when its session closes, so the
// next init still sees a live dispatcher in the container.
func TestADetachedDispatcherKeepsTheProcessThatRuns(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	at := time.Unix(1000, 0)
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.DispatcherStage = "registered"
		cur.DispatcherTerminal = "%1"
		cur.DispatcherPID = 9800401
		cur.DispatcherStart = at.Unix()
	})
	if err != nil {
		t.Fatal(err)
	}
	useFakeProcs(t, map[int]fakeProc{9800402: {ppid: 1, command: "codex", start: lstart(at)}})
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-pid"), `{"pid":9800402,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
	if err := cmdline.DetachDispatcher(dir, 1); err != nil {
		t.Fatal(err)
	}
	got, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DispatcherSession != 0 || got.DispatcherStage != "detached" {
		t.Fatalf("dispatcher %+v, want it detached", got)
	}
	if got.DispatcherPID != 9800402 {
		t.Fatalf("pid %d, want the process that runs now", got.DispatcherPID)
	}
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := wsops.ReconcileDispatcher(context.Background(), dir, got, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if kept.DispatcherTerminal != "%1" {
		t.Fatalf("dispatcher %+v, want the live record kept", kept)
	}
}

// A launch may leave no pid to check, so a dispatcher whose terminal is gone is stale even
// with no process record; a ready terminal still keeps it.
func TestReconcileClearsADispatcherWithNoProcessRecord(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.DispatcherStage = "started"
		cur.DispatcherTerminal = "%1"
		cur.DispatcherPID, cur.DispatcherStart = 0, 0
	})
	if err != nil {
		t.Fatal(err)
	}
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.notReady = true
	got, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if got.DispatcherTerminal != "" || got.DispatcherStage != "" {
		t.Fatalf("dispatcher %+v, want it cleared", got)
	}
}

func TestReconcileKeepsADispatcherWithAReadyTerminal(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.DispatcherStage = "started"
		cur.DispatcherTerminal = "%1"
		cur.DispatcherPID, cur.DispatcherStart = 0, 0
	})
	if err != nil {
		t.Fatal(err)
	}
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if got.DispatcherTerminal != "%1" {
		t.Fatalf("dispatcher %+v, want the ready terminal kept", got)
	}
}

// A dispatcher run while another backend's destination answers keeps addressing its own
// container: the launch backend stands in only for a record that never saved one.
func TestDispatcherRunUsesItsOwnContainerAfterADestinationChange(t *testing.T) {
	dir, ws := dispatcherRig(t)
	placeA := workspaces.TerminalPlace{Workspace: ws.ID, Root: ws.Root, Backend: "tmux", Container: "walkie-ab12"}
	if err := terminals.SavePlaceIn(dir, placeA); err != nil {
		t.Fatal(err)
	}
	if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.DispatcherStage = "registered"
		cur.DispatcherPlace = placeA
		cur.DispatcherPID, cur.DispatcherStart = 0, 0
	}); err != nil {
		t.Fatal(err)
	}
	// The destination moves to another container while the dispatcher runs in A.
	placeB := placeA
	placeB.Container = "walkie-zz99"
	if err := terminals.SavePlaceIn(dir, placeB); err != nil {
		t.Fatal(err)
	}
	ws, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	// B answers not-ready while A still runs the dispatcher: only a check in A is true.
	ready := map[string]bool{"walkie-ab12": true}
	backends := map[string]*stopRecorder{"tmux": {}}
	old := terminals.Factories["tmux"]
	terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend {
		return &containerReady{stopRecorder: backends["tmux"], ready: ready}
	}
	t.Cleanup(func() { terminals.Factories["tmux"] = old })
	rec := backends["tmux"]
	got, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, placeB)
	if err != nil {
		t.Fatal(err)
	}
	if got.DispatcherTerminal != "term-c" {
		t.Fatalf("dispatcher %+v, want the record kept", got)
	}
	for _, p := range rec.readyPlaces {
		if p.Container != "walkie-ab12" {
			t.Fatalf("checked %+v, want only the dispatcher's own container", rec.readyPlaces)
		}
	}
}

// containerReady answers Ready per container, so a test can prove which one was checked.
type containerReady struct {
	*stopRecorder
	ready map[string]bool
}

func (c *containerReady) Ready(_ context.Context, place workspaces.TerminalPlace, _ string) (bool, error) {
	c.readyPlaces = append(c.readyPlaces, place)
	return c.ready[place.Container], nil
}

func TestDispatcherRoleCompatibility(t *testing.T) {
	for _, role := range []string{"dispatcher", "coordinator"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			statedir.WriteFile(filepath.Join(dir, statedir.RoleFile), role+"\n")
			if !statedir.IsDispatcherRole(dir) {
				t.Fatal("dispatcher role not recognized")
			}
		})
	}
}

func TestDispatcherForgetRoutesClearPin(t *testing.T) {
	for _, route := range []string{"detach", "replace", "reconcile", "free", "stop", "stale stop"} {
		t.Run(route, func(t *testing.T) {
			s, rec, dir, ws := stopRig(t)
			ws.AnnouncementPin = 1
			if route == "replace" || route == "stale stop" {
				ws.DispatcherTerminal = ""
			}
			if route == "reconcile" {
				ws.DispatcherStage = "started"
				rec.notReady = true
			}
			if err := workspaces.SaveIn(dir, ws); err != nil {
				t.Fatal(err)
			}
			var err error
			switch route {
			case "detach":
				err = cmdline.DetachDispatcher(dir, 1)
			case "replace":
				statedir.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), "")
				_, err = wsops.ReplaceDispatcher(dir, ws.ID, "OMP", time.Now())
			case "reconcile":
				place, _ := terminals.LoadPlaceIn(dir, ws.ID)
				_, err = wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, place)
			case "free":
				err = lifecycle.FreeDead(&newCLI(dir).Env, context.Background(), 1)
			default:
				if r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}}); !r.OK {
					t.Fatalf("stop %+v", r)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := workspaces.LoadIn(dir, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.DispatcherSession != 0 || got.AnnouncementPin != 0 {
				t.Fatalf("forgotten owner kept its pin: %+v", got)
			}
		})
	}
}

func TestDispatcherDetachPreservesOtherPinAndNewOwner(t *testing.T) {
	for _, owner := range []int{1, 3} {
		t.Run(strconv.Itoa(owner), func(t *testing.T) {
			dir, ws := dispatcherRig(t)
			ws.DispatcherSession = owner
			ws.AnnouncementPin = 3
			workspaces.SaveIn(dir, ws)
			if err := cmdline.DetachDispatcher(dir, 1); err != nil {
				t.Fatal(err)
			}
			got, _ := workspaces.LoadIn(dir, ws.ID)
			want := owner
			if owner == 1 {
				want = 0
			}
			if got.DispatcherSession != want || got.AnnouncementPin != 3 {
				t.Fatalf("changed other owner or marker: %+v", got)
			}
		})
	}
}

func TestStaleReconcilePreservesReusedDispatcherIdentifiers(t *testing.T) {
	for _, changed := range []string{"pid", "start", "place"} {
		t.Run(changed, func(t *testing.T) {
			_, rec, dir, stale := stopRig(t)
			stale.DispatcherStage = "registered"
			stale.DispatcherPID = 99999999
			stale.DispatcherStart = 1
			if changed == "start" {
				stale.DispatcherPID = os.Getpid()
			}
			current := stale
			current.AnnouncementPin = 1
			switch changed {
			case "pid":
				current.DispatcherPID = os.Getpid()
			case "start":
				current.DispatcherStart = ownership.LaunchedStart(os.Getpid())
			case "place":
				current.DispatcherPlace = workspaces.TerminalPlace{Workspace: stale.ID, Backend: "tmux", Container: "new-container"}
			}
			if err := workspaces.SaveIn(dir, current); err != nil {
				t.Fatal(err)
			}
			place, _ := terminals.LoadPlaceIn(dir, stale.ID)
			got, err := wsops.ReconcileDispatcher(context.Background(), dir, stale, rec, place)
			if err != nil {
				t.Fatal(err)
			}
			if got.DispatcherSession != 1 || got.AnnouncementPin != 1 || got.DispatcherPID != current.DispatcherPID || got.DispatcherStart != current.DispatcherStart || got.DispatcherPlace != current.DispatcherPlace {
				t.Fatalf("stale reconcile erased new owner: %+v", got)
			}
		})
	}
}

// A dispatcher is present while its bound session's own harness runs, with or without a
// terminal on record. Each case says what the reconcile keeps and what it clears.
func TestReconcileFollowsTheBoundSessionProcess(t *testing.T) {
	at := time.Unix(1000, 0)
	const launchPID, sessionPID = 9800601, 9800602
	cases := []struct {
		name          string
		stage         string
		terminal      string
		session       int
		alive         bool
		pidRecord     bool
		notReady      bool
		wantSession   int
		wantTerminal  string
		wantStage     string
		wantPID       int
		wantPlaceKept bool
	}{
		{"alive and terminal ready", "registered", "%1", 1, true, true, false, 1, "%1", "registered", launchPID, true},
		{"alive and terminal not ready", "registered", "%1", 1, true, true, true, 1, "", "registered", sessionPID, false},
		{"alive and terminal empty", "registered", "", 1, true, true, false, 1, "", "registered", sessionPID, false},
		{"alive, started, terminal not ready", "started", "%1", 1, true, true, true, 1, "", "registered", sessionPID, false},
		{"gone with a terminal", "registered", "%1", 1, false, true, true, 0, "", "", 0, false},
		{"gone with an empty terminal", "registered", "", 1, false, true, false, 0, "", "", 0, false},
		{"process cannot be read", "registered", "", 1, false, false, false, 0, "", "", 0, false},
		{"no session bound", "detached", "", 0, false, false, false, 0, "", "detached", launchPID, false},
		{"uncertain launch", "uncertain", "", 1, false, true, false, 1, "", "uncertain", launchPID, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rec, dir, ws := agentRig(t)
			place, err := terminals.LoadPlaceIn(dir, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			ws, err = workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
				cur.DispatcherStage = tc.stage
				cur.DispatcherTerminal = tc.terminal
				cur.DispatcherSession = tc.session
				cur.DispatcherPID, cur.DispatcherStart = launchPID, at.Unix()
				if tc.terminal != "" {
					cur.DispatcherPlace = place
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			procs := map[int]fakeProc{launchPID: {ppid: 1, command: "codex", start: lstart(at)}}
			if !tc.wantPlaceKept {
				// Only a ready terminal case keeps the launch process; elsewhere it is gone.
				delete(procs, launchPID)
			}
			if tc.alive {
				procs[sessionPID] = fakeProc{ppid: 1, command: "codex", start: lstart(at)}
			}
			useFakeProcs(t, procs)
			if tc.pidRecord {
				statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-pid"), `{"pid":`+strconv.Itoa(sessionPID)+`,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
			}
			rec.notReady = tc.notReady
			got, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, place)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := workspaces.LoadIn(dir, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range []workspaces.Workspace{got, saved} {
				if w.DispatcherSession != tc.wantSession || w.DispatcherTerminal != tc.wantTerminal || w.DispatcherStage != tc.wantStage || w.DispatcherPID != tc.wantPID {
					t.Fatalf("dispatcher %+v, want session %d terminal %q stage %q pid %d", w, tc.wantSession, tc.wantTerminal, tc.wantStage, tc.wantPID)
				}
				if (w.DispatcherPlace != workspaces.TerminalPlace{}) != tc.wantPlaceKept {
					t.Fatalf("place %+v, want kept %v", w.DispatcherPlace, tc.wantPlaceKept)
				}
			}
		})
	}
}

// A dispatcher whose harness runs on with no terminal on record is present: init launches no
// second one and agent stop does not forget it.
func TestALiveDispatcherWithNoTerminalStaysPresent(t *testing.T) {
	at := time.Unix(1000, 0)
	alive := func(t *testing.T, dir string) {
		statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-pid"), `{"pid":9800801,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
		useFakeProcs(t, map[int]fakeProc{9800801: {ppid: 1, command: "codex", start: lstart(at)}})
	}
	t.Run("init launches no second dispatcher", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		alive(t, dir)
		ws, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
			w.DispatcherTerminal, w.DispatcherStage = "", "registered"
		})
		if err != nil {
			t.Fatal(err)
		}
		rec := &launchRecorder{}
		l := &wsops.WorkspaceLaunch{State: dir, Backend: rec, Cfg: harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}},
			Bind: func(string, int) error { return nil },
			Wait: func(context.Context, string, string, string) (int, error) { return 9, nil },
		}
		got, steps, err := l.Run(context.Background(), ws)
		if err != nil {
			t.Fatalf("init: %v (%v)", err, steps)
		}
		for _, spec := range rec.launched {
			if spec.Env["WALKIE_ROLE"] == "dispatcher" {
				t.Fatalf("a second dispatcher was launched: %+v", rec.launched)
			}
		}
		if got.DispatcherSession != 1 {
			t.Fatalf("record %+v, want the live session kept", got)
		}
	})
	t.Run("agent stop does not forget it", func(t *testing.T) {
		s, _, dir, ws := stopRig(t)
		alive(t, dir)
		if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
			w.DispatcherTerminal, w.DispatcherStage = "", "registered"
		}); err != nil {
			t.Fatal(err)
		}
		r := s.handle(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": "1"}})
		if r.OK {
			t.Fatalf("stop answered %+v for a live dispatcher", r)
		}
		if saved, _ := workspaces.LoadIn(dir, ws.ID); saved.DispatcherSession != 1 {
			t.Fatalf("record %+v, want the live dispatcher kept", saved)
		}
	})
}

// An OpenCode dispatcher's harness-pid is the shared service, which runs on after its tab
// closed. It proves nothing, so a gone terminal clears the binding as before.
func TestReconcileDoesNotTrustAnOpenCodeService(t *testing.T) {
	_, rec, dir, ws := agentRig(t)
	at := time.Unix(1000, 0)
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness"), "OpenCode\n")
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-pid"), `{"pid":9801301,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
	useFakeProcs(t, map[int]fakeProc{9801301: {ppid: 1, command: "opencode", start: lstart(at)}})
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
		cur.Dispatcher, cur.DispatcherStage, cur.DispatcherTerminal = "OpenCode", "registered", "%1"
	})
	if err != nil {
		t.Fatal(err)
	}
	place, err := terminals.LoadPlaceIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.notReady = true
	got, err := wsops.ReconcileDispatcher(context.Background(), dir, ws, rec, place)
	if err != nil {
		t.Fatal(err)
	}
	if got.DispatcherSession != 0 || got.DispatcherStage != "" {
		t.Fatalf("dispatcher %+v, want the binding cleared", got)
	}
}

// A session that takes over a workspace writes every dispatcher field with its own values, so
// resume finds it and the stuck launch it replaced can no longer claim the role.
func TestTakeOverDispatcherWritesEveryField(t *testing.T) {
	dir, ws := dispatcherRig(t)
	// The stuck launch is this test's parent process, so before the take over LaunchedBy
	// matches this process the way it would match the stuck agent.
	text, ok := platform.ProcessStartIdentity(os.Getppid())
	if !ok {
		t.Skip("cannot read the parent start time")
	}
	stuckStart, ok := ownership.StartUnix(text, time.Local)
	if !ok {
		t.Skip("cannot parse the parent start time")
	}
	ws.DispatcherSession, ws.DispatcherStage = 0, "uncertain"
	ws.DispatcherPID, ws.DispatcherStart, ws.DispatcherTerminal = os.Getppid(), stuckStart, "%9"
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WALKIE_ROLE", "dispatcher")
	t.Setenv("WALKIE_HARNESS", "Codex")
	if !phonestart.LaunchedBy(ws, 0) {
		t.Fatal("the stuck launch did not match before the take over")
	}
	d := filepath.Join(dir, "sessions", "2")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
	statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":4242,"start":99}`+"\n")
	statedir.WriteFile(filepath.Join(d, "pane"), `{"backend":"tmux","pane":"%7","socket":"/tmp/walkie-test-tmux/default"}`+"\n")
	// The take over asks tmux which session holds the pane. This stub answers for it, so no
	// real tmux runs.
	var asked []string
	run := func(_ context.Context, argv []string, _ string) (string, error) {
		asked = append(asked, strings.Join(argv, " "))
		return "work\n", nil
	}
	if warn, err := wsops.TakeOverDispatcher(context.Background(), run, dir, ws.ID, 2); err != nil || warn != "" {
		t.Fatalf("take over: %q %v", warn, err)
	}
	if len(asked) != 1 || !strings.Contains(asked[0], "display-message -p -t %7 #S") {
		t.Fatalf("asked %q, want one tmux question about pane %%7", asked)
	}
	got, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2]any{
		"Dispatcher":         {got.Dispatcher, "Claude Code"},
		"Backend":            {got.Backend, "tmux"},
		"DispatcherSession":  {got.DispatcherSession, 2},
		"DispatcherStage":    {got.DispatcherStage, "registered"},
		"DispatcherPID":      {got.DispatcherPID, 4242},
		"DispatcherStart":    {got.DispatcherStart, int64(99)},
		"DispatcherTerminal": {got.DispatcherTerminal, "%7"},
		"DispatcherPlace":    {got.DispatcherPlace.Container, "work"},
	}
	// agent stop and the start checks read the terminal from this file, not from the record.
	if place, err := terminals.LoadPlaceIn(dir, ws.ID); err != nil || place.Backend != "tmux" || place.Container != "work" {
		t.Errorf("terminal file %+v %v, want tmux session work", place, err)
	}
	for field, pair := range want {
		if pair[0] != pair[1] {
			t.Errorf("%s = %v, want %v", field, pair[0], pair[1])
		}
	}
	if !statedir.IsDispatcherRole(d) {
		t.Error("the caller has no dispatcher role file")
	}
	// The stuck launch's process is no longer the record, and the terminal-only path needs no
	// bound session, so both ways the stuck agent could claim the role are closed.
	if phonestart.LaunchedBy(got, 0) {
		t.Error("the stuck launch still matches after the take over")
	}
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	if phonestart.LaunchedBy(workspaces.Workspace{Dispatcher: got.Dispatcher, DispatcherSession: got.DispatcherSession, DispatcherTerminal: "%9", DispatcherStage: got.DispatcherStage}, 0) {
		t.Error("a terminal-only match survived the take over")
	}
	// Each backend is asked which container holds the pane. The stubs answer for herdr and
	// herdr-app, so no real terminal runs; a backend that cannot answer saves no place.
	rows := []struct {
		name, pane, answer, container, warn string
		fail                                bool
	}{
		{"herdr", `{"backend":"herdr","pane":"p3","socket":"/tmp/walkie-test-herdr.sock"}`, `{"result":{"pane":{"workspace_id":"w2"}}}`, "w2", "", false},
		{"herdr-app", `{"backend":"herdr-app","pane":"t7","socket":"core1"}`, `{"address":"t7","labels":{"herdr.space":"sp4"}}`, "sp4", "", false},
		{"warning", `{"backend":"tmux","pane":"%7","socket":"/tmp/walkie-test-tmux/default"}`, "", "", "cannot find the tmux session of pane %7", true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			dir, ws := dispatcherRig(t)
			d := filepath.Join(dir, "sessions", "2")
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
			statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
			statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
			statedir.WriteFile(filepath.Join(d, "pane"), row.pane+"\n")
			run := func(context.Context, []string, string) (string, error) {
				if row.fail {
					return "", errors.New("no server running")
				}
				return row.answer, nil
			}
			warn, err := wsops.TakeOverDispatcher(context.Background(), run, dir, ws.ID, 2)
			if err != nil || !strings.Contains(warn, row.warn) || (row.warn == "") != (warn == "") {
				t.Fatalf("take over: %q %v, want warning %q", warn, err, row.warn)
			}
			got, err := workspaces.LoadIn(dir, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.DispatcherSession != 2 || got.DispatcherPlace.Container != row.container {
				t.Fatalf("record session %d place %q, want session 2 place %q", got.DispatcherSession, got.DispatcherPlace.Container, row.container)
			}
		})
	}
}

// Every change of dispatcher reaches the Announcement through the same bind: a take over binds
// the caller, a replace binds the new launch, and a resume binds whatever number it got. Each
// new number takes the old pin down and puts one new pin up; the same number again pins nothing.
func TestDispatcherChangeRepinsAnnouncement(t *testing.T) {
	s, wa, dir, ws := annPinRig(t)
	pins := func() (texts []string, unpins []string) {
		for _, x := range wa.sent {
			if strings.HasPrefix(x, "text "+ws.Announcement+" ") {
				texts = append(texts, strings.TrimPrefix(x, "text "+ws.Announcement+" "))
			}
		}
		for _, x := range wa.calls {
			if strings.HasPrefix(x, "unpin "+ws.Announcement+" ") {
				unpins = append(unpins, strings.TrimPrefix(x, "unpin "+ws.Announcement+" "))
			}
		}
		return texts, unpins
	}
	bindAs(t, s, ws, "1")
	texts, unpins := pins()
	if len(texts) != 1 || !strings.HasPrefix(texts[0], "[") || !strings.Contains(strings.SplitN(texts[0], "\n", 2)[0], "] dispatcher #1") || len(unpins) != 0 {
		t.Fatalf("first bind: texts %q unpins %q", texts, unpins)
	}
	first, _ := workspaces.LoadIn(dir, ws.ID)
	if first.AnnouncementPinID == "" {
		t.Fatal("the pinned message id was not saved")
	}
	// The first dispatcher is down, so the second may bind.
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), "")
	bindAs(t, s, ws, "2")
	texts, unpins = pins()
	if len(texts) != 2 || !strings.Contains(texts[1], "dispatcher #2") || len(unpins) != 1 || unpins[0] != first.AnnouncementPinID {
		t.Fatalf("new number: texts %q unpins %q, want one new pin and %q taken down", texts, unpins, first.AnnouncementPinID)
	}
	if strings.Contains(texts[1], "Branch") {
		t.Fatalf("the dispatcher pin has a Branch line: %q", texts[1])
	}
	bindAs(t, s, ws, "2")
	if again, down := pins(); len(again) != 2 || len(down) != 1 {
		t.Fatalf("same number: texts %q unpins %q, want nothing new", again, down)
	}
}
