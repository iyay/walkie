package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// The old agent runs below the pane's shell, the way a hand-made pane holds it. Both pids are
// far above any real pid, so no check ever touches a process of this machine.
const (
	stopShellPid   = 9800100
	stopHarnessPid = 9800101
	stopOtherPid   = 9800300
)

// stopFixture is the process table of a pane that still runs the old agent. A close call
// deletes the shell and the agent, the way a closed pane ends its processes.
type stopFixture struct {
	procs map[int]fakeProc
	want  ownership.Record
	// shown is the pid the pane reports: the shell, or another process after a replacement.
	shown int
	ran   [][]string
}

func newStopFixture(t *testing.T) *stopFixture {
	t.Helper()
	at := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	f := &stopFixture{
		procs: map[int]fakeProc{
			stopShellPid:   {ppid: 1, command: "zsh", start: lstart(at)},
			stopHarnessPid: {ppid: stopShellPid, command: "claude", start: lstart(at.Add(time.Second))},
			stopOtherPid:   {ppid: 1, command: "vim", start: lstart(at.Add(time.Minute))},
		},
		want:  ownership.Record{Pid: stopHarnessPid, Start: at.Add(time.Second).Unix()},
		shown: stopShellPid,
	}
	useFakeProcs(t, f.procs)
	old := statedir.ProcessAliveFunc
	statedir.ProcessAliveFunc = func(pid int) bool { _, ok := f.procs[pid]; return ok }
	t.Cleanup(func() { statedir.ProcessAliveFunc = old })
	return f
}

// closed ends the pane's processes, as a real close does.
func (f *stopFixture) closed() {
	delete(f.procs, stopShellPid)
	delete(f.procs, stopHarnessPid)
}

func (f *stopFixture) run(answer func(f *stopFixture, line string) (string, error)) terminals.TermRun {
	return func(_ context.Context, argv []string, _ string) (string, error) {
		f.ran = append(f.ran, argv)
		return answer(f, strings.Join(argv, " "))
	}
}

// commandsWith lists the commands that ran and hold one of the words.
func (f *stopFixture) commandsWith(words ...string) []string {
	var found []string
	for _, argv := range f.ran {
		line := strings.Join(argv, " ")
		for _, w := range words {
			if strings.Contains(line, w) {
				found = append(found, line)
				break
			}
		}
	}
	return found
}

