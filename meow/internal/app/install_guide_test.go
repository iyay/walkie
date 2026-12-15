package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"walkie/internal/installer"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/wiring"
	"walkie/internal/wiring/wiringtest"
)

func TestInstallGuideReadiness(t *testing.T) {
	for _, state := range []string{"linked", "unlinked", "unknown", "missing integration"} {
		t.Run(state, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			if state == "unlinked" {
				wa.user = ""
			}
			if state != "unknown" {
				serveTest(t, s, dir)
			}
			home := wiringtest.HarnessHome(t, ".claude", ".config/opencode")
			var out bytes.Buffer
			// The empty answer is the default yes to the hook question.
			rec := (&wizardH{home: home, dir: dir, in: strings.NewReader("y\n\nlater\nlater\n\ny\n"), out: &out}).wizard()
			if state != "missing integration" {
				rec.wizard.ApplyIntegrations = wiring.InstallIntegrations
			}
			got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			if err != nil || !got.Applied {
				t.Fatal(err)
			}
			// Only what is left shows: a linked account needs no link step, and an unknown link
			// is never called linked.
			text := out.String()
			check := "Check the link: walkie status"
			if !statedir.FileExists(filepath.Join(dir, "self")) {
				check = installer.LinkStep
			}
			want := map[string]string{"linked": "", "unlinked": installer.LinkStep, "unknown": check, "missing integration": "Run walkie install again to finish the agent integrations."}[state]
			if want != "" && !strings.Contains(text, want) {
				t.Fatalf("%s: next steps lack %q: %s", state, want, text)
			}
			if state == "linked" && (strings.Contains(text, installer.LinkStep) || strings.Contains(text, "Check the link")) {
				t.Fatalf("a linked account was asked to link again: %s", text)
			}
			if state != "missing integration" && strings.Contains(text, "finish the agent integrations") {
				t.Fatalf("%s: integrations called missing: %s", state, text)
			}
			if len(wa.madeNames) != 0 || len(wa.sent) != 0 {
				t.Fatal("guide created a group or sent a WhatsApp message")
			}
		})
	}
}

func TestInstallGuideSelectedHarnesses(t *testing.T) {
	for harness, command := range map[string]string{"Claude Code": "/walkie start", "Codex": "$walkie start", "omp": "/skill:walkie start", "pi": "/skill:walkie start", "OpenCode": "/walkie"} {
		t.Run(harness, func(t *testing.T) {
			rec := newWizardHarness(t, "n\n"+harness+"\n\nlater\nlater\ny\n")
			root := wiring.IntegrationRoot(harness, rec.home)
			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal(err)
			}
			if harness == "Codex" {
				// Wired already, so the scripted answers meet no hook question.
				wiringtest.WriteSettings(t, rec.home, ".codex/hooks.json", `{"hooks": {"PreToolUse": [{"hooks": [{"command": "~/.codex/hooks/walkie-ask-guard.sh"}]}], "PermissionRequest": [{"hooks": [{"command": "~/.codex/hooks/walkie-permission-guard.sh"}]}], "PostModelRequest": [{"hooks": [{"command": "~/.codex/hooks/walkie-harness-event.sh"}]}]}}`)
			}
			var out bytes.Buffer
			rec.wizard.Out = &out
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
				t.Fatal(err)
			}
			guide := out.String()
			start := strings.Index(guide, "Next steps")
			if start < 0 {
				t.Fatalf("no first-session guide: %s", guide)
			}
			guide = guide[start:]
			for _, other := range wiring.HarnessNamesInInstallOrder {
				if other != harness && (strings.Contains(guide, fmt.Sprintf("  %-13s ", other)) || strings.Contains(guide, other+":")) {
					t.Fatalf("unselected harness %s appears in guide", other)
				}
			}
			// Each agent gets its own row, with the command in a column after the name.
			if !strings.Contains(guide, "Start a session from your agent:\n         "+fmt.Sprintf("%-13s %s\n", harness, command)) {
				t.Fatalf("selected start command missing: %s", guide)
			}
			if !strings.Contains(guide, "stop") || !strings.Contains(guide, "resume") || !strings.Contains(guide, "close") {
				t.Fatal("guide omits session controls")
			}
			// One clear first action: start the agent, then send one task in the group it makes.
			if !strings.Contains(guide, "Send one task in the group it makes") {
				t.Fatalf("guide omits the first message to try: %s", guide)
			}
			// A Codex CLI exit ends the CLI itself now, so no manual Ctrl+D is taught.
			if strings.Contains(guide, "Ctrl+D") {
				t.Fatal("the guide still teaches a manual Codex exit")
			}
			if harness == "OpenCode" && !strings.Contains(guide, "Ctrl+C") {
				t.Fatal("OpenCode manual exit omitted")
			}
			want := 0
			if harness == "Codex" {
				want = 1
			}
			if got := strings.Count(out.String(), codexSandboxLine); got != want {
				t.Fatalf("Codex sandbox line printed %d times for %s, want %d: %s", got, harness, want, out.String())
			}
		})
	}
}

