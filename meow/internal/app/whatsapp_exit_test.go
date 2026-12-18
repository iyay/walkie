package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/platform"
	"walkie/internal/wire"

	"walkie/internal/orderbook"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// exitWordRig is an idle Claude Code session with no workspace, in an owned tmux pane, with the
// daemon serving so the close can run. Signals are only recorded.
type exitWordRig struct {
	*newCatch
	killed *[]int
}

func newExitWordRig(t *testing.T) exitWordRig {
	t.Helper()
	nc := newCatchFixture(t)
	serveTest(t, nc.s, nc.dir)
	killed := []int{}
	old := platform.PIDKillerFor
	platform.PIDKillerFor = func() platform.PIDKiller {
		return platform.PIDKiller{
			Command: func(int) string { return "" },
			Kill:    func(pid int) error { killed = append(killed, pid); return nil },
		}
	}
	t.Cleanup(func() { platform.PIDKillerFor = old })
	return exitWordRig{newCatch: nc, killed: &killed}
}

func (r exitWordRig) sessionKept(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(r.dir, "sessions", "1"))
	return err == nil
}

func (r exitWordRig) said(text string) bool {
	return slices.ContainsFunc(r.wa.sentLines(), func(line string) bool { return strings.Contains(line, text) })
}

func TestExitClosesAnIdleSessionAndEndsItsAgent(t *testing.T) {
	for _, tc := range []struct{ name, word, screen string }{
		{"exit", "exit", ""}, {"/exit", "/exit", ""}, {"Keluar", "Keluar", ""}, {"EXIT", "EXIT", ""},
		// On 2026-12-18 an idle Claude Code pane in rex drew its suggestion grey. It holds nothing.
		{"exit under a grey suggestion", "exit", claudeScreen(claudeDone, "❯\u00a0"+reset+grey+"nyalain lagi vm admin"+reset)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newExitWordRig(t)
			r.screen = tc.screen
			r.send(tc.word)
			if r.sessionKept(t) {
				t.Fatalf("the session stayed; sent %q", r.wa.sentLines())
			}
			if !slices.Equal(*r.killed, []int{9800002}) {
				t.Fatalf("killed %v, want the recorded harness", *r.killed)
			}
			if !r.said("claude --resume old") || !r.said("Closing session #1") {
				t.Fatalf("no closing line with the resume command: %q", r.wa.sentLines())
			}
			// With no bound Announcement the closing line lives in the group, so its chat is kept.
			if len(r.wa.left) != 1 || len(r.wa.deleted) != 0 {
				t.Fatalf("left %v deleted %v", r.wa.left, r.wa.deleted)
			}
			if got := readQueue(t, r.dir, 1); len(got) != 0 {
				t.Fatalf("exit reached the agent: %+v", got)
			}
		})
	}
}

func TestExitRefusesAndChangesNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(r exitWordRig)
		says  string
	}{
		{"open work", func(r exitWordRig) { r.send("fix the tests") }, "exit: the agent is still working. Send /exit again when it is done."},
		{"a draft on screen", func(r exitWordRig) { r.screen = claudeScreen(claudeDone, "❯ half a thought") },
			"exit: the agent's terminal is not ready (text after the prompt). Send /exit again when it is."},
		{"a running turn", func(r exitWordRig) {
			r.screen = claudeScreen([]string{"✽ Bootstrapping… (11s · ↓ 589 tokens)"}, reset+grey+"❯ "+reset)
		}, "exit: the agent's terminal is not ready (the prompt is grey, so a turn runs). Send /exit again when it is."},
		{"an active hold", func(r exitWordRig) { r.send("hold") }, "Send or cancel the held messages before changing the session."},
		// An idle agent with an empty queue is held only by orders nobody closed, so the answer
		// names that and how to end the session anyway.
		{"one open order", func(r exitWordRig) { r.openOrders(1) }, "exit: 1 order is still open, so the session is kept. Send /exit again within 2 minutes to end it anyway."},
		{"two open orders", func(r exitWordRig) { r.openOrders(2) }, "exit: 2 orders are still open, so the session is kept. Send /exit again within 2 minutes to end it anyway."},
		{"an open order and a running turn", func(r exitWordRig) {
			r.openOrders(1)
			r.screen = claudeScreen([]string{"✽ Bootstrapping… (11s · ↓ 589 tokens)"}, reset+grey+"❯ "+reset)
		}, "exit: the agent's terminal is not ready (the prompt is grey, so a turn runs). Send /exit again when it is."},
		{"an open order and a queued item", func(r exitWordRig) {
			r.openOrders(1)
			r.send("fix the tests")
		}, "exit: the agent is still working. Send /exit again when it is done."},
		// walkie cannot see whether such an agent is idle, so the answer says that and why.
		{"an open order and a pane walkie cannot read", func(r exitWordRig) {
			r.openOrders(1)
			statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "pane"), `{"backend":"herdr","pane":"p1"}`+"\n")
		}, "exit: 1 order is still open, and walkie cannot see whether the agent is idle (walkie cannot read its terminal). Send /exit again once the agent closed its orders."},
		{"an open order and a harness walkie does not end", func(r exitWordRig) {
			r.openOrders(1)
			statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "harness"), "Codex\n")
		}, "exit: 1 order is still open, and walkie cannot see whether the agent is idle (walkie does not end Codex from WhatsApp). Send /exit again once the agent closed its orders."},
		// A group a workspace names but no session holds hears how to get a session there.
		{"a workspace group with no session", func(r exitWordRig) {
			os.Remove(filepath.Join(r.dir, "sessions", "1", "group"))
			r.workspaceNames(r.group)
		}, "exit: no session runs in this group. Type /walkie in its tab to start one or take one back."},
		// Outside every workspace community walkie says nothing, as before.
		{"a group with no session outside every workspace", func(r exitWordRig) {
			os.Remove(filepath.Join(r.dir, "sessions", "1", "group"))
		}, ""},
		// A group the router refuses stays silent: an answer there would speak for a session
		// that belongs to some other workspace.
		{"a workspace group its session does not belong to", func(r exitWordRig) {
			r.workspaceNames(r.group)
		}, ""},
		{"a group two workspaces list", func(r exitWordRig) {
			id := r.workspaceListing(r.dir, r.group)
			r.workspaceListing("another", r.group)
			statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "workspace"), id+"\n")
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newExitWordRig(t)
			tc.setup(r)
			r.send("exit")
			if !r.sessionKept(t) || len(*r.killed) != 0 || len(r.wa.left) != 0 {
				t.Fatalf("kept %v killed %v left %v", r.sessionKept(t), *r.killed, r.wa.left)
			}
			if tc.says == "" {
				if len(r.wa.sentLines()) != 0 {
					t.Fatalf("replies %q, want no answer", r.wa.sentLines())
				}
				return
			}
			if !r.said(tc.says) {
				t.Fatalf("replies %q, want %q", r.wa.sentLines(), tc.says)
			}
		})
	}
}

// workspaceNames saves a workspace record that lists group, as a group made in its community.
func (r exitWordRig) workspaceNames(group string) {
	r.workspaceListing(r.dir, group)
}

// workspaceListing saves a workspace record made from key that lists group, and gives its id.
// Two keys make two workspaces, so a test can have both list one group.
func (r exitWordRig) workspaceListing(key, group string) string {
	ws, err := workspaces.New(key, r.dir, "dir")
	if err != nil {
		panic(err)
	}
	ws.Community = "120363000000000009@g.us"
	ws.Groups = []string{group}
	if err := workspaces.SaveIn(r.dir, ws); err != nil {
		panic(err)
	}
	return ws.ID
}

// openOrders gives session 1 k open orders, O1 and up, the way answered orders nobody closed
// leave them. The queue stays empty.
func (r exitWordRig) openOrders(k int) {
	var open []orderbook.OpenOrder
	for i := 1; i <= k; i++ {
		open = append(open, orderbook.OpenOrder{ID: "O" + strconv.Itoa(i), Chat: r.group, Text: "order " + strconv.Itoa(i)})
	}
	if err := orderbook.WriteOrders(r.s.dir, 1, open); err != nil {
		panic(err)
	}
}

// pinExitClock sets the clock the held exit reads, and hands back a way to move it.
func pinExitClock(t *testing.T) func(time.Duration) {
	t.Helper()
	now := time.Date(2026, 11, 26, 11, 0, 0, 0, time.UTC)
	old := sessionExitNow
	sessionExitNow = func() time.Time { return now }
	t.Cleanup(func() { sessionExitNow = old })
	return func(d time.Duration) { now = now.Add(d) }
}

