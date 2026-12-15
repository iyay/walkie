package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/lifecycle"
	"walkie/internal/parking"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// startLaunch is one launch the rig caught instead of starting an agent.
type startLaunch struct {
	p chatgroups.PendingGroup
	c phonestart.GroupChoice
}

// startRig is a ready workspace with a parked group, a worker session in its own group and a
// dispatcher that holds the Announcement. Launches are caught, so no agent starts.
func startRig(t *testing.T) (*server, *fakeWA, workspaces.Workspace, string, string, *[]startLaunch) {
	t.Helper()
	s, wa, w, parked := workerTakeRig(t)
	s.background = func(f func()) { f() }
	var launched []startLaunch
	s.adoptLaunch = func(p chatgroups.PendingGroup, c phonestart.GroupChoice) {
		launched = append(launched, startLaunch{p, c})
	}
	old := platform.LookProgram
	platform.LookProgram = func(name string) (string, error) { return "/bin/" + name, nil }
	t.Cleanup(func() { platform.LookProgram = old })
	if err := terminals.SaveRexServer(s.dir, terminals.RexServer{Socket: "unix:///x", Program: "/opt/rex"}); err != nil {
		t.Fatal(err)
	}
	// The dispatcher keeps the Announcement as its own group, so the Announcement is read.
	if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(s.dir, 2), "group"), w.Announcement+"\n"); err != nil {
		t.Fatal(err)
	}
	w, err := workspaces.Update(s.dir, w.ID, func(cur *workspaces.Workspace) { cur.Dispatcher, cur.Backend = "Codex", "tmux" })
	if err != nil {
		t.Fatal(err)
	}
	chat := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(s.dir, 1), "group"))
	return s, wa, w, parked, chat, &launched
}

// textsTo lists the texts the fake sent to one chat, and then the ones that wait in its outbox
// for a send slot: both are answers the chat gets.
func textsTo(t *testing.T, s *server, wa *fakeWA, chat string) []string {
	t.Helper()
	var out []string
	for _, line := range wa.sentLines() {
		if text, ok := strings.CutPrefix(line, "text "+chat+" "); ok {
			out = append(out, text)
		}
	}
	return append(out, announcementNotices(t, s, chat)...)
}

func TestStartWordWithAHarnessAndATerminalLaunches(t *testing.T) {
	s, wa, w, parked, chat, launched := startRig(t)
	made := len(wa.madeNames)
	s.onMessage(wire.InMsg{Chat: chat, ID: "S1", Text: "/start codex tmux"})
	if len(*launched) != 1 || (*launched)[0].c != (phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"}) {
		t.Fatalf("launched %+v, want one Codex tmux launch", *launched)
	}
	p := (*launched)[0].p
	if p.Group != parked || p.Workspace != w.ID || p.Launch == "" {
		t.Fatalf("launch %+v, want the parked group %s with a launch token", p, parked)
	}
	if len(wa.madeNames) != made {
		t.Fatalf("a group was made while one was parked")
	}
	if got := readQueue(t, s.dir, 1); len(got) != 0 {
		t.Fatalf("/start reached the agent as an order: %+v", got)
	}
	// The pending record holds the group now, so the claim and the parked entry are both gone.
	if len(claimIDs(t, s.dir)) != 0 || len(parkedIDs(t, s.dir)) != 0 {
		t.Fatalf("claims %v parked %v, want both empty", claimIDs(t, s.dir), parkedIDs(t, s.dir))
	}
	// The answer goes out once the agent binds, since only then is the session name known.
	name := "#3 " + chatgroups.SessionWords[0]
	if r := s.handle(wire.Request{Cmd: "adoptgroup", To: parked, Name: name, Parts: map[string]string{"launch": p.Launch}}); !r.OK {
		t.Fatalf("adopt: %+v", r)
	}
	if got := textsTo(t, s, wa, chat); len(got) != 1 || !strings.Contains(got[0], name) {
		t.Fatalf("sent to the chat %q, want one answer naming %s", got, name)
	}
}

