package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/daemonapi"
	"walkie/internal/installer"
	"walkie/internal/wiring"
	"walkie/internal/wiring/wiringtest"
)

// shortWizard is a wizard on the short path whose output is kept. used makes the machine a
// re-run: it has a sessions folder, so it is no first install.
func shortWizard(t *testing.T, answers string, used bool) (*wizardHarness, *bytes.Buffer) {
	t.Helper()
	rec := newWizardHarness(t, answers)
	var out bytes.Buffer
	rec.wizard.Out = &out
	if used {
		if err := os.MkdirAll(filepath.Join(rec.wizard.StateDir, "sessions"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return rec, &out
}

// saveState writes one state file the way an earlier install left it.
func saveState(t *testing.T, w *installer.Wizard, name, text string) {
	t.Helper()
	if err := os.MkdirAll(w.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.StateDir, name), []byte(text+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// customOnly is a piece of each question only walkie install --custom asks.
var customOnly = []string{"How should Walkie organise", "Use a dispatcher?", "tmux is missing", "lid closed?", "Phone alerts? Choose", "Subscribed?", "Phone alerts:"}

// shortPrompts is every question a short first install may print, in order.
var shortPrompts = []string{"Install for all of them? [Y/n]", linkPrompt, "Phone, digits only with country code, like 62812345678:", "Apply? [Y/n]"}

// The short wizard asks and sends nothing after the apply: no alert test, no topic note. A
// saved topic stays as it is, and the link made in this run changes nothing about that.
func TestInstallShortAsksAndSendsNothingAfterTheApply(t *testing.T) {
	for _, tc := range []struct {
		name, answers string
		used          bool
	}{
		{"a re-run with a saved topic", "\n\n\n", true},
		{"a topic file alone", "\n\n\n", false},
		{"a link made in this run", "\ny\n62800000001\n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// No answer here may reach a real push server, whatever the code under test asks.
			t.Setenv("WALKIE_NTFY_URL", "http://127.0.0.1:1")
			rec, out := shortWizard(t, tc.answers, tc.used)
			saveState(t, rec.wizard, "topic", "walkie-topic-kept")
			// The link works, so a custom run would send the topic to the user's own chat.
			rec.wizard.StartPairing = func(_ context.Context, choice, phone string) (installer.PairResult, error) {
				return installer.PairResult{Linked: choice == "new", NoCommunity: true}, nil
			}
			got, err := rec.wizard.Run(context.Background(), installer.Choices{})
			if err != nil || !got.Applied {
				t.Fatalf("wizard: %v, applied %v\n%s", err, got.Applied, out)
			}
			text := out.String()
			// Every question mark that ends a prompt belongs to one of the short prompts.
			rest := text
			for _, p := range shortPrompts {
				rest = strings.ReplaceAll(rest, p, "")
			}
			for _, line := range strings.Split(rest, "\n") {
				if strings.Contains(line, "? [") || strings.HasSuffix(strings.TrimSpace(line), "?") {
					t.Errorf("the short wizard asked %q:\n%s", line, text)
				}
			}
			if strings.Contains(text, "Subscribed?") || strings.Contains(text, "ntfy app") || len(rec.noted) != 0 {
				t.Errorf("alerts came up after the apply, notes %q:\n%s", rec.noted, text)
			}
			if topic := strings.TrimSpace(readText(t, filepath.Join(rec.wizard.StateDir, "topic"))); topic != "walkie-topic-kept" {
				t.Errorf("the saved topic became %q", topic)
			}
		})
	}
	t.Run("a phone the caller passed in is never kept", func(t *testing.T) {
		rec, out := shortWizard(t, "\n\n\n", false)
		got, err := rec.wizard.Run(context.Background(), installer.Choices{Pairing: "new", Phone: "62800000001"})
		if err != nil || got.Pairing != "later" || got.Phone != "" || rec.paired != "later" || rec.phone != "" {
			t.Fatalf("err %v, pairing %q with %q, started %q with %q\n%s", err, got.Pairing, got.Phone, rec.paired, rec.phone, out)
		}
	})
	t.Run("a typo at the agents prompt offers no way back", func(t *testing.T) {
		rec, out := shortWizard(t, "back\nx\n\n\n\n", false)
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{}); err != nil {
			t.Fatalf("wizard: %v\n%s", err, out)
		}
		if text := out.String(); strings.Contains(text, "or back") || strings.Count(text, "answer y or n") == 0 || strings.Count(text, "This will install walkie") != 1 {
			t.Fatalf("back was taken or offered on the short path:\n%s", text)
		}
	})
}

// The short wizard asks nothing about alerts, so it says once how to turn them on later, and
// how to link when the number is not linked. Neither line shows when it does not apply.
func TestInstallShortNamesLinkAndAlert(t *testing.T) {
	for _, tc := range []struct {
		name            string
		topic, self     string
		linked          bool
		wantAlert, link bool
	}{
		{name: "link skipped and no topic", wantAlert: true, link: true},
		{name: "a topic left off by an earlier later", topic: "off", wantAlert: true, link: true},
		{name: "a saved topic", topic: "walkie-topic-kept", link: true},
		{name: "a saved link", self: "62800000001", linked: true, wantAlert: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WALKIE_NTFY_URL", "http://127.0.0.1:1")
			rec, out := shortWizard(t, "\n\n\n", true)
			if tc.topic != "" {
				saveState(t, rec.wizard, "topic", tc.topic)
			}
			if tc.self != "" {
				saveState(t, rec.wizard, "self", tc.self)
			}
			if tc.linked {
				rec.wizard.Status = func() (daemonapi.Response, error) { return daemonapi.Response{OK: true, Status: "linked"}, nil }
			}
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{}); err != nil {
				t.Fatalf("wizard: %v\n%s", err, out)
			}
			text := out.String()
			if got := strings.Contains(strings.Join(strings.Fields(text), " "), installer.AlertsOffLine); got != tc.wantAlert {
				t.Errorf("alert line shown %v, want %v:\n%s", got, tc.wantAlert, text)
			}
			if got := strings.Contains(text, "Link WhatsApp later: walkie link."); got != tc.link {
				t.Errorf("link step shown %v, want %v:\n%s", got, tc.link, text)
			}
			if strings.Contains(text, "walkie setup") {
				t.Errorf("the guide still names walkie setup:\n%s", text)
			}
		})
	}
	t.Run("a failed apply prints no alert line", func(t *testing.T) {
		rec, out := shortWizard(t, "\n\n\n", true)
		rec.wizard.InstallPackage = func(string, string, string) error { return errors.New("disk full") }
		rec.wizard.Run(context.Background(), installer.Choices{})
		if text := out.String(); !strings.Contains(text, "Fix the error above") || strings.Contains(text, "Phone alerts are off") {
			t.Errorf("a failed apply should name the error and not the alerts:\n%s", text)
		}
	})
	t.Run("a custom run prints no alert line", func(t *testing.T) {
		var out bytes.Buffer
		rec := (&wizardH{home: wiringtest.HarnessHome(t, ".claude"), dir: t.TempDir(), in: strings.NewReader("y\n\nlater\nlater\n\ny\n"), out: &out}).wizard()
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatalf("wizard: %v\n%s", err, out.String())
		}
		if strings.Contains(out.String(), "Phone alerts are off") {
			t.Errorf("a custom run printed the alert line:\n%s", out.String())
		}
	})
}

