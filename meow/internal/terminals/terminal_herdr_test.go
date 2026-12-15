package terminals

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"walkie/internal/workspaces"
)

// cannedRun answers herdr CLI calls from a table and records what it was asked, so a test can
// prove the exact arguments a backend passes and that nothing is retried.
type cannedRun struct {
	calls  [][]string
	answer func(argv []string) (string, error)
}

func (c *cannedRun) run(_ context.Context, argv []string, _ string) (string, error) {
	c.calls = append(c.calls, argv)
	return c.answer(argv)
}

func TestHerdrTerminalBackend(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"
	root := "/tmp/project with spaces"
	place := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "herdr"}

	t.Run("the workspace is created once and then reused", func(t *testing.T) {
		created := false
		run := &cannedRun{answer: func(argv []string) (string, error) {
			switch {
			case argIs(argv, "list"):
				if created {
					return `{"id":"cli:workspace:list","result":{"workspaces":[{"workspace_id":"wT","label":"walkie-ab12cd34ef56ab78"}]}}`, nil
				}
				return `{"id":"cli:workspace:list","result":{"workspaces":[]}}`, nil
			case argIs(argv, "create"):
				created = true
				return `{"id":"cli:workspace:create","result":{"type":"workspace_created","workspace":{"workspace_id":"wT"},"root_pane":{"pane_id":"wT:p1"}}}`, nil
			}
			return "", errors.New("unexpected call " + strings.Join(argv, " "))
		}}
		b, err := BackendFor("herdr", run.run)
		if err != nil {
			t.Fatal(err)
		}
		first, err := b.Ensure(context.Background(), place)
		if err != nil {
			t.Fatalf("first ensure: %v", err)
		}
		if first.Container != "wT" {
			t.Fatalf("container %q", first.Container)
		}
		// The literal folder travels as one argument, so spaces survive.
		var create []string
		for _, call := range run.calls {
			if argIs(call, "create") {
				create = call
			}
		}
		if !hasArg(create, root) {
			t.Fatalf("create did not pass the folder literally: %v", create)
		}
		second, err := b.Ensure(context.Background(), first)
		if err != nil {
			t.Fatalf("second ensure: %v", err)
		}
		if second.Container != "wT" {
			t.Fatalf("reuse changed the container: %+v", second)
		}
		for _, call := range run.calls {
			if argIs(call, "create") && len(run.calls) > 2 {
				t.Fatalf("a replay created again: %v", run.calls)
			}
		}
	})

	t.Run("a workspace Herdr no longer lists is made again", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			switch {
			case argIs(argv, "list"):
				return `{"id":"cli:workspace:list","result":{"workspaces":[{"workspace_id":"wM"}]}}`, nil
			case argIs(argv, "create"):
				return `{"id":"cli:workspace:create","result":{"type":"workspace_created","workspace":{"workspace_id":"wN"},"root_pane":{"pane_id":"wN:p1"}}}`, nil
			}
			return "", errors.New("unexpected call " + strings.Join(argv, " "))
		}}
		b, _ := BackendFor("herdr", run.run)
		got, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "herdr", Container: "wT"})
		if err != nil {
			t.Fatalf("gone workspace: %v", err)
		}
		if got.Container != "wN" || got.Backend != "herdr" || got.Workspace != workspaceID || got.Root != root {
			t.Fatalf("place after the heal: %+v", got)
		}
		creates := 0
		for _, call := range run.calls {
			if argIs(call, "create") {
				creates++
				if !hasArg(call, root) {
					t.Fatalf("create did not pass the folder: %v", call)
				}
			}
		}
		if creates != 1 {
			t.Fatalf("want one workspace create, got %d: %v", creates, run.calls)
		}
	})

	t.Run("an empty workspace list makes a new workspace too", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			if argIs(argv, "create") {
				return `{"id":"cli:workspace:create","result":{"type":"workspace_created","workspace":{"workspace_id":"wN"},"root_pane":{"pane_id":"wN:p1"}}}`, nil
			}
			return `{"id":"cli:workspace:list","result":{"workspaces":[]}}`, nil
		}}
		b, _ := BackendFor("herdr", run.run)
		got, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "herdr", Container: "wT"})
		if err != nil || got.Container != "wN" {
			t.Fatalf("empty list: %+v, %v", got, err)
		}
	})

	t.Run("a list that fails or cannot be read makes nothing", func(t *testing.T) {
		cases := map[string]func(argv []string) (string, error){
			"no Herdr window":   func([]string) (string, error) { return "", errors.New("no Herdr window: Connection refused") },
			"timeout":           func([]string) (string, error) { return "", context.DeadlineExceeded },
			"unreadable answer": func([]string) (string, error) { return "not json", nil },
			"herdr refused": func([]string) (string, error) {
				return `{"id":"cli:workspace:list","error":{"message":"busy"}}`, nil
			},
		}
		for name, answer := range cases {
			t.Run(name, func(t *testing.T) {
				run := &cannedRun{answer: answer}
				b, _ := BackendFor("herdr", run.run)
				got, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "herdr", Container: "wT"})
				if err == nil {
					t.Fatalf("a failed list was taken as a gone workspace: %+v", got)
				}
				for _, call := range run.calls {
					if argIs(call, "create") {
						t.Fatalf("a workspace was made after a failed list: %v", run.calls)
					}
				}
			})
		}
	})

	t.Run("a launch returns the pane it made and the pid it can see", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			switch {
			case argIs(argv, "create") && argIs(argv, "tab"):
				return `{"id":"cli:tab:create","result":{"tab":{"tab_id":"wT:t9"},"root_pane":{"pane_id":"wT:p9","tab_id":"wT:t9"}}}`, nil
			case argIs(argv, "run"):
				return "", nil
			case argIs(argv, "process-info"):
				return `{"id":"cli:pane:process_info","result":{"process_info":{"pane_id":"wT:p9","foreground_processes":[{"argv":["codex","--yolo"],"pid":4242}]}}}`, nil
			}
			return "", errors.New("unexpected call " + strings.Join(argv, " "))
		}}
		b, _ := BackendFor("herdr", run.run)
		owner := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "herdr", Container: "wT"}
		res, err := b.Launch(context.Background(), owner, LaunchSpec{Dir: root, Argv: []string{"codex", "--yolo"}, Label: "agent"})
		if err != nil {
			t.Fatalf("launch: %v", err)
		}
		if res.Terminal != "wT:p9" || res.PID != 4242 || res.State != LaunchStarted {
			t.Fatalf("launch result %+v", res)
		}
		// The pane is told exactly one literal command line, with each argument quoted.
		typed := run.calls[len(run.calls)-2]
		// The line drops another conversation's Claude Code values first, then runs the agent.
		if len(typed) == 0 || !strings.HasPrefix(typed[len(typed)-1], "'env' '-u' 'CLAUDECODE' ") || !strings.HasSuffix(typed[len(typed)-1], " 'codex' '--yolo'") {
			t.Fatalf("typed command %v", typed)
		}
		ready, err := b.Ready(context.Background(), owner, res.Terminal)
		if err != nil || !ready {
			t.Fatalf("ready: %v %v", ready, err)
		}
	})

	t.Run("a pane the CLI says it no longer has is a stopped agent", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			return `{"error":{"code":"pane_not_found","message":"no such pane"}}`, errors.New("exit status 1")
		}}
		b, err := BackendFor("herdr", run.run)
		if err != nil {
			t.Fatal(err)
		}
		owner := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "herdr", Container: "wT"}
		if ready, err := b.Ready(context.Background(), owner, "wT:p9"); err != nil || ready {
			t.Fatalf("ready %v err %v, want a stopped agent and no error", ready, err)
		}
	})

	t.Run("a pane the CLI cannot report is an error, not a missing process", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			return "", errors.New("herdr: daemon not running")
		}}
		b, err := BackendFor("herdr", run.run)
		if err != nil {
			t.Fatal(err)
		}
		owner := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "herdr", Container: "wT"}
		if ready, err := b.Ready(context.Background(), owner, "wT:p9"); err == nil || ready {
			t.Fatalf("ready %v err %v, want an error the caller can report", ready, err)
		}
	})

	t.Run("a submission that may have been typed is uncertain", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			switch {
			case argIs(argv, "tab"):
				return `{"id":"cli:tab:create","result":{"tab":{"tab_id":"wT:t9"},"root_pane":{"pane_id":"wT:p9"}}}`, nil
			case argIs(argv, "run"):
				return "", errors.New("socket closed while typing")
			}
			return "", errors.New("unexpected call")
		}}
		b, _ := BackendFor("herdr", run.run)
		owner := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "herdr", Container: "wT"}
		res, err := b.Launch(context.Background(), owner, LaunchSpec{Dir: root, Argv: []string{"codex"}})
		if !errors.Is(err, ErrUncertain) || res.State != LaunchUncertain {
			t.Fatalf("uncertain submission: %+v %v", res, err)
		}
	})

	t.Run("a malformed answer is not a launch", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			if argIs(argv, "create") {
				return `{"id":"cli:workspace:create","result":{}}`, nil
			}
			return `{"result":{"workspaces":[]}}`, nil
		}}
		b, _ := BackendFor("herdr", run.run)
		if _, err := b.Ensure(context.Background(), place); !errors.Is(err, ErrUncertain) {
			t.Fatalf("empty create: %v", err)
		}
		run.answer = func([]string) (string, error) { return "not json", nil }
		if _, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "herdr"}); err == nil {
			t.Fatal("unreadable answer accepted")
		}
	})

	t.Run("a blocked Herdr is reported, never retried", func(t *testing.T) {
		run := &cannedRun{answer: func([]string) (string, error) { return "", errors.New("no Herdr window: Connection refused") }}
		b, _ := BackendFor("herdr", run.run)
		if _, err := b.Ensure(context.Background(), place); err == nil {
			t.Fatal("blocked Herdr accepted")
		}
		if len(run.calls) != 1 {
			t.Fatalf("blocked Herdr was retried: %v", run.calls)
		}
	})
}