// A stop closes only the one recorded pane, and only while the pane still runs the old agent.
func TestStopSessionPane(t *testing.T) {
	// The close words every backend uses. Nothing else may close anything.
	closeWords := []string{"kill-pane", "block close", "pane close", "hc kill", "close target", "close (terminal id"}
	unexpected := func(line string) (string, error) { return "", fmt.Errorf("unexpected command: %s", line) }
	rows := []struct {
		name    string
		pane    terminals.PaneRecord
		skipOn  string
		answer  func(f *stopFixture, line string) (string, error)
		closeBy string
	}{
		{
			name: "tmux pane in the daemon's own session",
			pane: terminals.PaneRecord{Backend: "tmux", Pane: "%7", Socket: "/tmp/tmux-sock"},
			answer: func(f *stopFixture, line string) (string, error) {
				switch line {
				case "tmux -u -S /tmp/tmux-sock display-message -p -t %7 #{pane_pid}":
					return fmt.Sprintf("%d\n", f.shown), nil
				case "tmux -u -S /tmp/tmux-sock list-panes -a -F #{pane_id}\t#{pane_pid}\t#{pane_current_command}":
					return fmt.Sprintf("%%3\t1\tzsh\n%%7\t%d\tzsh\n", f.shown), nil
				case "tmux -u -S /tmp/tmux-sock kill-pane -t %7":
					f.closed()
					return "", nil
				}
				return unexpected(line)
			},
			closeBy: "tmux -u -S /tmp/tmux-sock kill-pane -t %7",
		},
		{
			// The record has no tmux session name, so the pane is found among all of them.
			name: "tmux pane in another tmux session",
			pane: terminals.PaneRecord{Backend: "tmux", Pane: "%9"},
			answer: func(f *stopFixture, line string) (string, error) {
				switch line {
				case "tmux -u display-message -p -t %9 #{pane_pid}":
					return fmt.Sprintf("%d\n", f.shown), nil
				case "tmux -u list-panes -a -F #{pane_id}\t#{pane_pid}\t#{pane_current_command}":
					return fmt.Sprintf("%%2\t1\tzsh\n%%9\t%d\tzsh\n", f.shown), nil
				case "tmux -u kill-pane -t %9":
					f.closed()
					return "", nil
				}
				return unexpected(line)
			},
			closeBy: "tmux -u kill-pane -t %9",
		},
		{
			name: "rex block",
			pane: terminals.PaneRecord{Backend: "rex", Pane: "b3", Session: "sess", Socket: "/rex.sock", Program: "/bin/rex"},
			answer: func(f *stopFixture, line string) (string, error) {
				switch line {
				case "/bin/rex --autostart=false -S /rex.sock block call process -s sess --block b3":
					return fmt.Sprintf(`{"child":{"pid":%d}}`, f.shown), nil
				case "/bin/rex --autostart=false -S /rex.sock block close -s sess b3":
					f.closed()
					return "", nil
				}
				return unexpected(line)
			},
			closeBy: "/bin/rex --autostart=false -S /rex.sock block close -s sess b3",
		},
		{
			name: "herdr pane",
			pane: terminals.PaneRecord{Backend: "herdr", Pane: "p1"},
			answer: func(f *stopFixture, line string) (string, error) {
				switch line {
				case "herdr pane process-info --pane p1":
					pid := stopHarnessPid
					if f.shown != stopShellPid {
						pid = f.shown
					}
					return fmt.Sprintf(`{"result":{"process_info":{"foreground_processes":[{"pid":%d,"argv":["x"]}]}}}`, pid), nil
				case "herdr pane close p1":
					f.closed()
					return `{"result":{}}`, nil
				}
				return unexpected(line)
			},
			closeBy: "herdr pane close p1",
		},
		{
			name: "herdr app terminal",
			pane: terminals.PaneRecord{Backend: "herdr-app", Pane: "t7", Socket: "core1"},
			answer: func(f *stopFixture, line string) (string, error) {
				switch line {
				case "hc server status --json":
					return `{"core":{"id":"core1"}}`, nil
				case "hc get t7 --json":
					return fmt.Sprintf(`{"address":"t7","pid":%d,"state":"live"}`, f.shown), nil
				case "hc kill t7":
					f.closed()
					return "", nil
				}
				return unexpected(line)
			},
			closeBy: "hc kill t7",
		},
		{
			name:   "Terminal.app tab",
			skipOn: "darwin only",
			pane:   terminals.PaneRecord{Backend: "terminal", Pane: "/dev/ttys004", Window: "42"},
			answer: func(f *stopFixture, line string) (string, error) {
				switch {
				case line == fmt.Sprintf("ps -o tty= -p %d", stopHarnessPid):
					if f.shown != stopShellPid {
						return "ttys009\n", nil
					}
					return "ttys004\n", nil
				case strings.HasPrefix(line, "osascript -e tell application \"Terminal\""):
					if !strings.Contains(line, "tabs of window id 42") || !strings.Contains(line, `"/dev/ttys004"`) || !strings.Contains(line, "close target") {
						return "", fmt.Errorf("the script does not close the one recorded tab: %s", line)
					}
					f.closed()
					return "", nil
				}
				return unexpected(line)
			},
			closeBy: "osascript",
		},
		{
			name:    "Ghostty tab",
			skipOn:  "darwin only",
			pane:    ghosttyTab,
			answer:  ghosttyStopAnswer,
			closeBy: "osascript",
		},
	}
	for _, tc := range rows {
		t.Run(tc.name+" closes only that pane", func(t *testing.T) {
			if tc.skipOn != "" && runtime.GOOS != "darwin" {
				t.Skip(tc.skipOn)
			}
			f := newStopFixture(t)
			if err := wsops.StopSessionPane(context.Background(), f.run(tc.answer), tc.pane, f.want); err != nil {
				t.Fatalf("stop: %v", err)
			}
			closes := f.commandsWith(closeWords...)
			if len(closes) != 1 || !strings.HasPrefix(closes[0], tc.closeBy) {
				t.Fatalf("closing commands = %q, want exactly one starting with %q", closes, tc.closeBy)
			}
		})
		t.Run(tc.name+" refuses a pane that runs another process", func(t *testing.T) {
			if tc.skipOn != "" && runtime.GOOS != "darwin" {
				t.Skip(tc.skipOn)
			}
			f := newStopFixture(t)
			f.shown = stopOtherPid
			err := wsops.StopSessionPane(context.Background(), f.run(tc.answer), tc.pane, f.want)
			if !errors.Is(err, terminals.ErrPaneReplaced) {
				t.Fatalf("stop err = %v, want terminals.ErrPaneReplaced", err)
			}
			if closes := f.commandsWith(closeWords...); len(closes) != 0 {
				t.Fatalf("a pane with another process was closed: %q", closes)
			}
		})
	}
}