// An agent may bind its /start group long after 10 minutes, as when its terminal waits on a
// prompt. The pending record holds the group all that time: the sweep and prune leave it alone,
// and the late session gets its orders.
func TestStartWordGroupBoundAfterTenMinutesIsNeverSwept(t *testing.T) {
	s, wa, w, parked, chat, launched := startRig(t)
	base := time.Now()
	oldNow := platform.LeaseNow
	platform.LeaseNow = func() time.Time { return base }
	t.Cleanup(func() { platform.LeaseNow = oldNow })
	s.onMessage(wire.InMsg{Chat: chat, ID: "S1", Text: "/start codex tmux"})
	if len(*launched) != 1 {
		t.Fatalf("launched %+v, want one launch", *launched)
	}
	p := (*launched)[0].p
	platform.LeaseNow = func() time.Time { return base.Add(11 * time.Minute) }
	var out strings.Builder
	if err := wsops.SweepStrandedGroups(s.dir, w.ID, &out); err != nil {
		t.Fatal(err)
	}
	if cur, err := workspaces.LoadIn(s.dir, w.ID); err != nil || !slices.Contains(cur.Groups, parked) || len(orphanIDs(s.dir)) != 0 {
		t.Fatalf("after the sweep: groups %v orphans %v (%v), output %q", cur.Groups, orphanIDs(s.dir), err, out.String())
	}
	d := statedir.SessionDir(s.dir, 3)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{workspaces.File: w.ID, "group": parked} {
		if err := statedir.WriteFile(filepath.Join(d, name), value+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	clienv.TouchSeen(d)
	if r := s.handle(wire.Request{Cmd: "adoptgroup", To: parked, Name: "#3 " + chatgroups.SessionWords[0], Parts: map[string]string{"launch": p.Launch}}); !r.OK {
		t.Fatalf("adopt: %+v", r)
	}
	s.onMessage(wire.InMsg{Chat: parked, ID: "M1", Text: "please run the tests"})
	if got := readQueue(t, s.dir, 3); len(got) != 1 {
		t.Fatalf("orders queued for the late session: %+v, want one", got)
	}
	serveTest(t, s, s.dir)
	c := newCLI(s.dir)
	var pout strings.Builder
	c.Out = &pout
	if rc := lifecycle.PruneLeftovers(&c.Env, context.Background()); rc != 0 || len(wa.left) != 0 {
		t.Fatalf("prune leftovers: exit %d, left %v, output %q", rc, wa.left, pout.String())
	}
}

// Every way a message can be the command, and every way it stays an order.
func TestStartWordReadsOnlyLaunchWords(t *testing.T) {
	long := strings.Repeat("a", 300)
	rows := []struct {
		name, text string
		// launch is the choice that must start, or zero for none.
		launch phonestart.GroupChoice
		tuning harnesskit.LaunchTuning
		// order says the text goes to the agent; refused says the chat gets the refusal.
		order, refused bool
		// why is the reason the refusal starts with, for a word walkie cannot use.
		why string
	}{
		// A start that leaves out the harness or the terminal asks for both and takes no group.
		{name: "bare start", text: "start", refused: true},
		{name: "bare slash start", text: "/start", refused: true},
		{name: "slash start with a harness only", text: "/start claude", refused: true},
		{name: "slash start with a terminal only", text: "/start rex", refused: true},
		{name: "slash start with a model and an effort only", text: "/start opus high", refused: true},
		{name: "mixed case and a trailing newline", text: "/START Claude REX opus High\n", launch: phonestart.GroupChoice{Harness: "Claude Code", Terminal: "rex"}, tuning: harnesskit.LaunchTuning{Model: "opus", Effort: "high"}},
		{name: "slash start with a harness, a terminal, a model and an effort", text: "/start claude rex opus high", launch: phonestart.GroupChoice{Harness: "Claude Code", Terminal: "rex"}, tuning: harnesskit.LaunchTuning{Model: "opus", Effort: "high"}},
		{name: "slash start with the desktop app", text: "/start codex app", launch: phonestart.GroupChoice{Harness: "Codex", Terminal: harnesskit.NativeTerminal}},
		// Every word is a launch word, so this is the command, and it asks rather than going to the agent.
		{name: "start with a harness", text: "start claude", refused: true},
		{name: "start with a harness, a terminal and an effort", text: "start codex rex high", launch: phonestart.GroupChoice{Harness: "Codex", Terminal: "rex"}, tuning: harnesskit.LaunchTuning{Effort: "high"}},
		{name: "start with a terminal only", text: "start rex", refused: true},
		// Without the slash, a model or an effort alone is not enough: it reads like an order.
		{name: "start with a model word only", text: "start opus", order: true},
		{name: "start with an effort only", text: "start high", order: true},
		{name: "start with a model and an effort", text: "start opus high", order: true},
		{name: "start with an ordinary word", text: "start testing", order: true},
		{name: "start with a harness and an ordinary word", text: "start claude the build", order: true},
		{name: "slash start with a model word only", text: "/start opus", refused: true},
		{name: "slash start with an effort only", text: "/start high", refused: true},
		{name: "start the build", text: "start the build", order: true},
		{name: "start with a 300 character word", text: "start " + long, order: true},
		// The reason names the word, cut short when it is long.
		{name: "slash start with a 300 character word", text: "/start " + long, refused: true, why: `walkie cannot use "` + brief.HeadTail(long, 40) + `" here.`},
		{name: "slash start with a shell-shaped model", text: "/start claude rex $(touch)", refused: true, why: `walkie cannot use "$(touch)" here.`},
		{name: "a longer first word", text: "/started claude rex", order: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			s, wa, w, parked, chat, launched := startRig(t)
			s.onMessage(wire.InMsg{Chat: chat, ID: "S1", Text: row.text})
			queued := len(readQueue(t, s.dir, 1)) != 0
			if queued != row.order {
				t.Fatalf("queued %v, want %v", queued, row.order)
			}
			if row.launch == (phonestart.GroupChoice{}) {
				if len(*launched) != 0 || !slices.Equal(parkedIDs(t, s.dir), []string{parked}) {
					t.Fatalf("launched %+v parked %v, want no launch and the group still parked", *launched, parkedIDs(t, s.dir))
				}
			} else {
				if len(*launched) != 1 || (*launched)[0].c != row.launch {
					t.Fatalf("launched %+v, want %+v", *launched, row.launch)
				}
				if p, err := chatgroups.LoadPendingGroup(s.dir, parked); err != nil || (harnesskit.LaunchTuning{Model: p.Model, Effort: p.Effort}) != row.tuning {
					t.Fatalf("pending %+v %v, want tuning %+v", p, err, row.tuning)
				}
			}
			got := textsTo(t, s, wa, chat)
			if row.refused {
				harnesses, _ := phonestart.HarnessChoices(s.dir)
				terminals := phonestart.TerminalChoices(s.dir)
				want := phonestart.ChoiceQuestion(harnesses, terminals, phonestart.SuggestedChoice(w, harnesses, terminals), row.why)
				if len(got) != 1 || got[0] != want {
					t.Fatalf("sent %q, want the phone-group refusal %q", got, want)
				}
			} else if len(got) != 0 {
				t.Fatalf("sent %q, want nothing yet", got)
			}
		})
	}
}

// The Announcement reads /start while a dispatcher holds it, and answers there.
func TestStartWordInTheAnnouncement(t *testing.T) {
	s, _, w, parked, _, launched := startRig(t)
	s.onMessage(wire.InMsg{Chat: w.Announcement, ID: "S1", Text: "/start codex tmux"})
	if len(*launched) != 1 || (*launched)[0].p.Group != parked || (*launched)[0].p.From != w.Announcement {
		t.Fatalf("launched %+v, want the parked group answered in the Announcement", *launched)
	}
	if got := readQueue(t, s.dir, 2); len(got) != 0 {
		t.Fatalf("/start reached the dispatcher: %+v", got)
	}
}

// An Announcement with no bound dispatcher is not read at all, so /start there does nothing.
func TestStartWordInAnUnboundAnnouncementIsNotRead(t *testing.T) {
	s, wa, w, parked, _, launched := startRig(t)
	if _, err := workspaces.Update(s.dir, w.ID, func(cur *workspaces.Workspace) {
		cur.Dispatcher, cur.Backend, cur.DispatcherSession = statedir.NoDispatcher, "", 0
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(statedir.SessionDir(s.dir, 2), "role")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(statedir.SessionDir(s.dir, 2), "group")); err != nil {
		t.Fatal(err)
	}
	sent := len(wa.sentLines())
	s.onMessage(wire.InMsg{Chat: w.Announcement, ID: "S1", Text: "/start"})
	if len(*launched) != 0 || len(wa.sentLines()) != sent || !slices.Equal(parkedIDs(t, s.dir), []string{parked}) {
		t.Fatalf("launched %+v sent %q", *launched, wa.sentLines())
	}
}

// A workspace that suggests no terminal no longer matters to /start: the words name both, so a
// bare /start gets the launch message, and a full one launches.
func TestStartWordInAWorkspaceWithNoSuggestedTerminal(t *testing.T) {
	s, wa, w, parked, chat, launched := startRig(t)
	w, err := workspaces.Update(s.dir, w.ID, func(cur *workspaces.Workspace) { cur.Backend = "" })
	if err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: chat, ID: "S1", Text: "/start"})
	got := textsTo(t, s, wa, chat)
	harnesses, _ := phonestart.HarnessChoices(s.dir)
	terminals := phonestart.TerminalChoices(s.dir)
	want := phonestart.ChoiceQuestion(harnesses, terminals, phonestart.SuggestedChoice(w, harnesses, terminals), "")
	if len(*launched) != 0 || len(got) != 1 || got[0] != want {
		t.Fatalf("launched %+v sent %q, want the launch message %q", *launched, got, want)
	}
	if !slices.Equal(parkedIDs(t, s.dir), []string{parked}) {
		t.Fatalf("a group was taken by a /start with no harness or terminal")
	}
	s.onMessage(wire.InMsg{Chat: chat, ID: "S2", Text: "/start codex tmux"})
	if len(*launched) != 1 || (*launched)[0].c != (phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"}) {
		t.Fatalf("launched %+v", *launched)
	}
}

