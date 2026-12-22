package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/lifecycle"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// tkCmdRig is the /start rig with session 1 owned by a Claude Code agent whose liveness, pane
// and screen the test sets, so no row reads a real process or terminal.
type tkCmdRig struct {
	s        *server
	wa       *fakeWA
	w        workspaces.Workspace
	chat     string
	launched *[]startLaunch
	live     harnessrt.OwnerLive
	idle     bool
	why      string
}

func newTakeoverCmdRig(t *testing.T) *tkCmdRig {
	t.Helper()
	s, wa, w, _, chat, launched := startRig(t)
	r := &tkCmdRig{s: s, wa: wa, w: w, chat: chat, launched: launched, live: harnessrt.OwnerGone, idle: true}
	d := statedir.SessionDir(s.dir, 1)
	for name, value := range map[string]string{
		"harness":    "Claude Code\n",
		"harness-id": "old-conversation\n",
		"pane":       `{"backend":"tmux","pane":"%3"}` + "\n",
	} {
		if err := statedir.WriteFile(filepath.Join(d, name), value); err != nil {
			t.Fatal(err)
		}
	}
	oldLive, oldIdle := wsops.TakeoverLiveness, wsops.TakeoverPaneIdle
	wsops.TakeoverLiveness = func(string, int) harnessrt.OwnerLive { return r.live }
	wsops.TakeoverPaneIdle = func(context.Context, string) (bool, string) { return r.idle, r.why }
	t.Cleanup(func() { wsops.TakeoverLiveness, wsops.TakeoverPaneIdle = oldLive, oldIdle })
	return r
}

// say sends one message and returns what the chat it was sent in heard back.
func (r *tkCmdRig) say(t *testing.T, chat, text string) []string {
	t.Helper()
	before := len(textsTo(t, r.s, r.wa, chat))
	r.s.onMessage(wire.InMsg{Chat: chat, ID: "T" + text, Text: text})
	return textsTo(t, r.s, r.wa, chat)[before:]
}

