package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// Rex and tmux also name their window, so their calls are checked in their own test files.
func TestRenameTabSendsOneCommandToTheRecordedPane(t *testing.T) {
	cases := []struct {
		name   string
		pane   terminals.PaneRecord
		label  string
		others []terminals.PaneRecord
		want   []string
		// holds is what the one osascript script must hold. A Ghostty row has it and no want.
		holds  []string
		darwin bool
	}{
		{name: "herdr renames the pane",
			pane: terminals.PaneRecord{Backend: "herdr", Pane: "p_9"}, label: "lucida",
			want: []string{"herdr", "pane", "rename", "--", "p_9", "lucida"}},
		{name: "Ghostty names the tab that holds the recorded terminal", pane: ghosttyTab, label: "lucida", darwin: true,
			holds: []string{`window id "tab-group-1a"`, `"` + ghosttyTabID + `"`, "set name override of", `"lucida"`}},
		{name: "Ghostty leaves a tab that holds another session's terminal", pane: ghosttyTab, label: "lucida", darwin: true,
			others: []terminals.PaneRecord{{Backend: "ghostty", Pane: ghosttyOtherID}, {Backend: "tmux", Pane: "%1"}, ghosttyTab},
			holds:  []string{`{"` + ghosttyOtherID + `"}`, `return "shared"`}},
		{name: "Ghostty sends a name with a quote as one quoted text", pane: ghosttyTab, label: `say "hi"`, darwin: true,
			holds: []string{`to "say \"hi\""`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.darwin && runtime.GOOS != "darwin" {
				t.Skip("Ghostty can only be scripted on macOS")
			}
			run := &cannedRun{answer: func([]string) (string, error) { return "", nil }}
			if err := terminals.RenameTab(context.Background(), run.run, c.pane, c.label, c.others); err != nil {
				t.Fatalf("rename: %v", err)
			}
			if len(run.calls) != 1 {
				t.Fatalf("calls %q, want one call", run.calls)
			}
			if c.want != nil && !reflect.DeepEqual(run.calls[0], c.want) {
				t.Fatalf("calls %q, want one call %q", run.calls, c.want)
			}
			for _, part := range c.holds {
				if script := run.calls[0][len(run.calls[0])-1]; run.calls[0][0] != "osascript" || !strings.Contains(script, part) {
					t.Fatalf("script %q does not hold %q", script, part)
				}
			}
		})
	}
}

// A Ghostty tab, as a session in Ghostty records it, and the terminal of another session.
const (
	ghosttyTabID   = "0A1B2C3D-4E5F-4A6B-8C7D-9E0F1A2B3C4D"
	ghosttyOtherID = "1B2C3D4E-5F6A-4B7C-8D9E-0F1A2B3C4D5E"
)

var ghosttyTab = terminals.PaneRecord{Backend: "ghostty", Pane: ghosttyTabID, Window: "tab-group-1a"}

func TestRenameTabKeepsANameOneArgument(t *testing.T) {
	for _, name := range []string{"two words", `say "hi"`, "a;b", "-rf"} {
		run := &cannedRun{answer: func([]string) (string, error) { return "", nil }}
		if err := terminals.RenameTab(context.Background(), run.run, terminals.PaneRecord{Backend: "herdr", Pane: "p_9"}, name, nil); err != nil {
			t.Fatalf("rename %q: %v", name, err)
		}
		got := run.calls[0]
		if got[len(got)-1] != name || got[len(got)-3] != "--" {
			t.Fatalf("name %q became %q", name, got)
		}
	}
}