// argIs says whether argv holds this exact word, so a test names the subcommand it expects.
func argIs(argv []string, word string) bool {
	for _, a := range argv {
		if a == word {
			return true
		}
	}
	return false
}

// hasArg says whether argv holds this exact argument.
func hasArg(argv []string, want string) bool {
	for _, a := range argv {
		if a == want {
			return true
		}
	}
	return false
}

// A recovery asks a recorded pane what it holds before it runs an agent there again: only a
// shell may be reused; an agent or nothing proved is busy; a pane Herdr no longer has is lost; a
// Herdr that does not answer is an error.
func TestHerdrIdlePane(t *testing.T) {
	answers := map[string]struct {
		out  string
		err  error
		want PaneIdle
	}{
		"shell": {`{"result":{"process_info":{"foreground_processes":[{"argv":["-zsh"],"pid":11}]}}}`, nil, PaneShell},
		"agent": {`{"result":{"process_info":{"foreground_processes":[{"argv":["-zsh"],"pid":11},{"argv":["claude"],"pid":12}]}}}`, nil, PaneBusy},
		"empty": {`{"result":{"process_info":{"foreground_processes":[]}}}`, nil, PaneBusy},
		"lost":  {`{"error":{"code":"pane_not_found","message":"no pane"}}`, errors.New("exit 1"), PaneLost},
	}
	for name, a := range answers {
		t.Run(name, func(t *testing.T) {
			run := &cannedRun{answer: func([]string) (string, error) { return a.out, a.err }}
			got, err := (&HerdrTerm{Run: run.run}).IdlePane(context.Background(), workspaces.TerminalPlace{}, "w1:p4")
			if err != nil || got != a.want {
				t.Fatalf("got %v, %v; want %v", got, err, a.want)
			}
			if call := run.calls[0]; !slices.Equal(call, []string{"herdr", "pane", "process-info", "--pane", "w1:p4"}) {
				t.Fatalf("call %q", call)
			}
		})
	}
	run := &cannedRun{answer: func([]string) (string, error) { return "", errors.New("connection refused") }}
	if _, err := (&HerdrTerm{Run: run.run}).IdlePane(context.Background(), workspaces.TerminalPlace{}, "w1:p4"); err == nil {
		t.Fatal("an unreachable Herdr read as a pane state")
	}
}

