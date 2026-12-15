//go:build darwin

package terminals

import (
	"context"
	"errors"
	"strings"
	"testing"

	"walkie/internal/workspaces"
)

func TestNativeTerminalBackend(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"
	root := "/tmp/project with spaces"

	t.Run("the first launch opens one owned window", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			if !strings.Contains(argv[2], "do script") {
				return "", errors.New("unexpected statement")
			}
			return " 501 \n", nil
		}}
		b, err := BackendFor("terminal", run.run)
		if err != nil {
			t.Fatal(err)
		}
		place, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "terminal"})
		if err != nil {
			t.Fatalf("ensure: %v", err)
		}
		if place.Container != "501" {
			t.Fatalf("window %q", place.Container)
		}
		// The folder travels as one shell-quoted argument, so its spaces survive.
		if !strings.Contains(run.calls[0][2], ShellLine([]string{"cd", root})) {
			t.Fatalf("script %q", run.calls[0][2])
		}
	})

	t.Run("a new window is made when Terminal says the recorded one is gone", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			if strings.Contains(argv[2], "do script") {
				return "612\n", nil
			}
			return "", errors.New("exit status 1: execution error: Terminal got an error: Can't get window id 501. (-1728)")
		}}
		b, _ := BackendFor("terminal", run.run)
		got, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "terminal", Container: "501"})
		if err != nil || got.Container != "612" || got.Backend != "terminal" {
			t.Fatalf("ensure %+v %v", got, err)
		}
		if len(run.calls) != 2 || !strings.Contains(run.calls[0][2], "window id 501") || !strings.Contains(run.calls[1][2], "do script") {
			t.Fatalf("calls %v", run.calls)
		}
	})

	t.Run("a window Terminal fails on without a definite answer is refused and nothing is made", func(t *testing.T) {
		for name, tc := range map[string]struct {
			container string
			answer    string
			failure   error
		}{
			"plain error":     {container: "501", failure: errors.New("something broke")},
			"timeout":         {container: "501", failure: context.DeadlineExceeded},
			"osascript gone":  {container: "501", failure: errors.New("exec: \"osascript\": executable file not found in $PATH")},
			"other app error": {container: "501", failure: errors.New("execution error: Terminal got an error: Connection is invalid. (-609)")},
			"bad id text":     {container: "abc", failure: errors.New("(-1728)")},
			"zero id":         {container: "0", failure: errors.New("(-1728)")},
			"negative id":     {container: "-4", failure: errors.New("(-1728)")},
			"other window":    {container: "501", answer: "999\n"},
		} {
			run := &cannedRun{answer: func([]string) (string, error) { return tc.answer, tc.failure }}
			b, _ := BackendFor("terminal", run.run)
			if _, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "terminal", Container: tc.container}); !errors.Is(err, ErrBadRecord) {
				t.Fatalf("%s: closed window: %v", name, err)
			}
			for _, call := range run.calls {
				if strings.Contains(call[2], "do script") {
					t.Fatalf("%s: a window was made: %v", name, run.calls)
				}
			}
		}
	})

	t.Run("a denied automation permission is reported", func(t *testing.T) {
		run := &cannedRun{answer: func([]string) (string, error) {
			return "", errors.New("osascript is not allowed assistive access. (-1743)")
		}}
		b, _ := BackendFor("terminal", run.run)
		if _, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "terminal"}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("denied permission: %v", err)
		}
	})

	// The fake Terminal answers by kind of script: the Cmd+T step, the command typed into the new
	// tab, or the command that opens a new window. A kind with no answer fails the test, so a
	// launch can never reach for a script the case did not expect.
	type reply struct {
		out string
		err error
	}
	scripted := func(t *testing.T, keys, inTab, newWindow *reply) *cannedRun {
		return &cannedRun{answer: func(argv []string) (string, error) {
			var r *reply
			switch script := argv[2]; {
			case strings.Contains(script, "keystroke"):
				r = keys
			case strings.Contains(script, "do script") && strings.Contains(script, " in t"):
				r = inTab
			case strings.Contains(script, "do script"):
				r = newWindow
			}
			if r == nil {
				t.Errorf("unexpected script %q", argv[2])
				return "", errors.New("unexpected script")
			}
			return r.out, r.err
		}}
	}
	// kinds lists which kind of script each call was, in order.
	kinds := func(run *cannedRun) []string {
		var got []string
		for _, call := range run.calls {
			switch script := call[2]; {
			case strings.Contains(script, "keystroke"):
				got = append(got, "keys")
			case strings.Contains(script, "do script") && strings.Contains(script, " in t"):
				got = append(got, "inTab")
			case strings.Contains(script, "do script"):
				got = append(got, "newWindow")
			default:
				got = append(got, "other")
			}
		}
		return got
	}
	owner := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "terminal", Container: "501"}
	spec := LaunchSpec{Dir: root, Argv: []string{"codex", "--yolo"}, Label: "agent"}

	t.Run("Cmd+T waits for Terminal and for the tab, never a fixed pause", func(t *testing.T) {
		run := scripted(t, &reply{out: "2,3,501,/dev/ttys004\n"}, &reply{out: "/dev/ttys004\n"}, nil)
		b, _ := BackendFor("terminal", run.run)
		if _, err := b.Launch(context.Background(), owner, spec); err != nil {
			t.Fatalf("launch: %v", err)
		}
		keys := run.calls[0][2]
		if strings.Contains(keys, "delay 0.3") {
			t.Fatalf("the Cmd+T step still holds a fixed pause: %q", keys)
		}
		// A slow Mac gets up to 2 seconds for each wait: 20 checks, 0.1 seconds apart.
		frontWait := strings.Index(keys, `if (name of first application process whose frontmost is true) is "Terminal" then exit repeat`)
		press := strings.Index(keys, "keystroke")
		tabWait := strings.Index(keys, "if (count of tabs of w) > tabCountBefore then exit repeat")
		answer := strings.Index(keys, "return (tabCountBefore")
		if frontWait < 0 || tabWait < 0 || !(frontWait < press && press < tabWait && tabWait < answer) {
			t.Fatalf("the waits are missing or out of order: %q", keys)
		}
		if strings.Count(keys, "repeat 20 times") != 2 || strings.Count(keys, "delay 0.1") != 2 {
			t.Fatalf("each wait must check 20 times, 0.1 seconds apart: %q", keys)
		}
	})

	t.Run("one new tab gets the command, and only that tab", func(t *testing.T) {
		run := scripted(t, &reply{out: "2,3,501,/dev/ttys004\n"}, &reply{out: "/dev/ttys004\n"}, nil)
		b, _ := BackendFor("terminal", run.run)
		res, err := b.Launch(context.Background(), owner, spec)
		if err != nil {
			t.Fatalf("launch: %v", err)
		}
		if res.Container != "501" || res.Terminal != "/dev/ttys004" || res.State != LaunchStarted {
			t.Fatalf("launch result %+v", res)
		}
		if got := kinds(run); len(got) != 2 || got[0] != "keys" || got[1] != "inTab" {
			t.Fatalf("scripts %v", got)
		}
		// The command is typed only after the new tab is proved, and only into the tab the first
		// step saw: the script checks that tab's tty before it runs anything.
		if strings.Contains(run.calls[0][2], "do script") {
			t.Fatalf("the Cmd+T step ran a command: %q", run.calls[0][2])
		}
		if !strings.Contains(run.calls[1][2], "'codex' '--yolo'") || !strings.Contains(run.calls[1][2], "window id 501") || !strings.Contains(run.calls[1][2], "/dev/ttys004") {
			t.Fatalf("typed command %q", run.calls[1][2])
		}
	})

	t.Run("no new tab or a refused Cmd+T opens a new window of its own", func(t *testing.T) {
		for name, keys := range map[string]*reply{
			"cmd+t added no tab":     {out: "2,2,501,/dev/ttys002\n"},
			"keystrokes refused":     {err: errors.New("execution error: osascript is not allowed to send keystrokes. (1002)")},
			"system events refused":  {err: errors.New("execution error: Not authorized to send Apple events to System Events. (-1743)")},
			"terminal did not front": {err: errors.New("execution error: Terminal did not come to the front (-2700)")},
		} {
			run := scripted(t, keys, nil, &reply{out: "777,/dev/ttys011,/dev/ttys011\n"})
			b, _ := BackendFor("terminal", run.run)
			res, err := b.Launch(context.Background(), owner, spec)
			if err != nil {
				t.Fatalf("%s: launch: %v", name, err)
			}
			// The new window is the agent's own place; the workspace's recorded window is not touched.
			if res.Container != "777" || res.Terminal != "/dev/ttys011" || res.State != LaunchStarted {
				t.Fatalf("%s: result %+v", name, res)
			}
			if got := kinds(run); len(got) != 2 || got[0] != "keys" || got[1] != "newWindow" {
				t.Fatalf("%s: scripts %v", name, got)
			}
			if strings.Contains(run.calls[1][2], "window id 501") || !strings.Contains(run.calls[1][2], "'codex' '--yolo'") {
				t.Fatalf("%s: fallback script %q", name, run.calls[1][2])
			}
		}
	})

	t.Run("an answer that does not prove one new tab runs nothing", func(t *testing.T) {
		for name, keys := range map[string]*reply{
			"two new tabs":        {out: "2,4,501,/dev/ttys004\n"},
			"a tab fewer":         {out: "2,1,501,/dev/ttys004\n"},
			"landed elsewhere":    {out: "2,3,900,/dev/ttys004\n"},
			"empty":               {out: ""},
			"words":               {out: "done"},
			"three fields":        {out: "2,3,501\n"},
			"five fields":         {out: "2,3,501,/dev/ttys004,x\n"},
			"count is not number": {out: "a,3,501,/dev/ttys004\n"},
			"no tty":              {out: "2,3,501,\n"},
			"tty is not a device": {out: "2,3,501,ttys004\n"},
			"quote in tty":        {out: "2,3,501,/dev/tty\"s4\n"},
		} {
			run := scripted(t, keys, nil, nil)
			b, _ := BackendFor("terminal", run.run)
			res, err := b.Launch(context.Background(), owner, spec)
			if !errors.Is(err, ErrUncertain) || res.State == LaunchStarted {
				t.Fatalf("%s: %+v %v", name, res, err)
			}
			if got := kinds(run); len(got) != 1 || got[0] != "keys" {
				t.Fatalf("%s: scripts %v", name, got)
			}
		}
	})

	t.Run("a tab that landed elsewhere is named for a person to check", func(t *testing.T) {
		run := scripted(t, &reply{out: "2,3,900,/dev/ttys004\n"}, nil, nil)
		b, _ := BackendFor("terminal", run.run)
		res, err := b.Launch(context.Background(), owner, spec)
		if !errors.Is(err, ErrUncertain) || res.State != LaunchUncertain || res.Detail == "" {
			t.Fatalf("moved tab: %+v %v", res, err)
		}
	})

	t.Run("another failure of the Cmd+T step opens nothing", func(t *testing.T) {
		for name, failure := range map[string]error{
			"timeout":      context.DeadlineExceeded,
			"window gone":  errors.New("Can't get window id 501. (-1728)"),
			"osascript":    errors.New("exec: \"osascript\": executable file not found in $PATH"),
			"app is busy":  errors.New("execution error: Terminal got an error: Connection is invalid. (-609)"),
			"plain failed": errors.New("something broke"),
		} {
			run := scripted(t, &reply{err: failure}, nil, nil)
			b, _ := BackendFor("terminal", run.run)
			res, err := b.Launch(context.Background(), owner, spec)
			if err == nil || errors.Is(err, ErrUncertain) || res.State == LaunchStarted {
				t.Fatalf("%s: %+v %v", name, res, err)
			}
			if got := kinds(run); len(got) != 1 || got[0] != "keys" {
				t.Fatalf("%s: scripts %v", name, got)
			}
		}
	})

	t.Run("a command that did not land in the proved tab is uncertain", func(t *testing.T) {
		for name, inTab := range map[string]*reply{
			"other tty": {out: "/dev/ttys009\n"},
			"empty":     {out: ""},
		} {
			run := scripted(t, &reply{out: "2,3,501,/dev/ttys004\n"}, inTab, nil)
			b, _ := BackendFor("terminal", run.run)
			res, err := b.Launch(context.Background(), owner, spec)
			if !errors.Is(err, ErrUncertain) || res.State != LaunchUncertain {
				t.Fatalf("%s: %+v %v", name, res, err)
			}
			if got := kinds(run); len(got) != 2 || got[1] != "inTab" {
				t.Fatalf("%s: scripts %v", name, got)
			}
		}
	})

	t.Run("a refused run in the new tab is not a start and opens no window", func(t *testing.T) {
		run := scripted(t, &reply{out: "2,3,501,/dev/ttys004\n"}, &reply{err: errors.New("execution error: the selected tab changed")}, nil)
		b, _ := BackendFor("terminal", run.run)
		res, err := b.Launch(context.Background(), owner, spec)
		if err == nil || errors.Is(err, ErrUncertain) || res.State == LaunchStarted {
			t.Fatalf("%+v %v", res, err)
		}
		if got := kinds(run); len(got) != 2 {
			t.Fatalf("scripts %v", got)
		}
	})

	t.Run("a failed fallback window is an error with nothing recorded as started", func(t *testing.T) {
		run := scripted(t, &reply{out: "2,2,501,/dev/ttys002\n"}, nil, &reply{err: errors.New("execution error: Terminal got an error. (-609)")})
		b, _ := BackendFor("terminal", run.run)
		res, err := b.Launch(context.Background(), owner, spec)
		if err == nil || errors.Is(err, ErrUncertain) || res.State == LaunchStarted {
			t.Fatalf("%+v %v", res, err)
		}
		run = scripted(t, &reply{err: errors.New("(1002)")}, nil, &reply{err: errors.New("Not authorized to send Apple events to Terminal. (-1743)")})
		b, _ = BackendFor("terminal", run.run)
		if _, err := b.Launch(context.Background(), owner, spec); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("denied fallback: %v", err)
		}
	})

	t.Run("a fallback answer that does not name the new window is uncertain", func(t *testing.T) {
		for name, out := range map[string]string{
			"empty":               "",
			"no window number":    "abc,/dev/ttys011,/dev/ttys011\n",
			"zero window":         "0,/dev/ttys011,/dev/ttys011\n",
			"no tty":              "777,,\n",
			"front tab differs":   "777,/dev/ttys011,/dev/ttys012\n",
			"two fields":          "777,/dev/ttys011\n",
			"tty is not a device": "777,ttys011,ttys011\n",
		} {
			run := scripted(t, &reply{out: "2,2,501,/dev/ttys002\n"}, nil, &reply{out: out})
			b, _ := BackendFor("terminal", run.run)
			res, err := b.Launch(context.Background(), owner, spec)
			if !errors.Is(err, ErrUncertain) || res.State == LaunchStarted {
				t.Fatalf("%s: %+v %v", name, res, err)
			}
		}
	})

	t.Run("a launch with a bad window or folder runs no script", func(t *testing.T) {
		run := scripted(t, nil, nil, nil)
		b, _ := BackendFor("terminal", run.run)
		bad := owner
		bad.Container = "abc"
		if _, err := b.Launch(context.Background(), bad, spec); !errors.Is(err, ErrBadRecord) {
			t.Fatalf("bad window: %v", err)
		}
		relative := spec
		relative.Dir = "project"
		if _, err := b.Launch(context.Background(), owner, relative); !errors.Is(err, ErrBadRecord) {
			t.Fatalf("relative folder: %v", err)
		}
		lineBreak := spec
		lineBreak.Argv = []string{"codex", "a\nb"}
		if _, err := b.Launch(context.Background(), owner, lineBreak); !errors.Is(err, ErrBadRecord) {
			t.Fatalf("line break: %v", err)
		}
		if len(run.calls) != 0 {
			t.Fatalf("scripts %v", run.calls)
		}
	})

	t.Run("readiness is the tab still being there", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			if strings.Contains(argv[2], "tty of tabs") {
				return "/dev/ttys004, /dev/ttys009\n", nil
			}
			return "", errors.New("unexpected statement")
		}}
		b, _ := BackendFor("terminal", run.run)
		owner := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "terminal", Container: "501"}
		if ready, err := b.Ready(context.Background(), owner, "/dev/ttys004"); err != nil || !ready {
			t.Fatalf("ready: %v %v", ready, err)
		}
	})
}
