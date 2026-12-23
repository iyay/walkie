package app

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/launcher"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// realShellRig is shellRig with real bash in an empty folder. "!<text>" runs until its file
// "ready" is there. It returns the id of the process in the file "pid".
func realShellRig(t *testing.T, text string) (s *server, wa *fakeWA, dir, g string, pid int) {
	t.Helper()
	s, wa, _, dir, g = shellRig(t)
	s.shell.run = launcher.RunShell
	s.background = func(f func()) { go f() }
	work := t.TempDir()
	if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "start-dir"), work+"\n"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.closeIntake(); s.posts.Wait() })
	s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "!" + text, Time: shellNow.Unix()})
	waitFor(t, "the command to run", func() bool { _, err := os.Stat(filepath.Join(work, "ready")); return err == nil })
	data, err := os.ReadFile(filepath.Join(work, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	if pid, err = strconv.Atoi(strings.TrimSpace(string(data))); err != nil {
		t.Fatal(err)
	}
	return s, wa, dir, g, pid
}

func runs(pid int) bool { return syscall.Kill(pid, 0) == nil }

// stubborn is a command that no SIGTERM ends.
const stubborn = "trap '' TERM; echo $$ > pid; echo > ready; while :; do sleep 0.02; done"

// tellAfterRestart starts a new daemon on the same state and returns what it says in the group.
func tellAfterRestart(t *testing.T, s *server, wa *fakeWA, dir, g string) []string {
	t.Helper()
	before := len(wa.sentLines())
	again := newServer(dir, s.phone, wa, delivery.NewLimiter(60, 10, 60))
	again.shell.stopGrace = 100 * time.Millisecond
	again.settleLostShells()
	sendQueued(t, again, g)
	if _, err := os.Stat(filepath.Join(statedir.SessionDir(dir, 1), shellRunFile)); !os.IsNotExist(err) {
		t.Fatalf("the command is still on record: %v", err)
	}
	return wa.sentLines()[before:]
}

const shellWasEnded = ", and the command was ended. It may have done part of its work."

// A daemon that stops takes its command with it, and the next one says so.
func TestShellCommandWhenTheDaemonStops(t *testing.T) {
	if left := exitBudget - shellStopGrace; left < 1500*time.Millisecond {
		t.Fatalf("only %v left for the rest of an exit", left)
	}
	for name, text := range map[string]string{
		"it obeys":           "echo $$ > pid; echo > ready; exec sleep 60",
		"it ignores SIGTERM": stubborn,
	} {
		t.Run(name, func(t *testing.T) {
			s, wa, dir, g, pid := realShellRig(t, text)
			s.shell.stopGrace = 100 * time.Millisecond
			s.closeIntake()
			// The daemon's exit waits for posts, so the command must be gone once they are done.
			s.posts.Wait()
			if runs(pid) {
				t.Fatal("the command outlived the daemon")
			}
			if n := s.out.Count(g); n != 0 || len(wa.sentLines()) != 0 {
				t.Fatalf("said %q with %d waiting, while the daemon stopped", wa.sentLines(), n)
			}
			want := "text " + g + ` !: walkie restarted while "` + text + `" ran` + shellWasEnded
			if got := tellAfterRestart(t, s, wa, dir, g); !slices.Equal(got, []string{want}) {
				t.Fatalf("said %q, want %q", got, want)
			}
			if got := quietReactions(t, wa, 2); !slices.Equal(got, []string{g + " Q 💭", g + " Q "}) {
				t.Fatalf("reactions %q", got)
			}
		})
	}
	// The five seconds a !stop gives are more than a daemon has.
	t.Run("while a !stop still waits for it", func(t *testing.T) {
		s, _, _, g, pid := realShellRig(t, stubborn)
		s.shell.stopGrace = 100 * time.Millisecond
		s.onMessage(wire.InMsg{Chat: g, ID: "S", Text: "!stop", Time: shellNow.Unix()})
		s.closeIntake()
		at := time.Now()
		s.posts.Wait()
		if took := time.Since(at); took > shellStopGrace || runs(pid) {
			t.Fatalf("after %v it still runs: %v", took, runs(pid))
		}
	})
}

// startGroup runs script in a process group of its own, as a daemon that is gone now did.
func startGroup(t *testing.T, script string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("/bin/bash", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var ended sync.WaitGroup
	ended.Go(func() { _ = cmd.Wait() })
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); ended.Wait() })
	return cmd
}

