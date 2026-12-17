package harnessrt

import (
	"context"
	"strings"
	"testing"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// A stop closes a pane only while it still runs the process walkie launched, the same pid
// started at the same time. A replacement process in that pane, like an editor with unsaved
// work, is never closed.
func TestStopRefusesReplacementProcess(t *testing.T) {
	at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
	launched := ownership.Record{Pid: 101, Start: at.Unix()}
	for name, tc := range map[string]struct {
		backend string
		answer  func(argv []string) string
	}{
		"tmux": {"tmux", func(argv []string) string {
			if argv[1] == "-u" && argv[2] == "list-panes" {
				return "%7\t202\tvim\n"
			}
			return ""
		}},
		"herdr": {"herdr", func(argv []string) string {
			if len(argv) > 2 && argv[2] == "process-info" {
				return `{"result":{"process_info":{"foreground_processes":[{"pid":202,"argv":["vim"]}]}}}`
			}
			return `{"result":{}}`
		}},
	} {
		t.Run(name, func(t *testing.T) {
			useFakeProcs(t, map[int]fakeProc{
				101: {ppid: 1, command: "codex", start: lstart(at)},
				202: {ppid: 1, command: "vim", start: lstart(at.Add(time.Minute))},
			})
			var closed bool
			run := func(_ context.Context, argv []string, _ string) (string, error) {
				if strings.Contains(strings.Join(argv, " "), "kill-pane") || strings.Contains(strings.Join(argv, " "), "pane close") {
					closed = true
				}
				return tc.answer(argv), nil
			}
			backend, err := terminals.BackendFor(tc.backend, run)
			if err != nil {
				t.Fatal(err)
			}
			_, err = backend.Stop(context.Background(), workspaces.TerminalPlace{Container: "walkie-ab12"}, "%7", launched)
			if err == nil || !strings.Contains(err.Error(), "pane now runs something else") || closed {
				t.Fatalf("stop: err %v closed %v", err, closed)
			}
		})
	}
}

// The launched process still in its pane is stopped, and a process that outlives its pane is
// reported instead of called stopped.
func TestStopClosesOwnPaneAndChecksExit(t *testing.T) {
	at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
	launched := ownership.Record{Pid: 101, Start: at.Unix()}
	for _, survives := range []bool{false, true} {
		procs := map[int]fakeProc{101: {ppid: 1, command: "codex", start: lstart(at)}}
		useFakeProcs(t, procs)
		// Whether the pid runs comes from the same fake table, never from this machine.
		old := statedir.ProcessAliveFunc
		statedir.ProcessAliveFunc = func(pid int) bool { _, ok := procs[pid]; return ok }
		t.Cleanup(func() { statedir.ProcessAliveFunc = old })
		closed := false
		run := func(_ context.Context, argv []string, _ string) (string, error) {
			if argv[1] == "-u" && argv[2] == "list-panes" {
				return "%7\t101\tcodex\n", nil
			}
			if argv[1] == "-u" && argv[2] == "kill-pane" {
				closed = true
				if !survives {
					delete(procs, 101)
				}
			}
			return "", nil
		}
		backend, _ := terminals.BackendFor("tmux", run)
		// The pane stop gives a surviving process no more than this long to go.
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		pid, err := backend.Stop(ctx, workspaces.TerminalPlace{Container: "walkie-ab12"}, "%7", launched)
		cancel()
		if !closed || pid != 101 || (err != nil) != survives {
			t.Fatalf("survives=%v: pid %d err %v closed %v", survives, pid, err, closed)
		}
	}
}

// A Herdr pane back at its shell has no agent in it, so it is not ready.
func TestHerdrReadyFalseForShell(t *testing.T) {
	for argv, want := range map[string]bool{`["-zsh"]`: false, `["/bin/bash"]`: false, `["codex","--model","x"]`: true} {
		out := `{"result":{"process_info":{"foreground_processes":[{"pid":303,"argv":` + argv + `}]}}}`
		run := func(context.Context, []string, string) (string, error) { return out, nil }
		backend, _ := terminals.BackendFor("herdr", run)
		if ready, err := backend.Ready(context.Background(), workspaces.TerminalPlace{}, "p1"); err != nil || ready != want {
			t.Fatalf("%s: ready %v err %v, want %v", argv, ready, err, want)
		}
	}
}
