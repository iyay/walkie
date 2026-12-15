package terminals

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/workspaces"
)

const (
	ghosttyWindow    = "tab-group-7b9922fd40"
	ghosttyNewWindow = "window-7ac7cd4380"
	ghosttyTab       = "tab-7b98f7b800"
	ghosttyTerminal  = "DE10F844-0732-4F5C-BB59-BA62E3CB160E"
	ghosttyOldTerm   = "0A1B2C3D-AB0C-4D0E-8F0A-0B0C0D0E0AAA"
	ghosttyOtherTerm = "0A1B2C3D-AB0C-4D0E-8F0A-0B0C0D0E0BBB"
)

// ghosttyFake answers each osascript call with the next step and records the script it got, so
// a test sees both the order of the calls and what each one said.
type ghosttyFake struct {
	steps   []func(script string) (string, error)
	scripts []string
}

func answer(out string) func(string) (string, error) {
	return func(string) (string, error) { return out, nil }
}

func fail(msg string) func(string) (string, error) {
	return func(string) (string, error) { return "", errors.New(msg) }
}

func (f *ghosttyFake) run(_ context.Context, argv []string, _ string) (string, error) {
	f.scripts = append(f.scripts, argv[len(argv)-1])
	if len(f.scripts) > len(f.steps) {
		return "", errors.New("the backend sent a script the test did not expect")
	}
	return f.steps[len(f.scripts)-1](argv[len(argv)-1])
}