// Every refusal answers once, launches nothing and never reaches the agent as an order.
func TestWhatsAppTakeoverRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, r *tkCmdRig) (chat, text string)
		want  string
	}{
		{"a session in another workspace", func(t *testing.T, r *tkCmdRig) (string, string) {
			d := statedir.SessionDir(r.s.dir, 7)
			os.MkdirAll(d, 0700)
			statedir.WriteFile(filepath.Join(d, "group"), "120363000000000977@g.us\n")
			statedir.WriteFile(filepath.Join(d, workspaces.File), "another-workspace\n")
			return r.chat, "/takeover #7 claude tmux"
		}, "is not in this workspace"},
		{"no such session", func(t *testing.T, r *tkCmdRig) (string, string) {
			return r.chat, "/takeover #42 claude tmux"
		}, "there is no session #42"},
		{"the Announcement with no session number", func(t *testing.T, r *tkCmdRig) (string, string) {
			return r.w.Announcement, "/takeover claude tmux"
		}, "name the session"},
		{"a takeover already running", func(t *testing.T, r *tkCmdRig) (string, string) {
			r.s.takeovers.Mark(1, true)
			return r.chat, "/takeover claude tmux"
		}, "already runs"},
		{"a live owner whose pane is busy", func(t *testing.T, r *tkCmdRig) (string, string) {
			r.live, r.idle, r.why = harnessrt.OwnerAlive, false, "a turn is at work"
			return r.chat, "/takeover claude tmux"
		}, "the old agent is busy: a turn is at work"},
		{"a live owner with an open order", func(t *testing.T, r *tkCmdRig) (string, string) {
			r.live = harnessrt.OwnerAlive
			statedir.WriteFile(filepath.Join(statedir.SessionDir(r.s.dir, 1), "open-orders"), `{"id":"O1","chat":"`+r.chat+`","text":"build it"}`+"\n")
			return r.chat, "/takeover claude tmux"
		}, "the old agent is busy: an order is open"},
		{"a live owner with no pane", func(t *testing.T, r *tkCmdRig) (string, string) {
			r.live = harnessrt.OwnerAlive
			os.Remove(filepath.Join(statedir.SessionDir(r.s.dir, 1), "pane"))
			return r.chat, "/takeover claude tmux"
		}, "no pane on record"},
		{"a live owner in a pane walkie cannot read", func(t *testing.T, r *tkCmdRig) (string, string) {
			r.live = harnessrt.OwnerAlive
			statedir.WriteFile(filepath.Join(statedir.SessionDir(r.s.dir, 1), "pane"), `{"backend":"herdr","pane":"p1"}`+"\n")
			return r.chat, "/takeover claude tmux"
		}, "cannot tell it is idle"},
		{"an owner nobody can prove alive or gone", func(t *testing.T, r *tkCmdRig) (string, string) {
			r.live = harnessrt.OwnerUnknown
			return r.chat, "/takeover claude tmux"
		}, "cannot tell whether the old agent lives"},
		{"a terminal this machine does not offer", func(t *testing.T, r *tkCmdRig) (string, string) {
			return r.chat, "/takeover claude nosuchterm"
		}, "*Terminal*"},
		{"a harness this machine does not offer", func(t *testing.T, r *tkCmdRig) (string, string) {
			return r.chat, "/takeover nosuch tmux"
		}, "*Harness*"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newTakeoverCmdRig(t)
			chat, text := c.setup(t, r)
			heard := r.say(t, chat, text)
			if len(heard) != 1 || !strings.Contains(heard[0], c.want) {
				t.Fatalf("the chat heard %q, want one line saying %q", heard, c.want)
			}
			if len(*r.launched) != 0 {
				t.Fatalf("a refused takeover launched %+v", *r.launched)
			}
			if got := readQueue(t, r.s.dir, 1); len(got) != 0 {
				t.Fatalf("/takeover reached the agent as an order: %+v", got)
			}
		})
	}

	t.Run("a held session holds /takeover like any other word", func(t *testing.T) {
		r := newTakeoverCmdRig(t)
		r.s.onMessage(wire.InMsg{Chat: r.chat, ID: "hold", Text: "/hold"})
		r.s.onMessage(wire.InMsg{Chat: r.chat, ID: "tk", Text: "/takeover claude tmux"})
		if len(*r.launched) != 0 {
			t.Fatalf("a held /takeover launched %+v", *r.launched)
		}
		if r.s.takeovers.Running(1) {
			t.Fatal("a held /takeover started a takeover")
		}
	})
}

// takeoverLaunchRig records the launch on a fake tmux backend and holds the 3-minute timer, so a
// test fires it by hand.
func takeoverLaunchRig(t *testing.T) (*tkCmdRig, *launchRecorder, *[]func()) {
	t.Helper()
	r := newTakeoverCmdRig(t)
	rec := &launchRecorder{}
	old := terminals.Factories["tmux"]
	terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return rec }
	t.Cleanup(func() { terminals.Factories["tmux"] = old })
	var timers []func()
	oldTimer := lifecycle.TakeoverTimer
	lifecycle.TakeoverTimer = func(_ time.Duration, f func()) func() {
		timers = append(timers, f)
		return func() { timers = timers[:0] }
	}
	t.Cleanup(func() { lifecycle.TakeoverTimer = oldTimer })
	return r, rec, &timers
}

