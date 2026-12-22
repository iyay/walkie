package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/phonestart"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// startedRig is session 1 of Claude Code in its own group, with a home that holds no record of
// any conversation yet. The group hears for real what started.
func startedRig(t *testing.T, model string) (s *server, wa *fakeWA, d, group string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	s.sayStarted = s.tellStarted
	group = makeGroup(t, s, "#1 lyra")
	d = statedir.SessionDir(dir, 1)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"group": group, "harness": "Claude Code", "harness-id": effortConversation, "model": model} {
		if err := statedir.WriteFile(filepath.Join(d, name), value+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", t.TempDir())
	return s, wa, d, group
}

// pausesBetweenLooks makes the wait of s give this many pauses, then no more. at runs in each
// pause with its number.
func pausesBetweenLooks(s *server, pauses int, at func(pause int)) {
	s.effortPauses = func() func() bool {
		pause := 0
		return func() bool {
			if pause == pauses {
				return false
			}
			pause++
			at(pause)
			return true
		}
	}
}

func startedRequest(asked string) wire.Request {
	return wire.Request{Cmd: "sessionstarted", Parts: map[string]string{"session": "1", "asked": asked}}
}

func TestStartedNotice(t *testing.T) {
	// The effort is there from the start in each row but the ones that say otherwise.
	for _, tc := range []struct {
		name, model, asked, want string
	}{
		{"model and effort", "Opus 5.6 · xhigh", "", "Session #1 started by Claude Code · Opus 5.6 · xhigh."},
		{"no effort to read", "Opus 5.6", "", "Session #1 started by Claude Code · Opus 5.6."},
		{"an unknown model", "unknown", "high", "Session #1 started by Claude Code."},
		{"another effort than asked", "Opus 5.6 · xhigh", "high", "Session #1 started by Claude Code · Opus 5.6 · xhigh (asked high)."},
		{"the asked effort", "Opus 5.6 · xhigh", "xhigh", "Session #1 started by Claude Code · Opus 5.6 · xhigh."},
		{"an asked effort and none to read", "Opus 5.6", "high", "Session #1 started by Claude Code · Opus 5.6."},
		{"an asked value that is no effort word", "Opus 5.6 · xhigh", "banana", "Session #1 started by Claude Code · Opus 5.6 · xhigh."},
		{"an asked value with a line break", "Opus 5.6 · xhigh", "high\nExtra line", "Session #1 started by Claude Code · Opus 5.6 · xhigh."},
		{"an asked value with markup", "Opus 5.6 · xhigh", "*high*", "Session #1 started by Claude Code · Opus 5.6 · xhigh."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, _, group := startedRig(t, tc.model)
			if r := s.handle(startedRequest(tc.asked)); !r.OK {
				t.Fatalf("sessionstarted: %+v", r)
			}
			s.posts.Wait()
			if got := textsTo(t, s, wa, group); !slices.Equal(got, []string{"*walkie:* " + tc.want}) {
				t.Fatalf("the group heard %q, want %q once", got, tc.want)
			}
		})
	}

	// The first effort can reach the disk only after the start. pauses counts the looks between.
	for _, tc := range []struct {
		name   string
		late   func(t *testing.T, d string)
		at     int
		pauses int
		want   []string
		model  string
	}{
		{"an effort that comes late is said and saved", func(t *testing.T, _ string) { claudeRuns(t, effortConversation, "max") }, 3, 3,
			[]string{"*walkie:* Session #1 started by Claude Code · Opus 5.6 · max."}, "Opus 5.6 · max"},
		{"an effort that never comes ends the wait", nil, 0, 5,
			[]string{"*walkie:* Session #1 started by Claude Code · Opus 5.6."}, "Opus 5.6"},
		{"a session that closed is told nothing", func(t *testing.T, d string) {
			if err := os.RemoveAll(d); err != nil {
				t.Error(err)
			}
		}, 2, 2, nil, ""},
		{"another conversation in the session is told nothing", func(t *testing.T, d string) {
			if err := statedir.WriteFile(filepath.Join(d, "harness-id"), "another\n"); err != nil {
				t.Error(err)
			}
		}, 2, 2, nil, "Opus 5.6"},
		{"another harness in the session is told nothing", func(t *testing.T, d string) {
			if err := statedir.WriteFile(filepath.Join(d, "harness"), "OMP\n"); err != nil {
				t.Error(err)
			}
		}, 2, 2, nil, "Opus 5.6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, d, group := startedRig(t, "Opus 5.6")
			pauses := 0
			pausesBetweenLooks(s, 5, func(pause int) {
				pauses = pause
				// The wait holds no lock, so another request is answered in the middle of it.
				if r := s.handle(wire.Request{Cmd: "status"}); !r.OK {
					t.Errorf("status during the wait: %+v", r)
				}
				if pause == tc.at {
					tc.late(t, d)
				}
			})
			if r := s.handle(startedRequest("")); !r.OK {
				t.Fatalf("sessionstarted: %+v", r)
			}
			s.posts.Wait()
			if got := textsTo(t, s, wa, group); !slices.Equal(got, tc.want) {
				t.Fatalf("the group heard %q, want %q", got, tc.want)
			}
			if pauses != tc.pauses {
				t.Fatalf("%d pauses, want %d", pauses, tc.pauses)
			}
			if got := strings.TrimSpace(statedir.SessionFile(d, "model")); got != tc.model {
				t.Fatalf("model %q, want %q", got, tc.model)
			}
		})
	}

	t.Run("another group in the session is told nothing", func(t *testing.T) {
		s, wa, d, group := startedRig(t, "Opus 5.6")
		other := makeGroup(t, s, "#1 other")
		pausesBetweenLooks(s, 5, func(int) {
			if err := statedir.WriteFile(filepath.Join(d, "group"), other+"\n"); err != nil {
				t.Error(err)
			}
		})
		if r := s.handle(startedRequest("")); !r.OK {
			t.Fatalf("sessionstarted: %+v", r)
		}
		s.posts.Wait()
		if got := append(textsTo(t, s, wa, group), textsTo(t, s, wa, other)...); len(got) != 0 {
			t.Fatalf("the groups heard %q, want nothing", got)
		}
	})

	t.Run("a Codex effort is read in the home of its session", func(t *testing.T) {
		s, wa, d, group := startedRig(t, "gpt-6.1-sol")
		home := t.TempDir()
		for name, value := range map[string]string{"harness": "Codex", "codex-home": home} {
			if err := statedir.WriteFile(filepath.Join(d, name), value+"\n"); err != nil {
				t.Fatal(err)
			}
		}
		pausesBetweenLooks(s, 5, func(int) { codexRuns(t, home, effortConversation, "high") })
		if r := s.handle(startedRequest("")); !r.OK {
			t.Fatalf("sessionstarted: %+v", r)
		}
		s.posts.Wait()
		if got := textsTo(t, s, wa, group); !slices.Equal(got, []string{"*walkie:* Session #1 started by Codex · gpt-6.1-sol · high."}) {
			t.Fatalf("the group heard %q, want the effort in the session's Codex home", got)
		}
	})

	t.Run("a daemon that stops says the model at once", func(t *testing.T) {
		s, wa, _, group := startedRig(t, "Opus 5.6")
		s.effortPauses = func() func() bool { return pausesWithin(s.quit, effortWait, effortPause) }
		close(s.quit)
		began := time.Now()
		if r := s.handle(startedRequest("")); !r.OK {
			t.Fatalf("sessionstarted: %+v", r)
		}
		s.posts.Wait()
		// Far less than the whole wait, with room for a slow machine.
		if took := time.Since(began); took > effortWait/6 {
			t.Fatalf("the line took %s on a daemon that stops", took)
		}
		if got := textsTo(t, s, wa, group); !slices.Equal(got, []string{"*walkie:* Session #1 started by Claude Code · Opus 5.6."}) {
			t.Fatalf("the group heard %q, want the model alone", got)
		}
	})

	t.Run("a session with no group is refused", func(t *testing.T) {
		s, _, d, _ := startedRig(t, "Opus 5.6")
		if err := os.Remove(filepath.Join(d, "group")); err != nil {
			t.Fatal(err)
		}
		if r := s.handle(startedRequest("")); r.OK {
			t.Fatalf("sessionstarted: %+v, want a refusal", r)
		}
	})
}