// The short wizard asks which agents and nothing about layout, dispatcher, tmux, lid or alerts.
// A first install gets the defaults; a machine that has walkie keeps what it saved.
func TestInstallShortAsksAgentsOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		used bool
		// saved is the layout, dispatcher and topic files an earlier install left; empty is no file.
		savedLayout, savedDispatcher, savedTopic string
		// want is what apply got, and the layout and dispatcher files after it.
		layout, dispatcher, alerts string
		sleep                      bool
		fileLayout, fileDispatcher string
		row                        string
	}{
		{name: "first install", layout: "by-project", dispatcher: "none", alerts: "later", sleep: true,
			fileLayout: "by-project", fileDispatcher: "none", row: "By project · no dispatcher"},
		{name: "re-run with no layout file is Simple", used: true, alerts: "later", row: "Simple"},
		{name: "re-run keeps a saved Simple", used: true, savedLayout: "simple", alerts: "later",
			fileLayout: "simple", row: "Simple"},
		{name: "re-run keeps By project and its dispatcher", used: true, savedLayout: "by-project", savedDispatcher: "OpenCode",
			alerts: "later", fileLayout: "by-project", fileDispatcher: "OpenCode", row: "By project · dispatcher OpenCode"},
		{name: "re-run keeps a saved alert topic", used: true, savedTopic: "walkie-topic-kept", alerts: "keep", row: "Simple"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Agents, pairing later, apply.
			rec, out := shortWizard(t, "\nlater\ny\n", tc.used)
			// A Mac with the lid hold off would get the lid question on the custom path.
			rec.wizard.LidSupported = func() bool { return true }
			rec.wizard.LidPreference = func() bool { return false }
			for name, text := range map[string]string{"layout": tc.savedLayout, "dispatcher": tc.savedDispatcher, "topic": tc.savedTopic} {
				if text != "" {
					saveState(t, rec.wizard, name, text)
				}
			}
			got, err := rec.wizard.Run(context.Background(), installer.Choices{})
			if err != nil {
				t.Fatalf("wizard: %v\n%s", err, out)
			}
			text := out.String()
			for _, asked := range customOnly {
				if strings.Contains(text, asked) {
					t.Errorf("the short wizard asked %q:\n%s", asked, text)
				}
			}
			if !got.Applied || got.Layout != tc.layout || got.Dispatcher != tc.dispatcher || got.Notifications != tc.alerts ||
				got.Sleep != tc.sleep || got.Lid || got.TmuxFound || got.TmuxInstall != nil {
				t.Errorf("choices %+v", got)
			}
			if l, d := savedLayout(t, rec.wizard); l != tc.fileLayout || d != tc.fileDispatcher {
				t.Errorf("saved layout %q dispatcher %q, want %q %q", l, d, tc.fileLayout, tc.fileDispatcher)
			}
			if !strings.Contains(text, "layout          "+tc.row+"\n") {
				t.Errorf("the review does not show layout %q:\n%s", tc.row, text)
			}
			if strings.Contains(strings.Join(rec.written, "\n"), "run ") {
				t.Errorf("the short wizard ran a package command: %v", rec.written)
			}
		})
	}
	t.Run("--custom asks them all, in today's order", func(t *testing.T) {
		rec, out := shortWizard(t, "y\n2\ny\nopencode\nlater\nlater\ny\n", false)
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatalf("wizard: %v\n%s", err, out)
		}
		text := out.String()
		at := -1
		for _, asked := range []string{"Install for all of them? [Y/n/back]", "How should Walkie organise", "Use a dispatcher?", "WhatsApp pairing?", "Phone alerts? Choose", "Apply these changes?"} {
			i := strings.Index(text, asked)
			if i <= at {
				t.Fatalf("%q is missing or out of order:\n%s", asked, text)
			}
			at = i
		}
	})
	t.Run("a wrong flag prints the usage with --custom", func(t *testing.T) {
		code, _, errOut := runTestCLI(t, t.TempDir(), "install", "--nope")
		if code != 2 || errOut != "usage: walkie install [--custom] [--bundle <archive>]\n" {
			t.Fatalf("exit %d, stderr %q", code, errOut)
		}
	})
}