func ghosttyBackend(t *testing.T, f *ghosttyFake) Backend {
	t.Helper()
	b, err := BackendFor("ghostty", f.run)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func wantScript(t *testing.T, f *ghosttyFake, i int, parts ...string) {
	t.Helper()
	if i >= len(f.scripts) {
		t.Fatalf("only %d scripts ran, wanted a script %d", len(f.scripts), i)
	}
	for _, p := range parts {
		if !strings.Contains(f.scripts[i], p) {
			t.Fatalf("script %d is missing %q:\n%s", i, p, f.scripts[i])
		}
	}
}

func TestGhosttyEnsureAndLaunch(t *testing.T) {
	ctx := context.Background()
	root := "/tmp/project with spaces"
	place := workspaces.TerminalPlace{Workspace: "ws_ab12cd34ef56ab78", Root: root, Backend: "ghostty", Container: ghosttyWindow}
	spec := LaunchSpec{Dir: root, Argv: []string{"claude", "--name", "it's me"}, Env: map[string]string{"WALKIE_WORKSPACE": "ws_ab12cd34ef56ab78"}}
	// The steps a window made by the backend itself goes through: the ids before, the call that
	// makes it, the ids after, and the window that holds the new terminal.
	ownWindow := func(before, after string) []func(string) (string, error) {
		return []func(string) (string, error){answer(before), answer(""), answer(after), answer(ghosttyNewWindow + "\n")}
	}
	tabFailed := fail("execution error: Ghostty got an error: Failed to create tab. (-10000)")

	t.Run("a recorded window that still lives is kept", func(t *testing.T) {
		f := &ghosttyFake{steps: []func(string) (string, error){answer(ghosttyWindow + "\n")}}
		got, err := ghosttyBackend(t, f).Ensure(ctx, place)
		if err != nil || got != place {
			t.Fatalf("Ensure = %+v, %v; want the record unchanged", got, err)
		}
		wantScript(t, f, 0, `window id "`+ghosttyWindow+`"`)
		if len(f.scripts) != 1 {
			t.Fatalf("%d scripts ran, want one", len(f.scripts))
		}
	})

	t.Run("a window that is gone gets a new one", func(t *testing.T) {
		f := &ghosttyFake{steps: append([]func(string) (string, error){fail(`Can't get window id "x". (-1728)`)}, ownWindow("", ghosttyTerminal)...)}
		got, err := ghosttyBackend(t, f).Ensure(ctx, place)
		if err != nil || got.Container != ghosttyNewWindow || got.Backend != "ghostty" {
			t.Fatalf("Ensure = %+v, %v; want window %s", got, err, ghosttyNewWindow)
		}
		wantScript(t, f, 2, "new window with configuration", `initial working directory of cfg to "`+root+`"`)
		wantScript(t, f, 4, `"`+ghosttyTerminal+`"`)
	})

	t.Run("any other lookup error keeps the record and goes up", func(t *testing.T) {
		f := &ghosttyFake{steps: []func(string) (string, error){fail("Ghostty is busy")}}
		got, err := ghosttyBackend(t, f).Ensure(ctx, place)
		if err == nil || !strings.Contains(err.Error(), "busy") || got.Container != "" || len(f.scripts) != 1 {
			t.Fatalf("Ensure = %+v, %v after %d scripts; want the error and no new window", got, err, len(f.scripts))
		}
	})

	t.Run("a bad window id or folder runs no script", func(t *testing.T) {
		for name, p := range map[string]workspaces.TerminalPlace{
			"quote in id":      {Container: `tab"x`, Root: root},
			"space in id":      {Container: "tab x", Root: root},
			"folder not whole": {Root: "project"},
			"no folder":        {},
		} {
			f := &ghosttyFake{}
			if _, err := ghosttyBackend(t, f).Ensure(ctx, p); !errors.Is(err, ErrBadRecord) || len(f.scripts) != 0 {
				t.Fatalf("%s: err %v after %d scripts, want a bad-record error and none", name, err, len(f.scripts))
			}
		}
	})

	t.Run("a launch types its command in a new tab of the recorded window", func(t *testing.T) {
		f := &ghosttyFake{steps: []func(string) (string, error){answer(ghosttyTab + ", " + ghosttyTerminal + "\n")}}
		res, err := ghosttyBackend(t, f).Launch(ctx, place, spec)
		want := LaunchResult{Container: ghosttyWindow, Terminal: ghosttyTerminal, State: LaunchStarted}
		if err != nil || res != want {
			t.Fatalf("Launch = %+v, %v; want %+v", res, err, want)
		}
		wantScript(t, f, 0, `new tab in (window id "`+ghosttyWindow+`")`, "set initial input of cfg", "& linefeed",
			applescriptQuote(ShellLine([]string{"cd", root})+" && "+ShellLine(LaunchArgv(spec))), "WALKIE_WORKSPACE=ws_ab12cd34ef56ab78")
		if len(f.scripts) != 1 {
			t.Fatalf("%d scripts ran, want one", len(f.scripts))
		}
	})

	t.Run("a launch with a bad record or argument runs no script", func(t *testing.T) {
		withArg := spec
		withArg.Argv = []string{"claude", "a\nb"}
		withRoot := spec
		withRoot.Dir = "project"
		for name, c := range map[string]struct {
			place workspaces.TerminalPlace
			spec  LaunchSpec
		}{
			"bad window":       {workspaces.TerminalPlace{Container: `x"y`}, spec},
			"no window":        {workspaces.TerminalPlace{}, spec},
			"folder not whole": {place, withRoot},
			"line break":       {place, withArg},
		} {
			f := &ghosttyFake{}
			if _, err := ghosttyBackend(t, f).Launch(ctx, c.place, c.spec); !errors.Is(err, ErrBadRecord) || len(f.scripts) != 0 {
				t.Fatalf("%s: err %v after %d scripts, want a bad-record error and none", name, err, len(f.scripts))
			}
		}
	})

	t.Run("a Ghostty that cannot make a tab gives the agent a window of its own", func(t *testing.T) {
		f := &ghosttyFake{steps: append([]func(string) (string, error){tabFailed}, ownWindow(ghosttyOldTerm, ghosttyOldTerm+", "+ghosttyTerminal)...)}
		res, err := ghosttyBackend(t, f).Launch(ctx, place, spec)
		want := LaunchResult{Container: ghosttyNewWindow, Terminal: ghosttyTerminal, State: LaunchStarted}
		if err != nil || res != want {
			t.Fatalf("Launch = %+v, %v; want %+v", res, err, want)
		}
		wantScript(t, f, 2, "new window with configuration", "set initial input of cfg", "WALKIE_WORKSPACE=ws_ab12cd34ef56ab78")
		if strings.Contains(f.scripts[2], "new tab") {
			t.Fatalf("the own-window script still asks for a tab:\n%s", f.scripts[2])
		}
	})

	t.Run("a new window with no new terminal or with two claims nothing", func(t *testing.T) {
		for name, after := range map[string]string{
			"none": ghosttyOldTerm,
			"two":  ghosttyOldTerm + ", " + ghosttyTerminal + ", " + ghosttyOtherTerm,
		} {
			f := &ghosttyFake{steps: append([]func(string) (string, error){tabFailed}, ownWindow(ghosttyOldTerm, after)...)}
			res, err := ghosttyBackend(t, f).Launch(ctx, place, spec)
			if !errors.Is(err, ErrUncertain) || res.State != LaunchUncertain || res.Container != "" || res.Terminal != "" {
				t.Fatalf("%s: Launch = %+v, %v; want uncertain and nothing claimed", name, res, err)
			}
		}
	})

	t.Run("an answer that names no tab is uncertain", func(t *testing.T) {
		for name, out := range map[string]string{"empty": "", "bad id": `tab-1, bad"id`, "one id": ghosttyTab} {
			f := &ghosttyFake{steps: []func(string) (string, error){answer(out)}}
			res, err := ghosttyBackend(t, f).Launch(ctx, place, spec)
			if !errors.Is(err, ErrUncertain) || res.State != LaunchUncertain || len(f.scripts) != 1 {
				t.Fatalf("%s: Launch = %+v, %v after %d scripts; want uncertain and no retry", name, res, err, len(f.scripts))
			}
		}
	})

	t.Run("a call that runs out of time is uncertain and never retried", func(t *testing.T) {
		hang := func(c context.Context, _ []string, _ string) (string, error) {
			<-c.Done()
			return "", errors.New("signal: killed")
		}
		var calls int
		counted := func(c context.Context, argv []string, dir string) (string, error) { calls++; return hang(c, argv, dir) }
		b := &ghosttyTerm{run: counted, timeout: 20 * time.Millisecond}
		if _, err := b.Launch(ctx, place, spec); !errors.Is(err, ErrUncertain) || calls != 1 {
			t.Fatalf("Launch err %v after %d calls, want uncertain after one", err, calls)
		}
		if _, err := b.Ensure(ctx, place); !errors.Is(err, ErrUncertain) || calls != 2 {
			t.Fatalf("Ensure err %v after %d calls, want uncertain after one more", err, calls-1)
		}
	})

	t.Run("a denied consent gives one message a person can act on", func(t *testing.T) {
		denied := fail("execution error: Not authorized to send Apple events to Ghostty. (-1743)")
		for name, call := range map[string]func(Backend) error{
			"ensure": func(b Backend) error { _, err := b.Ensure(ctx, place); return err },
			"launch": func(b Backend) error { _, err := b.Launch(ctx, place, spec); return err },
		} {
			err := call(ghosttyBackend(t, &ghosttyFake{steps: []func(string) (string, error){denied}}))
			if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "Ghostty") || !strings.Contains(err.Error(), "Automation") {
				t.Fatalf("%s: err %v, want an unsupported error naming Ghostty and Automation", name, err)
			}
		}
	})

	t.Run("a Ghostty with no dictionary gets one clear refusal", func(t *testing.T) {
		noWords := fail(`execution error: Ghostty got an error: Ghostty doesn't understand the "new tab" message. (-1708)`)
		f := &ghosttyFake{steps: []func(string) (string, error){noWords}}
		_, err := ghosttyBackend(t, f).Launch(ctx, place, spec)
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "macos-applescript") || len(f.scripts) != 1 {
			t.Fatalf("Launch err %v after %d scripts, want one refusal that names macos-applescript", err, len(f.scripts))
		}
	})

	t.Run("a window id that holds the digits of a dictionary error is not that error", func(t *testing.T) {
		odd := place
		odd.Container = "window-2740ab"
		f := &ghosttyFake{steps: []func(string) (string, error){fail(`execution error: Ghostty got an error: Can't make window id "window-2740ab" into type specifier. (-1700)`)}}
		_, err := ghosttyBackend(t, f).Ensure(ctx, odd)
		if err == nil || errors.Is(err, ErrUnsupported) || strings.Contains(err.Error(), "macos-applescript") || !strings.Contains(err.Error(), "window-2740ab") {
			t.Fatalf("Ensure err %v, want the original error that names the window", err)
		}
	})
}