// A machine with no terminal backend, no harness, or neither answers /start with the refusal,
// whatever words follow, and never crashes the daemon.
func TestStartWordWithNoTerminalOrNoHarnessAnswersTheRefusal(t *testing.T) {
	setups := []struct {
		name                     string
		noTerminal, noHarnessSet bool
	}{
		{name: "no terminal backend", noTerminal: true},
		{name: "no harness", noHarnessSet: true},
		{name: "neither", noTerminal: true, noHarnessSet: true},
	}
	texts := []string{"/start", "/start claude tmux", "/start claude app high", "/start opus", "start"}
	for _, setup := range setups {
		for _, text := range texts {
			t.Run(setup.name+"/"+text, func(t *testing.T) {
				s, wa, _, parked, chat, launched := startRig(t)
				if setup.noTerminal {
					platform.LookProgram = func(string) (string, error) { return "", os.ErrNotExist }
					if err := os.Remove(terminals.RexServerPath(s.dir)); err != nil {
						t.Fatal(err)
					}
				}
				if setup.noHarnessSet {
					old := launcher.BuiltInLaunch
					launcher.BuiltInLaunch = map[string][]string{}
					t.Cleanup(func() { launcher.BuiltInLaunch = old })
				}
				harnesses, err := phonestart.HarnessChoices(s.dir)
				if err != nil {
					t.Fatal(err)
				}
				terminals := phonestart.TerminalChoices(s.dir)
				if (len(terminals) == 0) != setup.noTerminal || (len(harnesses) == 0) != setup.noHarnessSet {
					t.Fatalf("rig: harnesses %v terminals %v", harnesses, terminals)
				}
				s.onMessage(wire.InMsg{Chat: chat, ID: "S1", Text: text})
				got := textsTo(t, s, wa, chat)
				if want := phonestart.NothingToLaunch(harnesses, terminals); len(got) != 1 || got[0] != want {
					t.Fatalf("sent %q, want the refusal %q", got, want)
				}
				if len(*launched) != 0 || len(readQueue(t, s.dir, 1)) != 0 {
					t.Fatalf("launched %+v queued %v, want neither", *launched, readQueue(t, s.dir, 1))
				}
				if !slices.Equal(parkedIDs(t, s.dir), []string{parked}) {
					t.Fatalf("parked %v, want the group still parked", parkedIDs(t, s.dir))
				}
			})
		}
	}
}

