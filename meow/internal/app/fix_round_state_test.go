package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

func TestStateFixRound1(t *testing.T) {
	t.Run("B1 a worker with no or an unknown launch token is still recorded", func(t *testing.T) {
		_, _, dir, ws := agentRig(t)
		for n, token := range map[int]string{4: "", 5: "gone"} {
			if err := wsops.RecordWorker(dir, ws.ID, token, n); err != nil {
				t.Fatalf("token %q: %v", token, err)
			}
		}
		saved, _ := workspaces.LoadIn(dir, ws.ID)
		if saved.WorkerOf(4) < 0 || saved.WorkerOf(5) < 0 {
			t.Fatalf("workers %+v", saved.Workers)
		}
	})

	t.Run("B2 an uncertain worker does not block init", func(t *testing.T) {
		dir, ws := dispatcherRig(t)
		ws.DispatcherTerminal = ""
		ws.DispatcherSession = 0
		ws.DispatcherStage = ""
		ws.Workers = []workspaces.WorkerEntry{{Launch: "u1", Stage: "uncertain", Harness: "Codex"}}
		if err := workspaces.SaveIn(dir, ws); err != nil {
			t.Fatal(err)
		}
		rec := &launchRecorder{}
		l := &wsops.WorkspaceLaunch{State: dir, Backend: rec, Cfg: harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}},
			Bind: func(string, int) error { return nil },
			Wait: func(context.Context, string, string, string) (int, error) { return 9, nil },
		}
		if _, _, err := l.Run(context.Background(), ws); err != nil {
			t.Fatalf("init: %v", err)
		}
		if len(rec.launched) != 1 || rec.launched[0].Env["WALKIE_ROLE"] != "dispatcher" {
			t.Fatalf("launches %+v", rec.launched)
		}
	})

	t.Run("B3 an Agent dispatcher starts workers", func(t *testing.T) {
		s, rec, dir, ws := agentRig(t)
		ws.Dispatcher = "Agent"
		if err := workspaces.SaveIn(dir, ws); err != nil {
			t.Fatal(err)
		}
		if err := statedir.WriteFile(launcher.LaunchConfigPath(dir), `{"Agent": ["agent"]}`); err != nil {
			t.Fatal(err)
		}
		if r := s.handle(wire.Request{Cmd: "workspaceagent", Parts: map[string]string{"session": "1"}}); !r.OK || len(rec.launched) != 1 {
			t.Fatalf("Agent worker: %+v", r)
		}
	})
}

// A start that fails after a self-made worker entry leaves no entry behind.
func TestFailedStartDropsItsOwnWorkerEntry(t *testing.T) {
	_, _, dir, ws := agentRig(t)
	four := statedir.SessionDir(dir, 4)
	if err := os.MkdirAll(four, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(four, "workspace"), ws.ID+"\n")
	for i := 0; i < 3; i++ {
		if err := wsops.RecordWorker(dir, ws.ID, "", 4); err != nil {
			t.Fatal(err)
		}
		wsops.ClearWorkerSession(dir, 4)
	}
	if saved, _ := workspaces.LoadIn(dir, ws.ID); len(saved.Workers) != 0 {
		t.Fatalf("workers %+v", saved.Workers)
	}
}
