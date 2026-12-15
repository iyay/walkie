package app

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/phonestart"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/wsops"
)

// writeLaunchJSON writes the user's launch.json with these entries and hides the note walkie
// prints about a wrapper it leaves alone.
func writeLaunchJSON(t *testing.T, dir string, entries map[string][]string) {
	t.Helper()
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launcher.LaunchConfigPath(dir), data, 0600); err != nil {
		t.Fatal(err)
	}
	old := launcher.LaunchNotes
	launcher.LaunchNotes = io.Discard
	t.Cleanup(func() { launcher.LaunchNotes = old })
}

// builtInConfig is the launch config with no launch.json, so each case sees the built-in commands.
func builtInConfig(t *testing.T) harnesskit.LaunchConfig {
	t.Helper()
	cfg, err := launcher.LaunchCommands(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestTunedCommandPutsTheFlagsRightAfterTheProgram(t *testing.T) {
	cfg := builtInConfig(t)
	both := harnesskit.LaunchTuning{Model: "m1", Effort: "high"}
	for _, tc := range []struct {
		harness string
		tuning  harnesskit.LaunchTuning
		want    []string
	}{
		{"Claude Code", both, []string{"claude", "--model", "m1", "--effort", "high", "--dangerously-skip-permissions", "/walkie start"}},
		{"Claude Code", harnesskit.LaunchTuning{Model: "opus"}, []string{"claude", "--model", "opus", "--dangerously-skip-permissions", "/walkie start"}},
		{"Claude Code", harnesskit.LaunchTuning{Effort: "max"}, []string{"claude", "--effort", "max", "--dangerously-skip-permissions", "/walkie start"}},
		{"Claude Code", harnesskit.LaunchTuning{}, []string{"claude", "--dangerously-skip-permissions", "/walkie start"}},
		{"Codex", both, []string{"codex", "-m", "m1", "-c", "model_reasoning_effort=high", "--yolo", "$walkie start"}},
		{"Codex", harnesskit.LaunchTuning{Effort: "none"}, []string{"codex", "-c", "model_reasoning_effort=none", "--yolo", "$walkie start"}},
		{"OMP", both, []string{"omp", "--model", "m1", "--thinking", "high", "--yolo", "/skill:walkie start"}},
		{"OMP", harnesskit.LaunchTuning{Effort: "auto"}, []string{"omp", "--thinking", "auto", "--yolo", "/skill:walkie start"}},
		{"pi", both, []string{"pi", "--model", "m1", "--thinking", "high", "/skill:walkie start"}},
		{"pi", harnesskit.LaunchTuning{Effort: "off"}, []string{"pi", "--thinking", "off", "/skill:walkie start"}},
		{"Codex", harnesskit.LaunchTuning{Model: "m1"}, []string{"codex", "-m", "m1", "--yolo", "$walkie start"}},
		{"Codex", harnesskit.LaunchTuning{}, []string{"codex", "--yolo", "$walkie start"}},
		{"OMP", harnesskit.LaunchTuning{Model: "m1"}, []string{"omp", "--model", "m1", "--yolo", "/skill:walkie start"}},
		{"OMP", harnesskit.LaunchTuning{}, []string{"omp", "--yolo", "/skill:walkie start"}},
		{"pi", harnesskit.LaunchTuning{Model: "m1"}, []string{"pi", "--model", "m1", "/skill:walkie start"}},
		{"pi", harnesskit.LaunchTuning{}, []string{"pi", "/skill:walkie start"}},
		{"OpenCode", harnesskit.LaunchTuning{}, []string{"opencode", "--yolo"}},
	} {
		got, why := harnesskit.TunedCommand(cfg, tc.harness, "tmux", tc.tuning)
		if why != "" || !slices.Equal(got, tc.want) {
			t.Errorf("%s %+v: %q %q", tc.harness, tc.tuning, got, why)
		}
	}
}

// Codex gets its own flags from launcher.AgentSpec after walkie adds the model and effort;
// both must stay together and in order.
func TestTunedCodexCommandKeepsItsFlagsThroughAgentSpec(t *testing.T) {
	cfg := builtInConfig(t)
	argv, why := harnesskit.TunedCommand(cfg, "Codex", "tmux", harnesskit.LaunchTuning{Model: "m1", Effort: "high"})
	if why != "" {
		t.Fatal(why)
	}
	cfg.Commands["Codex"] = argv
	spec, err := launcher.AgentSpec(cfg, "Codex", t.TempDir(), "ws_1", "worker", "tok")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(spec.Argv, "-m")
	if i < 0 || !slices.Equal(spec.Argv[i:i+4], []string{"-m", "m1", "-c", "model_reasoning_effort=high"}) || !slices.Contains(spec.Argv, "--disable") {
		t.Fatalf("argv %q", spec.Argv)
	}
}

func TestTunedCommandRefusesWhatCannotTakeTheFlags(t *testing.T) {
	cfg := builtInConfig(t)
	for _, tc := range []struct {
		harness, terminal string
		tuning            harnesskit.LaunchTuning
		says              string
	}{
		{"OpenCode", "tmux", harnesskit.LaunchTuning{Model: "m1"}, "OpenCode cannot start with a model or an effort"},
		{"OpenCode", "tmux", harnesskit.LaunchTuning{Effort: "high"}, "OpenCode cannot start with a model or an effort"},
		{"Claude Code", harnesskit.NativeTerminal, harnesskit.LaunchTuning{Model: "opus"}, "app cannot start with a model or an effort"},
		{"Codex", harnesskit.NativeTerminal, harnesskit.LaunchTuning{Effort: "high"}, "app cannot start with a model or an effort"},
		{"Claude Code", "tmux", harnesskit.LaunchTuning{Effort: "off"}, "Claude Code does not take the effort off. It takes: low, medium, high, xhigh, max"},
		{"Claude Code", "tmux", harnesskit.LaunchTuning{Effort: "none"}, "does not take the effort none"},
		{"Codex", "tmux", harnesskit.LaunchTuning{Effort: "auto"}, "Codex does not take the effort auto. It takes: none, minimal, low, medium, high, xhigh, max"},
		{"Claude Code", "tmux", harnesskit.LaunchTuning{Effort: "minimal"}, "does not take the effort minimal"},
		{"Claude Code", "tmux", harnesskit.LaunchTuning{Effort: "auto"}, "does not take the effort auto"},
		{"Codex", "tmux", harnesskit.LaunchTuning{Effort: "off"}, "does not take the effort off"},
		{"pi", "tmux", harnesskit.LaunchTuning{Effort: "none"}, "does not take the effort none"},
		{"OMP", "tmux", harnesskit.LaunchTuning{Effort: "none"}, "OMP does not take the effort none"},
		{"pi", "tmux", harnesskit.LaunchTuning{Effort: "auto"}, "pi does not take the effort auto"},
	} {
		got, why := harnesskit.TunedCommand(cfg, tc.harness, tc.terminal, tc.tuning)
		if got != nil || !strings.Contains(why, tc.says) {
			t.Errorf("%s %s %+v: %q %q", tc.harness, tc.terminal, tc.tuning, got, why)
		}
	}
}

func TestTunedCommandRefusesALaunchJSONEntryItCannotChange(t *testing.T) {
	for _, tc := range []struct {
		entry  []string
		tuning harnesskit.LaunchTuning
		says   string
	}{
		{[]string{"env", "X=1", "claude", "/walkie start"}, harnesskit.LaunchTuning{Model: "opus"}, "does not start claude"},
		{[]string{"/opt/wrap.sh", "/walkie start"}, harnesskit.LaunchTuning{Effort: "high"}, "does not start claude"},
		{[]string{"claude", "--model", "opus", "/walkie start"}, harnesskit.LaunchTuning{Model: "sonnet"}, "already sets a model"},
		{[]string{"claude", "--model=opus", "/walkie start"}, harnesskit.LaunchTuning{Model: "sonnet"}, "already sets a model"},
		{[]string{"claude", "-m", "opus", "/walkie start"}, harnesskit.LaunchTuning{Model: "sonnet"}, "already sets a model"},
		{[]string{"claude", "--effort", "low", "/walkie start"}, harnesskit.LaunchTuning{Effort: "high"}, "already sets an effort"},
		{[]string{"claude", "--effort=low", "/walkie start"}, harnesskit.LaunchTuning{Effort: "high"}, "already sets an effort"},
		{[]string{"claude", "--thinking", "low", "/walkie start"}, harnesskit.LaunchTuning{Effort: "high"}, "already sets an effort"},
		{[]string{"claude", "--thinking=low", "/walkie start"}, harnesskit.LaunchTuning{Effort: "high"}, "already sets an effort"},
		{[]string{"claude", "-c", "model_reasoning_effort=low", "/walkie start"}, harnesskit.LaunchTuning{Effort: "high"}, "already sets an effort"},
	} {
		dir := t.TempDir()
		writeLaunchJSON(t, dir, map[string][]string{"Claude Code": tc.entry})
		cfg, err := launcher.LaunchCommands(dir)
		if err != nil {
			t.Fatal(err)
		}
		got, why := harnesskit.TunedCommand(cfg, "Claude Code", "tmux", tc.tuning)
		if got != nil || !strings.Contains(why, tc.says) {
			t.Errorf("%q %+v: %q %q", tc.entry, tc.tuning, got, why)
		}
	}
}

func TestTunedCommandLeavesALaunchJSONEntryAloneWhenNothingClashes(t *testing.T) {
	for _, tc := range []struct {
		entry  []string
		tuning harnesskit.LaunchTuning
		want   []string
	}{
		// Two words change nothing, even for a wrapper or an entry that sets its own model.
		{[]string{"env", "X=1", "claude", "/walkie start"}, harnesskit.LaunchTuning{}, []string{"env", "X=1", "claude", "/walkie start"}},
		{[]string{"claude", "--model", "opus", "--dangerously-skip-permissions"}, harnesskit.LaunchTuning{}, []string{"claude", "--model", "opus", "--dangerously-skip-permissions"}},
		// A model in the entry does not stop an effort, and the other way round.
		{[]string{"/usr/local/bin/claude", "--model", "opus", "--dangerously-skip-permissions"}, harnesskit.LaunchTuning{Effort: "high"},
			[]string{"/usr/local/bin/claude", "--effort", "high", "--model", "opus", "--dangerously-skip-permissions"}},
		{[]string{"claude", "--effort", "low", "--dangerously-skip-permissions"}, harnesskit.LaunchTuning{Model: "opus"},
			[]string{"claude", "--model", "opus", "--effort", "low", "--dangerously-skip-permissions"}},
	} {
		dir := t.TempDir()
		writeLaunchJSON(t, dir, map[string][]string{"Claude Code": tc.entry})
		cfg, err := launcher.LaunchCommands(dir)
		if err != nil {
			t.Fatal(err)
		}
		got, why := harnesskit.TunedCommand(cfg, "Claude Code", "tmux", tc.tuning)
		if why != "" || !slices.Equal(got, tc.want) {
			t.Errorf("%q %+v: %q %q", tc.entry, tc.tuning, got, why)
		}
	}
}

// A tuned reply launches with its model and effort; the launch path only passes them on.
func TestAPhoneGroupLaunchStartsTheHarnessWithItsModelAndEffort(t *testing.T) {
	s, wa, _, rec, p := launchRig(t)
	p.Model, p.Effort = "opus", "high"
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Claude Code", Terminal: "tmux"})
	want := []string{"claude", "--model", "opus", "--effort", "high", "--dangerously-skip-permissions", "/walkie start"}
	if len(rec.launched) != 1 || !slices.Equal(rec.launched[0].Argv, want) {
		t.Fatalf("launched %+v, sent %q", rec.launched, wa.sent)
	}
}

func TestAPhoneGroupLaunchThatCannotTakeItsTuningStartsNothing(t *testing.T) {
	s, wa, _, rec, p := launchRig(t)
	p.Model = "m1"
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "OpenCode", Terminal: "tmux"})
	if len(rec.launched) != 0 || len(wa.sentLines()) == 0 {
		t.Fatalf("launched %+v, sent %q", rec.launched, wa.sentLines())
	}
}

