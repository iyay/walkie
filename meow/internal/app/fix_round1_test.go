package app

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/wire"

	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// fixRig is a daemon with a workspace whose Announcement is a real group, and session 1 bound to
// that workspace with the given role and group.
func fixRig(t *testing.T, role string, onAnnouncement bool) (*server, *fakeWA, string, workspaces.Workspace) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "proj"})
	if !c.OK {
		t.Fatalf("community %+v", c)
	}
	ann := makeGroup(t, s, "Announcement")
	own := makeGroup(t, s, "#1 Claude")
	ws := workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: t.TempDir(), Name: "proj", Kind: "dir", Community: c.ID, Announcement: ann, Stage: wsops.StageAnnouncement, DispatcherSession: 1}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	group := own
	if onAnnouncement {
		group = ann
	}
	statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
	statedir.WriteFile(filepath.Join(d, "role"), role+"\n")
	statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(d, "group"), group+"\n")
	statedir.WriteFile(filepath.Join(d, "label"), "proj\n")
	clienv.TouchSeen(d)
	return s, wa, dir, ws
}

func TestFixRound1(t *testing.T) {
	t.Run("B3 a takeover moves the harness pid", func(t *testing.T) {
		at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
		self := os.Getpid()
		useFakeProcs(t, map[int]fakeProc{
			self:    {ppid: 9400000, command: "/tmp/walkie.test", start: lstart(at)},
			9400000: {ppid: 9400002, command: "/bin/zsh -c walkie resume", start: lstart(at)},
			9400002: {ppid: 1, command: "claude", start: lstart(at)},
		})
		dir := t.TempDir()
		c := newCLI(dir)
		d := c.SessionDir(1)
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
		statedir.WriteFile(filepath.Join(d, "harness-id"), "old\n")
		statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":9400001,"start":5}`+"\n")
		if err := harnessrt.RebindSession(&c.Env, 1, harnessrt.SessionOwner{ID: "old"}, harnessrt.SessionOwner{ID: "new", Evidence: `{"pid":9400002}`}); err != nil {
			t.Fatal(err)
		}
		if got, ok := ownership.SessionHarnessPID(d); !ok || got.Pid != 9400002 {
			t.Fatalf("harness-pid after takeover = %+v, %v", got, ok)
		}
	})

	t.Run("B4 prune on a dispatcher detaches it", func(t *testing.T) {
		// Claude's registry is an empty folder here, so the owner reads as stopped.
		config := t.TempDir()
		os.MkdirAll(filepath.Join(config, "sessions"), 0700)
		t.Setenv("CLAUDE_CONFIG_DIR", config)
		_, wa, dir, ws := fixRig(t, "dispatcher", true)
		statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-id"), "own-id\n")
		statedir.WriteFile(filepath.Join(dir, "sessions", "1", "owner"), `{"pid":9800801,"start":1000}`+"\n")
		useFakeProcs(t, nil)
		if code, out, errOut := runTestCLI(t, dir, "prune", "--yes"); code != 0 {
			t.Fatalf("prune: exit %d %q %q", code, out, errOut)
		}
		if got, _ := workspaces.LoadIn(dir, ws.ID); got.DispatcherSession != 0 || len(wa.left) != 0 {
			t.Fatalf("after prune: record %+v left %v", got, wa.left)
		}
	})

	t.Run("B5 a worker on a dispatcher's old number never gets the Announcement", func(t *testing.T) {
		_, _, dir, ws := fixRig(t, "worker", false)
		got := delivery.Route(delivery.ReadSessions(dir, time.Now()), wire.InMsg{Kind: "message", Chat: ws.Announcement, ID: "M1", Text: "hi"})
		if len(got) != 0 {
			t.Fatalf("an Announcement message reached the worker: %+v", got)
		}
	})

	t.Run("a broken workspace record stops every leave", func(t *testing.T) {
		s, wa, dir, _ := fixRig(t, "worker", false)
		g := makeGroup(t, s, "other")
		if err := os.WriteFile(filepath.Join(dir, workspaces.DirName, "ws_cd34ef56ab78cd90.json"), []byte("{not json"), 0600); err != nil {
			t.Fatal(err)
		}
		if r := s.handle(wire.Request{Cmd: "leave", To: g}); r.OK || len(wa.left) != 0 {
			t.Fatalf("left with a broken record: %+v %v", r, wa.left)
		}
	})

	t.Run("a dead dispatcher's number frees its binding", func(t *testing.T) {
		_, _, dir, ws := fixRig(t, "dispatcher", true)
		at := time.Unix(1000, 0)
		statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-pid"), `{"pid":9800601,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
		if err := lifecycle.FreeDead(&newCLI(dir).Env, context.Background(), 1); err != nil {
			t.Fatal(err)
		}
		got, _ := workspaces.LoadIn(dir, ws.ID)
		if got.DispatcherSession != 0 {
			t.Fatalf("the dead dispatcher is still bound: %+v", got)
		}
		// The number is free, but the agent still runs: the record keeps its own process.
		if got.DispatcherPID != 9800601 || got.DispatcherStart != at.Unix() {
			t.Fatalf("process %d/%d, want the one that runs", got.DispatcherPID, got.DispatcherStart)
		}
	})

	t.Run("a join that cannot save the group binds nothing", func(t *testing.T) {
		_, _, dir, ws := fixRig(t, "worker", false)
		ws.DispatcherSession = 0
		if err := workspaces.SaveIn(dir, ws); err != nil {
			t.Fatal(err)
		}
		d := filepath.Join(dir, "sessions", "2")
		// A folder where the group file goes makes the write fail.
		if err := os.MkdirAll(filepath.Join(d, "group"), 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
		if err := lifecycle.JoinAnnouncement(&newCLI(dir).Env, 2, d, ws.ID); err == nil {
			t.Fatal("the join reported success with no group saved")
		}
		if got, _ := workspaces.LoadIn(dir, ws.ID); got.DispatcherSession != 0 {
			t.Fatalf("bound a dispatcher with no group: %+v", got)
		}
	})

	t.Run("prune all never leaves an Announcement left from a reused number", func(t *testing.T) {
		_, wa, dir, ws := fixRig(t, "worker", false)
		statedir.WriteFile(filepath.Join(dir, "orphan-groups"), ws.Announcement+"\n")
		code, out, _ := runTestCLI(t, dir, "prune", "all", "--yes")
		for _, g := range wa.left {
			if g == ws.Announcement {
				t.Fatalf("prune all left the Announcement: %v", wa.left)
			}
		}
		// Skipped, not failed: it is no retry, so it neither stays on the list nor fails the run.
		if _, err := os.Stat(filepath.Join(dir, "orphan-groups")); code != 0 || !os.IsNotExist(err) {
			t.Fatalf("prune all: exit %d, orphan list %v, out %q", code, err, out)
		}
	})
}