// A create refusal reaches the chat where /start was typed, and nothing launches. The only
// parked group is in another workspace's community, so the start must create, and the
// running cooldown refuses that create.
func TestStartWordAnswersTheRefusal(t *testing.T) {
	s, wa, _, parked, chat, launched := startRig(t)
	saveOtherWorkspace(t, s.dir)
	moveGroup(wa, parked, otherCommunity)
	blockCreates(t, s)
	s.onMessage(wire.InMsg{Chat: chat, ID: "S1", Text: "/start codex tmux"})
	got := textsTo(t, s, wa, chat)
	if len(*launched) != 0 || len(got) != 1 || !strings.Contains(got[0], "blocked until") {
		t.Fatalf("launched %+v sent %q, want the refusal", *launched, got)
	}
	if !slices.Equal(parkedIDs(t, s.dir), []string{parked}) {
		t.Fatalf("parked %v, want the group still parked", parkedIDs(t, s.dir))
	}
}

// olderParked is a parked entry of the rig's community that waits longer than the rig's own
// group, so a take by age would pick it and a take by id must not.
const olderParked = "120363000000000399@g.us"

// parkedStartRig is startRig with a second, older parked group in the same community.
func parkedStartRig(t *testing.T) (*server, *fakeWA, workspaces.Workspace, string, *[]startLaunch) {
	t.Helper()
	s, wa, w, parked, _, launched := startRig(t)
	parkAt(t, s.dir, olderParked, w.Community, time.Now().Add(-time.Hour))
	wa.mu.Lock()
	wa.sent = nil
	wa.mu.Unlock()
	return s, wa, w, parked, launched
}