func TestRenameTabRefusesWhatItCannotName(t *testing.T) {
	cases := []struct {
		name  string
		pane  terminals.PaneRecord
		label string
	}{
		{"herdr-app has no rename", terminals.PaneRecord{Backend: "herdr-app", Pane: "t7"}, "lucida"},
		{"Terminal.app gives no tab id", terminals.PaneRecord{Backend: "terminal", Pane: "w1", TermProgram: "Apple_Terminal"}, "lucida"},
		{"an empty pane id", terminals.PaneRecord{Backend: "tmux"}, "lucida"},
		{"no backend", terminals.PaneRecord{TermProgram: "Apple_Terminal"}, "lucida"},
		{"Ghostty with no window on record", terminals.PaneRecord{Backend: "ghostty", Pane: ghosttyTabID}, "lucida"},
		{"Ghostty with an id that could carry a script", terminals.PaneRecord{Backend: "ghostty", Pane: `x" & (do shell script "id") & "`, Window: "tab-group-1a"}, "lucida"},
		{"Ghostty with a name on two lines", ghosttyTab, "lu\ncida"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			run := &cannedRun{answer: func([]string) (string, error) { return "", nil }}
			err := terminals.RenameTab(context.Background(), run.run, c.pane, c.label, nil)
			if !errors.Is(err, terminals.ErrUnsupported) {
				t.Fatalf("err %v, want terminals.ErrUnsupported", err)
			}
			if len(run.calls) != 0 {
				t.Fatalf("calls %q, want none", run.calls)
			}
		})
	}
}

func TestRenameTabReturnsAFailedCommand(t *testing.T) {
	boom := errors.New("exit status 1")
	run := &cannedRun{answer: func([]string) (string, error) { return "", boom }}
	if err := terminals.RenameTab(context.Background(), run.run, terminals.PaneRecord{Backend: "tmux", Pane: "%4"}, "lucida", nil); err == nil {
		t.Fatalf("err %v, want the command's error", err)
	}
	if runtime.GOOS != "darwin" {
		return
	}
	// A Ghostty terminal that is gone is a record walkie cannot use, and nothing is named.
	gone := &cannedRun{answer: func([]string) (string, error) {
		return "", errors.New("execution error: walkie: no such terminal in this window (-2700)")
	}}
	if err := terminals.RenameTab(context.Background(), gone.run, ghosttyTab, "lucida", nil); !errors.Is(err, terminals.ErrBadRecord) {
		t.Fatalf("err %v, want terminals.ErrBadRecord for a terminal that is gone", err)
	}
}

// renameCalls swaps the terminal runner for one that records every call and answers fail.
func renameCalls(t *testing.T, fail error) *[][]string {
	t.Helper()
	var calls [][]string
	old := terminals.RealTermRun
	terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
		calls = append(calls, argv)
		return "", fail
	}
	t.Cleanup(func() { terminals.RealTermRun = old })
	return &calls
}

// clearPaneEnv leaves only the tmux pane this test names, so the shell the tests run in is
// never read as the agent's terminal.
func clearPaneEnv(t *testing.T, tmux string) {
	t.Helper()
	for _, key := range []string{"TMUX_PANE", "TMUX", "HERDR_PANE_ID", "HC_TERMINAL_ID", "REX_SESSION", "REX_BLOCK"} {
		t.Setenv(key, "")
	}
	t.Setenv("TMUX_PANE", tmux)
}

// namedSession makes a session folder inside a state folder, with the word when one is given.
func namedSession(t *testing.T, name string) (state, d string) {
	t.Helper()
	state = t.TempDir()
	d = filepath.Join(state, "sessions", "6")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if name != "" {
		statedir.WriteFile(filepath.Join(d, "name"), name+"\n")
	}
	return state, d
}

// terminals.RecordPane also runs on every omp and pi turn and on a takeover. None of those may rename the
// tab, or a name the user set by hand would be undone each turn.
func TestRecordPaneLeavesTheTabName(t *testing.T) {
	clearPaneEnv(t, "%4")
	calls := renameCalls(t, nil)
	_, d := namedSession(t, "lucida")
	if !terminals.RecordPane(d) {
		t.Fatal("the pane was not recorded")
	}
	if len(*calls) != 0 {
		t.Fatalf("terminals.RecordPane ran %q, want no rename", *calls)
	}
}