func TestGhosttyReadyAndStop(t *testing.T) {
	ctx := context.Background()
	place := workspaces.TerminalPlace{Backend: "ghostty", Container: ghosttyWindow}
	const pid = 4321
	step := func(s func(string) (string, error)) []func(string) (string, error) {
		return []func(string) (string, error){s}
	}
	noWindow := fail(`execution error: Ghostty got an error: Can't get window id "x". (-1728)`)
	noTerminal := fail("execution error: walkie: no such terminal in this window (-2700)")
	denied := fail("execution error: Not authorized to send Apple events to Ghostty. (-1743)")

	t.Run("ready only when the terminal is listed in the recorded window", func(t *testing.T) {
		for name, c := range map[string]struct {
			step func(string) (string, error)
			want bool
		}{
			"listed":            {answer(ghosttyOldTerm + ", " + ghosttyTerminal + "\n"), true},
			"alone":             {answer(ghosttyTerminal + "\n"), true},
			"not in the window": {answer(ghosttyOldTerm + ", " + ghosttyOtherTerm + "\n"), false},
			"window has none":   {answer("\n"), false},
			"window is gone":    {noWindow, false},
		} {
			f := &ghosttyFake{steps: step(c.step)}
			got, err := ghosttyBackend(t, f).Ready(ctx, place, ghosttyTerminal)
			if err != nil || got != c.want {
				t.Fatalf("%s: Ready = %v, %v; want %v and no error", name, got, err, c.want)
			}
			wantScript(t, f, 0, `id of every terminal of window id "`+ghosttyWindow+`"`)
			if len(f.scripts) != 1 {
				t.Fatalf("%s: %d scripts ran, want one", name, len(f.scripts))
			}
		}
	})

	t.Run("ready is an error, never false, when Ghostty cannot say", func(t *testing.T) {
		hang := func(c context.Context, _ []string, _ string) (string, error) {
			<-c.Done()
			return "", errors.New("signal: killed")
		}
		slow := &ghosttyTerm{run: hang, timeout: 20 * time.Millisecond}
		if got, err := slow.Ready(ctx, place, ghosttyTerminal); !errors.Is(err, ErrUncertain) || got {
			t.Fatalf("a hang: Ready = %v, %v; want uncertain", got, err)
		}
		got, err := ghosttyBackend(t, &ghosttyFake{steps: step(denied)}).Ready(ctx, place, ghosttyTerminal)
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "Automation") || got {
			t.Fatalf("denied: Ready = %v, %v; want the Automation message", got, err)
		}
		got, err = ghosttyBackend(t, &ghosttyFake{steps: step(fail("Ghostty is busy"))}).Ready(ctx, place, ghosttyTerminal)
		if err == nil || got || !strings.Contains(err.Error(), "busy") {
			t.Fatalf("busy: Ready = %v, %v; want the error", got, err)
		}
		got, err = ghosttyBackend(t, &ghosttyFake{steps: step(answer(`bad"id`))}).Ready(ctx, place, ghosttyTerminal)
		if !errors.Is(err, ErrBadRecord) || got {
			t.Fatalf("odd id in the answer: Ready = %v, %v; want a bad-record error", got, err)
		}
	})

	t.Run("stop closes only the recorded terminal and returns its pid", func(t *testing.T) {
		f := &ghosttyFake{steps: step(answer("4321\n"))}
		got, err := ghosttyBackend(t, f).Stop(ctx, place, ghosttyTerminal, ownership.Record{})
		if err != nil || got != pid {
			t.Fatalf("Stop = %d, %v; want pid %d", got, err, pid)
		}
		// The lookup, the pid and the close are one script, so nothing can change in between.
		wantScript(t, f, 0, `tabs of window id "`+ghosttyWindow+`"`, `"`+ghosttyTerminal+`"`, "pid of terminal id", `close (terminal id "`+ghosttyTerminal+`")`)
		// A tab can hold other splits, and a window other tabs. Neither is ever closed.
		if len(f.scripts) != 1 || strings.Contains(f.scripts[0], "close window") || strings.Contains(f.scripts[0], "close tab") || strings.Count(f.scripts[0], "close ") != 1 {
			t.Fatalf("%d scripts ran, want one that closes one terminal:\n%s", len(f.scripts), strings.Join(f.scripts, "\n--\n"))
		}
		if strings.Index(f.scripts[0], "pid of terminal id") > strings.Index(f.scripts[0], "close (terminal id") {
			t.Fatalf("the pid is read after the close:\n%s", f.scripts[0])
		}
	})

	t.Run("stop refuses when the terminal or the window is gone", func(t *testing.T) {
		for name, s := range map[string]func(string) (string, error){"terminal gone or in another window": noTerminal, "window gone": noWindow} {
			f := &ghosttyFake{steps: step(s)}
			got, err := ghosttyBackend(t, f).Stop(ctx, place, ghosttyTerminal, ownership.Record{})
			if !errors.Is(err, ErrBadRecord) || got != 0 || len(f.scripts) != 1 {
				t.Fatalf("%s: Stop = %d, %v after %d scripts; want a bad-record refusal", name, got, err, len(f.scripts))
			}
		}
	})

	t.Run("stop with no answer in time is uncertain, with a denied consent is the Automation message", func(t *testing.T) {
		hang := func(c context.Context, _ []string, _ string) (string, error) {
			<-c.Done()
			return "", errors.New("signal: killed")
		}
		slow := &ghosttyTerm{run: hang, timeout: 20 * time.Millisecond}
		if got, err := slow.Stop(ctx, place, ghosttyTerminal, ownership.Record{}); !errors.Is(err, ErrUncertain) || got != 0 {
			t.Fatalf("a hang: Stop = %d, %v; want uncertain", got, err)
		}
		got, err := ghosttyBackend(t, &ghosttyFake{steps: step(denied)}).Stop(ctx, place, ghosttyTerminal, ownership.Record{})
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "Automation") || got != 0 {
			t.Fatalf("denied: Stop = %d, %v; want the Automation message", got, err)
		}
	})

	t.Run("a bad window or terminal id runs no script", func(t *testing.T) {
		for name, c := range map[string]struct{ window, terminal string }{
			"quote in window":   {`tab"x`, ghosttyTerminal},
			"no window":         {"", ghosttyTerminal},
			"quote in terminal": {ghosttyWindow, `a" & (do shell script "x") & "`},
			"no terminal":       {ghosttyWindow, ""},
		} {
			p := workspaces.TerminalPlace{Container: c.window}
			f := &ghosttyFake{}
			b := ghosttyBackend(t, f)
			if ok, err := b.Ready(ctx, p, c.terminal); !errors.Is(err, ErrBadRecord) || ok {
				t.Fatalf("%s: Ready = %v, %v; want a bad-record error", name, ok, err)
			}
			if _, err := b.Stop(ctx, p, c.terminal, ownership.Record{}); !errors.Is(err, ErrBadRecord) || len(f.scripts) != 0 {
				t.Fatalf("%s: Stop err %v after %d scripts; want a bad-record error and none", name, err, len(f.scripts))
			}
		}
	})
}

