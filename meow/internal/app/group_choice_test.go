package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/harnesskit"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// launchWords reads a text the way a /start reads the words after it: lower case, split on
// spaces, then phonestart.SortLaunchWords. It is a launch only when every word fits and both the harness
// and the terminal are named, the same test phonestart.StartChoice makes.
func launchWords(text string, harnesses, terminals []string) (phonestart.GroupChoice, harnesskit.LaunchTuning, bool) {
	c, t, bad := phonestart.SortLaunchWords(strings.Fields(strings.ToLower(text)), harnesses, terminals)
	if bad != "" || c.Harness == "" || c.Terminal == "" {
		return phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false
	}
	return c, t, true
}

func TestSortLaunchWords(t *testing.T) {
	harnesses := []string{"Claude Code", "Codex", "OMP"}
	terminals := []string{"rex", "tmux"}
	for _, tc := range []struct {
		text string
		want phonestart.GroupChoice
		ok   bool
	}{
		{"claude rex", phonestart.GroupChoice{Harness: "Claude Code", Terminal: "rex"}, true},
		{"REX Claude", phonestart.GroupChoice{Harness: "Claude Code", Terminal: "rex"}, true},
		{"  omp\n tmux ", phonestart.GroupChoice{Harness: "OMP", Terminal: "tmux"}, true},
		// ok no longer launches the suggested pair: it names neither a harness nor a terminal.
		{"ok", phonestart.GroupChoice{}, false},
		{"OK", phonestart.GroupChoice{}, false},
		{"", phonestart.GroupChoice{}, false},
		{"claude", phonestart.GroupChoice{}, false},
		{"claude rex tmux", phonestart.GroupChoice{}, false},
		{"rex tmux", phonestart.GroupChoice{}, false},
		{"claude omp", phonestart.GroupChoice{}, false},
		{"pi rex", phonestart.GroupChoice{}, false},
		{"claude herdr", phonestart.GroupChoice{}, false},
		{"claude; rm", phonestart.GroupChoice{}, false},
		{"$(claude) rex", phonestart.GroupChoice{}, false},
		{"クロード rex", phonestart.GroupChoice{}, false},
	} {
		got, tuning, ok := launchWords(tc.text, harnesses, terminals)
		if ok != tc.ok || got != tc.want || tuning != (harnesskit.LaunchTuning{}) {
			t.Errorf("%q: %+v %+v %v", tc.text, got, tuning, ok)
		}
	}
}