func TestWhatsAppTakeoverLaunch(t *testing.T) {
	t.Run("an accepted takeover saves one claim and launches with it", func(t *testing.T) {
		r, rec, timers := takeoverLaunchRig(t)
		heard := r.say(t, r.chat, "/takeover claude tmux")
		if len(heard) != 1 || !strings.Contains(heard[0], "Taking over #1 with Claude Code in tmux") {
			t.Fatalf("the chat heard %q, want the started line", heard)
		}
		if len(rec.launched) != 1 {
			t.Fatalf("launched %d agents, want one", len(rec.launched))
		}
		argv := rec.launched[0].Argv
		last := argv[len(argv)-1]
		token, ok := strings.CutPrefix(last, "/walkie start --takeover ")
		if !ok || !workspaces.LaunchTokenShape.MatchString(token) {
			t.Fatalf("the agent's prompt is %q, want /walkie start --takeover <token>", last)
		}
		if g := rec.launched[0].Env["WALKIE_GROUP"]; g != "" {
			t.Fatalf("a takeover launch carries WALKIE_GROUP %q, which would start a new session", g)
		}
		claim, err := wsops.UseTakeoverClaim(r.s.dir, token, time.Now())
		if err != nil || claim.Session != 1 || claim.HarnessID != "old-conversation" || claim.Harness != "Claude Code" {
			t.Fatalf("claim %+v (%v), want session 1 of old-conversation for Claude Code", claim, err)
		}
		if len(*timers) != 1 || !r.s.takeovers.Running(1) {
			t.Fatalf("%d timers, running %v, want one timer and the takeover running", len(*timers), r.s.takeovers.Running(1))
		}
		if len(*r.launched) != 0 {
			t.Fatalf("a takeover went through the /start group launch: %+v", *r.launched)
		}
	})

	t.Run("no finish in time says so once and leaves everything else", func(t *testing.T) {
		r, rec, timers := takeoverLaunchRig(t)
		r.say(t, r.chat, "/takeover claude tmux")
		before := len(textsTo(t, r.s, r.wa, r.chat))
		(*timers)[0]()
		heard := textsTo(t, r.s, r.wa, r.chat)[before:]
		if len(heard) != 1 || !strings.Contains(heard[0], "takeover did not finish") {
			t.Fatalf("the chat heard %q, want one did-not-finish line", heard)
		}
		if r.s.takeovers.Running(1) {
			t.Fatal("the takeover still counts as running after its time ran out")
		}
		if got := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(r.s.dir, 1), "harness-id")); got != "old-conversation" {
			t.Fatalf("the old binding changed to %q", got)
		}
		if len(rec.launched) != 1 {
			t.Fatalf("launched %d agents, want the one from before", len(rec.launched))
		}
	})

	t.Run("a finished takeover cancels the timer", func(t *testing.T) {
		r, rec, timers := takeoverLaunchRig(t)
		r.say(t, r.chat, "/takeover claude tmux")
		argv := rec.launched[0].Argv
		token := strings.TrimPrefix(argv[len(argv)-1], "/walkie start --takeover ")
		if resp := r.s.handle(wire.Request{Cmd: "takeoverdone", Parts: map[string]string{"session": "1", "token": token}}); !resp.OK {
			t.Fatalf("takeoverdone: %+v", resp)
		}
		if len(*timers) != 0 || r.s.takeovers.Running(1) {
			t.Fatalf("%d timers left, running %v, want none", len(*timers), r.s.takeovers.Running(1))
		}
		if resp := r.s.handle(wire.Request{Cmd: "takeoverdone", Parts: map[string]string{"session": "1", "token": "a1b2c3d4e5f6"}}); resp.OK {
			t.Fatal("a done with a token that is not the running one was taken")
		}
	})
}