func TestATunedReplyIsClaimedWithItsModelAndEffort(t *testing.T) {
	s, _, dir, launched := choiceRig(t)
	var claimed []chatgroups.PendingGroup
	s.adoptLaunch = func(p chatgroups.PendingGroup, c phonestart.GroupChoice) {
		claimed = append(claimed, p)
		*launched = append(*launched, c)
	}
	s.onJoinedGroup(groupEvent(s))
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "claude opus high rex"})
	if len(claimed) != 1 || claimed[0].Model != "opus" || claimed[0].Effort != "high" {
		t.Fatalf("claimed %+v", claimed)
	}
	saved, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if err != nil || saved.Model != "opus" || saved.Effort != "high" {
		t.Fatalf("saved %+v %v", saved, err)
	}
}

func TestARefusedTuningSaysWhyAndClaimsNothing(t *testing.T) {
	for _, tc := range []struct{ text, says string }{
		{"opencode m1 rex", "OpenCode cannot start with a model or an effort"},
		{"claude app opus", "app cannot start with a model or an effort"},
		{"claude rex off", "Claude Code does not take the effort off"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			s, wa, dir, launched := choiceRig(t)
			s.onJoinedGroup(groupEvent(s))
			base := len(wa.sent)
			s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: tc.text})
			lines := wa.sentLines()
			if len(*launched) != 0 || len(wa.sent) != base+1 || !strings.Contains(lines[len(lines)-1], tc.says) {
				t.Fatalf("launched %v sent %q", *launched, lines)
			}
			if p, err := chatgroups.LoadPendingGroup(dir, adoptGroup); err != nil || p.Launch != "" {
				t.Fatalf("pending %+v %v", p, err)
			}
		})
	}
}