// The daemon crashed, so nothing ended the command, and the record is all the next one has.
func TestShellCommandCutByARestart(t *testing.T) {
	const maybe = ". Part of it may still be running."
	started := func(t *testing.T, pid int) string {
		start, ok := platform.ProcessStartIdentity(pid)
		if !ok {
			t.Fatal("no start time")
		}
		return start
	}
	for _, c := range []struct {
		name   string
		record func(t *testing.T, r *shellRecord) (pid int) // pid is looked at after, 0 for none
		want   string
		lives  bool
	}{
		{name: "it still runs", want: shellWasEnded, record: func(t *testing.T, r *shellRecord) int {
			r.PID = startGroup(t, "sleep 60; true").Process.Pid
			r.Start = started(t, r.PID)
			return r.PID
		}},
		{name: "only a child is left", want: maybe, lives: true, record: func(t *testing.T, r *shellRecord) int {
			r.PID = startGroup(t, "sleep 60 &").Process.Pid
			r.Start = "Wed Dec 23 17:00:00 2026"
			waitFor(t, "the first process to end", func() bool { return !runs(r.PID) })
			return -r.PID
		}},
		{name: "nothing is left", want: ". It has ended by itself, and its result is lost.", record: func(t *testing.T, r *shellRecord) int {
			r.PID = startGroup(t, "true").Process.Pid
			r.Start = "Wed Dec 23 17:00:00 2026"
			waitFor(t, "the process to end", func() bool { return !runs(r.PID) })
			return r.PID
		}},
		{name: "a stranger has its id", want: maybe, lives: true, record: func(t *testing.T, r *shellRecord) int {
			r.PID, r.Start = startGroup(t, "sleep 60; true").Process.Pid, "Wed Dec 23 17:00:00 2025"
			return r.PID
		}},
		{name: "no start time was read", want: maybe, lives: true, record: func(t *testing.T, r *shellRecord) int {
			r.PID = startGroup(t, "sleep 60; true").Process.Pid
			return r.PID
		}},
		{name: "the daemon died as it started", want: maybe, record: func(*testing.T, *shellRecord) int { return 0 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, wa, _, dir, g := shellRig(t)
			r := shellRecord{Chat: g, ID: "Q", Line: "make"}
			pid := c.record(t, &r)
			if err := r.save(statedir.SessionDir(dir, 1)); err != nil {
				t.Fatal(err)
			}
			want := "text " + g + ` !: walkie restarted while "make" ran` + c.want
			if got := tellAfterRestart(t, s, wa, dir, g); !slices.Equal(got, []string{want}) {
				t.Fatalf("said %q, want %q", got, want)
			}
			if pid != 0 {
				if c.lives && !runs(pid) {
					t.Fatal("walkie ended a process it cannot know")
				}
				if !c.lives {
					waitFor(t, "the end of the command", func() bool { return !runs(pid) })
				}
			}
			if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{g + " Q "}) {
				t.Fatalf("reactions %q", got)
			}
		})
	}
	t.Run("the line gets out only after the next restart", func(t *testing.T) {
		s, wa, _, dir, g := shellRig(t)
		d := statedir.SessionDir(dir, 1)
		r := shellRecord{Chat: g, ID: "Q", Line: "make", PID: startGroup(t, "sleep 60; true").Process.Pid}
		r.Start = started(t, r.PID)
		if err := r.save(d); err != nil {
			t.Fatal(err)
		}
		// A folder in the place of this file makes the outbox refuse the line.
		sent := filepath.Join(d, "sent-ids")
		if err := errors.Join(os.Remove(sent), os.Mkdir(sent, 0o700)); err != nil {
			t.Fatal(err)
		}
		s.settleLostShells()
		waitFor(t, "the end of the command", func() bool { return !runs(r.PID) })
		if err := os.Remove(sent); err != nil {
			t.Fatal(err)
		}
		want := "text " + g + ` !: walkie restarted while "make" ran` + shellWasEnded
		if got := tellAfterRestart(t, s, wa, dir, g); !slices.Equal(got, []string{want}) {
			t.Fatalf("said %q, want %q", got, want)
		}
	})
	t.Run("the record cannot be read", func(t *testing.T) {
		s, wa, _, dir, g := shellRig(t)
		if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), shellRunFile), "{"); err != nil {
			t.Fatal(err)
		}
		if got := tellAfterRestart(t, s, wa, dir, g); !slices.Equal(got, []string{"text " + g + " !: walkie restarted while a command ran" + maybe}) {
			t.Fatalf("said %q", got)
		}
	})
	t.Run("a command that ended leaves no record", func(t *testing.T) {
		s, wa, _, dir, g := shellRig(t)
		s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "!ls", Time: shellNow.Unix()})
		sendQueued(t, s, g)
		if got := tellAfterRestart(t, s, wa, dir, g); len(got) != 0 {
			t.Fatalf("said %q", got)
		}
	})
}