func TestWhatsAppTakeoverHandoff(t *testing.T) {
	typist := func(t *testing.T) *[]string {
		t.Helper()
		var typed []string
		old := wsops.TakeoverTypeHandoff
		wsops.TakeoverTypeHandoff = func(_ context.Context, _ terminals.PaneRecord, text string) error {
			typed = append(typed, text)
			return nil
		}
		t.Cleanup(func() { wsops.TakeoverTypeHandoff = old })
		return &typed
	}

	t.Run("a live idle owner is asked once for a handoff", func(t *testing.T) {
		r, _, _ := takeoverLaunchRig(t)
		typed := typist(t)
		r.live = harnessrt.OwnerAlive
		r.say(t, r.chat, "/takeover claude tmux")
		path := filepath.Join(statedir.SessionDir(r.s.dir, 1), "handoff.md")
		if len(*typed) != 1 || !strings.Contains((*typed)[0], path) {
			t.Fatalf("typed %q, want one handoff prompt naming %s", *typed, path)
		}
	})

	t.Run("a dead owner gets no prompt", func(t *testing.T) {
		r, _, _ := takeoverLaunchRig(t)
		typed := typist(t)
		r.say(t, r.chat, "/takeover claude tmux")
		if len(*typed) != 0 {
			t.Fatalf("typed %q into a dead owner's pane", *typed)
		}
	})

	t.Run("an old handoff from before never counts", func(t *testing.T) {
		r, _, _ := takeoverLaunchRig(t)
		typist(t)
		r.live = harnessrt.OwnerAlive
		path := filepath.Join(statedir.SessionDir(r.s.dir, 1), "handoff.md")
		statedir.WriteFile(path, "stale\n")
		r.say(t, r.chat, "/takeover claude tmux")
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("the old handoff stayed: %v", err)
		}
	})

	// The stop waits for the handoff and an idle pane, inside the takeover's own time.
	for _, c := range []struct {
		name    string
		written int // the poll the handoff appears on; 0 is never
		idle    bool
		want    bool
	}{
		{"written and idle goes on at once", 1, true, true},
		{"written on a later poll goes on then", 3, true, true},
		{"written while the agent still types waits it out", 1, false, false},
		{"never written runs out of time", 0, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newTakeoverCmdRig(t)
			useFastWorkerWait(t)
			d := statedir.SessionDir(r.s.dir, 1)
			statedir.WriteFile(filepath.Join(d, wsops.HandoffWanted), "a1b2c3d4e5f6\n")
			polls := 0
			r.idle = c.idle
			wsops.TakeoverPaneIdle = func(context.Context, string) (bool, string) {
				polls++
				if c.written > 0 && polls >= c.written {
					statedir.WriteFile(filepath.Join(d, "handoff.md"), "notes\n")
				}
				return r.idle, "a turn is at work"
			}
			start := wsops.WorkerNow()
			got := wsops.AwaitHandoff(context.Background(), r.s.dir, 1)
			if got != c.want {
				t.Fatalf("AwaitHandoff = %v, want %v", got, c.want)
			}
			if !got && wsops.WorkerNow().Sub(start) < wsops.HandoffWait {
				t.Fatalf("gave up after %v, want the full %v", wsops.WorkerNow().Sub(start), wsops.HandoffWait)
			}
			if _, err := os.Stat(filepath.Join(d, wsops.HandoffWanted)); !os.IsNotExist(err) {
				t.Fatalf("the handoff mark stayed after the wait: %v", err)
			}
		})
	}

	t.Run("no handoff wanted means no wait", func(t *testing.T) {
		r := newTakeoverCmdRig(t)
		useFastWorkerWait(t)
		start := wsops.WorkerNow()
		if !wsops.AwaitHandoff(context.Background(), r.s.dir, 1) || wsops.WorkerNow() != start {
			t.Fatal("a takeover with no handoff wanted waited")
		}
	})
}