// Every state of a session held by open orders, with what the first and second word do. Only
// the same word from the user, while the agent stays idle and the queue empty, within 2
// minutes of the first, ends the session.
func TestASecondWordEndsASessionHeldOnlyByOpenOrders(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second string
		// between runs after the first word.
		between func(r exitWordRig, move func(time.Duration))
		ended   bool
		says    string
	}{
		{name: "exit then exit", first: "exit", second: "exit", ended: true},
		{name: "close then close", first: "close", second: "/close", ended: true},
		{name: "exit then exit on the edge of 2 minutes", first: "exit", second: "exit", ended: true,
			between: func(_ exitWordRig, move func(time.Duration)) { move(exitConfirmWindow) }},
		{name: "exit then exit after 2 minutes", first: "exit", second: "exit",
			between: func(_ exitWordRig, move func(time.Duration)) { move(exitConfirmWindow + time.Second) },
			says:    "exit: 1 order is still open, so the session is kept. Send /exit again within 2 minutes to end it anyway."},
		{name: "exit then close", first: "exit", second: "close",
			says: "close: 1 order is still open, so the session is kept. Send /close again within 2 minutes to end it anyway."},
		{name: "exit, then a turn starts, then exit", first: "exit", second: "exit",
			between: func(r exitWordRig, _ func(time.Duration)) {
				r.screen = claudeScreen([]string{"✽ Bootstrapping… (11s · ↓ 589 tokens)"}, reset+grey+"❯ "+reset)
			},
			says: "exit: the agent's terminal is not ready (the prompt is grey, so a turn runs). Send /exit again when it is."},
		{name: "exit, then an item is queued, then exit", first: "exit", second: "exit",
			between: func(r exitWordRig, _ func(time.Duration)) { r.send("fix the tests") },
			says:    "exit: the agent is still working. Send /exit again when it is done."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newExitWordRig(t)
			move := pinExitClock(t)
			r.openOrders(1)
			r.send(tc.first)
			if !r.sessionKept(t) {
				t.Fatal("the first word ended a session held by an open order")
			}
			if tc.between != nil {
				tc.between(r, move)
			}
			r.wa.mu.Lock()
			r.wa.sent = nil
			r.wa.mu.Unlock()
			r.send(tc.second)
			if !tc.ended {
				if !r.sessionKept(t) || len(*r.killed) != 0 || len(r.wa.left) != 0 {
					t.Fatalf("kept %v killed %v left %v", r.sessionKept(t), *r.killed, r.wa.left)
				}
				if !r.said(tc.says) {
					t.Fatalf("replies %q, want %q", r.wa.sentLines(), tc.says)
				}
				return
			}
			if r.sessionKept(t) || !r.said("Closing session #1") {
				t.Fatalf("the second word did not close the session; sent %q", r.wa.sentLines())
			}
			// exit ends the idle agent, close keeps it, just as with no open order.
			if wantKilled := tc.first == "exit"; (len(*r.killed) == 1) != wantKilled {
				t.Fatalf("killed %v after %s", *r.killed, tc.first)
			}
			// The open order is closed with the session, so its 💭 does not stay on the phone.
			if got := reactionsSoon(t, r.wa, 1); !slices.Contains(got, r.group+" O1 ✅") {
				t.Fatalf("reactions %q, want O1 closed with ✅", got)
			}
		})
	}
}

