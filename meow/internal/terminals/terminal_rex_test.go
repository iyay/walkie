package terminals

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"walkie/internal/ownership"
	"walkie/internal/workspaces"
)

func TestRexTerminalBackend(t *testing.T) {
	const addr = "unix:///tmp/rex%20test/server.sock"
	const session = "session:01a19c56-aba9-7b1f-8bfc-56d6ab65b912"
	const block = "block:01a19c56-abdd-7943-82ba-c8e352bcb261"
	const workspaceID = "ws_ab12cd34ef56ab78"
	root := "/tmp/project with spaces"
	place := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "rex", Socket: addr, Container: session}
	base := []string{"rex", "--autostart=false", "-S", addr}
	joined := func(argv []string) string { return strings.Join(argv, " ") }
	backend := func(t *testing.T, run *cannedRun) Backend {
		t.Helper()
		b, err := BackendFor("rex", run.run)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	t.Run("a place with no server address is refused", func(t *testing.T) {
		run := &cannedRun{answer: func([]string) (string, error) { return "", nil }}
		for _, p := range []workspaces.TerminalPlace{{Workspace: workspaceID, Root: root, Backend: "rex"}, {Workspace: workspaceID, Root: root, Backend: "rex", Container: session}} {
			if _, err := backend(t, run).Ensure(context.Background(), p); !errors.Is(err, ErrBadRecord) {
				t.Fatalf("no address: %v", err)
			}
		}
		if len(run.calls) != 0 {
			t.Fatalf("calls %v", run.calls)
		}
	})

	t.Run("ensure makes a session in the project folder", func(t *testing.T) {
		run := &cannedRun{answer: func([]string) (string, error) { return `{"session_id":"` + session + `"}`, nil }}
		got, err := backend(t, run).Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "rex", Socket: addr})
		if err != nil || got.Container != session || got.Backend != "rex" {
			t.Fatalf("ensure %+v %v", got, err)
		}
		want := joined(append(append([]string{}, base...), "new", "walkie-ab12cd34ef56ab78", "--json", "-c", root))
		if joined(run.calls[0]) != want {
			t.Fatalf("call %v", run.calls[0])
		}
	})

	t.Run("ensure refuses a session rex lost and an answer with no id", func(t *testing.T) {
		run := &cannedRun{answer: func([]string) (string, error) { return "", errors.New("session not found") }}
		if _, err := backend(t, run).Ensure(context.Background(), place); !errors.Is(err, ErrBadRecord) {
			t.Fatalf("lost session: %v", err)
		}
		run = &cannedRun{answer: func([]string) (string, error) { return "{}", nil }}
		if _, err := backend(t, run).Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "rex", Socket: addr}); err == nil {
			t.Fatal("an answer with no session id passed")
		}
	})

	t.Run("ensure makes a new session when rex says the recorded one is not found", func(t *testing.T) {
		const fresh = "session:0b2c3d4e-aaaa-7bbb-8ccc-dddddddabcd"
		run := &cannedRun{answer: func(argv []string) (string, error) {
			if argIs(argv, "block") {
				return "", errors.New(`Error: session target "` + session + `" not found`)
			}
			return `{"session_id":"` + fresh + `"}`, nil
		}}
		got, err := backend(t, run).Ensure(context.Background(), place)
		if err != nil || got.Container != fresh || got.Backend != "rex" || got.Socket != addr {
			t.Fatalf("ensure %+v %v", got, err)
		}
		if len(run.calls) != 2 || !argIs(run.calls[0], "block") || !argIs(run.calls[1], "new") {
			t.Fatalf("calls %v", run.calls)
		}
	})

	t.Run("ensure makes nothing when rex fails without a definite not found", func(t *testing.T) {
		for name, failure := range map[string]error{
			"no Rex server": errors.New("no Rex server is running"),
			"timeout":       context.DeadlineExceeded,
			"other error":   errors.New("rex exploded"),
			// A not found for some other session must not wipe this record.
			"other session": errors.New(`Error: session target "session:other" not found`),
			"rex missing":   errors.New(`exec: "rex": executable file not found in $PATH`),
		} {
			run := &cannedRun{answer: func([]string) (string, error) { return "", failure }}
			_, err := backend(t, run).Ensure(context.Background(), place)
			if err == nil {
				t.Fatalf("%s: Ensure passed", name)
			}
			// The real error stays in the message, so a timeout does not read like gone.
			if !strings.Contains(err.Error(), failure.Error()) {
				t.Fatalf("%s: real error dropped from %q", name, err)
			}
			if len(run.calls) != 1 || argIs(run.calls[0], "new") {
				t.Fatalf("%s: calls %v", name, run.calls)
			}
		}
	})

	t.Run("a launch keeps its argv literal and proves its pid", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			if argIs(argv, "run") {
				return `{"block_ids":["` + block + `"]}`, nil
			}
			return `{"child":{"pid":4242,"name":"claude"}}`, nil
		}}
		spec := LaunchSpec{Dir: root, Argv: []string{"claude", "a b; $HOME"}, Env: map[string]string{"WALKIE_ROLE": "worker"}}
		res, err := backend(t, run).Launch(context.Background(), place, spec)
		if err != nil || res.Terminal != block || res.PID != 4242 || res.State != LaunchStarted || res.Container != session {
			t.Fatalf("launch %+v %v", res, err)
		}
		call := run.calls[0]
		if call[len(call)-1] != "a b; $HOME" || call[len(call)-2] != "claude" || !hasArg(call, "WALKIE_ROLE=worker") || !hasArg(call, "--focus=false") {
			t.Fatalf("run %q", call)
		}
		if joined(call[:4]) != joined(base) {
			t.Fatalf("no server address in %q", call)
		}
	})

	t.Run("a launch with no provable pid is uncertain", func(t *testing.T) {
		// A block that was made is named even when its pid is unknown, so the user can find
		// and close it. With no block there is nothing to name.
		for _, c := range []struct {
			name   string
			answer func([]string) (string, error)
			want   string
		}{
			{"no block", func(argv []string) (string, error) {
				if argIs(argv, "run") {
					return `{"block_ids":[]}`, nil
				}
				return "", nil
			}, ""},
			{"no process in the block", func(argv []string) (string, error) {
				if argIs(argv, "run") {
					return `{"block_ids":["` + block + `"]}`, nil
				}
				return `{"child":null}`, nil
			}, block},
			{"the pid read fails", func(argv []string) (string, error) {
				if argIs(argv, "run") {
					return `{"block_ids":["` + block + `"]}`, nil
				}
				return "", errors.New("timeout")
			}, block},
		} {
			run := &cannedRun{answer: c.answer}
			res, err := backend(t, run).Launch(context.Background(), place, LaunchSpec{Dir: root, Argv: []string{"claude"}})
			if !errors.Is(err, ErrUncertain) {
				t.Fatalf("%s: launch: %v", c.name, err)
			}
			if res.Terminal != c.want || res.PID != 0 {
				t.Fatalf("%s: result %+v, want terminal %q and no pid", c.name, res, c.want)
			}
			if c.want != "" && res.Container != session {
				t.Fatalf("%s: result %+v, want container %q", c.name, res, session)
			}
		}
	})

	t.Run("a refused run starts nothing", func(t *testing.T) {
		run := &cannedRun{answer: func([]string) (string, error) { return "", errors.New("no Rex server is running") }}
		_, err := backend(t, run).Launch(context.Background(), place, LaunchSpec{Dir: root, Argv: []string{"claude"}})
		if err == nil || errors.Is(err, ErrUncertain) {
			t.Fatalf("launch: %v", err)
		}
	})

	t.Run("ready tells a live block from a gone one from a rex failure", func(t *testing.T) {
		run := &cannedRun{answer: func([]string) (string, error) { return `{"child":{"pid":7}}`, nil }}
		if ok, err := backend(t, run).Ready(context.Background(), place, block); err != nil || !ok {
			t.Fatalf("live: %v %v", ok, err)
		}
		run = &cannedRun{answer: func([]string) (string, error) { return "", errors.New(`block target "x" not found`) }}
		if ok, err := backend(t, run).Ready(context.Background(), place, block); err != nil || ok {
			t.Fatalf("gone: %v %v", ok, err)
		}
		run = &cannedRun{answer: func([]string) (string, error) { return "", errors.New("connection refused") }}
		if _, err := backend(t, run).Ready(context.Background(), place, block); err == nil {
			t.Fatal("a rex failure read as gone")
		}
	})

	t.Run("stop closes only a block that still runs the launch", func(t *testing.T) {
		pid := os.Getpid()
		start := ownership.LaunchedStart(pid)
		other := &cannedRun{answer: func([]string) (string, error) { return `{"child":{"pid":1}}`, nil }}
		if _, err := backend(t, other).Stop(context.Background(), place, block, ownership.Record{Pid: pid, Start: start}); !errors.Is(err, ErrPaneReplaced) {
			t.Fatalf("replaced: %v", err)
		}
		if len(other.calls) != 1 {
			t.Fatalf("closed a block it does not own: %v", other.calls)
		}
		if _, err := backend(t, other).Stop(context.Background(), place, block, ownership.Record{}); !errors.Is(err, ErrPaneReplaced) {
			t.Fatalf("no record: %v", err)
		}
	})
}