// A look can be slow itself, like one that asks a service that hangs. The time it takes counts
// too, so the line never waits for more than the limit and the look that runs then. The clock in
// here is not the real one, so nothing waits.
func TestPausesWithin(t *testing.T) {
	for _, tc := range []struct {
		name  string
		look  time.Duration
		fewer int
	}{
		{"quick looks", 0, 31},
		{"slow looks", 10 * time.Second, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				again := pausesWithin(nil, 30*time.Second, time.Second)
				began, looks := time.Now(), 0
				for more := true; more; more = again() {
					looks++
					<-time.After(tc.look)
				}
				if took := time.Since(began); took < 30*time.Second || took > 30*time.Second+tc.look {
					t.Fatalf("the wait took %s, want 30s and at most one look more", took)
				}
				if looks > tc.fewer {
					t.Fatalf("%d looks, want %d at most", looks, tc.fewer)
				}
			})
		})
	}
}

// toldStarts makes the server of a state folder only note which starts it would tell a group
// about, as "<session> <asked effort>".
func toldStarts(t *testing.T, dir string) func() []string {
	t.Helper()
	found, ok := testServers.Load(dir)
	if !ok {
		t.Fatalf("no test server for %s", dir)
	}
	var mu sync.Mutex
	var told []string
	found.(*server).sayStarted = func(n int, asked string) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, strings.TrimSpace(fmt.Sprintf("%d %s", n, asked)))
	}
	return func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(told) }
}