func TestWhatsAppTakeoverFinish(t *testing.T) {
	// done runs one takeover of session n to its finish, the way the new agent's start ends it.
	// model is what the start saved, and asked the effort it says the user asked for.
	doneWith := func(t *testing.T, r *tkCmdRig, n int, harness, model, asked string) {
		t.Helper()
		d := statedir.SessionDir(r.s.dir, n)
		statedir.WriteFile(filepath.Join(d, "harness"), harness+"\n")
		statedir.WriteFile(filepath.Join(d, "model"), model)
		claim := wsops.TakeoverClaim{Token: "a1b2c3d4e5f6", Session: n, Harness: harness}
		r.s.takeovers.Register(n, claim.Token)
		r.s.startTakeoverClock(r.chat, claim)
		if resp := r.s.handle(wire.Request{Cmd: "takeoverdone", Parts: map[string]string{"session": strconv.Itoa(n), "token": "a1b2c3d4e5f6", "asked": asked}}); !resp.OK {
			t.Fatalf("takeoverdone: %+v", resp)
		}
		r.s.posts.Wait()
	}
	done := func(t *testing.T, r *tkCmdRig, n int, harness string) {
		t.Helper()
		doneWith(t, r, n, harness, "Opus 5.5 · low\n", "")
	}

	t.Run("a worker group is pinned again with the new model, never cleared, and told once", func(t *testing.T) {
		r, _, _ := takeoverLaunchRig(t)
		d := statedir.SessionDir(r.s.dir, 1)
		statedir.WriteFile(filepath.Join(d, "pin-text"), "[tmux] skills\n\n- *Session ID:* #1\n- *Model:* old-model\n\nReply here to give orders.\n"+launcher.PinLastLine+"\n")
		before := len(r.wa.sentLines())
		done(t, r, 1, "Claude Code")
		var pins, clears int
		for _, line := range r.wa.sentLines()[before:] {
			switch {
			case strings.HasPrefix(line, "pin "+r.chat):
				pins++
			case strings.HasPrefix(line, "clear "):
				clears++
			}
		}
		if pins != 1 || clears != 0 {
			t.Fatalf("%d pins and %d clears, want one pin and no clear", pins, clears)
		}
		if got := statedir.SessionFile(d, "pin-text"); !strings.Contains(got, "- *Model:* Opus 5.5") || strings.Contains(got, "old-model") {
			t.Fatalf("the new pin reads %q, want the new model", got)
		}
		said := 0
		for _, text := range textsTo(t, r.s, r.wa, r.chat) {
			if strings.Contains(text, "Session #1 taken over by Claude Code · Opus 5.5 · low.") {
				said++
			}
		}
		if said != 1 {
			t.Fatalf("the finished line went out %d times, want once", said)
		}
	})

	// The new agent's first effort can reach the disk after its start. Only the line waits for it.
	t.Run("the line waits for an effort that comes late, and the pin does not", func(t *testing.T) {
		r, _, _ := takeoverLaunchRig(t)
		d := statedir.SessionDir(r.s.dir, 1)
		statedir.WriteFile(filepath.Join(d, "pin-text"), "[tmux] skills\n\n- *Session ID:* #1\n- *Model:* old-model\n\nReply here to give orders.\n"+launcher.PinLastLine+"\n")
		statedir.WriteFile(filepath.Join(d, "harness-id"), effortConversation+"\n")
		t.Setenv("HOME", t.TempDir())
		pinned := false
		r.s.effortPause = func() bool {
			pinned = strings.Contains(statedir.SessionFile(d, "pin-text"), "- *Model:* Opus 5.5\n")
			claudeRuns(t, effortConversation, "max")
			return true
		}
		doneWith(t, r, 1, "Claude Code", "Opus 5.5\n", "high")
		if !pinned {
			t.Fatal("the new pin waited for the effort")
		}
		if got := textsTo(t, r.s, r.wa, r.chat); !slices.Contains(got, "*walkie:* Session #1 taken over by Claude Code · Opus 5.5 · max (asked high).") {
			t.Fatalf("the group heard %q, want the effort that came late", got)
		}
	})

	// The notice names the model only when walkie knows it, and a mismatch only when it can
	// see one. The asked effort comes from a request, so only a known effort word is shown.
	for _, tc := range []struct {
		name, model, asked, want string
	}{
		{"a saved model is named", "Opus 5.5 · low\n", "", "Session #1 taken over by Claude Code · Opus 5.5 · low."},
		{"an unknown model is left out", "unknown\n", "medium", "Session #1 taken over by Claude Code."},
		{"an empty model file is left out", "", "medium", "Session #1 taken over by Claude Code."},
		{"another effort than asked is said", "Opus 5.5 · low\n", "medium", "Session #1 taken over by Claude Code · Opus 5.5 · low (asked medium)."},
		{"the asked effort gets no note", "Opus 5.5 · Low\n", "low", "Session #1 taken over by Claude Code · Opus 5.5 · Low."},
		{"a model with no effort at its end gets no note", "opus\n", "medium", "Session #1 taken over by Claude Code · opus."},
		{"an asked value that is no effort word is dropped", "Opus 5.5 · low\n", "banana", "Session #1 taken over by Claude Code · Opus 5.5 · low."},
		{"an asked value with a line break is dropped", "Opus 5.5 · low\n", "medium\nExtra line", "Session #1 taken over by Claude Code · Opus 5.5 · low."},
		{"an asked value with markup is dropped", "Opus 5.5 · low\n", "*medium*", "Session #1 taken over by Claude Code · Opus 5.5 · low."},
	} {
		t.Run("the notice: "+tc.name, func(t *testing.T) {
			r, _, _ := takeoverLaunchRig(t)
			d := statedir.SessionDir(r.s.dir, 1)
			statedir.WriteFile(filepath.Join(d, "pin-text"), "[tmux] skills\n\n- *Session ID:* #1\n- *Model:* old-model\n\nReply here to give orders.\n"+launcher.PinLastLine+"\n")
			doneWith(t, r, 1, "Claude Code", tc.model, tc.asked)
			var notices []string
			for _, text := range textsTo(t, r.s, r.wa, r.chat) {
				if strings.Contains(text, "taken over by") {
					notices = append(notices, text)
				}
			}
			if len(notices) != 1 || notices[0] != "*walkie:* "+tc.want {
				t.Fatalf("notices %q, want one: %q", notices, "*walkie:* "+tc.want)
			}
			if pin := statedir.SessionFile(d, "pin-text"); strings.Contains(pin, "asked") {
				t.Fatalf("the pin shows the asked effort: %q", pin)
			}
		})
	}

	t.Run("a plain session pin gets the new coding agent line", func(t *testing.T) {
		got := takeoverPin("[tmux] skills\n\n- *Session ID:* #1\n- *Coding Agent:* OMP\n- *Model:* old\n", "Claude Code", "unknown")
		if !strings.Contains(got, "- *Coding Agent:* Claude Code") || !strings.Contains(got, "- *Model:* unknown") {
			t.Fatalf("pin %q, want the new coding agent and an unknown model", got)
		}
	})

	t.Run("a dispatcher keeps its session and gets the new harness on record", func(t *testing.T) {
		r, _, _ := takeoverLaunchRig(t)
		if _, err := workspaces.Update(r.s.dir, r.w.ID, func(cur *workspaces.Workspace) { cur.DispatcherSession = 2 }); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(statedir.SessionDir(r.s.dir, 2), "role"), "dispatcher\n")
		done(t, r, 2, "Claude Code")
		w, err := workspaces.LoadIn(r.s.dir, r.w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if w.Dispatcher != "Claude Code" || w.DispatcherSession != 2 {
			t.Fatalf("dispatcher %q session %d, want Claude Code on session 2", w.Dispatcher, w.DispatcherSession)
		}
	})
}

