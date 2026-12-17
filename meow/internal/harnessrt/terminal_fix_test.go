package harnessrt

import (
	"context"
	"strings"
	"testing"

	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

func TestTerminalFixRound1(t *testing.T) {
	t.Run("B1 tmux records the pane pid while the launch is still starting", func(t *testing.T) {
		run := func(_ context.Context, argv []string, _ string) (string, error) {
			if argv[1] != "-u" {
				return "", nil
			}
			switch argv[2] {
			case "new-window":
				return "%7\n", nil
			case "list-panes":
				// Right after the launch tmux still names the shell, not the agent.
				return "%7\t555\tzsh\n", nil
			}
			return "", nil
		}
		backend, _ := terminals.BackendFor("tmux", run)
		res, err := backend.Launch(context.Background(), workspaces.TerminalPlace{Container: "walkie-ab12"}, terminals.LaunchSpec{Dir: "/tmp", Argv: []string{"claude"}})
		if err != nil || res.PID != 555 {
			t.Fatalf("launch pid %d err %v", res.PID, err)
		}
	})

	t.Run("B2 the runner error carries what the command printed", func(t *testing.T) {
		_, err := terminals.OsTermRun(context.Background(), []string{"sh", "-c", "echo 'window id 42. (-1728)' >&2; exit 1"}, "")
		if err == nil || !strings.Contains(err.Error(), "(-1728)") {
			t.Fatalf("err %v", err)
		}
	})

	t.Run("Herdr records the agent, not the shell that started it", func(t *testing.T) {
		run := func(_ context.Context, argv []string, _ string) (string, error) {
			switch {
			case argv[1] == "tab":
				return `{"result":{"root_pane":{"pane_id":"p1"}}}`, nil
			case len(argv) > 2 && argv[2] == "process-info":
				return `{"result":{"process_info":{"foreground_processes":[{"pid":10,"argv":["-zsh"]},{"pid":11,"argv":["claude"]}]}}}`, nil
			}
			return `{"result":{}}`, nil
		}
		backend, _ := terminals.BackendFor("herdr", run)
		res, err := backend.Launch(context.Background(), workspaces.TerminalPlace{Container: "w1"}, terminals.LaunchSpec{Dir: "/tmp", Argv: []string{"env", "A=1", "claude"}})
		if err != nil || res.PID != 11 {
			t.Fatalf("launch pid %d err %v", res.PID, err)
		}
	})

	t.Run("a stop that cannot see the process exit is not a stop", func(t *testing.T) {
		useFakeProcs(t, map[int]fakeProc{101: {ppid: 1, command: "codex", start: ""}})
		old := statedir.ProcessAliveFunc
		statedir.ProcessAliveFunc = func(int) bool { return true }
		t.Cleanup(func() { statedir.ProcessAliveFunc = old })
		if err := terminals.StoppedProcess(context.Background(), ownership.Record{Pid: 101, Start: 5}); err == nil {
			t.Fatal("a process walkie cannot read was called stopped")
		}
	})
}