// A second exit word for a session never runs a second close, whenever it starts.
func TestExitWordRunsOnce(t *testing.T) {
	t.Run("a word during a running exit is dropped", func(t *testing.T) {
		r := newExitWordRig(t)
		pinExitClock(t)
		r.openOrders(1)
		r.send("exit")
		if !r.s.exits.Begin(1) {
			t.Fatal("the first word left its exit marked as running")
		}
		r.wa.mu.Lock()
		r.wa.sent = nil
		r.wa.mu.Unlock()
		r.send("exit")
		if !r.sessionKept(t) || len(*r.killed) != 0 || len(r.wa.left) != 0 || len(r.wa.sentLines()) != 0 {
			t.Fatalf("kept %v killed %v left %v sent %q, want nothing done", r.sessionKept(t), *r.killed, r.wa.left, r.wa.sentLines())
		}
		// The dropped word used nothing up: the first word is still held, so one more ends it.
		r.s.exits.End(1)
		r.send("exit")
		if r.sessionKept(t) || !r.said("Closing session #1") {
			t.Fatalf("the word after the running exit did not close the session; sent %q", r.wa.sentLines())
		}
	})
	t.Run("an exit for a group that is no longer the session's", func(t *testing.T) {
		r := newExitWordRig(t)
		gone := makeGroup(t, r.s, "#1 • gone")
		r.wa.mu.Lock()
		r.wa.sent = nil
		r.wa.mu.Unlock()
		r.s.exitSession(1, gone, "exit")
		if !r.sessionKept(t) || len(*r.killed) != 0 || len(r.wa.left) != 0 || len(r.wa.sentLines()) != 0 {
			t.Fatalf("kept %v killed %v left %v sent %q, want nothing done", r.sessionKept(t), *r.killed, r.wa.left, r.wa.sentLines())
		}
		// Its exit is given back, so the session's own group can still close it.
		r.send("exit")
		if r.sessionKept(t) {
			t.Fatalf("the session's own word did not close it; sent %q", r.wa.sentLines())
		}
	})
}

// The second word must come from the user. Anyone else's word is dropped before it counts.
func TestAnExitFromAnotherSenderIsNoSecondWord(t *testing.T) {
	r := newExitWordRig(t)
	pinExitClock(t)
	r.openOrders(1)
	r.send("exit")
	r.s.onMessage(wire.InMsg{Chat: r.group, ID: "OTHER1", Text: "exit", Other: true})
	if !r.sessionKept(t) || len(*r.killed) != 0 {
		t.Fatalf("another sender's word ended the session: sent %q", r.wa.sentLines())
	}
}

func TestExitLeavesAHarnessItCannotProve(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r exitWordRig)
		says  string
	}{
		{"Codex", func(t *testing.T, r exitWordRig) {
			statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "harness"), "Codex\n")
		}, "keeps running"},
		{"OpenCode", func(t *testing.T, r exitWordRig) {
			statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "harness"), "OpenCode\n")
		}, "keeps running"},
		{"a pane walkie cannot read", func(t *testing.T, r exitWordRig) {
			statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "pane"), `{"backend":"herdr","pane":"p1"}`+"\n")
		}, "keeps running"},
		{"no recorded process", func(t *testing.T, r exitWordRig) {
			os.Remove(filepath.Join(r.dir, "sessions", "1", "harness-pid"))
		}, "keeps running"},
		{"a process that started at another time", func(t *testing.T, r exitWordRig) {
			useFakeProcs(t, map[int]fakeProc{
				9800002: {ppid: 9800003, command: "claude", start: lstart(at.Add(time.Hour))},
				9800003: {ppid: 1, command: "-zsh", start: lstart(at)},
			})
		}, "keeps running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newExitWordRig(t)
			tc.setup(t, r)
			r.send("exit")
			if r.sessionKept(t) {
				t.Fatalf("the session stayed; sent %q", r.wa.sentLines())
			}
			if len(*r.killed) != 0 {
				t.Fatalf("signalled %v", *r.killed)
			}
			if !r.said(tc.says) {
				t.Fatalf("replies %q, want %q", r.wa.sentLines(), tc.says)
			}
		})
	}
}

func TestAFailedCloseKeepsTheSessionAndTheAgent(t *testing.T) {
	r := newExitWordRig(t)
	r.wa.leaveErr = true
	r.send("exit")
	if !r.sessionKept(t) || len(*r.killed) != 0 {
		t.Fatalf("kept %v killed %v", r.sessionKept(t), *r.killed)
	}
	if !r.said("exit: the session did not close") {
		t.Fatalf("replies %q", r.wa.sentLines())
	}
}

func TestALongerExitOrderReachesTheAgent(t *testing.T) {
	for _, text := range []string{"exit session", "keluar aja", "exit please", "stop now", "/stop please", "close it", "/close please"} {
		r := newExitWordRig(t)
		r.send(text)
		if !r.sessionKept(t) || len(*r.killed) != 0 || len(readQueue(t, r.dir, 1)) != 1 {
			t.Fatalf("%q: kept %v killed %v queue %+v", text, r.sessionKept(t), *r.killed, readQueue(t, r.dir, 1))
		}
	}
}