// linkPrompt is the one pairing question of the short wizard.
const linkPrompt = "Link a number now? Type y to link, Enter to skip:"

// Linking can get a number banned, so on the short path only a typed y or yes links one. Every
// other answer, Enter included, stores no phone and starts no link.
func TestInstallShortLinksOnlyOnATypedYes(t *testing.T) {
	phone := "62800000001"
	for _, tc := range []struct {
		name, answers   string
		pairing, number string
		warns           string
	}{
		{"Enter", "\n\ny\n", "later", "", ""},
		{"n", "\nn\ny\n", "later", "", ""},
		{"the word later", "\nlater\ny\n", "later", "", ""},
		{"a phone typed as the answer", "\n" + phone + "\ny\n", "later", "", ""},
		{"yy", "\nyy\ny\n", "later", "", ""},
		{"y and a phone", "\ny\n" + phone + "\ny\n", "new", phone, ""},
		{"Yes and a phone", "\nYes\n" + phone + "\ny\n", "new", phone, ""},
		{"y and a bad phone", "\ny\nabc\ny\n", "later", "", "that is not a phone number; pairing later"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, out := shortWizard(t, tc.answers, false)
			got, err := rec.wizard.Run(context.Background(), installer.Choices{})
			if err != nil {
				t.Fatalf("wizard: %v\n%s", err, out)
			}
			text := out.String()
			if got.Pairing != tc.pairing || got.Phone != tc.number || rec.paired != tc.pairing || rec.phone != tc.number {
				t.Fatalf("pairing %q with %q (started %q with %q), want %q with %q", got.Pairing, got.Phone, rec.paired, rec.phone, tc.pairing, tc.number)
			}
			if strings.Count(text, linkPrompt) != 1 || strings.Contains(text, "WhatsApp pairing?") {
				t.Fatalf("the short pairing step is not the one prompt:\n%s", text)
			}
			if !strings.Contains(text, strings.Split(installer.PairingRisk, "\n")[0]) || strings.Count(text, "ban") != 1 {
				t.Fatalf("the pairing text is not shown once:\n%s", text)
			}
			if asked := strings.Contains(text, "Phone, digits only"); asked != (tc.number != "" || tc.warns != "") {
				t.Fatalf("phone asked %v:\n%s", asked, text)
			}
			if tc.warns != "" && !strings.Contains(text, tc.warns) {
				t.Fatalf("no warning %q:\n%s", tc.warns, text)
			}
		})
	}
	t.Run("a closed input links nothing and writes nothing", func(t *testing.T) {
		rec, out := shortWizard(t, "\n", false)
		got, err := rec.wizard.Run(context.Background(), installer.Choices{})
		if err == nil || got.Applied || got.Phone != "" || rec.paired != "" || len(rec.written) != 0 {
			t.Fatalf("err %v, choices %+v, paired %q, wrote %v\n%s", err, got, rec.paired, rec.written, out)
		}
	})
	t.Run("a saved link gets no risk text and no prompt", func(t *testing.T) {
		rec, out := shortWizard(t, "\ny\n", true)
		saveState(t, rec.wizard, "self", phone)
		got, err := rec.wizard.Run(context.Background(), installer.Choices{})
		if err != nil {
			t.Fatalf("wizard: %v\n%s", err, out)
		}
		text := out.String()
		if got.Pairing != "reuse" || got.Phone != "" || rec.paired != "reuse" {
			t.Fatalf("pairing %q with %q, started %q", got.Pairing, got.Phone, rec.paired)
		}
		if strings.Contains(text, "ban") || strings.Contains(text, linkPrompt) || !strings.Contains(text, "saved link kept") {
			t.Fatalf("a saved link was asked about again:\n%s", text)
		}
	})
}