// A stop ends an agent, so the daemon gives one only to the takeover that is under way now.
func TestTakeoverStopNeedsItsRun(t *testing.T) {
	stop := func(r *tkCmdRig, token string) daemonapi.Response {
		return r.s.handle(wire.Request{Cmd: "takeoverstop", Parts: map[string]string{"session": "1", "token": token}})
	}
	t.Run("a takeover whose time ran out gets no stop", func(t *testing.T) {
		r, _, timers := takeoverLaunchRig(t)
		r.say(t, r.chat, "/takeover claude tmux")
		token := r.s.takeovers.Token(1)
		(*timers)[0]()
		if resp := stop(r, token); resp.OK || !strings.Contains(resp.Error, "no takeover of #1") {
			t.Fatalf("a late stop got %+v, want a refusal", resp)
		}
	})
	t.Run("another takeover's token gets no stop and no finish", func(t *testing.T) {
		r, _, _ := takeoverLaunchRig(t)
		r.say(t, r.chat, "/takeover claude tmux")
		if resp := stop(r, "f0f0f0f0f0f0"); resp.OK || !strings.Contains(resp.Error, "no takeover of #1") {
			t.Fatalf("a wrong token got a stop: %+v", resp)
		}
		if resp := r.s.handle(wire.Request{Cmd: "takeoverdone", Parts: map[string]string{"session": "1", "token": "f0f0f0f0f0f0"}}); resp.OK {
			t.Fatalf("a wrong token finished the takeover: %+v", resp)
		}
		if !r.s.takeovers.Running(1) {
			t.Fatal("a wrong token ended the running takeover")
		}
	})
	t.Run("an order that came in meanwhile keeps the old agent", func(t *testing.T) {
		r, _, _ := takeoverLaunchRig(t)
		r.say(t, r.chat, "/takeover claude tmux")
		statedir.WriteFile(filepath.Join(statedir.SessionDir(r.s.dir, 1), "open-orders"), `{"id":"O1","chat":"`+r.chat+`","text":"wait"}`+"\n")
		if resp := stop(r, r.s.takeovers.Token(1)); resp.OK || !strings.Contains(resp.Error, "busy") {
			t.Fatalf("a stop with an open order got %+v, want busy", resp)
		}
	})
}