// announcedDispatcherRig is the Announcement rig with session 2 as an idle Claude Code dispatcher that
// keeps the Announcement as its own group, and a daemon serving so a pause can run.
func announcedDispatcherRig(t *testing.T) (*server, *fakeWA, string, workspaces.Workspace, exitWordRig) {
	t.Helper()
	s, wa, dir, ws := announcementRig(t)
	s.background = func(f func()) { f() }
	r := newExitWordRig(t)
	copySessionFiles(t, r.dir, dir, 2)
	statedir.WriteFile(filepath.Join(dir, "sessions", "2", "group"), ws.Announcement+"\n")
	// WhatsApp names the Announcement the community's default group, so a removal may leave it.
	if wa.facts == nil {
		wa.facts = map[string]wsops.GroupFacts{}
	}
	wa.facts[ws.Announcement] = wsops.GroupFacts{Name: "Announcement", Parent: ws.Community, Default: true}
	serveTest(t, s, dir)
	return s, wa, dir, ws, r
}

func TestStopInTheAnnouncementPausesTheDispatcher(t *testing.T) {
	for _, word := range []string{"/stop", "stop"} {
		t.Run(word, func(t *testing.T) {
			s, wa, dir, ws, r := announcedDispatcherRig(t)
			nameSession(t, dir, 2, "atlas")
			s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "x", Text: word})
			if _, err := os.Stat(filepath.Join(dir, "sessions", "2", "stop")); err != nil {
				t.Fatalf("dispatcher not paused: %v; sent %q", err, wa.sentLines())
			}
			// The worker in the same workspace is never the one a word in the Announcement pauses.
			if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "stop")); err == nil {
				t.Fatal("the worker was paused")
			}
			if len(*r.killed) != 0 || len(wa.left) != 0 {
				t.Fatalf("killed %v left %v", *r.killed, wa.left)
			}
			lines := wa.sentLines()
			if len(lines) != 1 || !strings.Contains(lines[0], ws.Announcement) || !strings.Contains(lines[0], "#2 atlas paused. Send /resume here to continue.") {
				t.Fatalf("sent %q", lines)
			}
			if got := readQueue(t, dir, 2); len(got) != 0 {
				t.Fatalf("stop reached the dispatcher: %+v", got)
			}
		})
	}
}

// While the dispatcher works, stop most likely asks it to stop, so it goes on as an order.
func TestStopInTheAnnouncementWhileTheDispatcherWorksReachesIt(t *testing.T) {
	s, wa, dir, ws, _ := announcedDispatcherRig(t)
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "w", Text: "check the workers"})
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "x", Text: "stop"})
	if _, err := os.Stat(filepath.Join(dir, "sessions", "2", "stop")); err == nil {
		t.Fatal("the dispatcher was paused")
	}
	q := readQueue(t, dir, 2)
	if len(q) == 0 || q[len(q)-1].Text != "stop" {
		t.Fatalf("queue %+v, want the stop as the last order", q)
	}
	if slices.ContainsFunc(wa.sentLines(), func(l string) bool { return strings.Contains(l, "paused") }) {
		t.Fatalf("sent %q", wa.sentLines())
	}
}

func TestCloseInTheAnnouncementPointsToStopAndExit(t *testing.T) {
	for _, word := range []string{"/close", "close"} {
		t.Run(word, func(t *testing.T) {
			s, wa, dir, ws, r := announcedDispatcherRig(t)
			s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "x", Text: word})
			for n := 1; n <= 2; n++ {
				if _, err := os.Stat(filepath.Join(dir, "sessions", strconv.Itoa(n), "stop")); err == nil {
					t.Fatalf("session %d paused", n)
				}
				if got := readQueue(t, dir, n); len(got) != 0 {
					t.Fatalf("session %d got %+v", n, got)
				}
			}
			if len(*r.killed) != 0 || len(wa.left) != 0 {
				t.Fatalf("killed %v left %v", *r.killed, wa.left)
			}
			lines := wa.sentLines()
			if len(lines) != 1 || !strings.Contains(lines[0], "close does not work here. Send /stop to pause the dispatcher, or /exit to remove this workspace.") {
				t.Fatalf("sent %q", lines)
			}
		})
	}
}