// ghosttyStopAnswer answers the two scripts a Ghostty stop sends. Ghostty shows the process in
// front: the agent while it lives in its own tab, else whatever the tab holds now.
func ghosttyStopAnswer(f *stopFixture, line string) (string, error) {
	front := f.shown
	if _, alive := f.procs[stopHarnessPid]; alive && f.shown == stopShellPid {
		front = stopHarnessPid
	}
	switch {
	case line == `osascript -e tell application "Ghostty" to return pid of terminal id "`+ghosttyTabID+`"`:
		return fmt.Sprintf("%d\n", front), nil
	case strings.HasPrefix(line, `osascript -e tell application "Ghostty"`) && strings.Contains(line, "close "):
		if !strings.Contains(line, `window id "tab-group-1a"`) || strings.Count(line, "close ") != 1 || !strings.Contains(line, `close (terminal id "`+ghosttyTabID+`")`) {
			return "", fmt.Errorf("the script does not close the one recorded terminal only: %s", line)
		}
		f.closed()
		return fmt.Sprintf("%d\n", front), nil
	}
	return "", fmt.Errorf("unexpected command: %s", line)
}

// A pane the old agent no longer owns is left alone, and a record that names no pane or a
// backend this build lacks runs nothing at all.
func TestStopSessionPaneRefusesBadRecords(t *testing.T) {
	any := func(_ *stopFixture, line string) (string, error) {
		return "", fmt.Errorf("a refused record ran: %s", line)
	}
	for name, tc := range map[string]struct {
		pane terminals.PaneRecord
		dead bool
		want error
	}{
		"no pane on record":      {pane: terminals.PaneRecord{}, want: terminals.ErrUnsupported},
		"backend without a pane": {pane: terminals.PaneRecord{Backend: "tmux"}, want: terminals.ErrUnsupported},
		"unknown backend":        {pane: terminals.PaneRecord{Backend: "zellij", Pane: "z1"}, want: terminals.ErrUnsupported},
		"old agent already gone": {pane: terminals.PaneRecord{Backend: "tmux", Pane: "%7"}, dead: true, want: terminals.ErrPaneReplaced},
	} {
		t.Run(name, func(t *testing.T) {
			f := newStopFixture(t)
			if tc.dead {
				f.closed()
			}
			err := wsops.StopSessionPane(context.Background(), f.run(any), tc.pane, f.want)
			if !errors.Is(err, tc.want) {
				t.Fatalf("stop err = %v, want %v", err, tc.want)
			}
			if len(f.ran) != 0 {
				t.Fatalf("a refused record ran commands: %q", f.ran)
			}
		})
	}
}

// takeoverRun answers the tmux and Terminal.app commands of a takeover stop. onClose says what a
// close does to the processes. ttyArgs is what Terminal.app's tty holds.
func takeoverRun(f *stopFixture, onClose func(), ttyArgs string) terminals.TermRun {
	return f.run(func(f *stopFixture, line string) (string, error) {
		switch {
		case line == "tmux -u display-message -p -t %7 #{pane_pid}":
			return fmt.Sprintf("%d\n", f.shown), nil
		case line == "tmux -u list-panes -a -F #{pane_id}\t#{pane_pid}\t#{pane_current_command}":
			return fmt.Sprintf("%%7\t%d\tzsh\n", f.shown), nil
		case line == "tmux -u kill-pane -t %7":
			onClose()
			return "", nil
		case line == "ps -t ttys004 -o args=":
			return ttyArgs, nil
		case strings.HasPrefix(line, `osascript -e tell application "Ghostty"`):
			out, err := ghosttyStopAnswer(f, line)
			if err == nil && strings.Contains(line, "close (terminal id") {
				onClose()
			}
			return out, err
		case strings.HasPrefix(line, "osascript -e"):
			onClose()
			return "", nil
		}
		return "", fmt.Errorf("unexpected command: %s", line)
	})
}