// codexSandboxLine is what a Codex user must read before starting: the default sandbox blocks
// walkie send and codex queue, so walkie would look broken.
const codexSandboxLine = "Codex: start it as codex --yolo, open /hooks and trust the walkie hook."

// A failed install still tells a Codex user how to start Codex, since they will retry the install
// and then start it the same way.
func TestInstallGuideNamesTheCodexSandboxEvenOnAnInstallError(t *testing.T) {
	for harness, want := range map[string]int{"Codex": 1, "Claude Code": 0} {
		t.Run(harness, func(t *testing.T) {
			rec := newWizardHarness(t, "")
			var out bytes.Buffer
			rec.wizard.Out = &out
			rec.wizard.PrintGuide(installer.Choices{Custom: true, Harnesses: []string{harness}}, false, errors.New("package failed"))
			if got := strings.Count(out.String(), codexSandboxLine); got != want {
				t.Fatalf("Codex sandbox line printed %d times, want %d: %s", got, want, out.String())
			}
		})
	}
}

func TestInstallGuidePartialFailure(t *testing.T) {
	for _, step := range []string{"package", "integrations", "pairing"} {
		t.Run(step, func(t *testing.T) {
			// No to the hook question, so the wiring guide is what is left to show.
			rec := newWizardHarness(t, "y\n\nnew\ny\n62800000001\nlater\nn\ny\n")
			if err := os.Remove(filepath.Join(rec.home, ".claude", "settings.json")); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			rec.wizard.Out = &out
			switch step {
			case "package":
				rec.wizard.InstallPackage = func(string, string, string) error { return errors.New("package failed") }
			case "integrations":
				rec.wizard.ApplyIntegrations = func(string, []string) ([]string, []string, error) { return nil, nil, errors.New("integration failed") }
			case "pairing":
				rec.wizard.StartPairing = func(context.Context, string, string) (installer.PairResult, error) {
					return installer.PairResult{}, errors.New("pairing failed")
				}
			}
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err == nil {
				t.Fatal("apply failure not propagated")
			}
			if !strings.Contains(out.String(), "Fix the error above") || strings.Contains(out.String(), "Start a session") {
				t.Fatalf("partial failure presented as ready: %s", out.String())
			}
			if step == "pairing" && (!strings.Contains(out.String(), "merge this into") || !strings.Contains(out.String(), "Merge the hook settings shown below")) {
				t.Fatal("partial failure lost hook wiring guide")
			}
			if _, err := os.Stat(filepath.Join(rec.wizard.StateDir, "sessions")); !os.IsNotExist(err) {
				t.Fatal("guide created a session")
			}
		})
	}
}

