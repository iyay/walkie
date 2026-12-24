package app

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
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
		{name: "slash start with the native word for the desktop app", text: "/start claude native", launch: phonestart.GroupChoice{Harness: "Claude Code", Terminal: harnesskit.NativeTerminal}},
		{name: "slash start with an app the harness does not have", text: "/start omp app", refused: true, why: `walkie cannot use "app" here.`},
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
			made, asks := len(wa.madeNames), 0
			s.wa = inviteLinks{fakeWA: wa, calls: &asks}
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
			// The parked group itself is taken, so nothing asks for a link or makes a group.
			if asks != 0 || len(wa.madeNames) != made {
				t.Fatalf("%d link asks, %d groups made, want none", asks, len(wa.madeNames)-made)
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