func TestSortLaunchWordsReadsAModelAndAnEffort(t *testing.T) {
	harnesses := []string{"Claude Code", "Codex", "OMP", "pi"}
	terminals := []string{"rex", "tmux"}
	claudeRex := phonestart.GroupChoice{Harness: "Claude Code", Terminal: "rex"}
	long := strings.Repeat("a", 64)
	for _, tc := range []struct {
		text   string
		want   phonestart.GroupChoice
		tuning harnesskit.LaunchTuning
		ok     bool
	}{
		{"claude opus medium rex", claudeRex, harnesskit.LaunchTuning{Model: "opus", Effort: "medium"}, true},
		{"rex HIGH claude", claudeRex, harnesskit.LaunchTuning{Model: "", Effort: "high"}, true},
		{"opus claude rex", claudeRex, harnesskit.LaunchTuning{Model: "opus", Effort: ""}, true},
		{"medium rex opus claude", claudeRex, harnesskit.LaunchTuning{Model: "opus", Effort: "medium"}, true},
		{"codex gpt-5.2 xhigh tmux", phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"}, harnesskit.LaunchTuning{Model: "gpt-5.2", Effort: "xhigh"}, true},
		{"omp openai/gpt_5 auto rex", phonestart.GroupChoice{Harness: "OMP", Terminal: "rex"}, harnesskit.LaunchTuning{Model: "openai/gpt_5", Effort: "auto"}, true},
		// An effort word is never a model, even for a harness that does not take it.
		{"pi rex minimal", phonestart.GroupChoice{Harness: "pi", Terminal: "rex"}, harnesskit.LaunchTuning{Model: "", Effort: "minimal"}, true},
		{"claude rex off", claudeRex, harnesskit.LaunchTuning{Model: "", Effort: "off"}, true},
		{"claude rex none", claudeRex, harnesskit.LaunchTuning{Model: "", Effort: "none"}, true},
		{"claude rex " + long, claudeRex, harnesskit.LaunchTuning{Model: long, Effort: ""}, true},
		{"claude rex " + long + "a", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex opus sonnet", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex high low", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude codex rex high", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex tmux high", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude opus high", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"opus high rex", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude opus high rex tmux", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex opus high max", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex ok", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"ok high", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		// A harness word or a backend name that is not offered here is not a model.
		{"claude rex opencode", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex herdr", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex terminal", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex native", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		// A model word reaches a command line, so only the plain pattern passes.
		{"claude rex -opus", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex .opus", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex opus;rm", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex $opus", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex sonnet:high", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{`claude rex "opus"`, phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex op`us", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
		{"claude rex opüs", phonestart.GroupChoice{}, harnesskit.LaunchTuning{}, false},
	} {
		got, tuning, ok := launchWords(tc.text, harnesses, terminals)
		if ok != tc.ok || got != tc.want || tuning != tc.tuning {
			t.Errorf("%q: %+v %+v %v", tc.text, got, tuning, ok)
		}
	}
}

func TestUpperCaseModelWordsAreReadInLowerCase(t *testing.T) {
	_, tuning, ok := launchWords("Claude OPUS rex", []string{"Claude Code"}, []string{"rex"})
	if !ok || tuning.Model != "opus" {
		t.Fatalf("%+v %v", tuning, ok)
	}
}

// choiceRig records what would launch, so no test starts an agent.
func choiceRig(t *testing.T) (*server, *fakeWA, string, *[]phonestart.GroupChoice) {
	t.Helper()
	s, wa, dir, _ := adoptRig(t)
	var launched []phonestart.GroupChoice
	s.adoptLaunch = func(_ chatgroups.PendingGroup, c phonestart.GroupChoice) { launched = append(launched, c) }
	old := platform.LookProgram
	platform.LookProgram = func(name string) (string, error) { return "/bin/" + name, nil }
	t.Cleanup(func() { platform.LookProgram = old })
	if err := terminals.SaveRexServer(dir, terminals.RexServer{Socket: "unix:///x", Program: "/opt/rex"}); err != nil {
		t.Fatal(err)
	}
	return s, wa, dir, &launched
}

func TestQuestionOrDescriptionOnANewGroup(t *testing.T) {
	t.Run("a description on the event launches and asks nothing", func(t *testing.T) {
		s, wa, _, launched := choiceRig(t)
		j := groupEvent(s)
		j.Topic = "claude rex"
		s.onJoinedGroup(j)
		if !slices.Equal(*launched, []phonestart.GroupChoice{{Harness: "Claude Code", Terminal: "rex"}}) || len(wa.sent) != 0 {
			t.Fatalf("launched %v sent %q", *launched, wa.sent)
		}
	})
	t.Run("the query fills in what the event left out", func(t *testing.T) {
		s, wa, _, launched := choiceRig(t)
		wa.facts = map[string]wsops.GroupFacts{adoptGroup: {Topic: "codex tmux"}}
		s.onJoinedGroup(groupEvent(s))
		if !slices.Equal(*launched, []phonestart.GroupChoice{{Harness: "Codex", Terminal: "tmux"}}) {
			t.Fatalf("launched %v", *launched)
		}
	})
	t.Run("a failed query still asks", func(t *testing.T) {
		s, wa, _, launched := choiceRig(t)
		s.onJoinedGroup(groupEvent(s))
		if len(*launched) != 0 || len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "claude") {
			t.Fatalf("launched %v sent %q", *launched, wa.sent)
		}
	})
	t.Run("an invalid description asks", func(t *testing.T) {
		s, wa, _, launched := choiceRig(t)
		j := groupEvent(s)
		j.Topic = "our project notes"
		s.onJoinedGroup(j)
		if len(*launched) != 0 || len(wa.sent) != 1 {
			t.Fatalf("launched %v sent %q", *launched, wa.sent)
		}
	})
}

func TestTextInAPendingGroupIsAnAnswer(t *testing.T) {
	s, wa, dir, launched := choiceRig(t)
	s.onJoinedGroup(groupEvent(s))
	base := len(wa.sent)
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "what is this"})
	if len(*launched) != 0 || len(wa.sent) != base+1 {
		t.Fatalf("launched %v sent %q", *launched, wa.sent)
	}
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A2", Image: func(context.Context) ([]byte, error) { return nil, nil }})
	if len(wa.sent) != base+1 {
		t.Fatalf("media got a reply: %q", wa.sent)
	}
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A3", Text: "claude rex"})
	if !slices.Equal(*launched, []phonestart.GroupChoice{{Harness: "Claude Code", Terminal: "rex"}}) {
		t.Fatalf("launched %v", *launched)
	}
	if ids := queuedIDs(t, dir); len(ids) != 0 {
		t.Fatalf("queued %q", ids)
	}
}

// A reply in a group made on the phone is read the way /start is: the leading word may be there
// or not, it must name a harness and a terminal, and a word walkie cannot use is named first.
func TestAPhoneGroupReplyIsReadLikeStart(t *testing.T) {
	claudeRex := phonestart.GroupChoice{Harness: "Claude Code", Terminal: "rex"}
	for _, tc := range []struct {
		name, text string
		launch     phonestart.GroupChoice
		why        string
	}{
		{name: "slash start with both", text: "/start claude rex", launch: claudeRex},
		{name: "both with no leading word", text: "claude rex", launch: claudeRex},
		// ok used to take the suggestion. Both words are needed now, so it only gets the message.
		{name: "ok alone", text: "ok", why: `walkie cannot use "ok" here.`},
		{name: "a word walkie cannot use", text: "claude rex sonnet:high", why: `walkie cannot use "sonnet:high" here.`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir, launched := choiceRig(t)
			s.onJoinedGroup(groupEvent(s))
			base := len(wa.sent)
			s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: tc.text})
			if tc.launch != (phonestart.GroupChoice{}) {
				if !slices.Equal(*launched, []phonestart.GroupChoice{tc.launch}) || len(wa.sent) != base {
					t.Fatalf("launched %v sent %q", *launched, wa.sent[base:])
				}
				return
			}
			harnesses, _ := phonestart.HarnessChoices(dir)
			terminals := phonestart.TerminalChoices(dir)
			w, _ := workspaces.LoadIn(dir, "ws_ab12cd34ef56ab78")
			want := "text " + adoptGroup + " " + phonestart.ChoiceQuestion(harnesses, terminals, phonestart.SuggestedChoice(w, harnesses, terminals), tc.why)
			if len(*launched) != 0 || !slices.Equal(wa.sent[base:], []string{want}) {
				t.Fatalf("launched %v sent %q, want %q", *launched, wa.sent[base:], want)
			}
		})
	}
	t.Run("two good replies start one agent", func(t *testing.T) {
		s, _, _, launched := choiceRig(t)
		s.onJoinedGroup(groupEvent(s))
		s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "/start claude rex"})
		s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A2", Text: "codex tmux"})
		if !slices.Equal(*launched, []phonestart.GroupChoice{claudeRex}) {
			t.Fatalf("launched %v", *launched)
		}
	})
}

func TestLaterDescription(t *testing.T) {
	user := "62800000001@s.whatsapp.net"
	t.Run("on a pending group from the user it launches once", func(t *testing.T) {
		s, _, _, launched := choiceRig(t)
		s.onJoinedGroup(groupEvent(s))
		s.onGroupTopic(adoptGroup, "claude rex", []string{user})
		s.onGroupTopic(adoptGroup, "claude rex", []string{user})
		if !slices.Equal(*launched, []phonestart.GroupChoice{{Harness: "Claude Code", Terminal: "rex"}}) {
			t.Fatalf("launched %v", *launched)
		}
	})
	t.Run("an invalid one or another sender does nothing", func(t *testing.T) {
		s, wa, _, launched := choiceRig(t)
		s.onJoinedGroup(groupEvent(s))
		base := len(wa.sent)
		s.onGroupTopic(adoptGroup, "notes", []string{user})
		s.onGroupTopic(adoptGroup, "claude rex", []string{"628111@s.whatsapp.net"})
		if len(*launched) != 0 || len(wa.sent) != base {
			t.Fatalf("launched %v sent %q", *launched, wa.sent)
		}
	})
	t.Run("a group that is not pending does nothing", func(t *testing.T) {
		s, _, _, launched := choiceRig(t)
		s.onGroupTopic(adoptGroup, "claude rex", []string{user})
		if len(*launched) != 0 {
			t.Fatalf("launched %v", *launched)
		}
	})
}

// withNoDispatcher makes the rig's workspace one that was made with none: no dispatcher, no
// recorded terminal.
func withNoDispatcher(t *testing.T, dir string) {
	t.Helper()
	if _, err := workspaces.Update(dir, "ws_ab12cd34ef56ab78", func(w *workspaces.Workspace) {
		w.Dispatcher, w.Backend = statedir.NoDispatcher, ""
	}); err != nil {
		t.Fatal(err)
	}
}

// With no dispatcher there is no suggestion to follow, so the example names the first harness
// the question offers and the first terminal found.
func TestGroupPhoneWithNoDispatcherSuggestsTheFirstChoices(t *testing.T) {
	t.Run("the question suggests the first harness and terminal", func(t *testing.T) {
		s, wa, dir, _ := choiceRig(t)
		withNoDispatcher(t, dir)
		harnesses, err := phonestart.HarnessChoices(dir)
		if err != nil || len(harnesses) < 2 {
			t.Fatalf("harnesses %v %v", harnesses, err)
		}
		terminals := phonestart.TerminalChoices(dir)
		if len(terminals) < 2 {
			t.Fatalf("terminals %v", terminals)
		}
		s.onJoinedGroup(groupEvent(s))
		if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "like: `/start "+phonestart.WordFor(harnesses[0])+" "+terminals[0]+"`") {
			t.Fatalf("sent %q, want a suggestion of %s %s", wa.sent, phonestart.WordFor(harnesses[0]), terminals[0])
		}
		// Codex takes the effort none, so the effort sections are left out of this check.
		var choices []string
		for _, section := range strings.Split(wa.sent[0], "\n\n") {
			if !strings.HasPrefix(section, "*Effort for ") {
				choices = append(choices, section)
			}
		}
		if q := strings.Join(choices, "\n"); strings.Contains(q, "none") || strings.Contains(q, "dispatcher") {
			t.Fatalf("the question points at a dispatcher: %q", wa.sent[0])
		}
	})
	t.Run("a typed answer still wins", func(t *testing.T) {
		s, _, dir, launched := choiceRig(t)
		withNoDispatcher(t, dir)
		s.onJoinedGroup(groupEvent(s))
		s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "claude rex"})
		if !slices.Equal(*launched, []phonestart.GroupChoice{{Harness: "Claude Code", Terminal: "rex"}}) {
			t.Fatalf("launched %v", *launched)
		}
	})
	t.Run("a workspace with a dispatcher keeps its own suggestion", func(t *testing.T) {
		s, wa, _, _ := choiceRig(t)
		s.onJoinedGroup(groupEvent(s))
		if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "like: `/start codex tmux`") {
			t.Fatalf("sent %q", wa.sent)
		}
	})
	t.Run("the follow-up after an agent that never showed up suggests them too", func(t *testing.T) {
		s, wa, dir, _, p := launchRig(t)
		withNoDispatcher(t, dir)
		if err := terminals.SaveRexServer(dir, terminals.RexServer{Socket: "unix:///x", Program: "/opt/rex"}); err != nil {
			t.Fatal(err)
		}
		old := platform.LookProgram
		platform.LookProgram = func(name string) (string, error) { return "/bin/" + name, nil }
		t.Cleanup(func() { platform.LookProgram = old })
		harnesses, _ := phonestart.HarnessChoices(dir)
		terminals := phonestart.TerminalChoices(dir)
		p.ClaimedAt = time.Now().Add(-chatgroups.PendingGrace - time.Minute)
		if err := chatgroups.SavePendingGroup(dir, p); err != nil {
			t.Fatal(err)
		}
		s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "hello"})
		want := "like: `/start " + phonestart.WordFor(harnesses[0]) + " " + terminals[0] + "`"
		if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "did not show up") || !strings.Contains(wa.sent[0], want) {
			t.Fatalf("sent %q, want it to end with %q", wa.sent, want)
		}
	})
}

// With no dispatcher bound, the Announcement stays as it is: a message typed there reaches no
// session, and nothing is sent back.
func TestGroupAnnouncementOfAWorkspaceWithNoDispatcherIsInert(t *testing.T) {
	s, wa, dir, ws := announcementRig(t)
	if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
		w.Dispatcher, w.Backend, w.DispatcherSession = statedir.NoDispatcher, "", 0
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "sessions", "2", "role")); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "M1", Text: "what is every session doing?"})
	for n := 1; n <= 2; n++ {
		if got := readQueue(t, dir, n); len(got) != 0 {
			t.Fatalf("session %d got %+v", n, got)
		}
	}
	if len(wa.sent) != 0 {
		t.Fatalf("the Announcement was answered: %q", wa.sent)
	}
}