func TestEveryRexBlockCallNamesTheSession(t *testing.T) {
	var calls [][]string
	run := func(_ context.Context, argv []string, _ string) (string, error) {
		calls = append(calls, argv)
		return `{"child":{"pid":1}}`, nil
	}
	b, _ := BackendFor("rex", run)
	place := workspaces.TerminalPlace{Workspace: "ws_ab12cd34ef56ab78", Backend: "rex", Socket: "unix:///x", Container: "session:1"}
	b.Ready(context.Background(), place, "block:1")
	if len(calls) == 0 {
		t.Fatal("no call")
	}
	for _, call := range calls {
		if argIs(call, "block") && !strings.Contains(strings.Join(call, " "), "-s session:1") {
			t.Fatalf("no session in %q", call)
		}
	}
}

// A Rex window holds the tab name. It takes the session name only when no other walkie session
// has a block in it, so one session never takes the tab another session also lives in.
func TestRexRenameNamesTheWindowWhenNoOtherSessionSharesIt(t *testing.T) {
	const window = "window:5"
	own := PaneRecord{Backend: "rex", Pane: "block:7", Session: "session:3", Socket: "unix:///tmp/rex.sock", Program: "rex"}
	other := PaneRecord{Backend: "rex", Pane: "block:8", Session: "session:3", Socket: "unix:///tmp/rex.sock", Program: "rex"}
	cases := []struct {
		name       string
		blocks     string
		others     []PaneRecord
		wantWindow bool
	}{
		{"a lone block", "block:7\n", nil, true},
		{"next to a plain shell", "block:7\nblock:9\n", []PaneRecord{other}, true},
		{"next to another session's block", "block:7\nblock:8\n", []PaneRecord{other}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			run := &cannedRun{answer: func(argv []string) (string, error) {
				switch {
				case slices.Contains(argv, "inspect"):
					return `{"block":{"block_id":"block:7","window_id":"` + window + `"}}`, nil
				case slices.Contains(argv, "ls"):
					return c.blocks, nil
				}
				return "", nil
			}}
			if err := RenameTab(context.Background(), run.run, own, "#4 ouranos", c.others); err != nil {
				t.Fatalf("rename: %v", err)
			}
			if !slices.ContainsFunc(run.calls, func(a []string) bool {
				return slices.Equal(a[len(a)-6:], []string{"rename", "-s", "session:3", "--", "block:7", "#4 ouranos"})
			}) {
				t.Fatalf("calls %q, want the block renamed", run.calls)
			}
			renamed := slices.ContainsFunc(run.calls, func(a []string) bool {
				return slices.Equal(a[len(a)-7:], []string{"window", "rename", "-s", "session:3", "--", window, "#4 ouranos"})
			})
			if renamed != c.wantWindow {
				t.Fatalf("window renamed %v, want %v: %q", renamed, c.wantWindow, run.calls)
			}
		})
	}
}