// The daemon request answers OK only when the old agent's process is gone. It reads the pane
// from the session's own record and leaves the workspace launch record as it was.
func TestTakeoverStop(t *testing.T) {
	tmuxPane := terminals.PaneRecord{Backend: "tmux", Pane: "%7"}
	tabPane := terminals.PaneRecord{Backend: "terminal", Pane: "/dev/ttys004", Window: "42"}
	rows := []struct {
		name     string
		pane     *terminals.PaneRecord
		dead     bool
		shown    int
		codexBy  bool
		ttyArgs  string
		keepOld  bool
		diesAt   int
		wantOK   bool
		wantErr  string
		closes   int
		darwin   bool
		minWait  time.Duration
		noOutput bool
		// childCmd is a program the pane's shell runs, such as vim or ssh.
		childCmd string
		// shellCmd replaces the command line of the pane's own process, such as "-zsh" or "bash x.sh".
		shellCmd string
		// slowStop makes the backend's Stop answer "still runs", as it does when the pane's own
		// process is the agent and it needs a moment to exit. stopErr makes it answer that error.
		slowStop bool
		stopErr  string
		noPolls  bool
		// wantPane is what the answer says about a dead owner's leftover pane.
		wantPane string
	}{
		{name: "the old agent is gone within 30 seconds", pane: &tmuxPane, shown: stopShellPid, diesAt: 3, wantOK: true, closes: 1},
		{name: "the old agent is still alive after 30 seconds", pane: &tmuxPane, shown: stopShellPid, keepOld: true, wantErr: "still running", closes: 1, minWait: 30 * time.Second},
		{name: "the pane's own process is still exiting when the backend gives up, the wait goes on", pane: &tmuxPane, shown: stopShellPid, slowStop: true, diesAt: 3, wantOK: true},
		{name: "the pane's own process never exits, the full 30 seconds pass", pane: &tmuxPane, shown: stopShellPid, slowStop: true, keepOld: true, wantErr: "still running", minWait: 30 * time.Second},
		{name: "a backend refusal other than a slow exit does not wait", pane: &tmuxPane, shown: stopShellPid, stopErr: "tmux no longer has pane %7", wantErr: "not stopped: tmux no longer has pane", noPolls: true},
		{name: "no pane on record", pane: nil, shown: stopShellPid, wantErr: "no pane", noOutput: true},
		{name: "the pane runs another process", pane: &tmuxPane, shown: stopOtherPid, wantErr: "pane now runs something else"},
		{name: "owner already dead, its leftover shell pane closes", pane: &tmuxPane, dead: true, shown: stopShellPid, wantOK: true, closes: 1, wantPane: "closed"},
		{name: "owner already dead, its shell runs vim, the pane stays open", pane: &tmuxPane, dead: true, shown: stopShellPid, childCmd: "vim notes.txt", wantOK: true, wantPane: "left open"},
		{name: "owner already dead, its shell runs ssh, the pane stays open", pane: &tmuxPane, dead: true, shown: stopShellPid, childCmd: "ssh host", wantOK: true, wantPane: "left open"},
		{name: "owner already dead, the pane id now holds vim itself, the pane stays open", pane: &tmuxPane, dead: true, shown: stopOtherPid, wantOK: true, wantPane: "left open"},
		{name: "owner already dead, the pane runs another harness", pane: &tmuxPane, dead: true, shown: stopShellPid, codexBy: true, wantOK: true, wantPane: "left open"},
		{name: "owner already dead, its leftover Terminal.app tab closes", pane: &tabPane, dead: true, shown: stopShellPid, ttyArgs: "-zsh\n", wantOK: true, closes: 1, darwin: true, wantPane: "closed"},
		{name: "owner already dead, its Terminal.app tab holds login and a shell, the tab closes", pane: &tabPane, dead: true, shown: stopShellPid, ttyArgs: "login -pf someone\n-zsh\n", wantOK: true, closes: 1, darwin: true, wantPane: "closed"},
		{name: "owner already dead, the tab runs a harness", pane: &tabPane, dead: true, shown: stopShellPid, ttyArgs: "claude --resume abc\n", wantOK: true, darwin: true, wantPane: "left open"},
		{name: "owner already dead, its login shell -zsh alone, the pane closes", pane: &tmuxPane, dead: true, shown: stopShellPid, shellCmd: "-zsh", wantOK: true, closes: 1, wantPane: "closed"},
		{name: "owner already dead, its shell runs zsh -l, the pane closes", pane: &tmuxPane, dead: true, shown: stopShellPid, shellCmd: "zsh -l", wantOK: true, closes: 1, wantPane: "closed"},
		{name: "owner already dead, the pane's own process is bash x.sh, the pane stays open", pane: &tmuxPane, dead: true, shown: stopShellPid, shellCmd: "bash x.sh", wantOK: true, wantPane: "bash"},
		{name: "owner already dead, the pane's own process is sh -c cmd, the pane stays open", pane: &tmuxPane, dead: true, shown: stopShellPid, shellCmd: "sh -c cmd", wantOK: true, wantPane: "left open"},
		{name: "owner already dead, the pane's process is gone, the answer names it as gone", pane: &tmuxPane, dead: true, shown: stopOtherPid + 50, wantOK: true, wantPane: "is gone"},
		{name: "owner already dead, the tab has login, -zsh and bash x.sh, the tab stays open", pane: &tabPane, dead: true, shown: stopShellPid, ttyArgs: "login -pf someone\n-zsh\nbash x.sh\n", wantOK: true, darwin: true, wantPane: "bash"},
		{name: "owner already dead, the tab has login and two shells, the tab stays open", pane: &tabPane, dead: true, shown: stopShellPid, ttyArgs: "login -pf someone\n-zsh\n-bash\n", wantOK: true, darwin: true, wantPane: "left open"},
		{name: "owner already dead, the tab shell runs vim, the tab stays open", pane: &tabPane, dead: true, shown: stopShellPid, ttyArgs: "-zsh\nvim notes.txt\n", wantOK: true, darwin: true, wantPane: "left open"},
		{name: "owner already dead, its leftover Ghostty tab is a bare shell, the tab closes", pane: &ghosttyTab, dead: true, shown: stopShellPid, wantOK: true, closes: 1, darwin: true, wantPane: "closed"},
		{name: "owner already dead, its Ghostty tab runs vim, the tab stays open", pane: &ghosttyTab, dead: true, shown: stopOtherPid, wantOK: true, darwin: true, wantPane: "left open"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			if tc.darwin && runtime.GOOS != "darwin" {
				t.Skip("darwin only")
			}
			s, _, dir := newTestServer(t)
			f := newStopFixture(t)
			f.shown = tc.shown
			if tc.codexBy {
				f.procs[stopOtherPid+1] = fakeProc{ppid: stopShellPid, command: "codex resume abc", start: f.procs[stopShellPid].start}
			}
			if tc.childCmd != "" {
				f.procs[stopOtherPid+2] = fakeProc{ppid: stopShellPid, command: tc.childCmd, start: f.procs[stopShellPid].start}
			}
			if tc.shellCmd != "" {
				shell := f.procs[stopShellPid]
				shell.command = tc.shellCmd
				f.procs[stopShellPid] = shell
			}
			if tc.dead {
				delete(f.procs, stopHarnessPid)
			}
			if tc.slowStop || tc.stopErr != "" {
				oldFactory := terminals.Factories["tmux"]
				terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend {
					return slowStopBackend{err: tc.stopErr, onStop: func() { delete(f.procs, stopShellPid) }}
				}
				t.Cleanup(func() { terminals.Factories["tmux"] = oldFactory })
			}
			old := terminals.RealTermRun
			terminals.RealTermRun = takeoverRun(f, func() {
				delete(f.procs, stopShellPid)
				if !tc.keepOld && tc.diesAt == 0 {
					delete(f.procs, stopHarnessPid)
				}
			}, tc.ttyArgs)
			t.Cleanup(func() { terminals.RealTermRun = old })

			// The workspace record must stay exactly as it was.
			ws := workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: t.TempDir(), Name: "proj", Kind: "dir", Dispatcher: "Claude Code", Backend: "tmux",
				Stage: wsops.StageAnnouncement, DispatcherSession: 1, DispatcherTerminal: "term-c"}
			if err := workspaces.SaveIn(dir, ws); err != nil {
				t.Fatal(err)
			}
			before, _ := workspaces.LoadIn(dir, ws.ID)
			d := statedir.SessionDir(dir, 1)
			os.MkdirAll(d, 0o700)
			statedir.WriteFile(filepath.Join(d, "workspace"), ws.ID+"\n")
			statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n")
			record, _ := json.Marshal(f.want)
			statedir.WriteFile(filepath.Join(d, "harness-pid"), string(record)+"\n")
			if tc.pane != nil {
				paneJSON, _ := json.Marshal(tc.pane)
				statedir.WriteFile(filepath.Join(d, "pane"), string(paneJSON)+"\n")
			}
			// The old agent exits on the poll named, so the wait is seen to poll.
			polls := 0
			base := wsops.SleepWorkerWait
			wsops.SleepWorkerWait = func(ctx context.Context, d time.Duration) bool {
				polls++
				if polls == tc.diesAt {
					delete(f.procs, stopHarnessPid)
				}
				return base(ctx, d)
			}
			t.Cleanup(func() { wsops.SleepWorkerWait = base })

			started := wsops.WorkerNow()
			// A stop is only for a takeover under way, so the rig opens one.
			s.takeovers.Register(1, "a1b2c3d4e5f6")
			r := s.handle(wire.Request{Cmd: "takeoverstop", Parts: map[string]string{"session": "1", "token": "a1b2c3d4e5f6"}})
			if r.OK != tc.wantOK || (tc.wantErr == "") != (r.Error == "") || !strings.Contains(r.Error, tc.wantErr) {
				t.Fatalf("answer %+v, want ok %v and error holding %q", r, tc.wantOK, tc.wantErr)
			}
			if got := len(f.commandsWith("kill-pane", "close target", "close (terminal id")); got != tc.closes {
				t.Fatalf("closing commands = %q, want %d", f.commandsWith("kill-pane", "close target", "close (terminal id"), tc.closes)
			}
			if tc.noOutput && len(f.ran) != 0 {
				t.Fatalf("a refused request ran commands: %q", f.ran)
			}
			if waited := wsops.WorkerNow().Sub(started); waited < tc.minWait || waited >= 30*time.Second+time.Second && tc.wantOK {
				t.Fatalf("waited %v on the clock", waited)
			}
			if tc.noPolls && polls != 0 {
				t.Fatalf("a refused stop polled %d times, want none", polls)
			}
			if tc.wantPane != "" && !strings.Contains(r.Parts["pane"], tc.wantPane) {
				t.Fatalf("pane answer = %q, want it to hold %q", r.Parts["pane"], tc.wantPane)
			}
			if tc.diesAt > 0 && polls < tc.diesAt {
				t.Fatalf("the wait polled %d times, want at least %d", polls, tc.diesAt)
			}
			after, _ := workspaces.LoadIn(dir, ws.ID)
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("the workspace record changed: %+v -> %+v", before, after)
			}
		})
	}
}

// slowStopBackend is a tmux backend whose Stop ends the pane's shell at once, then answers what
// the real one answers when the agent is still exiting, or the error it was given.
type slowStopBackend struct {
	terminals.Backend
	err    string
	onStop func()
}

func (slowStopBackend) Name() string { return "tmux" }

func (b slowStopBackend) Stop(_ context.Context, _ workspaces.TerminalPlace, _ string, want ownership.Record) (int, error) {
	if b.err != "" {
		return 0, errors.New(b.err)
	}
	b.onStop()
	return want.Pid, fmt.Errorf("the pane closed but process %d still runs", want.Pid)
}