// The short review is six kinds of row and one question. Its yes is the yes for the install
// and for every settings file the hooks row counted; nothing is written before it.
func TestInstallShortReviewAppliesOnOneYes(t *testing.T) {
	const old = `{"model": "x", "hooks": null}`
	for _, tc := range []struct {
		name, apply string
		applied     bool
		asked       int
		fails       bool
	}{
		{"Enter", "\n", true, 1, false},
		{"y", "y\n", true, 1, false},
		{"n", "n\n", false, 1, false},
		{"another word asks again", "maybe\nn\n", false, 2, false},
		{"a closed input", "", false, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, out := wiringWizard(t, "\n\n"+tc.apply)
			wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", old)
			// Voice notes could work here, so a custom run would ask macOS for speech.
			speech := 0
			rec.wizard.VoiceNative = func() bool { return true }
			rec.wizard.VoiceFFmpeg = func() bool { return true }
			rec.wizard.SpeechAuth = func(string) (string, error) { speech++; return "not-determined", nil }
			got, err := rec.wizard.Run(context.Background(), installer.Choices{})
			if (err != nil) != tc.fails {
				t.Fatalf("wizard: %v\n%s", err, out)
			}
			text := out.String()
			claude := filepath.Join(rec.home, ".claude", "settings.json")
			codex := filepath.Join(rec.home, ".codex", "hooks.json")
			if got.Applied != tc.applied || strings.Count(text, "Apply? [Y/n]") != tc.asked {
				t.Fatalf("applied %v after %d questions, want %v after %d:\n%s", got.Applied, strings.Count(text, "Apply? [Y/n]"), tc.applied, tc.asked, text)
			}
			review := text[strings.Index(text, "3  Review"):]
			for _, label := range []string{"agents", "layout", "WhatsApp", "hooks", "keep awake", "usage counts"} {
				if !strings.Contains(review, "\n       "+label+" ") {
					t.Errorf("the review has no %q row:\n%s", label, review)
				}
			}
			if !strings.Contains(review, "hooks           2 settings files") || strings.Contains(review, "voice notes") || strings.Contains(review, "? [Y/n]\n       update") || strings.Contains(text, "update ~/") {
				t.Errorf("the review is not the short one:\n%s", review)
			}
			if speech != 0 {
				t.Errorf("the short wizard asked macOS for speech %d times", speech)
			}
			if !tc.applied {
				if len(rec.written) != 0 || rec.paired != "" || readText(t, claude) != old || len(backupsOf(t, claude)) != 0 {
					t.Fatalf("wrote %v, paired %q, settings %q, without a yes", rec.written, rec.paired, readText(t, claude))
				}
				if _, err := os.Lstat(codex); !os.IsNotExist(err) {
					t.Fatalf("%s exists without a yes: %v", codex, err)
				}
				if !tc.fails && !strings.Contains(text, "nothing was changed") {
					t.Fatalf("a no did not say nothing was changed:\n%s", text)
				}
				return
			}
			if gaps := wiring.MissingWiring(rec.home, []string{"Claude Code", "Codex"}); len(gaps) != 0 {
				t.Fatalf("hooks still missing after the yes: %+v", gaps)
			}
			if backups := backupsOf(t, claude); len(backups) != 1 || readText(t, backups[0]) != old {
				t.Fatalf("backups %v, want one holding the old bytes", backups)
			}
			if !strings.Contains(readText(t, claude), `"model": "x"`) {
				t.Fatalf("the user's key was lost:\n%s", readText(t, claude))
			}
		})
	}
	t.Run("a file walkie will not write says so and stays", func(t *testing.T) {
		rec, out := wiringWizard(t, "\n\ny\n")
		wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", "{")
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{}); err != nil {
			t.Fatalf("wizard: %v\n%s", err, out)
		}
		text := out.String()
		review := text[strings.Index(text, "3  Review"):strings.Index(text, "Apply? [Y/n]")]
		if !strings.Contains(review, "hooks           1 settings file") || !strings.Contains(strings.Join(strings.Fields(review), " "), "~/.claude/settings.json: not written it is not valid hook settings") {
			t.Fatalf("the review does not name the file it leaves:\n%s", review)
		}
		if readText(t, filepath.Join(rec.home, ".claude", "settings.json")) != "{" {
			t.Fatal("a file walkie cannot read was written")
		}
	})
	t.Run("--custom still asks per file and applies only on a typed y", func(t *testing.T) {
		rec, out := wiringWizard(t, "y\n\nlater\nlater\n\n\n\n")
		wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", old)
		got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
		if err != nil {
			t.Fatalf("wizard: %v\n%s", err, out)
		}
		text := out.String()
		if got.Applied || len(rec.written) != 0 || !strings.Contains(text, "update ~/.claude/settings.json") || !strings.Contains(text, "Apply these changes? [y/N]") {
			t.Fatalf("applied %v, wrote %v:\n%s", got.Applied, rec.written, text)
		}
	})
}