// No result goes out for a session that ended or that another agent has now.
func TestShellCommandEndsWithItsSession(t *testing.T) {
	// hold starts a command in session 1 of s that only ends when it is cut.
	hold := func(t *testing.T, s *server, group string, look time.Duration) (wait func()) {
		t.Helper()
		f := &fakeShell{hold: make(chan struct{})}
		s.shell.run, s.shell.now, s.shell.look = f.run, func() time.Time { return shellNow }, look
		allowShell(t, s.dir)
		var work sync.WaitGroup
		old := s.background
		s.background = func(f func()) { work.Go(f) }
		s.onMessage(wire.InMsg{Chat: group, ID: "Q", Text: "!sleep 60", Time: shellNow.Unix()})
		s.background = old
		waitFor(t, "command", func() bool { return len(f.texts()) == 1 })
		return work.Wait
	}
	// quiet fails when the group heard of the command, or when its 💭 stays.
	quiet := func(t *testing.T, s *server, wa *fakeWA, group string) {
		t.Helper()
		for _, line := range textsTo(t, s, wa, group) {
			if strings.Contains(line, "!* ") || strings.Contains(line, "!: ") {
				t.Fatalf("the group heard %q", line)
			}
		}
		if got := quietReactions(t, wa, 2); !slices.Equal(got, []string{group + " Q 💭", group + " Q "}) {
			t.Fatalf("reactions %q", got)
		}
	}
	for _, word := range []string{"/exit", "/close"} {
		t.Run(word, func(t *testing.T) {
			r := newExitWordRig(t)
			wait := hold(t, r.s, r.group, time.Millisecond)
			r.send(word)
			if r.sessionKept(t) {
				t.Fatalf("the session stayed: %q", r.wa.sentLines())
			}
			wait()
			quiet(t, r.s, r.wa, r.group)
		})
	}
	t.Run("the CLI removes the session", func(t *testing.T) {
		s, wa, _, dir, g := shellRig(t)
		wait := hold(t, s, g, time.Millisecond)
		if err := os.RemoveAll(statedir.SessionDir(dir, 1)); err != nil {
			t.Fatal(err)
		}
		wait()
		quiet(t, s, wa, g)
	})
	t.Run("a new session with its number runs a command at once", func(t *testing.T) {
		s, wa, _, dir, g := shellRig(t)
		// Before the daemon looks again, a new session has the number.
		wait := hold(t, s, g, time.Hour)
		if err := os.RemoveAll(statedir.SessionDir(dir, 1)); err != nil {
			t.Fatal(err)
		}
		liveSession(t, dir, 1, g)
		s.shell.run = (&fakeShell{result: launcher.ShellResult{Output: []byte("ok\n"), Took: time.Second}}).run
		s.onMessage(wire.InMsg{Chat: g, ID: "Q2", Text: "!ls", Time: shellNow.Unix()})
		wait()
		sendQueued(t, s, g)
		if got := wa.sentLines(); !slices.Equal(got, []string{"text " + g + " " + okReply}) {
			t.Fatalf("said %q, want only the result of the new command", got)
		}
	})
	t.Run("/takeover", func(t *testing.T) {
		r, rec, _ := takeoverLaunchRig(t)
		wait := hold(t, r.s, r.chat, time.Hour)
		r.say(t, r.chat, "/takeover claude tmux")
		if len(rec.launched) != 1 {
			t.Fatalf("launched %d agents", len(rec.launched))
		}
		wait()
		quiet(t, r.s, r.wa, r.chat)
		if _, err := os.Stat(filepath.Join(statedir.SessionDir(r.s.dir, 1), shellRunFile)); !os.IsNotExist(err) {
			t.Fatalf("the command is still on record: %v", err)
		}
	})
}