// wantStillParked checks a start that did not happen: no launch, both groups parked, no
// claim left and no pending record.
func wantStillParked(t *testing.T, s *server, parked string, launched *[]startLaunch) {
	t.Helper()
	if len(*launched) != 0 {
		t.Fatalf("launched %+v, want none", *launched)
	}
	if got := parkedIDs(t, s.dir); !slices.Contains(got, parked) || !slices.Contains(got, olderParked) {
		t.Fatalf("parked %v, want both groups still parked", got)
	}
	if got := claimIDs(t, s.dir); len(got) != 0 {
		t.Fatalf("claims %v, want none", got)
	}
	if _, err := chatgroups.LoadPendingGroup(s.dir, parked); err == nil {
		t.Fatal("a pending record holds the group")
	}
}

// Every message typed in a parked group, and what it does. Only the owner's /start, read by
// the same rule as in a session group, starts a session there; a refused word gets the
// refusal; anything else is dropped with no answer.
func TestStartInAParkedGroupReadsOnlyTheCommand(t *testing.T) {
	long := strings.Repeat("a", 300)
	rows := []struct {
		name, text string
		// quoted is the message a swipe-reply quotes, or empty for a plain message.
		quoted  string
		other   bool
		launch  phonestart.GroupChoice
		tuning  harnesskit.LaunchTuning
		refused bool
		// why is the reason the refusal starts with, for a word walkie cannot use.
		why string
	}{
		// A start that leaves out the harness or the terminal asks for both, and the group stays parked.
		{name: "slash start", text: "/start", refused: true},
		{name: "slash start with a harness and a terminal", text: "/start codex tmux", launch: phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"}},
		// The unarchive note asks for /start, so a swipe-reply of it is the command too.
		{name: "swipe-reply of start", text: "start", quoted: parkedUnarchiveQuestion, refused: true},
		{name: "swipe-reply of slash start", text: "/start codex tmux", quoted: "an older line", launch: phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"}},
		{name: "swipe-reply of start with launch words", text: "start claude rex opus", quoted: parkedUnarchiveQuestion, launch: phonestart.GroupChoice{Harness: "Claude Code", Terminal: "rex"}, tuning: harnesskit.LaunchTuning{Model: "opus"}},
		{name: "swipe-reply of start the build", text: "start the build", quoted: parkedUnarchiveQuestion},
		{name: "swipe-reply of slash start from another sender", text: "/start", quoted: parkedUnarchiveQuestion, other: true},
		{name: "bare start", text: "start", refused: true},
		{name: "mixed case and a trailing newline", text: "/START Claude REX opus High\n", launch: phonestart.GroupChoice{Harness: "Claude Code", Terminal: "rex"}, tuning: harnesskit.LaunchTuning{Model: "opus", Effort: "high"}},
		{name: "start with a harness", text: "start claude", refused: true},
		{name: "start the build", text: "start the build"},
		{name: "start with a model word only", text: "start opus"},
		{name: "start with a harness and an ordinary word", text: "start claude the build"},
		{name: "start with a 300 character word", text: "start " + long},
		{name: "any other text", text: "hello there"},
		{name: "slash start with a 300 character word", text: "/start " + long, refused: true, why: `walkie cannot use "` + brief.HeadTail(long, 40) + `" here.`},
		{name: "slash start with shell characters", text: "/start claude rex $(touch x); rm", refused: true, why: `walkie cannot use "$(touch" here.`},
		{name: "slash start from another sender", text: "/start", other: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			s, wa, w, parked, launched := parkedStartRig(t)
			s.onMessage(wire.InMsg{Chat: parked, ID: "S1", Text: row.text, Quoted: row.quoted, Other: row.other})
			got := textsTo(t, s, wa, parked)
			if row.launch == (phonestart.GroupChoice{}) {
				wantStillParked(t, s, parked, launched)
				var want []string
				if row.refused {
					harnesses, _ := phonestart.HarnessChoices(s.dir)
					terminals := phonestart.TerminalChoices(s.dir)
					want = []string{phonestart.ChoiceQuestion(harnesses, terminals, phonestart.SuggestedChoice(w, harnesses, terminals), row.why)}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("sent %q, want %q", got, want)
				}
				return
			}
			if len(*launched) != 1 || (*launched)[0].c != row.launch {
				t.Fatalf("launched %+v, want %+v", *launched, row.launch)
			}
			p := (*launched)[0].p
			if p.Group != parked || p.From != parked || p.Workspace != w.ID || (harnesskit.LaunchTuning{Model: p.Model, Effort: p.Effort}) != row.tuning {
				t.Fatalf("launch %+v, want group %s answered there with tuning %+v", p, parked, row.tuning)
			}
			if !slices.Equal(parkedIDs(t, s.dir), []string{olderParked}) || len(claimIDs(t, s.dir)) != 0 {
				t.Fatalf("parked %v claims %v, want only the older group parked and no claim", parkedIDs(t, s.dir), claimIDs(t, s.dir))
			}
			if len(got) != 0 {
				t.Fatalf("sent %q before the agent bound", got)
			}
		})
	}
}

// factsCountWA counts the times WhatsApp is asked about a group, so a test can tell that a
// message was dropped before WhatsApp heard of it.
type factsCountWA struct {
	*fakeWA
	asked atomic.Int32
}

func (f *factsCountWA) GroupFacts(ctx context.Context, jid string) (wsops.GroupFacts, error) {
	f.asked.Add(1)
	return f.fakeWA.GroupFacts(ctx, jid)
}

// A bare start with ordinary words is an order, not the command. In a parked group it is
// dropped before WhatsApp is asked, before the entry is written and before a slot is taken,
// even when the group is in no workspace community or WhatsApp cannot answer.
func TestStartInAParkedGroupDropsAnOrderBeforeAskingWhatsApp(t *testing.T) {
	texts := []string{"start claude the build", "start rex the logs", "start codex rex fix it"}
	places := []struct {
		name  string
		setup func(wa *fakeWA, parked string)
	}{
		{name: "in no workspace community", setup: func(wa *fakeWA, parked string) { moveGroup(wa, parked, otherCommunity) }},
		{name: "while WhatsApp cannot be asked", setup: func(wa *fakeWA, _ string) { wa.factsErr = errors.New("timed out") }},
	}
	for _, place := range places {
		for _, text := range texts {
			t.Run(place.name+"/"+text, func(t *testing.T) {
				s, wa, _, parked, launched := parkedStartRig(t)
				place.setup(wa, parked)
				counted := &factsCountWA{fakeWA: wa}
				s.wa = counted
				before := parkedEntry(t, s.dir, parked)
				// The rig's own park took a slot, so the count before is what must stay.
				s.mu.Lock()
				hourBefore, groupBefore := s.limit.Used(time.Now(), parked)
				s.mu.Unlock()
				s.onMessage(wire.InMsg{Chat: parked, ID: "S1", Text: text})
				wantStillParked(t, s, parked, launched)
				if got := textsTo(t, s, wa, parked); len(got) != 0 {
					t.Fatalf("sent %q, want nothing", got)
				}
				if n := counted.asked.Load(); n != 0 {
					t.Fatalf("WhatsApp was asked %d times about the group, want never", n)
				}
				if after := parkedEntry(t, s.dir, parked); after != before {
					t.Fatalf("the entry became %+v, want %+v as before", after, before)
				}
				s.mu.Lock()
				hour, inGroup := s.limit.Used(time.Now(), parked)
				s.mu.Unlock()
				if hour != hourBefore || inGroup != groupBefore {
					t.Fatalf("the limiter holds %d sends, %d to the group, want %d and %d as before", hour, inGroup, hourBefore, groupBefore)
				}
			})
		}
	}
}

// A swipe-reply of /start in a session group or an Announcement is still not the command:
// the rule there stays as it was.
func TestStartWordInASwipeReplyIsNotTheCommand(t *testing.T) {
	s, wa, w, parked, chat, launched := startRig(t)
	for _, to := range []string{chat, w.Announcement} {
		s.onMessage(wire.InMsg{Chat: to, ID: "S1", Text: "/start", Quoted: "an older line"})
		if got := textsTo(t, s, wa, to); len(got) != 0 {
			t.Fatalf("%s heard %q, want nothing", to, got)
		}
	}
	if len(*launched) != 0 || !slices.Equal(parkedIDs(t, s.dir), []string{parked}) {
		t.Fatalf("launched %+v parked %v, want no launch and the group still parked", *launched, parkedIDs(t, s.dir))
	}
}

// A /start in a parked group takes that very group with no link and no create, and the chat
// hears the session name when the agent binds.
func TestStartInAParkedGroupStartsTheSessionThere(t *testing.T) {
	s, wa, w, parked, launched := parkedStartRig(t)
	made := len(wa.madeNames)
	s.onMessage(wire.InMsg{Chat: parked, ID: "S1", Text: "/start codex tmux"})
	if len(*launched) != 1 {
		t.Fatalf("launched %+v, want one", *launched)
	}
	calls := fakeCalls(wa)
	if slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "link") }) || len(wa.madeNames) != made {
		t.Fatalf("calls %v made %d, want no link and no create", calls, len(wa.madeNames)-made)
	}
	if set, _, err := clienv.GroupsIn(s.dir); err != nil || !set[parked] {
		t.Fatalf("the group is not one of walkie's groups: %v", err)
	}
	if cur, err := workspaces.LoadIn(s.dir, w.ID); err != nil || !slices.Contains(cur.Groups, parked) {
		t.Fatalf("the workspace does not list the group: %v", err)
	}
	name := "#3 " + chatgroups.SessionWords[0]
	if r := s.handle(wire.Request{Cmd: "adoptgroup", To: parked, Name: name, Parts: map[string]string{"launch": (*launched)[0].p.Launch}}); !r.OK {
		t.Fatalf("adopt: %+v", r)
	}
	if got := textsTo(t, s, wa, parked); len(got) != 1 || !strings.Contains(got[0], name) {
		t.Fatalf("sent %q, want one answer naming %s", got, name)
	}
}