func TestStartsThatTellTheirGroup(t *testing.T) {
	run := func(t *testing.T, dir string, args ...string) {
		t.Helper()
		if code, out, errOut := runTestCLI(t, dir, args...); code != 0 || strings.Contains(errOut, "will not hear") {
			t.Fatalf("%q: exit %d (%q %q)", args, code, out, errOut)
		}
	}
	heard := func(t *testing.T, told func() []string, want ...string) {
		t.Helper()
		if got := told(); !slices.Equal(got, want) {
			t.Fatalf("told %q, want %q", got, want)
		}
	}

	t.Run("a session outside a workspace, and not again when it keeps its group", func(t *testing.T) {
		s, _, dir := newTestServer(t)
		serveTest(t, s, dir)
		clearHarnessEnv(t)
		told := toldStarts(t, dir)
		start := []string{"start", "--harness", "Claude Code", "--harness-id", "conv-1"}
		run(t, dir, start...)
		heard(t, told, "1")
		run(t, dir, start...)
		heard(t, told, "1")
	})

	t.Run("a session that takes a parked group", func(t *testing.T) {
		s, _, dir := newTestServer(t)
		serveTest(t, s, dir)
		told := toldStarts(t, dir)
		parked := makeGroup(t, s, "#9 old")
		if r := s.handle(wire.Request{Cmd: "park", To: parked}); !r.OK {
			t.Fatalf("park: %+v", r)
		}
		startSession(t, dir, "work")
		if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); got != parked {
			t.Fatalf("group %s, want the parked %s", got, parked)
		}
		heard(t, told, "1")
	})

	t.Run("a group made on the phone, with the effort asked for", func(t *testing.T) {
		s, _, dir, w := adoptRig(t)
		serveTest(t, s, dir)
		told := toldStarts(t, dir)
		s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) {}
		if err := clienv.SaveGroups(dir, map[string]bool{adoptGroup: true}, ""); err != nil {
			t.Fatal(err)
		}
		if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID, Launch: "tok", Effort: "high"}); err != nil {
			t.Fatal(err)
		}
		if code, out, errOut := bindStart(t, dir, w, adoptGroup, "tok"); code != 0 {
			t.Fatalf("exit %d %q %q", code, out, errOut)
		}
		heard(t, told, "1 high")
	})

	t.Run("a new dispatcher, and not again when it runs up again", func(t *testing.T) {
		r := newCoordRig(t, true)
		told := toldStarts(t, r.dir)
		start := []string{"start", "--harness", "Claude Code", "--harness-id", "conv-1"}
		run(t, r.dir, start...)
		if !statedir.IsDispatcherRole(statedir.SessionDir(r.dir, 1)) {
			t.Fatal("session 1 is no dispatcher")
		}
		heard(t, told, "1")
		run(t, r.dir, start...)
		heard(t, told, "1")
		// The workspace lost its dispatcher, so the same session takes the role back. It still
		// talks in the Announcement it had.
		if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) { w.DispatcherSession, w.DispatcherTerminal = 0, "" }); err != nil {
			t.Fatal(err)
		}
		run(t, r.dir, start...)
		if w, err := workspaces.LoadIn(r.dir, r.w.ID); err != nil || w.DispatcherSession != 1 {
			t.Fatalf("session 1 did not take the role back: %+v %v", w, err)
		}
		heard(t, told, "1")
	})

	t.Run("a bound worker, and once more when it becomes the dispatcher", func(t *testing.T) {
		r := newCoordRig(t, true)
		told := toldStarts(t, r.dir)
		start := []string{"start", "--harness", "Claude Code", "--harness-id", "conv-1"}
		run(t, r.dir, append(slices.Clone(start), "--dispatcher", "OMP")...)
		if statedir.IsDispatcherRole(statedir.SessionDir(r.dir, 1)) {
			t.Fatal("session 1 is a dispatcher before it was asked to be")
		}
		heard(t, told, "1")
		// The dispatcher it started with is gone, so the next start of the worker takes the role.
		if _, err := workspaces.Update(r.dir, r.w.ID, func(w *workspaces.Workspace) { w.DispatcherSession, w.DispatcherTerminal = 0, "" }); err != nil {
			t.Fatal(err)
		}
		run(t, r.dir, start...)
		if !statedir.IsDispatcherRole(statedir.SessionDir(r.dir, 1)) {
			t.Fatal("session 1 did not become the dispatcher")
		}
		heard(t, told, "1", "1")
	})

	t.Run("not a resume", func(t *testing.T) {
		r := newHarnessRig(t, "OMP")
		told := toldStarts(t, r.dir)
		if code, out, errOut := r.as(t, "resume", "1"); code != 0 {
			t.Fatalf("resume: exit %d (%q %q)", code, out, errOut)
		}
		heard(t, told)
	})

	t.Run("a daemon that refuses only warns", func(t *testing.T) {
		clearHarnessEnv(t)
		dir := servePlain(t, &plainDaemon{answer: func(r wire.Request) daemonapi.Response {
			switch r.Cmd {
			case "status":
				return daemonapi.Response{OK: true, Status: "linked", Parts: map[string]string{"group_create": "1"}}
			case "mkgroup":
				return daemonapi.Response{OK: true, ID: "42@g.us"}
			case "sessionstarted":
				return daemonapi.Fail("unknown request")
			}
			return daemonapi.Response{OK: true}
		}})
		code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "conv-1")
		if code != 0 || strings.TrimSpace(out) != "1" || !strings.Contains(errOut, "will not hear") {
			t.Fatalf("exit %d (%q %q), want session 1 and a warning", code, out, errOut)
		}
	})
}