// When Rex cannot say which window the block sits in, the block still gets its name and the
// error comes back, so the caller logs it.
func TestRexRenameKeepsTheBlockNameWhenTheWindowIsUnknown(t *testing.T) {
	own := PaneRecord{Backend: "rex", Pane: "block:7", Session: "session:3", Socket: "unix:///tmp/rex.sock", Program: "rex"}
	for _, failing := range []string{"inspect", "ls"} {
		t.Run(failing, func(t *testing.T) {
			run := &cannedRun{answer: func(argv []string) (string, error) {
				if slices.Contains(argv, failing) {
					return "", errors.New("exit status 1")
				}
				if slices.Contains(argv, "inspect") {
					return `{"block":{"window_id":"window:5"}}`, nil
				}
				return "block:7\n", nil
			}}
			if err := RenameTab(context.Background(), run.run, own, "#4 ouranos", nil); err == nil {
				t.Fatal("want the failed call's error")
			}
			if len(run.calls) == 0 || !slices.Contains(run.calls[0], "block") || !slices.Contains(run.calls[0], "rename") {
				t.Fatalf("first call %q, want the block rename", run.calls)
			}
			if slices.ContainsFunc(run.calls, func(a []string) bool { return slices.Contains(a, "window") }) {
				t.Fatalf("calls %q, want no window rename", run.calls)
			}
		})
	}
}

// Every Rex call names the recorded server, program and session, so the daemon reaches the
// right Rex even without REX_SERVER.
func TestRexRenameNamesItsServerProgramAndSession(t *testing.T) {
	pane := PaneRecord{Backend: "rex", Pane: "block:7", Session: "session:3", Socket: "unix:///tmp/rex.sock", Program: "/Applications/Rex.app/rex"}
	run := &cannedRun{answer: func(argv []string) (string, error) {
		if slices.Contains(argv, "inspect") {
			return `{"block":{"window_id":"window:5"}}`, nil
		}
		return "block:7\n", nil
	}}
	if err := RenameTab(context.Background(), run.run, pane, "lucida", nil); err != nil {
		t.Fatalf("rename: %v", err)
	}
	want := []string{"/Applications/Rex.app/rex", "--autostart=false", "-S", "unix:///tmp/rex.sock", "block", "rename", "-s", "session:3", "--", "block:7", "lucida"}
	if len(run.calls) == 0 || !slices.Equal(run.calls[0], want) {
		t.Fatalf("first call %q, want %q", run.calls, want)
	}
	for _, c := range run.calls {
		if !slices.Equal(c[:4], want[:4]) || !slices.Contains(c, "session:3") {
			t.Fatalf("call %q does not name the server and session", c)
		}
	}
}