// A description is quiet when it is wrong, and a refused tuning is wrong too.
func TestARefusedTuningInADescriptionStaysQuiet(t *testing.T) {
	s, wa, _, launched := choiceRig(t)
	s.onJoinedGroup(groupEvent(s))
	base := len(wa.sent)
	user, _ := s.wa.Self()
	s.onGroupTopic(adoptGroup, "opencode m1 rex", []string{user})
	if len(*launched) != 0 || len(wa.sent) != base {
		t.Fatalf("launched %v sent %q", *launched, wa.sentLines())
	}
}

// The model and effort of a phone group stay with its session, so a later agent for it starts the
// same way.
func TestABoundPhoneGroupKeepsItsModelAndEffort(t *testing.T) {
	s, wa, dir, w := adoptRig(t)
	serveTest(t, s, dir)
	s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) {}
	if err := clienv.SaveGroups(s.dir, map[string]bool{adoptGroup: true}, ""); err != nil {
		t.Fatal(err)
	}
	if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID, Launch: "tok", Model: "opus", Effort: "high"}); err != nil {
		t.Fatal(err)
	}
	wa.facts = map[string]wsops.GroupFacts{}
	if code, out, errOut := bindStart(t, dir, w, adoptGroup, "tok"); code != 0 {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
	if got := harnesskit.LoadLaunchTuning(statedir.SessionDir(dir, 1)); got != (harnesskit.LaunchTuning{Model: "opus", Effort: "high"}) {
		t.Fatalf("kept %+v", got)
	}
}