func TestInstallGuideReportsPartialIntegrationWrites(t *testing.T) {
	// Yes to the hook question: the integrations then fail, so no settings may be written.
	rec := newWizardHarness(t, "y\n\nlater\nlater\ny\ny\n")
	settings := filepath.Join(rec.home, ".claude", "settings.json")
	wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", `{}`)
	var out bytes.Buffer
	rec.wizard.Out = &out
	hook := filepath.Join(rec.home, ".claude/hooks/walkie-ask-guard.sh")
	rec.wizard.ApplyIntegrations = func(string, []string) ([]string, []string, error) {
		if err := os.MkdirAll(filepath.Dir(hook), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(hook, []byte("#!/bin/sh\n"), 0755); err != nil {
			t.Fatal(err)
		}
		return []string{hook}, nil, errors.New("later integration failed")
	}
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err == nil {
		t.Fatal("partial failure not returned")
	}
	if !strings.Contains(out.String(), "already written: ~/.claude/hooks/walkie-ask-guard.sh") || !strings.Contains(out.String(), "merge this into") {
		t.Fatalf("partial writes or wiring omitted: %s", out.String())
	}
	if body := readText(t, settings); body != `{}` || len(backupsOf(t, settings)) != 0 {
		t.Fatalf("settings written after the integrations failed: %s", body)
	}
	if !strings.Contains(out.String(), "the hook settings were not changed") {
		t.Fatalf("no warning that the settings were left alone: %s", out.String())
	}
}

// feedbackStep is the last next step. It shows only when feedback can be sent.
const feedbackStep = "Tell us how it goes: send /feedback <your thoughts> in a Walkie group."

// stepsOf returns the text of the numbered next steps, one entry per step.
func stepsOf(t *testing.T, out string) []string {
	t.Helper()
	start := strings.Index(out, "Next steps")
	if start < 0 {
		t.Fatalf("no next steps: %s", out)
	}
	var steps []string
	for _, line := range strings.Split(out[start:], "\n")[1:] {
		trimmed := strings.TrimSpace(line)
		if i := strings.Index(trimmed, ". "); i > 0 && i <= 2 && strings.TrimFunc(trimmed[:i], unicode.IsDigit) == "" {
			steps = append(steps, trimmed[i+2:])
		} else if len(steps) != 0 && strings.HasPrefix(line, "       ") {
			steps[len(steps)-1] += " " + trimmed
		}
	}
	return steps
}

// The feedback item is the last next step exactly when feedback can be sent, and never on a
// failed install, so no one is pointed at a command that would fail.
func TestInstallGuideEndsWithFeedbackWhenItCanBeSent(t *testing.T) {
	cases := []struct {
		name       string
		configured bool
		installErr error
		harness    string
		want       bool
	}{
		{"configured", true, nil, "Claude Code", true},
		{"configured, after the OpenCode exit step", true, nil, "OpenCode", true},
		{"not configured", false, nil, "Claude Code", false},
		{"configured but the install failed", true, errors.New("package failed"), "Claude Code", false},
		{"not configured and the install failed", false, errors.New("package failed"), "Codex", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := newWizardHarness(t, "")
			if tc.configured {
				if err := report.NewFeedbackStore(rec.wizard.StateDir).Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			rec.wizard.Out = &out
			rec.wizard.PrintGuide(installer.Choices{Custom: true, Harnesses: []string{tc.harness}}, true, tc.installErr)
			steps := stepsOf(t, out.String())
			if len(steps) == 0 {
				t.Fatalf("no steps: %s", out.String())
			}
			last := steps[len(steps)-1]
			if tc.want && last != feedbackStep {
				t.Fatalf("last step is %q, want the feedback item: %s", last, out.String())
			}
			if !tc.want && strings.Contains(out.String(), "/feedback") {
				t.Fatalf("feedback offered when it cannot be sent: %s", out.String())
			}
			if strings.Count(out.String(), feedbackStep) > 1 {
				t.Fatalf("feedback item repeated: %s", out.String())
			}
		})
	}
}

// A config file that is not valid does not count as feedback being available.
func TestInstallGuideSkipsFeedbackForABrokenConfig(t *testing.T) {
	rec := newWizardHarness(t, "")
	dir := filepath.Join(rec.wizard.StateDir, "feedback")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"endpoint":"http://example.com","token":"short"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rec.wizard.Out = &out
	rec.wizard.PrintGuide(installer.Choices{Custom: true, Harnesses: []string{"Claude Code"}}, true, nil)
	if strings.Contains(out.String(), "/feedback") {
		t.Fatalf("feedback offered for a broken config: %s", out.String())
	}
}

// multiplexerStepText is the next step that asks for a multiplexer, word for word.
const multiplexerStepText = "Install Herdr, Rex or tmux and start your agents inside it, so Walkie can resume them and start /new from your phone."

// The install item shows only when none of Herdr, Rex or tmux is on PATH, and sits right
// before the feedback item. Terminal.app does not count as a multiplexer.
func TestInstallGuideAsksForAMultiplexerOnlyWhenNoneIsFound(t *testing.T) {
	for _, tc := range terminalCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := newWizardHarness(t, "")
			if err := report.NewFeedbackStore(rec.wizard.StateDir).Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken); err != nil {
				t.Fatal(err)
			}
			rec.wizard.HasProgram = programsOnPath(tc.programs)
			rec.wizard.LidSupported = func() bool { return tc.mac }
			var out bytes.Buffer
			rec.wizard.Out = &out
			rec.wizard.PrintGuide(installer.Choices{Custom: true, Harnesses: []string{"Claude Code"}}, true, nil)
			steps := stepsOf(t, out.String())
			at := slices.Index(steps, multiplexerStepText)
			switch {
			case tc.install && at != len(steps)-2:
				t.Fatalf("install item at %d of %d, want right before feedback: %q", at, len(steps), steps)
			case !tc.install && at >= 0:
				t.Fatalf("install item shown though a multiplexer is found: %q", steps)
			case steps[len(steps)-1] != feedbackStep:
				t.Fatalf("feedback is not last: %q", steps)
			}
		})
	}
}