// walkie start asks the daemon to name the session once, after its group is made: the pane
// takes the group name, even though the start also writes a new pane record.
func TestStartNamesItsTab(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 9500000, command: "/tmp/walkie.test", start: lstart(at)},
		9500000:     {ppid: 9500001, command: "/bin/zsh -c walkie start", start: lstart(at)},
		9500001:     {ppid: 1, command: "claude", start: lstart(at)},
	})
	clearPaneEnv(t, "%4")
	calls := renameCalls(t, nil)
	if n := startSession(t, dir, "work"); n != "1" {
		t.Fatalf("start printed %q", n)
	}
	s.wakes.Wait()
	name := "#1 " + strings.TrimSpace(readSessionFile(t, dir, 1, "name"))
	var titles [][]string
	for _, c := range *calls {
		if slices.Contains(c, "select-pane") {
			titles = append(titles, c)
		}
	}
	want := []string{"tmux", "-u", "select-pane", "-t", "%4", "-T", name}
	if len(titles) != 1 || !reflect.DeepEqual(titles[0], want) {
		t.Fatalf("pane titles %q, want one %q", titles, want)
	}
}

// A pane record that moves to another pane outside a start names the session there; the same
// pane written again, or a change in a field that is not the pane, names nothing.
func TestAPaneChangeNamesTheSession(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		before string
		env    string
		want   bool
	}{
		"a new pane":       {`{"backend":"tmux","pane":"%3"}`, "%4", true},
		"the same pane":    {`{"backend":"tmux","pane":"%4"}`, "%4", false},
		"only term change": {`{"backend":"tmux","pane":"%4","term_program":"other"}`, "%4", false},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			serveTest(t, s, dir)
			d := filepath.Join(dir, "sessions", "1")
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			statedir.WriteFile(filepath.Join(d, "name"), "ouranos\n")
			statedir.WriteFile(filepath.Join(d, "pane"), tc.before+"\n")
			paneEnv(t, map[string]string{"TMUX_PANE": tc.env, "TERM_PROGRAM": "tmux"})
			claudeUnderShell(t, at)
			calls := renameCalls(t, nil)
			c := newCLI(dir)
			clienv.RecordHarnessPIDAndName(&c.Env, 1, d, "Claude Code")
			s.wakes.Wait()
			titled := slices.ContainsFunc(*calls, func(a []string) bool { return slices.Contains(a, "select-pane") })
			if titled != tc.want {
				t.Fatalf("named %v, want %v: %q", titled, tc.want, *calls)
			}
		})
	}
}

// With the daemon down, asking for the name costs one log line and the caller goes on.
func TestNameSessionWithNoDaemonOnlyLogs(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	clienv.NameSession(&newCLI(dir).Env, 1)
	log, _ := os.ReadFile(filepath.Join(dir, "daemon.log"))
	if strings.Count(string(log), "\n") != 1 || !strings.Contains(string(log), "#1") {
		t.Fatalf("daemon.log %q, want one line", log)
	}
}

// A tab that refuses its name costs one log line, never the start.
func TestStartWithAFailedRenameStillStarts(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 9500000, command: "/tmp/walkie.test", start: lstart(at)},
		9500000:     {ppid: 9500001, command: "/bin/zsh -c walkie start", start: lstart(at)},
		9500001:     {ppid: 1, command: "claude", start: lstart(at)},
	})
	clearPaneEnv(t, "%4")
	old := terminals.RealTermRun
	terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
		if slices.Contains(argv, "select-pane") {
			return "", errors.New("exit status 1")
		}
		return "", nil
	}
	t.Cleanup(func() { terminals.RealTermRun = old })
	// The daemon's standard error is its daemon.log.
	log := captureStderr(t, func() {
		if n := startSession(t, dir, "work"); n != "1" {
			t.Fatalf("start printed %q", n)
		}
		s.wakes.Wait()
	})
	if got := strings.Count(log, "cannot name the tmux tab"); got != 1 {
		t.Fatalf("the daemon names the failed rename %d times, want once: %q", got, log)
	}
}