// Each reason a /start in a parked group cannot start gets one line there, and the group
// stays parked with no claim.
func TestStartInAParkedGroupThatCannotStart(t *testing.T) {
	rows := []struct {
		name  string
		setup func(t *testing.T, s *server, wa *fakeWA, w workspaces.Workspace, parked string)
		want  func(s *server, w workspaces.Workspace) string
	}{
		{name: "the group is in no community of a walkie workspace",
			setup: func(_ *testing.T, _ *server, wa *fakeWA, _ workspaces.Workspace, parked string) {
				moveGroup(wa, parked, otherCommunity)
			},
			want: func(*server, workspaces.Workspace) string { return phonestart.ParkedStartNoWorkspace }},
		{name: "a session folder still names the group",
			setup: func(t *testing.T, s *server, _ *fakeWA, _ workspaces.Workspace, parked string) {
				writeSessionGroup(t, s.dir, 9, parked)
			},
			want: func(*server, workspaces.Workspace) string { return parkedStartHeld }},
		{name: "WhatsApp cannot be asked",
			setup: func(_ *testing.T, _ *server, wa *fakeWA, _ workspaces.Workspace, _ string) {
				wa.factsErr = errors.New("timed out")
			},
			want: func(*server, workspaces.Workspace) string { return phonestart.ParkedStartNotAsked + ": timed out" }},
		{name: "the machine has no harness to launch",
			setup: func(t *testing.T, _ *server, _ *fakeWA, _ workspaces.Workspace, _ string) {
				old := launcher.BuiltInLaunch
				launcher.BuiltInLaunch = map[string][]string{}
				t.Cleanup(func() { launcher.BuiltInLaunch = old })
			},
			want: func(s *server, _ workspaces.Workspace) string {
				harnesses, _ := phonestart.HarnessChoices(s.dir)
				return phonestart.NothingToLaunch(harnesses, phonestart.TerminalChoices(s.dir))
			}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			s, wa, w, parked, launched := parkedStartRig(t)
			row.setup(t, s, wa, w, parked)
			s.onMessage(wire.InMsg{Chat: parked, ID: "S1", Text: "/start codex tmux"})
			wantStillParked(t, s, parked, launched)
			if got, want := textsTo(t, s, wa, parked), row.want(s, w); len(got) != 1 || got[0] != want {
				t.Fatalf("sent %q, want %q", got, want)
			}
		})
	}
}