// The offer check asks macOS for the app's id, which never starts Ghostty. It says yes only for
// an answer with an id, and no for a failed call or an empty answer.
func TestGhosttyOnThisMac(t *testing.T) {
	for name, tc := range map[string]struct {
		step func(string) (string, error)
		want bool
	}{
		"the app answers with its id": {answer("com.mitchellh.ghostty\n"), true},
		"the app is not installed":    {fail("Can't get application \"Ghostty\". (-1728)"), false},
		"an empty answer":             {answer("\n"), false},
	} {
		f := &ghosttyFake{steps: []func(string) (string, error){tc.step}}
		if got := ghosttyOnThisMac(f.run); got != tc.want {
			t.Fatalf("%s: got %v, want %v", name, got, tc.want)
		}
		if len(f.scripts) != 1 || f.scripts[0] != `id of application "Ghostty"` {
			t.Fatalf("%s: scripts %q", name, f.scripts)
		}
	}
}

// A new tab's shell starts the agent a moment after the launch answers. The backend takes the
// process in front of that one terminal only once it is the harness's own program, and gives
// up when the wait ends, the terminal is gone or Ghostty does not answer.
func TestGhosttyLaunchedPID(t *testing.T) {
	procs := map[int]string{700: "-zsh", 701: "/Users/me/.local/bin/claude --resume abc", 702: "vim notes.txt"}
	oldTree := ownership.Tree
	ownership.Tree = func() platform.ProcessTree {
		return platform.ProcessTree{Look: func(pid int) (int, string, bool) { c, ok := procs[pid]; return 1, c, ok }}
	}
	t.Cleanup(func() { ownership.Tree = oldTree })
	front := func(pid int) func(string) (string, error) { return answer(strconv.Itoa(pid) + "\n") }
	type step = func(string) (string, error)
	cases := []struct {
		name     string
		terminal string
		steps    []step
		// pauses is how many waits pass before the 20 seconds are over.
		pauses      int
		want, asked int
	}{
		{"the shell becomes the harness's program", ghosttyTerminal, []step{front(700), front(700), front(701)}, 9, 701, 3},
		{"the tab stays a shell until the wait ends", ghosttyTerminal, []step{front(700), front(700), front(700)}, 2, 0, 3},
		{"the tab runs another program until the wait ends", ghosttyTerminal, []step{front(702), front(702)}, 1, 0, 2},
		{"the process in front is gone from the table", ghosttyTerminal, []step{front(799)}, 0, 0, 1},
		{"Ghostty no longer has the terminal", ghosttyTerminal, []step{fail("execution error: Ghostty got an error: Can’t get terminal id. (-1728)")}, 9, 0, 1},
		{"Ghostty gives no answer", ghosttyTerminal, []step{func(string) (string, error) { return "", context.DeadlineExceeded }}, 9, 0, 1},
		{"an answer that is not a pid", ghosttyTerminal, []step{answer("missing value\n")}, 9, 0, 1},
		{"an id that could carry a script", `x" & (do shell script "id") & "`, nil, 9, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &ghosttyFake{steps: c.steps}
			pauses := 0
			b := ghosttyBackend(t, f).(*ghosttyTerm)
			b.pause = func(context.Context, time.Duration) bool { pauses++; return pauses <= c.pauses }
			got := LaunchedPID(context.Background(), b, LaunchResult{Terminal: c.terminal, State: LaunchStarted}, []string{"claude"})
			if got != c.want || len(f.scripts) != c.asked {
				t.Fatalf("pid %d after %d asks, want %d after %d; scripts %q", got, len(f.scripts), c.want, c.asked, f.scripts)
			}
			for _, s := range f.scripts {
				if s != `tell application "Ghostty" to return pid of terminal id "`+ghosttyTerminal+`"` {
					t.Fatalf("the wait sent a script that does more than read one pid: %q", s)
				}
			}
		})
	}
	// A launch that already names its process is never asked again.
	f := &ghosttyFake{}
	if got := LaunchedPID(context.Background(), ghosttyBackend(t, f), LaunchResult{Terminal: ghosttyTerminal, PID: 4242}, []string{"claude"}); got != 4242 || len(f.scripts) != 0 {
		t.Fatalf("pid %d after %d asks, want the launch's own 4242 and no ask", got, len(f.scripts))
	}
}