// A group waiting on its /start choice hears the choice again, never the no-session line.
func TestExitInAPendingGroupIsAWrongAnswer(t *testing.T) {
	for _, word := range []string{"exit", "close", "stop"} {
		t.Run(word, func(t *testing.T) {
			s, wa, _, launched := choiceRig(t)
			s.onJoinedGroup(groupEvent(s))
			base := len(wa.sent)
			s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "x", Text: word})
			if len(*launched) != 0 || len(wa.sent) != base+1 || !strings.Contains(wa.sentLines()[len(wa.sentLines())-1], "Send /start with a harness and a terminal") {
				t.Fatalf("launched %v sent %q", *launched, wa.sentLines())
			}
		})
	}
}

// copySessionFiles gives session n of dir the harness, pane and process of the rig's session 1.
func copySessionFiles(t *testing.T, from, dir string, n int) {
	t.Helper()
	for _, name := range []string{"harness", "harness-id", "harness-pid", "pane"} {
		data, err := os.ReadFile(filepath.Join(from, "sessions", "1", name))
		if err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(dir, "sessions", strconv.Itoa(n), name), string(data))
	}
}

// A group the workspace does not register routes nothing, so exit there closes nothing either.
func TestExitInARefusedGroupChangesNothing(t *testing.T) {
	s, wa, dir, ws := announcementRig(t)
	s.background = func(f func()) { f() }
	r := newExitWordRig(t)
	copySessionFiles(t, r.dir, dir, 1)
	if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.Groups = nil }); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: ws.Groups[0], ID: "x", Text: "exit"})
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); err != nil || len(*r.killed) != 0 || len(wa.sent) != 0 {
		t.Fatalf("session: %v killed %v sent %q", err, *r.killed, wa.sentLines())
	}
}

func TestExitIgnoresWhatIsNotTheUsersWholeWord(t *testing.T) {
	photo := func(context.Context) ([]byte, error) { return nil, nil }
	for _, tc := range []struct {
		name string
		m    wire.InMsg
	}{
		{"forwarded", wire.InMsg{Text: "exit", Forwarded: true}},
		{"with a photo", wire.InMsg{Text: "exit", Image: photo}},
		{"a swipe-reply", wire.InMsg{Text: "exit", Quoted: "SENT1"}},
		{"the daemon's own message", wire.InMsg{Text: "exit", ID: "SENT1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newExitWordRig(t)
			m := tc.m
			m.Chat = r.group
			if m.ID == "" {
				m.ID = "IN-" + tc.name
			}
			r.s.onMessage(m)
			if !r.sessionKept(t) || len(*r.killed) != 0 || r.said("Closing session") {
				t.Fatalf("kept %v killed %v sent %q", r.sessionKept(t), *r.killed, r.wa.sentLines())
			}
		})
	}
}