func TestABoundPhoneGroupWithNoTuningKeepsNone(t *testing.T) {
	s, wa, dir, w := adoptRig(t)
	serveTest(t, s, dir)
	s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) {}
	if err := clienv.SaveGroups(s.dir, map[string]bool{adoptGroup: true}, ""); err != nil {
		t.Fatal(err)
	}
	if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID, Launch: "tok"}); err != nil {
		t.Fatal(err)
	}
	wa.facts = map[string]wsops.GroupFacts{}
	if code, out, errOut := bindStart(t, dir, w, adoptGroup, "tok"); code != 0 {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
	for _, name := range []string{harnesskit.LaunchModelFile, harnesskit.LaunchEffortFile} {
		if _, err := os.Stat(filepath.Join(statedir.SessionDir(dir, 1), name)); !os.IsNotExist(err) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestNewFallbackStartsTheAgentWithTheKeptModelAndEffort(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		model, effort string
		want          []string
		fails         bool
	}{
		{"both", "opus", "high", []string{"claude", "--model", "opus", "--effort", "high", "--dangerously-skip-permissions", "/walkie start"}, false},
		{"model only", "opus", "", []string{"claude", "--model", "opus", "--dangerously-skip-permissions", "/walkie start"}, false},
		{"effort only", "", "max", []string{"claude", "--effort", "max", "--dangerously-skip-permissions", "/walkie start"}, false},
		{"none", "", "", []string{"claude", "--dangerously-skip-permissions", "/walkie start"}, false},
		// A file in the session folder can be changed by hand, so its words pass the rules again.
		{"a model that looks like a flag", "-x", "", nil, true},
		{"a model with a shell character", "opus;rm", "", nil, true},
		{"a model that is a harness word", "codex", "", nil, true},
		{"an effort no harness takes", "", "huge", nil, true},
		{"an effort this harness does not take", "", "off", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fr := newFallbackRig(t)
			useFakeProcs(t, map[int]fakeProc{101: {ppid: 1, command: "claude", start: lstart(at)}})
			d := filepath.Join(fr.dir, "sessions", "1")
			if tc.model != "" {
				statedir.WriteFile(filepath.Join(d, harnesskit.LaunchModelFile), tc.model+"\n")
			}
			if tc.effort != "" {
				statedir.WriteFile(filepath.Join(d, harnesskit.LaunchEffortFile), tc.effort+"\n")
			}
			_, _, err := wsops.LaunchFallback(context.Background(), fr.s.dir, 1, d, fallbackWS, "Claude Code")
			if tc.fails {
				if err == nil || len(fr.rec.launched) != 0 {
					t.Fatalf("err %v launched %+v", err, fr.rec.launched)
				}
				return
			}
			if err != nil || len(fr.rec.launched) != 1 || !slices.Equal(fr.rec.launched[0].Argv, tc.want) {
				t.Fatalf("err %v launched %+v", err, fr.rec.launched)
			}
		})
	}
}

// A close forgets the whole session, so a later session with the same number never inherits
// another group's model and effort.
func TestAClosedSessionHoldsNoLaunchModelOrEffort(t *testing.T) {
	rig := newExitRig(t, "c-1", "claude --resume c-1")
	d := filepath.Join(rig.dir, "sessions", "1")
	if err := harnesskit.SaveLaunchTuning(d, harnesskit.LaunchTuning{Model: "opus", Effort: "high"}); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, rig.dir, "exit"); code != 0 {
		t.Fatalf("exit %d (out %q err %q)", code, out, errOut)
	}
	for _, name := range []string{harnesskit.LaunchModelFile, harnesskit.LaunchEffortFile} {
		if _, err := os.Stat(filepath.Join(d, name)); !os.IsNotExist(err) {
			t.Fatalf("%s outlived the close: %v", name, err)
		}
	}
}