// A group that moved on the phone gets its new community written into its entry, the way the
// refresh writes it, so the next take reads the truth.
func TestStartInAParkedGroupWritesTheCommunityWhatsAppSays(t *testing.T) {
	s, wa, _, parked, _ := parkedStartRig(t)
	moveGroup(wa, parked, otherCommunity)
	s.onMessage(wire.InMsg{Chat: parked, ID: "S1", Text: "/start codex tmux"})
	if got := parkedEntry(t, s.dir, parked).Community; got != otherCommunity {
		t.Fatalf("the entry records %q, want %q", got, otherCommunity)
	}
}

// A group a start has claimed is about to be a session, so a /start there is dropped.
func TestStartInAClaimedParkedGroupIsDropped(t *testing.T) {
	s, wa, _, parked, launched := parkedStartRig(t)
	claim := workspaces.ParkedClaim{ParkedGroup: parkedEntry(t, s.dir, parked), Claimed: time.Now()}
	if err := parking.SaveClaims(s.dir, []workspaces.ParkedClaim{claim}); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: parked, ID: "S1", Text: "/start codex tmux"})
	if got := textsTo(t, s, wa, parked); len(*launched) != 0 || len(got) != 0 {
		t.Fatalf("launched %+v sent %q, want nothing", *launched, got)
	}
	if got := claimIDs(t, s.dir); !slices.Equal(got, []string{parked}) {
		t.Fatalf("claims %v, want the first claim only", got)
	}
}