// The agent runs in the recorded pane with the same literal command a new tab would get, and a
// failed run is uncertain, so nobody types it twice.
func TestHerdrRunIn(t *testing.T) {
	spec := LaunchSpec{Dir: "/tmp/work", Argv: []string{"claude", "--resume", "id 1"}}
	run := &cannedRun{answer: func([]string) (string, error) { return `{"result":{}}`, nil }}
	res, err := (&HerdrTerm{Run: run.run}).RunIn(context.Background(), workspaces.TerminalPlace{Container: "w1"}, "w1:p4", spec)
	if err != nil || res.Terminal != "w1:p4" || res.Container != "w1" {
		t.Fatalf("result %+v, %v", res, err)
	}
	if call := run.calls[0]; !slices.Equal(call, []string{"herdr", "pane", "run", "w1:p4", ShellLine(LaunchArgv(spec))}) {
		t.Fatalf("call %q", call)
	}
	failing := &cannedRun{answer: func([]string) (string, error) { return "", errors.New("broken pipe") }}
	if _, err := (&HerdrTerm{Run: failing.run}).RunIn(context.Background(), workspaces.TerminalPlace{Container: "w1"}, "w1:p4", spec); !errors.Is(err, ErrUncertain) {
		t.Fatalf("error %v, want uncertain", err)
	}
}