func TestExitClosesAPausedSession(t *testing.T) {
	r := newExitWordRig(t)
	if err := os.WriteFile(filepath.Join(r.dir, "sessions", "1", "stop"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	r.send("exit")
	if r.sessionKept(t) || !slices.Equal(*r.killed, []int{9800002}) {
		t.Fatalf("kept %v killed %v sent %q", r.sessionKept(t), *r.killed, r.wa.sentLines())
	}
}

// The process is checked again right before the signal, since the close takes seconds.
func TestExitSendsNoSignalToAProcessThatChangedDuringTheClose(t *testing.T) {
	r := newExitWordRig(t)
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	old := ownership.StartTime
	calls := 0
	ownership.StartTime = func(pid int) (string, bool) {
		if pid == 9800002 {
			calls++
			// The first read is the plan; after the close the pid belongs to a new process.
			if calls > 1 {
				return lstart(at.Add(time.Hour)), true
			}
		}
		return old(pid)
	}
	t.Cleanup(func() { ownership.StartTime = old })
	r.send("exit")
	if r.sessionKept(t) || len(*r.killed) != 0 {
		t.Fatalf("kept %v killed %v sent %q", r.sessionKept(t), *r.killed, r.wa.sentLines())
	}
}

// pushTo sends this rig's pushes to n, so a test can read what the phone was told.
func (r exitWordRig) pushTo(t *testing.T, n *noticeServer) {
	t.Helper()
	noPushEnv(t)
	topicState(t, r.dir, "walkie-abc")
	if err := os.WriteFile(filepath.Join(r.dir, "ntfy-url"), []byte(n.URL+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// With no bound Announcement the group is left before walkie knows the agent kept running, so
// that news goes as a push. An agent that was ended needs no push.
func TestExitWithNoAnnouncementPushesAnAgentThatKeepsRunning(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r exitWordRig)
		push  string
	}{
		{"a pid start that differs", func(t *testing.T, r exitWordRig) {
			old := ownership.StartTime
			ownership.StartTime = func(pid int) (string, bool) {
				// Once the close removed the session folder, the pid belongs to a new process.
				if _, err := os.Stat(filepath.Join(r.dir, "sessions", "1")); pid == 9800002 && os.IsNotExist(err) {
					return lstart(at.Add(time.Hour)), true
				}
				return old(pid)
			}
			t.Cleanup(func() { ownership.StartTime = old })
		}, "its process changed during the close"},
		{"a signal that fails", func(t *testing.T, _ exitWordRig) {
			old := platform.PIDKillerFor
			platform.PIDKillerFor = func() platform.PIDKiller {
				return platform.PIDKiller{
					Command: func(int) string { return "" },
					Kill:    func(int) error { return errors.New("operation not permitted") },
				}
			}
			t.Cleanup(func() { platform.PIDKillerFor = old })
		}, "the signal failed: operation not permitted"},
		{"an agent that was ended", func(*testing.T, exitWordRig) {}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newExitWordRig(t)
			n := newNoticeServer(t)
			r.pushTo(t, n)
			tc.setup(t, r)
			r.send("exit")
			if r.sessionKept(t) || len(r.wa.left) != 1 {
				t.Fatalf("kept %v left %v sent %q", r.sessionKept(t), r.wa.left, r.wa.sentLines())
			}
			got := n.got()
			if tc.push == "" {
				if len(got) != 0 {
					t.Fatalf("pushes %+v after an ended agent", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0].body, "keeps running: "+tc.push) || !strings.Contains(got[0].body, "closed") {
				t.Fatalf("pushes %+v, want one that says the agent keeps running: %s", got, tc.push)
			}
		})
	}
}

// With a bound Announcement the close parks the group, so the outcome is told in the Announcement.
func TestExitInAWorkspaceTellsTheAnnouncement(t *testing.T) {
	s, wa, dir, ws := announcementRig(t)
	serveTest(t, s, dir)
	s.background = func(f func()) { f() }
	r := newExitWordRig(t)
	d := filepath.Join(dir, "sessions", "1")
	for _, name := range []string{"harness", "harness-id", "harness-pid", "pane"} {
		data, err := os.ReadFile(filepath.Join(r.dir, "sessions", "1", name))
		if err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, name), string(data))
	}
	killed := r.killed
	nameSession(t, dir, 1, "okeanos")
	// WhatsApp knows the worker group sits in the workspace's community, so the close can park it.
	if wa.facts == nil {
		wa.facts = map[string]wsops.GroupFacts{}
	}
	wa.facts[ws.Groups[0]] = wsops.GroupFacts{Parent: ws.Community}
	s.onMessage(wire.InMsg{Chat: ws.Groups[0], ID: "x", Text: "exit"})
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatalf("the session stayed: %v; sent %q", err, wa.sentLines())
	}
	if !slices.Equal(*killed, []int{9800002}) {
		t.Fatalf("killed %v", *killed)
	}
	lines := wa.sentLines()
	last := lines[len(lines)-1]
	if !strings.Contains(last, ws.Announcement) || !strings.Contains(last, "#1 okeanos closed") || !strings.Contains(last, "claude --resume old") {
		t.Fatalf("sent %q", lines)
	}
	if got := parkedIDs(t, dir); len(got) != 1 || got[0] != ws.Groups[0] || len(wa.left) != 0 || len(wa.deleted) != 0 {
		t.Fatalf("parked %v left %v deleted %v, want the worker group parked", got, wa.left, wa.deleted)
	}
}

// close ends the session like exit, but never the agent, even one walkie could prove idle.
func TestCloseClosesAnIdleSessionAndKeepsItsAgent(t *testing.T) {
	for _, word := range []string{"close", "/close", "CLOSE"} {
		t.Run(word, func(t *testing.T) {
			r := newExitWordRig(t)
			r.send(word)
			if r.sessionKept(t) {
				t.Fatalf("the session stayed; sent %q", r.wa.sentLines())
			}
			if len(*r.killed) != 0 {
				t.Fatalf("killed %v, want the agent left running", *r.killed)
			}
			if !r.said("Closing session #1") || !r.said("keeps running in its terminal") {
				t.Fatalf("replies %q", r.wa.sentLines())
			}
			if got := readQueue(t, r.dir, 1); len(got) != 0 {
				t.Fatalf("close reached the agent: %+v", got)
			}
		})
	}
}

func TestCloseRefusesAndChangesNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(r exitWordRig)
		says  string
	}{
		{"open work", func(r exitWordRig) { r.send("fix the tests") }, "close: the agent is still working. Send /close again when it is done."},
		{"a draft on screen", func(r exitWordRig) { r.screen = claudeScreen(claudeDone, "❯ half a thought") },
			"close: the agent's terminal is not ready (text after the prompt). Send /close again when it is."},
		{"an active hold", func(r exitWordRig) { r.send("hold") }, "Send or cancel the held messages before changing the session."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newExitWordRig(t)
			tc.setup(r)
			r.send("/close")
			if !r.sessionKept(t) || len(*r.killed) != 0 || len(r.wa.left) != 0 {
				t.Fatalf("kept %v killed %v left %v", r.sessionKept(t), *r.killed, r.wa.left)
			}
			if !r.said(tc.says) {
				t.Fatalf("replies %q, want %q", r.wa.sentLines(), tc.says)
			}
		})
	}
}

// stop pauses the session like walkie stop: the group, the number and the agent all stay.
func TestStopPausesAnIdleSession(t *testing.T) {
	for _, word := range []string{"stop", "/stop", "STOP"} {
		t.Run(word, func(t *testing.T) {
			r := newExitWordRig(t)
			r.send(word)
			if _, err := os.Stat(filepath.Join(r.dir, "sessions", "1", "stop")); err != nil {
				t.Fatalf("no pause mark: %v; sent %q", err, r.wa.sentLines())
			}
			if !r.sessionKept(t) || len(*r.killed) != 0 || len(r.wa.left) != 0 {
				t.Fatalf("kept %v killed %v left %v", r.sessionKept(t), *r.killed, r.wa.left)
			}
			// A session with no name file keeps the name its group already has.
			if !r.said("Session 1 paused. Send /resume here to continue.") {
				t.Fatalf("replies %q", r.wa.sentLines())
			}
			if got := readQueue(t, r.dir, 1); len(got) != 0 {
				t.Fatalf("stop reached the agent: %+v", got)
			}
		})
	}
}

func TestStopRefusesAndChangesNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(r exitWordRig)
		says  string
	}{
		{"an active hold", func(r exitWordRig) { r.send("hold") }, "Send or cancel the held messages before changing the session."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newExitWordRig(t)
			tc.setup(r)
			r.send("stop")
			if _, err := os.Stat(filepath.Join(r.dir, "sessions", "1", "stop")); err == nil {
				t.Fatal("the session was paused")
			}
			if !r.said(tc.says) {
				t.Fatalf("replies %q, want %q", r.wa.sentLines(), tc.says)
			}
		})
	}
}

// A stop sent while the agent works most likely asks the agent to stop, so it reaches the agent
// as an order and nothing pauses. That holds for open work and for a turn seen on screen.
func TestStopWhileTheAgentWorksReachesTheAgent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(r exitWordRig)
	}{
		{"open work", func(r exitWordRig) { r.send("fix the tests") }},
		// An open order alone still sends stop on to the agent: the held exit is for exit and
		// close only.
		{"an open order", func(r exitWordRig) { r.openOrders(1) }},
		{"a running turn", func(r exitWordRig) {
			r.screen = claudeScreen([]string{"✽ Bootstrapping… (11s · ↓ 589 tokens)"}, reset+grey+"❯ "+reset)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newExitWordRig(t)
			tc.setup(r)
			r.send("stop")
			if _, err := os.Stat(filepath.Join(r.dir, "sessions", "1", "stop")); err == nil {
				t.Fatal("the session was paused")
			}
			q := readQueue(t, r.dir, 1)
			if len(q) == 0 || q[len(q)-1].Text != "stop" {
				t.Fatalf("queue %+v, want the stop as the last order", q)
			}
			if r.said("paused") || r.said("still working") {
				t.Fatalf("replies %q", r.wa.sentLines())
			}
		})
	}
}