// The clock counts from the launch, so a slow handoff never eats the new agent's time.
func TestTakeoverClockStartsAtLaunch(t *testing.T) {
	r, rec, timers := takeoverLaunchRig(t)
	r.live = harnessrt.OwnerAlive
	var order []string
	old := wsops.TakeoverTypeHandoff
	wsops.TakeoverTypeHandoff = func(context.Context, terminals.PaneRecord, string) error {
		order = append(order, "handoff, timers "+strconv.Itoa(len(*timers)))
		return nil
	}
	t.Cleanup(func() { wsops.TakeoverTypeHandoff = old })
	useFastWorkerWait(t)
	heard := r.say(t, r.chat, "/takeover claude tmux")
	if len(order) != 1 || order[0] != "handoff, timers 0" {
		t.Fatalf("order %q, want the handoff asked before any clock", order)
	}
	if len(*timers) != 1 || len(rec.launched) != 1 {
		t.Fatalf("%d timers and %d launches, want one of each after the handoff wait", len(*timers), len(rec.launched))
	}
	said := 0
	for _, line := range heard {
		if strings.Contains(line, "no handoff in time") {
			said++
		}
	}
	if said != 1 {
		t.Fatalf("the chat heard %q, want the no-handoff line once", heard)
	}
}

// A dispatcher taken over stays the dispatcher, so its new agent starts with that role.
func TestTakeoverLaunchKeepsTheRole(t *testing.T) {
	r, rec, _ := takeoverLaunchRig(t)
	d := statedir.SessionDir(r.s.dir, 2)
	statedir.WriteFile(filepath.Join(d, "role"), "dispatcher\n")
	statedir.WriteFile(filepath.Join(d, "harness"), "Codex\n")
	statedir.WriteFile(filepath.Join(d, "harness-id"), "old-thread\n")
	r.say(t, r.w.Announcement, "/takeover #2 claude tmux")
	if len(rec.launched) != 1 || rec.launched[0].Env["WALKIE_ROLE"] != "dispatcher" {
		t.Fatalf("launched %+v, want one launch with WALKIE_ROLE dispatcher", rec.launched)
	}
}