// A failed install keeps the short guide: the install item is not added to it.
func TestInstallGuideFailureHasNoMultiplexerItem(t *testing.T) {
	rec := newWizardHarness(t, "")
	rec.wizard.HasProgram = programsOnPath(nil)
	var out bytes.Buffer
	rec.wizard.Out = &out
	rec.wizard.PrintGuide(installer.Choices{Custom: true, Harnesses: []string{"Claude Code"}}, true, errors.New("package failed"))
	if strings.Contains(out.String(), "Install Herdr") {
		t.Fatalf("install item on a failed install: %s", out.String())
	}
}

// The short guide holds at most three steps, in order of need: a step walkie cannot work
// without is never cut for a later one.
func TestInstallShortGuideHoldsThreeSteps(t *testing.T) {
	const more = "More options: walkie install --custom."
	linked := installer.PairResult{Linked: true}
	for _, tc := range []struct {
		name     string
		harness  string
		pairing  installer.PairResult
		settings string // what the Claude Code settings file holds; empty keeps it wired
		err      error
		want     []string // a piece of each step, in order
	}{
		{name: "linked", harness: "Claude Code", pairing: linked,
			want: []string{"run /walkie start", more}},
		{name: "not linked", harness: "Claude Code",
			want: []string{"Link WhatsApp: walkie link", "run /walkie start", more}},
		{name: "not linked and a settings file not written", harness: "Claude Code", settings: "{",
			want: []string{"Link WhatsApp: walkie link", "Merge the hook settings shown below", "run /walkie start"}},
		{name: "a failed apply", harness: "Claude Code", err: errors.New("package failed"),
			want: []string{"Fix the error above"}},
		{name: "OpenCode", harness: "OpenCode", pairing: linked,
			want: []string{"run /walkie.", more}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := newWizardHarness(t, "")
			if tc.settings != "" {
				wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", tc.settings)
			}
			if _, _, err := wiring.InstallIntegrations(rec.home, []string{tc.harness}); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			rec.wizard.Out = &out
			rec.wizard.Pairing = tc.pairing
			rec.wizard.PrintGuide(installer.Choices{Harnesses: []string{tc.harness}, Pairing: "new", Phone: "62800000001"}, true, tc.err)
			steps := stepsOf(t, out.String())
			if len(steps) != len(tc.want) || len(steps) > 3 {
				t.Fatalf("steps %q, want %d like %q", steps, len(tc.want), tc.want)
			}
			for i, want := range tc.want {
				if !strings.Contains(steps[i], want) {
					t.Fatalf("step %d is %q, want it to hold %q (all: %q)", i+1, steps[i], want, steps)
				}
			}
		})
	}
	t.Run("Codex starts with --yolo and the hook trust", func(t *testing.T) {
		home := wiringtest.HarnessHome(t, ".codex")
		var out bytes.Buffer
		rec := (&wizardH{home: home, dir: filepath.Join(home, "state"), in: strings.NewReader(""), out: &out}).wizard()
		rec.wizard.Pairing = linked
		rec.wizard.PrintGuide(installer.Choices{Harnesses: []string{"Codex"}, Pairing: "new", Phone: "62800000001"}, true, nil)
		steps := stepsOf(t, out.String())
		text := strings.Join(steps, "\n")
		if len(steps) > 3 || !strings.Contains(text, "codex --yolo") || !strings.Contains(text, "trust the walkie hook") || !strings.Contains(text, "$walkie start") {
			t.Fatalf("steps %q", steps)
		}
	})
}
