package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/buildinfo"
	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/daemonapi"
	"walkie/internal/installer"
	"walkie/internal/platform"
	"walkie/internal/releases"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/wiring"
	"walkie/internal/wiring/wiringtest"
	"walkie/internal/workspaces"
)

// wizardHarness is a home with the folders of two harnesses, and a wizard whose writes are
// recorded instead of performed.
type wizardHarness struct {
	home    string
	wizard  *installer.Wizard
	written []string
	paired  string
	phone   string
	// removed is what the recorded integration step reports it took out.
	removed []string
	// noted is each text the own-chat note seam took; noteFail, when set, picks the
	// texts it refuses.
	noted    []string
	noteFail func(text string) bool
}

func newWizardHarness(t *testing.T, answers string) *wizardHarness {
	t.Helper()
	// A Mac test that says yes to the lid must never reach real sudo or visudo. Tests that
	// check the lid set their own stub on top of this one.
	oldLid := upkeep.LidCommand
	upkeep.LidCommand = func(name string, _ ...string) error { return errors.New(name + " never runs in a test") }
	t.Cleanup(func() { upkeep.LidCommand = oldLid })
	home := t.TempDir()
	for _, rel := range []string{".claude", ".config/opencode"} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Claude Code is wired already, so these tests get no hook question at the Review.
	wiringtest.WriteSettings(t, home, ".claude/settings.json", claudeWired)
	// The state folder a cli resolves in this home when nothing else is set.
	rec := &wizardH{home: home, in: strings.NewReader(answers), out: io.Discard, dir: filepath.Join(home, ".local", "state", "walkie")}
	return rec.wizard()
}

// wizardH builds a wizard over a scripted reader with recording seams.
type wizardH struct {
	home string
	in   io.Reader
	out  io.Writer
	// dir is the state folder the cli resolved; empty in tests that do not care.
	dir string
}

func (h *wizardH) wizard() *wizardHarness {
	w := cmdline.NewWizard(&cmdline.CLI{Env: clienv.Env{Dir: h.dir, In: h.in, Out: h.out}})
	w.Home = h.home
	rec := &wizardHarness{home: h.home, wizard: w}
	w.InstallPackage = func(bundle, home, version string) error {
		rec.written = append(rec.written, "package "+version)
		if err := os.MkdirAll(filepath.Join(home, ".local", "share", "walkie", "versions", version), 0700); err != nil {
			return err
		}
		return os.MkdirAll(filepath.Join(home, ".local", "bin"), 0700)
	}
	w.ApplyIntegrations = func(home string, selected []string) ([]string, []string, error) {
		rec.written = append(rec.written, "integrations "+strings.Join(selected, ","))
		return selected, rec.removed, nil
	}
	// No network in a test: the pinned release is a local bundle.
	w.FetchRelease = func(context.Context) (string, string, error) {
		rec.written = append(rec.written, "release 1.0.0")
		return "walkie_1.0.0_bundle.tar.gz", "1.0.0", nil
	}
	w.ApplySleep = func(enable bool) error {
		if enable {
			rec.written = append(rec.written, "sleep on")
		}
		return nil
	}
	// Tests run as Linux unless they say otherwise, so the macOS-only lid question does not
	// shift the scripted answers of tests that are not about the lid.
	w.LidSupported = func() bool { return false }
	// No test depends on the real ffmpeg or platform for the voice line.
	w.VoiceNative = func() bool { return false }
	w.VoiceFFmpeg = func() bool { return false }
	w.SpeechAuth = func(string) (string, error) { return "", errors.New("no speech helper in tests") }
	// No test sees a real login service unless it says so.
	w.LoginActive = func() bool { return false }
	// tmux is found and nothing really installs it: a test never runs a package manager.
	w.HasTmux = func() bool { return true }
	// Only tmux is on this computer unless a test says otherwise, so no run depends on the
	// real PATH.
	w.HasProgram = func(name string) bool { return name == "tmux" }
	w.RunPackage = func(argv []string) error {
		rec.written = append(rec.written, "run "+strings.Join(argv, " "))
		return nil
	}
	w.StartPairing = func(_ context.Context, choice, phone string) (installer.PairResult, error) {
		rec.paired = choice
		rec.phone = phone
		return installer.PairResult{}, nil
	}
	// The wait for the WhatsApp link never asks a real daemon or waits real time in a test.
	w.LinkedCheck = func() bool { return false }
	w.MakeCommunity = func(context.Context) error { return nil }
	w.NewCode = func(context.Context, string, string) (installer.PairResult, error) {
		return installer.PairResult{}, nil
	}
	w.CodeLife = func() time.Duration { return time.Hour }
	w.LinkTick = time.Millisecond
	// No test sends to a real WhatsApp: the Announcement send is recorded.
	w.SendNote = func(text string) bool {
		if rec.noteFail != nil && rec.noteFail(text) {
			return false
		}
		rec.noted = append(rec.noted, text)
		return true
	}
	return rec
}

func TestInstallWizardAppliesOnlyAfterReview(t *testing.T) {
	// Yes to the machine, all detected harnesses, pairing later, both options off, then yes.
	rec := newWizardHarness(t, "y\n\nlater\nlater\ny\n")
	got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
	if err != nil {
		t.Fatalf("wizard: %v", err)
	}
	// A first install turns sleep prevention on.
	if !got.Applied || got.Pairing != "later" || !got.Sleep {
		t.Fatalf("choices %+v", got)
	}
	joined := strings.Join(rec.written, "\n")
	if !strings.Contains(joined, "integrations Claude Code,OpenCode") {
		t.Fatalf("writes %v", rec.written)
	}
	if rec.paired != "later" {
		t.Fatalf("pairing %q", rec.paired)
	}
	// Nothing was written before the review: a run that stops there leaves no trace.
	quiet := newWizardHarness(t, "y\n\nlater\nlater\nn\n")
	if _, err := quiet.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatalf("cancelled wizard: %v", err)
	}
	if len(quiet.written) != 0 || quiet.paired != "" {
		t.Fatalf("a cancelled install wrote %v and paired %q", quiet.written, quiet.paired)
	}
}

// Linking a new number can get it banned, so the wizard shows the risk and links only after
// a typed y. Any other answer pairs later and never asks for the phone.
func TestWizardDeclinedRiskPairsLater(t *testing.T) {
	phone := "62800000001"
	for _, tc := range []struct {
		name, answers   string
		pairing, number string
	}{
		{"no", "y\n\nnew\nn\nlater\ny\n", "later", ""},
		{"empty", "y\n\nnew\n\nlater\ny\n", "later", ""},
		{"typo", "y\n\nnew\nx\nlater\ny\n", "later", ""},
		{"yes", "y\n\nnew\ny\n" + phone + "\nlater\ny\n", "new", phone},
		{"capital yes", "y\n\nnew\nY\n" + phone + "\nlater\ny\n", "new", phone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := newWizardHarness(t, tc.answers)
			var out bytes.Buffer
			rec.wizard.Out = &out
			got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			if err != nil {
				t.Fatalf("wizard: %v\n%s", err, out.String())
			}
			if got.Pairing != tc.pairing || rec.paired != tc.pairing || rec.phone != tc.number {
				t.Fatalf("pairing %q (started %q with %q), want %q with %q", got.Pairing, rec.paired, rec.phone, tc.pairing, tc.number)
			}
			text := out.String()
			for _, line := range strings.Split(installer.PairingRisk, "\n") {
				if !strings.Contains(text, line) {
					t.Fatalf("the risk line %q is missing:\n%s", line, text)
				}
			}
			// The risk is said once and calmly: one mention of a ban, the new words, no old heading.
			if n := strings.Count(text, "ban"); n != 1 {
				t.Fatalf("the pairing step names a ban %d times, want 1:\n%s", n, text)
			}
			if !strings.Contains(text, "walkie links to your own number.") || strings.Contains(text, "Before you link a number") {
				t.Fatalf("the pairing step shows the old risk words:\n%s", text)
			}
			asked := strings.Contains(text, "Phone, digits only")
			if asked != (tc.pairing == "new") {
				t.Fatalf("phone asked %v for pairing %q:\n%s", asked, tc.pairing, text)
			}
			if declined := strings.Contains(text, "not accepted; pairing later"); declined != (tc.pairing == "later") {
				t.Fatalf("decline warning %v for pairing %q:\n%s", declined, tc.pairing, text)
			}
		})
	}
}

// The wizard's own pairing runs after the user typed y, so it hands setup the consent flag.
// Setup saves the number only with that flag, so a saved number proves it was passed.
func TestWizardPairingPassesTheConsentToSetup(t *testing.T) {
	noPushEnv(t)
	old := platform.SpawnDaemon
	platform.SpawnDaemon = func(string) error { return daemonapi.ErrNoDaemon }
	t.Cleanup(func() { platform.SpawnDaemon = old })
	dir := t.TempDir()
	w := cmdline.NewWizard(&cmdline.CLI{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}})
	// No daemon runs in a test, so the pairing itself fails after the number is saved.
	if _, err := w.StartPairing(context.Background(), "new", "62800000001"); err == nil {
		t.Fatal("pairing with no daemon should report it did not finish")
	}
	if got := strings.TrimSpace(statedir.SessionFile(dir, "self")); got != "62800000001" {
		t.Fatalf("self is %q: the wizard did not pass --accept-risk", got)
	}
}

// Reuse keeps a link the user already made, and later links nothing, so neither shows the risk.
func TestWizardReuseAndLaterShowNoRisk(t *testing.T) {
	for _, choice := range []string{"reuse", "later"} {
		t.Run(choice, func(t *testing.T) {
			rec := newWizardHarness(t, "y\n\n"+choice+"\nlater\ny\n")
			state := filepath.Join(rec.home, ".local", "state", "walkie")
			if err := os.MkdirAll(state, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, "self"), []byte("62800000001\n"), 0600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			rec.wizard.Out = &out
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
				t.Fatalf("wizard: %v", err)
			}
			if rec.paired != choice {
				t.Fatalf("pairing %q, want %q", rec.paired, choice)
			}
			if strings.Contains(out.String(), "ban") {
				t.Fatalf("%s showed the risk:\n%s", choice, out.String())
			}
		})
	}
}

func TestInstallWizardLeavesEverythingAloneOnEOF(t *testing.T) {
	// The input ends at different steps: every one of them is a cancel with no writes.
	for _, answers := range []string{"", "y\n", "y\n2\n", "y\n2\n\n", "y\n\n", "y\n\nlater\n", "y\n\nlater\nlater\n"} {
		rec := newWizardHarness(t, answers)
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err == nil {
			t.Fatalf("answers %q: the wizard should report the closed input", answers)
		}
		if len(rec.written) != 0 || rec.paired != "" {
			t.Fatalf("answers %q: wrote %v", answers, rec.written)
		}
	}
}

func TestInstallWizardPrefersWhatTheUserPicked(t *testing.T) {
	// No to all, then only OpenCode. A first install turns sleep on and leaves login alone.
	rec := newWizardHarness(t, "n\nopencode\n\nlater\nlater\ny\n")
	got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
	if err != nil {
		t.Fatalf("wizard: %v", err)
	}
	if len(got.Harnesses) != 1 || got.Harnesses[0] != "OpenCode" {
		t.Fatalf("harnesses %v", got.Harnesses)
	}
	if !got.Sleep {
		t.Fatal("a first install left sleep prevention off")
	}
	joined := strings.Join(rec.written, "\n")
	for _, want := range []string{"integrations OpenCode", "sleep on"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("writes %v lack %q", rec.written, want)
		}
	}
	if strings.Contains(joined, "login on") {
		t.Fatalf("writes %v turned login on with no question", rec.written)
	}
}

func TestInstallWizardReentryIsUsable(t *testing.T) {
	// A second run finds the state folder and no longer offers "reuse" as nothing.
	rec := newWizardHarness(t, "y\n\nreuse\nlater\ny\n")
	if err := os.MkdirAll(filepath.Join(rec.home, ".local", "state", "walkie"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rec.home, ".local", "state", "walkie", "self"), []byte("62800000001"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
	if err != nil {
		t.Fatalf("wizard: %v", err)
	}
	if got.Pairing != "reuse" || !got.Applied {
		t.Fatalf("choices %+v", got)
	}
	// Deferred pairing still leaves an installed app.
	later := newWizardHarness(t, "y\n\nlater\nlater\ny\n")
	got, err = later.wizard.Run(context.Background(), installer.Choices{Custom: true})
	if err != nil || !got.Applied || got.Pairing != "later" {
		t.Fatalf("deferred pairing: %+v %v", got, err)
	}
	if !strings.Contains(strings.Join(later.written, "\n"), "integrations") {
		t.Fatalf("a deferred pairing must still install: %v", later.written)
	}
}

func TestInstallWizardUsesTheResolvedStateFolder(t *testing.T) {
	// The state folder is where the cli resolved it (XDG_STATE_HOME here), never a fixed
	// path under home: a choice written elsewhere is one the daemon never reads.
	home := t.TempDir()
	for _, rel := range []string{".claude", ".config/opencode"} {
		os.MkdirAll(filepath.Join(home, rel), 0700)
	}
	wiringtest.WriteSettings(t, home, ".claude/settings.json", claudeWired)
	state := filepath.Join(t.TempDir(), "xdg", "walkie")
	os.MkdirAll(state, 0700)
	os.WriteFile(filepath.Join(state, "self"), []byte("62800000001\n"), 0600)
	// Reuse the pairing there, then yes. A state folder with a pairing is a re-run, so sleep stays as it was.
	rec := (&wizardH{home: home, in: strings.NewReader("y\n\nreuse\nlater\ny\n"), out: io.Discard, dir: state}).wizard()
	rec.wizard.ApplySleep = cmdline.NewWizard(&cmdline.CLI{Env: clienv.Env{Dir: state}}).ApplySleep
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatalf("wizard: %v", err)
	}
	if rec.paired != "reuse" {
		t.Fatalf("the existing pairing in the state folder was not offered: pairing %q", rec.paired)
	}
	if upkeep.SleepPreference(&clienv.Env{Dir: state}) {
		t.Fatal("a re-run turned sleep prevention on")
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "state", "walkie")); !os.IsNotExist(err) {
		t.Fatalf("the wizard wrote to a state folder nobody resolved: %v", err)
	}
}

// runWizardOutput runs a scripted wizard with color on or off and returns what it printed.
func runWizardOutput(t *testing.T, answers string, color bool) string {
	t.Helper()
	home := t.TempDir()
	for _, rel := range []string{".claude", ".config/opencode"} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0700); err != nil {
			t.Fatal(err)
		}
	}
	wiringtest.WriteSettings(t, home, ".claude/settings.json", claudeWired)
	var out bytes.Buffer
	rec := (&wizardH{home: home, in: strings.NewReader(answers), out: &out, dir: filepath.Join(home, ".local", "state", "walkie")}).wizard()
	rec.wizard.Color = color
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatalf("wizard: %v", err)
	}
	return out.String()
}

func TestInstallWizardStepGuidance(t *testing.T) {
	for _, color := range []bool{false, true} {
		for _, saved := range []bool{false, true} {
			rec := newWizardHarness(t, "y\n\nlater\n\nn\n")
			var buf bytes.Buffer
			rec.wizard.Out, rec.wizard.Color = &buf, color
			if saved {
				if err := os.MkdirAll(rec.wizard.StateDir, 0700); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"topic", "self"} {
					if err := os.WriteFile(filepath.Join(rec.wizard.StateDir, name), []byte("saved\n"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			choices, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			if err != nil {
				t.Fatal(err)
			}
			want := "ntfy"
			if saved {
				want = "keep"
			}
			if choices.Notifications != want || len(rec.written) != 0 {
				t.Fatalf("defaults or refusal changed: %+v, writes %v", choices, rec.written)
			}
			out := buf.String()
			// Strip styling so both terminal modes must carry the same guidance.
			out = regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(out, "")
			last := -1
			for _, heading := range []string{"1  Coding agents", "2  Connect WhatsApp", "3  Phone alerts", "4  Review and apply"} {
				i := strings.Index(out, heading)
				if i <= last {
					t.Fatalf("missing or unordered heading %q:\n%s", heading, out)
				}
				last = i
			}
			for _, pair := range [][2]string{
				{"Walkie connects to the coding agents", "Install for all"},
				{"Link Walkie to your WhatsApp account", "WhatsApp pairing"},
				{"own WhatsApp account", "Phone alerts? Choose"},
				{"Nothing changes until you say yes", "Apply these changes?"},
			} {
				if a, b := strings.Index(out, pair[0]), strings.Index(out, pair[1]); a < 0 || b < 0 || a >= b {
					t.Errorf("guidance %q must precede %q", pair[0], pair[1])
				}
			}

			if saved && !strings.Contains(out, "keep     keep your saved alert settings") {
				t.Errorf("saved alert settings but no keep choice")
			}
			// A saved pairing makes this a re-run, so the review shows sleep off.
			sleepLine := "off: walkie sleep off"
			if saved {
				sleepLine = "on:  walkie sleep on"
			}
			for _, guidance := range []string{"own WhatsApp account", "free push app", "recommended", "Reading and replying", "the free ntfy.sh service", "your own ntfy server", "set up later; saved settings stay", sleepLine, "on:  walkie login on", "where your shell finds commands"} {
				if !strings.Contains(out, guidance) {
					t.Errorf("missing guidance %q", guidance)
				}
			}
		}
	}
}

// A pairing answer that is not an option, so the run also prints a warning.
const wizardAnswersWithWarning = "y\n\nnope\nlater\ny\n"

func TestInstallWizardAnswersOnTheQuestionLine(t *testing.T) {
	out := runWizardOutput(t, wizardAnswersWithWarning, false)
	if strings.Contains(out, "\x1b") {
		t.Fatalf("color off still printed an escape code:\n%q", out)
	}
	// The cursor waits one space after each question, so the answer lands on its line.
	for _, q := range []string{
		"Install for all of them? [Y/n/back]",
		"WhatsApp pairing? Choose 1-2 [2]:",
		"Phone alerts? Choose 1-3 [1]:",
		"Apply these changes? [y/N]",
	} {
		if !strings.Contains(out, q+" ") || strings.Contains(out, q+"\n") {
			t.Fatalf("question %q does not end with one space and no newline:\n%q", q, out)
		}
	}
}

func TestWizardColorStyles(t *testing.T) {
	out := runWizardOutput(t, wizardAnswersWithWarning, true)
	for _, want := range []string{
		"\x1b[1mwalkie install\x1b[0m",
		"\x1b[1;34m  1 \x1b[0m\x1b[1m Coding agents\x1b[0m",
		"\x1b[1m     Install for all of them? \x1b[0m\x1b[1;34m[Y/n/back]\x1b[0m ",
		"\x1b[1m     WhatsApp pairing? Choose 1-2 \x1b[0m\x1b[1;34m[2]\x1b[0m\x1b[1m:\x1b[0m ",
		"\x1b[1;34m  4 \x1b[0m\x1b[1m Review and apply\x1b[0m",
		"\x1b[1m     Apply these changes? \x1b[0m\x1b[1;34m[y/N]\x1b[0m ",
		"\x1b[90m     this computer   " + releases.CurrentTarget() + "\x1b[0m",
		"\x1b[90m       pairing         later\x1b[0m",
		"\x1b[31m     ▲ not an option; pairing later\x1b[0m",
		"\x1b[34m✓ walkie is installed\x1b[0m",
		"     add this line yourself after the install:",
		installer.LinkStep,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%q", want, out)
		}
	}
}

// specIntro is the spec's intro, word for word. The wizard may wrap it onto shorter lines,
// so the test joins the lines back before it compares.
const specIntro = "This will install walkie, a WhatsApp channel for your coding agents. Each agent session gets its own WhatsApp group: it sends you status and questions there, and your replies in that group go back to that session, so you can walk away from the terminal."

func TestInstallWizardOpensWithTheIntro(t *testing.T) {
	// Both runs share one home. If the first run saved a mark that the intro was shown,
	// the second run would skip it.
	home := t.TempDir()
	for _, rel := range []string{".claude", ".config/opencode"} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0700); err != nil {
			t.Fatal(err)
		}
	}
	wiringtest.WriteSettings(t, home, ".claude/settings.json", claudeWired)
	for _, c := range []struct {
		name         string
		color        bool
		title, step1 string
	}{
		{"color off", false, "walkie install", "  1  Coding agents"},
		{"color on", true, "\x1b[1mwalkie install\x1b[0m", "\x1b[1;34m  1 \x1b[0m\x1b[1m Coding agents\x1b[0m"},
	} {
		var buf bytes.Buffer
		rec := (&wizardH{home: home, in: strings.NewReader(wizardAnswersWithWarning), out: &buf, dir: filepath.Join(home, ".local", "state", "walkie")}).wizard()
		rec.wizard.Color = c.color
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatalf("%s: wizard: %v", c.name, err)
		}
		out := buf.String()
		if n := strings.Count(out, "This will install walkie"); n != 1 {
			t.Fatalf("%s: intro printed %d times, want once:\n%q", c.name, n, out)
		}
		// The title, a blank line, the intro, a blank line, then step 1.
		rest, ok := strings.CutPrefix(out, c.title+"\n\n")
		if !ok {
			t.Fatalf("%s: run does not open with the title and a blank line:\n%q", c.name, out)
		}
		intro, _, ok := strings.Cut(rest, "\n\n"+c.step1+"\n")
		if !ok {
			t.Fatalf("%s: no blank line and step 1 after the intro:\n%q", c.name, out)
		}
		if strings.Contains(intro, "\x1b") {
			t.Fatalf("%s: the intro has a color code:\n%q", c.name, intro)
		}
		if strings.Contains(intro, "\n\n") {
			t.Fatalf("%s: the intro is not one block:\n%q", c.name, intro)
		}
		for _, line := range strings.Split(intro, "\n") {
			if len(line) > 90 {
				t.Fatalf("%s: intro line is %d characters, want 90 or less: %q", c.name, len(line), line)
			}
		}
		if got := strings.Join(strings.Fields(intro), " "); got != specIntro {
			t.Fatalf("%s: intro text is\n%q\nwant\n%q", c.name, got, specIntro)
		}
	}
}

func TestWizardColorOnlyOnATerminal(t *testing.T) {
	// /dev/null is a character device, the same kind of file a terminal is.
	tty, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	plain, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	for _, c := range []struct {
		name    string
		out     io.Writer
		noColor string
		want    bool
	}{
		{"terminal", tty, "", true},
		{"terminal with NO_COLOR", tty, "1", false},
		{"regular file", plain, "", false},
		{"buffer", &bytes.Buffer{}, "", false},
	} {
		if got := installer.WantColor(c.out, c.noColor); got != c.want {
			t.Errorf("%s: WantColor = %v, want %v", c.name, got, c.want)
		}
	}
	// cmdline.NewWizard reads NO_COLOR itself.
	t.Setenv("NO_COLOR", "1")
	if cmdline.NewWizard(&cmdline.CLI{Env: clienv.Env{Out: tty}}).Color {
		t.Error("NO_COLOR=1 left color on")
	}
	t.Setenv("NO_COLOR", "")
	if !cmdline.NewWizard(&cmdline.CLI{Env: clienv.Env{Out: tty}}).Color {
		t.Error("an empty NO_COLOR on a terminal left color off")
	}
}

// wiringWizard is a wizard over a home with Claude Code, Codex and OpenCode folders, whose
// output is captured.
func wiringWizard(t *testing.T, answers string) (*wizardHarness, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	for _, rel := range []string{".claude", ".codex", ".config/opencode"} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0700); err != nil {
			t.Fatal(err)
		}
	}
	out := &bytes.Buffer{}
	rec := (&wizardH{home: home, in: strings.NewReader(answers), out: out, dir: filepath.Join(home, ".local", "state", "walkie")}).wizard()
	return rec, out
}

// claudeWired lists all seven Claude Code hooks.
const claudeWired = `{"hooks": {
  "PreToolUse": [{"matcher": "AskUserQuestion", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-ask-guard.sh"}]},
                 {"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-watch-guard.sh"}]},
                 {"matcher": "Skill", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-skill-seen.sh"}]}],
  "Stop": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-watch-guard.sh"}]}],
  "SessionStart": [{"matcher": "resume", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-resume-hint.sh"}]}],
  "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-channel-hint.sh"}]}],
  "PermissionRequest": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-permission-guard.sh", "timeout": 660}]}],
  "StopFailure": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-harness-event.sh"}]}]
}}`

func TestInstallWizardShowsWiring(t *testing.T) {
	// No to the Codex question, so both files get their snippet after the install.
	rec, out := wiringWizard(t, "y\n\nlater\nlater\nn\ny\n")
	wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", "{")
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatalf("wizard: %v", err)
	}
	text := out.String()
	claude := filepath.Join(rec.home, ".claude", "settings.json")
	codex := filepath.Join(rec.home, ".codex", "hooks.json")
	review := reviewOf(text)
	// The broken file keeps its line with the reason; the missing Codex file gets a question.
	if strings.Count(review, ": not written\n") != 1 {
		t.Fatalf("want one Review line, for the broken file:\n%s", review)
	}
	if !strings.Contains(strings.Join(strings.Fields(review), " "), "~/.claude/settings.json: not written it is not valid hook settings") {
		t.Fatalf("the Claude Code Review line lacks its reason:\n%s", review)
	}
	if strings.Contains(review, "update ~/.claude/settings.json") {
		t.Fatalf("a file walkie cannot read got a question:\n%s", review)
	}
	if !strings.Contains(review, "update ~/.codex/hooks.json (3 changes, new file)? [Y/n]") {
		t.Fatalf("the missing Codex file got no question:\n%s", review)
	}
	if _, err := os.Lstat(codex); !os.IsNotExist(err) {
		t.Fatalf("a no still created %s: %v", codex, err)
	}
	// The blocks come last, after the install is reported.
	after := text[strings.Index(text, "Next steps"):]
	for _, want := range []string{"merge this into " + claude, "merge this into " + codex, "walkie-watch-guard.sh", "^request_user_input$"} {
		if !strings.Contains(after, want) {
			t.Fatalf("the output after the install lacks %q:\n%s", want, after)
		}
	}
	if strings.Contains(text[:strings.Index(text, "Next steps")], "merge this into") {
		t.Fatalf("a wiring block came before the install was reported:\n%s", text)
	}
	// Only the Codex block gets the trust line, and the broken file's reason shows once.
	if n := strings.Count(after, "open /hooks and trust the walkie hook"); n != 1 {
		t.Fatalf("want the Codex trust line once, got %d:\n%s", n, after)
	}
	if n := strings.Count(text, "it is not valid hook settings"); n != 1 {
		t.Fatalf("want the invalid-JSON reason once, got %d:\n%s", n, text)
	}
}

func TestInstallWizardShowsStaleWiring(t *testing.T) {
	// Codex is no longer picked, its hook file went, and its settings still run it.
	rec, out := wiringWizard(t, "n\nclaude code, opencode\n\nlater\nlater\ny\n")
	wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", claudeWired)
	wiringtest.WriteSettings(t, rec.home, ".codex/hooks.json", `{"hooks": {"PreToolUse": [{"matcher": "^request_user_input$", "hooks": [{"type": "command", "command": "~/.codex/hooks/walkie-ask-guard.sh"}]}]}}`)
	rec.removed = []string{filepath.Join(rec.home, ".codex", "hooks", "walkie-ask-guard.sh")}
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatalf("wizard: %v", err)
	}
	want := "remove the entry that runs ~/.codex/hooks/walkie-ask-guard.sh from " + filepath.Join(rec.home, ".codex", "hooks.json")
	if !strings.Contains(out.String(), want) {
		t.Fatalf("output lacks %q:\n%s", want, out.String())
	}
}

func TestInstallWizardShowsWiringWhenPairingFails(t *testing.T) {
	// No to both hook questions, so the snippets are what the user gets.
	rec, out := wiringWizard(t, "y\n\nlater\nlater\nn\nn\ny\n")
	rec.wizard.StartPairing = func(context.Context, string, string) (installer.PairResult, error) {
		return installer.PairResult{}, errors.New("pairing did not finish")
	}
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err == nil {
		t.Fatal("the pairing error was lost")
	}
	// The hook files are on disk already, so the user still needs to see how to wire them.
	if !strings.Contains(out.String(), "merge this into "+filepath.Join(rec.home, ".claude", "settings.json")) {
		t.Fatalf("no wiring after a failed pairing:\n%s", out.String())
	}
}

func TestInstallWizardQuietWhenWired(t *testing.T) {
	rec, out := wiringWizard(t, "n\nclaude code, opencode\n\nlater\nlater\ny\n")
	wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", claudeWired)
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatalf("wizard: %v", err)
	}
	for _, unwanted := range []string{"hooks need wiring", "merge this into", "remove the entry", "update the hooks", "Hooks:"} {
		if strings.Contains(out.String(), unwanted) {
			t.Fatalf("every hook is wired, yet the output has %q:\n%s", unwanted, out.String())
		}
	}
	if backups := backupsOf(t, filepath.Join(rec.home, ".claude", "settings.json")); len(backups) != 0 {
		t.Fatalf("a repeat install made backups %v", backups)
	}
}

// reviewOf is the output up to the apply question: the Review screen and what came before.
// voiceActionable says whether a voice line asks the user to do something.
func voiceActionable(line string) bool {
	return strings.Contains(line, "need ffmpeg") || strings.Contains(line, "Speech Recognition is off")
}

// hasVoiceStep says whether the next steps hold the voice line as a step, wrapped or not.
func hasVoiceStep(guide, line string) bool {
	squash := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	return strings.Contains(squash(guide), squash("Voice notes: "+strings.TrimPrefix(strings.TrimSpace(line), "voice notes: ")))
}

// reviewHas says whether the review shows a "label: value" line as a row. A row may wrap its
// value onto a second line, so spacing and line breaks do not count.
func reviewHas(review, line string) bool {
	squash := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	label, value, _ := strings.Cut(line, ": ")
	return strings.Contains(squash(review), squash(label+" "+value))
}

func reviewOf(text string) string {
	if i := strings.Index(text, "Apply these changes?"); i >= 0 {
		return text[:i]
	}
	return text
}

// backupsOf lists the backups walkie made of one settings file.
func backupsOf(t *testing.T, settings string) []string {
	t.Helper()
	found, err := filepath.Glob(settings + ".walkie-*.bak")
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestInstallWizardWritesWiringOnYes(t *testing.T) {
	// Empty answers take the default yes for both settings files.
	rec, out := wiringWizard(t, "y\n\nlater\nlater\n\n\ny\n")
	// A null hooks key counts as no hooks, so the question is still asked.
	const old = `{"model": "x", "hooks": null}`
	wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", old)
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatalf("wizard: %v", err)
	}
	text := out.String()
	claude := filepath.Join(rec.home, ".claude", "settings.json")
	review := reviewOf(text)
	for _, want := range []string{
		"update ~/.claude/settings.json (8 changes, backup kept)? [Y/n]",
		"update ~/.codex/hooks.json (3 changes, new file)? [Y/n]",
	} {
		if !strings.Contains(review, want) {
			t.Fatalf("the Review lacks %q:\n%s", want, review)
		}
	}
	if strings.Contains(text, "hooks need wiring") || strings.Contains(text, "merge this into") {
		t.Fatalf("a file the user let walkie write still got the manual steps:\n%s", text)
	}
	backups := backupsOf(t, claude)
	if len(backups) != 1 || readText(t, backups[0]) != old {
		t.Fatalf("backups %v, want one holding the old bytes", backups)
	}
	after := text[strings.Index(text, "Apply these changes?"):]
	for _, want := range []string{
		installer.MarkLine("    hooks         ~/.claude/settings.json  8 changes", "✓"),
		"backup " + strings.Replace(backups[0], rec.home, "~", 1),
		installer.MarkLine("    hooks         ~/.codex/hooks.json  3 changes", "✓"),
		"open /hooks and trust the walkie hook",
	} {
		if !strings.Contains(after, want) {
			t.Fatalf("the output after the review lacks %q:\n%s", want, after)
		}
	}
	if gaps := wiring.MissingWiring(rec.home, []string{"Claude Code", "Codex"}); len(gaps) != 0 {
		t.Fatalf("hooks still missing after a yes: %+v", gaps)
	}
	if !strings.Contains(readText(t, claude), `"model": "x"`) {
		t.Fatalf("the user's key was lost:\n%s", readText(t, claude))
	}
}

func TestInstallWizardOnlyAYesWritesTheSettings(t *testing.T) {
	for answer, wantWrite := range map[string]bool{"": true, "y": true, "Y": true, "yes": true, " YES ": true, "n": false, "N": false, "no": false, "nope": false, "x": false} {
		t.Run(answer, func(t *testing.T) {
			rec, _ := wiringWizard(t, "n\nclaude code, opencode\n\nlater\nlater\n"+answer+"\ny\n")
			wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", `{}`)
			claude := filepath.Join(rec.home, ".claude", "settings.json")
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
				t.Fatalf("wizard: %v", err)
			}
			if wrote := readText(t, claude) != `{}`; wrote != wantWrite {
				t.Fatalf("answer %q: settings written = %v, want %v", answer, wrote, wantWrite)
			}
			if made := len(backupsOf(t, claude)) != 0; made != wantWrite {
				t.Fatalf("answer %q: backup made = %v, want %v", answer, made, wantWrite)
			}
		})
	}
}

func TestInstallWizardHookQuestionEOFChangesNothing(t *testing.T) {
	rec, _ := wiringWizard(t, "y\n\nlater\nlater\n")
	wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", `{}`)
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want the closed input", err)
	}
	if len(rec.written) != 0 {
		t.Fatalf("a cancelled install wrote %v", rec.written)
	}
	if body := readText(t, filepath.Join(rec.home, ".claude", "settings.json")); body != `{}` {
		t.Fatalf("settings = %q, want them untouched", body)
	}
}

func TestInstallWizardAsksNothingForAFileItCannotWrite(t *testing.T) {
	for name, c := range map[string]struct {
		setup  func(t *testing.T, home string)
		reason string
	}{
		"hooks is an array": {
			setup: func(t *testing.T, home string) {
				wiringtest.WriteSettings(t, home, ".claude/settings.json", `{"hooks": []}`)
			},
			reason: "it is not valid hook settings",
		},
		"symlink": {
			setup: func(t *testing.T, home string) {
				wiringtest.WriteSettings(t, home, "elsewhere.json", `{}`)
				if err := os.Symlink(filepath.Join(home, "elsewhere.json"), filepath.Join(home, ".claude", "settings.json")); err != nil {
					t.Fatal(err)
				}
			},
			reason: wiring.SymlinkReason,
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Only the Codex question is asked, and it gets a no.
			rec, out := wiringWizard(t, "y\n\nlater\nlater\nn\ny\n")
			c.setup(t, rec.home)
			claude := filepath.Join(rec.home, ".claude", "settings.json")
			before, _ := os.Lstat(claude)
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
				t.Fatalf("wizard: %v", err)
			}
			review := reviewOf(out.String())
			squash := func(s string) string { return strings.Join(strings.Fields(s), " ") }
			if !strings.Contains(squash(review), "~/.claude/settings.json: not written "+squash(c.reason)) {
				t.Fatalf("the Review line lacks the reason %q:\n%s", c.reason, review)
			}
			for _, line := range strings.Split(strings.NewReplacer("[Y/n] ", "[Y/n]\n").Replace(review), "\n") {
				if n := len([]rune(line)); n > installer.LineWidth {
					t.Fatalf("review line of %d columns: %q", n, line)
				}
			}
			if strings.Contains(review, "update ~/.claude/settings.json") {
				t.Fatalf("a file walkie cannot write got a question:\n%s", review)
			}
			after, err := os.Lstat(claude)
			if err != nil || after.Mode() != before.Mode() || after.ModTime() != before.ModTime() {
				t.Fatalf("the settings file changed: %v", err)
			}
			if !strings.Contains(out.String(), "merge this into "+claude) {
				t.Fatalf("no snippet for the file walkie left alone:\n%s", out.String())
			}
		})
	}
}

func TestInstallWizardRemovesStaleWiring(t *testing.T) {
	const hookBody = "#!/bin/sh\n"
	for name, edited := range map[string]bool{"hook file as walkie wrote it": false, "hook file the user edited": true} {
		t.Run(name, func(t *testing.T) {
			// Codex is no longer picked, and the record says walkie owns its hook file.
			answers := "n\nclaude code, opencode\n\nlater\nlater\n"
			if !edited {
				answers += "y\n"
			}
			rec, out := wiringWizard(t, answers+"y\n")
			wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", claudeWired)
			const old = `{"hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "~/mine.sh"}]}, {"matcher": "^request_user_input$", "hooks": [{"type": "command", "command": "~/.codex/hooks/walkie-ask-guard.sh"}]}]}}`
			wiringtest.WriteSettings(t, rec.home, ".codex/hooks.json", old)
			hook := filepath.Join(rec.home, ".codex", "hooks", "walkie-ask-guard.sh")
			wiringtest.WriteSettings(t, rec.home, ".codex/hooks/walkie-ask-guard.sh", hookBody)
			manifest := wiring.IntegrationManifest{Files: map[string]wiring.IntegrationEntry{hook: {Harnesses: []string{"Codex"}, Digest: wiring.DigestOf(hookBody)}}}
			if err := wiring.SaveIntegrationManifest(rec.home, manifest); err != nil {
				t.Fatal(err)
			}
			if edited {
				wiringtest.WriteSettings(t, rec.home, ".codex/hooks/walkie-ask-guard.sh", "#!/bin/sh\necho mine\n")
			} else {
				// What the real removal reports for a file it took out.
				rec.removed = []string{hook}
			}
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
				t.Fatalf("wizard: %v", err)
			}
			codex := filepath.Join(rec.home, ".codex", "hooks.json")
			review := reviewOf(out.String())
			if edited {
				// walkie keeps an edited hook file, so its entry still runs something.
				if strings.Contains(review, "update the hooks in") {
					t.Fatalf("an edited hook file counted as a change:\n%s", review)
				}
				if readText(t, codex) != old || len(backupsOf(t, codex)) != 0 {
					t.Fatalf("hooks.json was written for an edited hook file:\n%s", readText(t, codex))
				}
				return
			}
			if !strings.Contains(review, "update ~/.codex/hooks.json (1 change, backup kept)? [Y/n]") {
				t.Fatalf("the stale entry got no question:\n%s", review)
			}
			body := readText(t, codex)
			if strings.Contains(body, "walkie-ask-guard.sh") || !strings.Contains(body, "~/mine.sh") {
				t.Fatalf("hooks.json = %s, want only the user's entry", body)
			}
			if !strings.Contains(out.String(), installer.MarkLine("    hooks         ~/.codex/hooks.json  1 change", "✓")) || strings.Contains(out.String(), "remove the entry") {
				t.Fatalf("the removal was not reported as done:\n%s", out.String())
			}
		})
	}
}

func TestInstallWizardWritesWiringFromTheFileAsItIsThen(t *testing.T) {
	for name, meanwhile := range map[string]string{"another tool added a key": `{"added": true}`, "the file broke": "{"} {
		t.Run(name, func(t *testing.T) {
			rec, out := wiringWizard(t, "n\nclaude code, opencode\n\nlater\nlater\n\ny\n")
			wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", `{}`)
			claude := filepath.Join(rec.home, ".claude", "settings.json")
			rec.wizard.ApplyIntegrations = func(home string, selected []string) ([]string, []string, error) {
				wiringtest.WriteSettings(t, home, ".claude/settings.json", meanwhile)
				return selected, nil, nil
			}
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
				t.Fatalf("wizard: %v", err)
			}
			body := readText(t, claude)
			if meanwhile == "{" {
				if body != "{" || !strings.Contains(out.String(), "was left as it was") || !strings.Contains(out.String(), "merge this into "+claude) {
					t.Fatalf("a write that failed did not fall back to the snippet:\n%s", out.String())
				}
				return
			}
			if !strings.Contains(body, `"added": true`) || !strings.Contains(body, "walkie-channel-hint.sh") {
				t.Fatalf("settings = %s, want the new key and the walkie entries", body)
			}
		})
	}
}

func TestInstallWizardReadsADuplicateKeyFileAsTheHarnessDoes(t *testing.T) {
	// The harness reads a key written twice fine, so walkie must still see the hooks in it.
	t.Run("wired file stays quiet", func(t *testing.T) {
		rec, out := wiringWizard(t, "n\nclaude code, opencode\n\nlater\nlater\ny\n")
		wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", `{"model": "a", "model": "b", `+claudeWired[1:])
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatalf("wizard: %v", err)
		}
		for _, unwanted := range []string{"hooks need wiring", "merge this into", "still need manual wiring"} {
			if strings.Contains(out.String(), unwanted) {
				t.Fatalf("a wired file got %q:\n%s", unwanted, out.String())
			}
		}
	})
	t.Run("stale entry keeps its remove line", func(t *testing.T) {
		rec, out := wiringWizard(t, "n\nclaude code, opencode\n\nlater\nlater\ny\n")
		wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", claudeWired)
		wiringtest.WriteSettings(t, rec.home, ".codex/hooks.json", `{"x": 1, "x": 2, "hooks": {"PreToolUse": [{"hooks": [{"type": "command", "command": "~/.codex/hooks/walkie-ask-guard.sh"}]}]}}`)
		rec.removed = []string{filepath.Join(rec.home, ".codex", "hooks", "walkie-ask-guard.sh")}
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatalf("wizard: %v", err)
		}
		want := "remove the entry that runs ~/.codex/hooks/walkie-ask-guard.sh from " + filepath.Join(rec.home, ".codex", "hooks.json")
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output lacks %q:\n%s", want, out.String())
		}
	})
}

func TestInstallErrorLine(t *testing.T) {
	for _, c := range []struct {
		color bool
		want  string
	}{
		{true, "\x1b[31m▲ walkie install: boom\x1b[0m"},
		{false, "walkie install: boom"},
	} {
		if got := cmdline.ErrorLine(c.color, "walkie install: boom"); got != c.want {
			t.Errorf("color %v: cmdline.ErrorLine = %q, want %q", c.color, got, c.want)
		}
	}
}

func TestWizardColorOnTheReusePairingChoice(t *testing.T) {
	// A machine that is already paired offers reuse, which is a longer choice group.
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".claude"), 0700)
	// Wired already, so the scripted answers meet no hook question.
	wiringtest.WriteSettings(t, home, ".claude/settings.json", claudeWired)
	state := filepath.Join(home, ".local", "state", "walkie")
	os.MkdirAll(state, 0700)
	os.WriteFile(filepath.Join(state, "self"), []byte("62800000001\n"), 0600)
	var out bytes.Buffer
	rec := (&wizardH{home: home, in: strings.NewReader("y\n\nreuse\nlater\nn\n"), out: &out, dir: state}).wizard()
	rec.wizard.Color = true
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatalf("wizard: %v", err)
	}
	want := "\x1b[1m     WhatsApp pairing? Choose 1-3 \x1b[0m\x1b[1;34m[3]\x1b[0m\x1b[1m:\x1b[0m "
	if !strings.Contains(out.String(), want) {
		t.Fatalf("output lacks %q:\n%q", want, out.String())
	}
}

func TestInstallWizardLidRowFollowsThePlatform(t *testing.T) {
	// The real wizard uses the same platform check the lid hold uses, so the lid row shows
	// only where the hold can work.
	oldSupported := platform.LidSupported
	t.Cleanup(func() { platform.LidSupported = oldSupported })
	for _, mac := range []bool{true, false} {
		platform.LidSupported = mac
		if got := cmdline.NewWizard(&cmdline.CLI{}).LidSupported(); got != mac {
			t.Fatalf("with LidSupported %v the wizard says %v", mac, got)
		}
	}
}
func layoutWizard(t *testing.T, answers string, tmux bool, pkg []string) (*wizardHarness, *bytes.Buffer) {
	t.Helper()
	base := newWizardHarness(t, "")
	var out bytes.Buffer
	rec := (&wizardH{home: base.home, in: strings.NewReader(answers), out: &out, dir: base.wizard.StateDir}).wizard()
	rec.wizard.HasTmux = func() bool { return tmux }
	rec.wizard.TmuxInstall = func() []string { return pkg }
	return rec, &out
}

// savedLayout reads back what the wizard saved, empty when it saved nothing.
func savedLayout(t *testing.T, w *installer.Wizard) (layout, dispatcher string) {
	t.Helper()
	l, _ := os.ReadFile(filepath.Join(w.StateDir, "layout"))
	c, _ := os.ReadFile(filepath.Join(w.StateDir, "dispatcher"))
	return strings.TrimSpace(string(l)), strings.TrimSpace(string(c))
}

func TestInstallAsksTheLayout(t *testing.T) {
	brew := []string{"brew", "install", "tmux"}
	t.Run("a blank answer is Simple and saves only after the review", func(t *testing.T) {
		rec, out := layoutWizard(t, "y\n\nlater\nlater\ny\n", false, brew)
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatal(err)
		}
		if l, c := savedLayout(t, rec.wizard); l != "simple" || c != "" {
			t.Fatalf("saved %q %q", l, c)
		}
		if !strings.Contains(out.String(), "layout          Simple") || strings.Contains(out.String(), "tmux:") {
			t.Fatalf("review:\n%s", out)
		}
	})
	t.Run("By project saves the canonical dispatcher and finds tmux", func(t *testing.T) {
		rec, out := layoutWizard(t, "y\n2\ny\nopencode\nlater\nlater\ny\n", true, brew)
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatal(err)
		}
		if l, c := savedLayout(t, rec.wizard); l != "by-project" || c != "OpenCode" {
			t.Fatalf("saved %q %q", l, c)
		}
		for _, want := range []string{"layout          By project · dispatcher OpenCode", "tmux            found"} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("missing %q in:\n%s", want, out)
			}
		}
		if strings.Contains(strings.Join(rec.written, "\n"), "run ") {
			t.Fatalf("ran a package command with tmux found: %v", rec.written)
		}
	})
	t.Run("the dispatcher is offered only from the chosen harnesses", func(t *testing.T) {
		// Only Claude Code is picked in step 1, so OpenCode is not a dispatcher choice.
		rec, out := layoutWizard(t, "n\nclaude code\n2\ny\nopencode\nlater\nlater\ny\n", true, brew)
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatal(err)
		}
		if _, c := savedLayout(t, rec.wizard); c != "Claude Code" {
			t.Fatalf("dispatcher %q\n%s", c, out)
		}
	})
	t.Run("a missing tmux is installed only after the review's yes", func(t *testing.T) {
		rec, out := layoutWizard(t, "y\n2\n\n\ny\nlater\nlater\ny\n", false, brew)
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "brew install tmux") || !strings.Contains(out.String(), "tmux            install with brew install tmux") {
			t.Fatalf("output:\n%s", out)
		}
		if !slices.Contains(rec.written, "run brew install tmux") {
			t.Fatalf("writes %v", rec.written)
		}
		if _, c := savedLayout(t, rec.wizard); c != "Claude Code" {
			t.Fatalf("a blank dispatcher answer gave %q", c)
		}
	})
	t.Run("a no at the review changes nothing, tmux included", func(t *testing.T) {
		rec, _ := layoutWizard(t, "y\n2\n\n\ny\nlater\nlater\nn\n", false, brew)
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatal(err)
		}
		if l, c := savedLayout(t, rec.wizard); l != "" || c != "" || len(rec.written) != 0 {
			t.Fatalf("saved %q %q, wrote %v", l, c, rec.written)
		}
	})
	t.Run("a declined tmux install still finishes with a note", func(t *testing.T) {
		rec, out := layoutWizard(t, "y\n2\n\n\nn\nlater\nlater\ny\n", false, brew)
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(rec.written, "run brew install tmux") || !strings.Contains(out.String(), installer.NoTmuxNote) {
			t.Fatalf("writes %v\n%s", rec.written, out)
		}
		if l, _ := savedLayout(t, rec.wizard); l != "by-project" {
			t.Fatalf("layout %q", l)
		}
	})
	t.Run("an input that ends at the tmux question changes nothing", func(t *testing.T) {
		rec, _ := layoutWizard(t, "y\n2\n\n\n", false, brew)
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); !errors.Is(err, io.EOF) {
			t.Fatalf("err %v", err)
		}
		if l, _ := savedLayout(t, rec.wizard); l != "" || len(rec.written) != 0 {
			t.Fatalf("saved %q, wrote %v", l, rec.written)
		}
	})
	t.Run("an input that ends at a layout question stops at that question", func(t *testing.T) {
		for _, c := range []struct {
			answers, question string
			tmux              bool
		}{
			{"y\n", "Choose 1 or 2", true},
			{"y\n2\n", "Use a dispatcher?", true},
			{"y\n2\n\n", "Dispatcher for new workspaces", true},
			{"y\n2\n\n\n", "tmux is missing", false},
		} {
			rec, out := layoutWizard(t, c.answers, c.tmux, brew)
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); !errors.Is(err, io.EOF) {
				t.Fatalf("%q: err %v", c.question, err)
			}
			if l, co := savedLayout(t, rec.wizard); l != "" || co != "" || len(rec.written) != 0 {
				t.Fatalf("%q: saved %q %q, wrote %v", c.question, l, co, rec.written)
			}
			// A swallowed EOF would go on to print the next question after this one.
			text := out.String()
			i := strings.LastIndex(text, c.question)
			if i < 0 || strings.Contains(text[i:], "\n") {
				t.Fatalf("%q was not the last prompt:\n%s", c.question, text)
			}
		}
	})
	t.Run("no known package manager asks nothing and notes tmux", func(t *testing.T) {
		rec, out := layoutWizard(t, "y\n2\n\n\nlater\nlater\ny\n", false, nil)
		got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
		if err != nil {
			t.Fatal(err)
		}
		if !got.Applied || !strings.Contains(out.String(), installer.NoTmuxNote) {
			t.Fatalf("output:\n%s", out)
		}
	})
}

// The words the spec gives for the layout list and the dispatcher question, line for line.
const (
	specLayoutLines = `     1) Simple       one "Walkie" community, a group per session
     2) By project   a community per Git repository, a group per
                     session; a dispatcher agent is optional
`
	specDispatcherLines = `     Dispatcher (optional)
     One agent in the project's Announcement. Ask it there
     instead of opening each group:

       "what is every session doing?"
       "tell #2 to run the tests"
       "start a Codex session for the API"

     Needs tmux.

     Use a dispatcher? (recommended) [Y/n] `
)

func TestInstallShowsTheSpecsDispatcherWords(t *testing.T) {
	rec, out := layoutWizard(t, "y\n2\nn\nlater\nlater\ny\n", true, nil)
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{specLayoutLines, specDispatcherLines} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing the spec's lines:\n%s\nin:\n%s", want, text)
		}
	}
	for _, line := range strings.Split(specLayoutLines+specDispatcherLines, "\n") {
		if n := len([]rune(line)); n > installer.LineWidth {
			t.Errorf("line of %d columns: %q", n, line)
		}
	}
}

// Every By project path of the dispatcher question, with what the review (or the Installing
// rows) show and the file it saves.
func TestInstallSavesTheDispatcherChoice(t *testing.T) {
	brew := []string{"brew", "install", "tmux"}
	for _, c := range []struct {
		name       string
		answers    string // after "y\n2\n"
		tmux       bool
		pkg        []string
		installErr error
		saved      string
		review     string // the layout row of the review
		tmuxRow    string // the tmux row of the review, empty when none shows
		installing string // the layout row of the Installing block
		warned     bool
		harnessAsk bool
		ranInstall bool
	}{
		{name: "Enter is yes", answers: "\n\n", tmux: true, saved: "Claude Code",
			review: "By project · dispatcher Claude Code", tmuxRow: "found", installing: "By project", harnessAsk: true},
		{name: "y is yes", answers: "y\n\n", tmux: true, saved: "Claude Code",
			review: "By project · dispatcher Claude Code", tmuxRow: "found", installing: "By project", harnessAsk: true},
		{name: "capital Y is yes", answers: "Y\n2\n", tmux: true, saved: "OpenCode",
			review: "By project · dispatcher OpenCode", tmuxRow: "found", installing: "By project", harnessAsk: true},
		{name: "n skips the harness and the tmux check", answers: "n\n", tmux: false, pkg: brew, saved: "none",
			review: "By project · no dispatcher", installing: "By project"},
		{name: "capital N is no", answers: "N\n", tmux: true, saved: "none",
			review: "By project · no dispatcher", installing: "By project"},
		{name: "yes is not an answer, so it asks again", answers: "yes\nmaybe\n\n\n", tmux: true, saved: "Claude Code",
			review: "By project · dispatcher Claude Code", tmuxRow: "found", installing: "By project", harnessAsk: true},
		{name: "a stray word then n", answers: "nope\nn\n", tmux: true, saved: "none",
			review: "By project · no dispatcher", installing: "By project"},
		{name: "tmux missing and declined", answers: "\n\nn\n", tmux: false, pkg: brew, saved: "none",
			review: "By project · no dispatcher", installing: "By project", warned: true, harnessAsk: true},
		{name: "no package manager", answers: "\n\n", tmux: false, saved: "none",
			review: "By project · no dispatcher", installing: "By project", warned: true, harnessAsk: true},
		{name: "accepted install that fails after the review", answers: "\n\ny\n", tmux: false, pkg: brew,
			installErr: errors.New("brew is broken"), saved: "none",
			review: "By project · dispatcher Claude Code", tmuxRow: "install with brew install tmux",
			installing: "By project · no dispatcher", warned: true, harnessAsk: true, ranInstall: true},
		{name: "accepted install that works", answers: "\n\ny\n", tmux: false, pkg: brew, saved: "Claude Code",
			review: "By project · dispatcher Claude Code", tmuxRow: "install with brew install tmux",
			installing: "By project", harnessAsk: true, ranInstall: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, out := layoutWizard(t, "y\n2\n"+c.answers+"later\nlater\ny\n", c.tmux, c.pkg)
			checks := 0
			has := rec.wizard.HasTmux
			rec.wizard.HasTmux = func() bool { checks++; return has() }
			ran := false
			rec.wizard.RunPackage = func([]string) error { ran = true; return c.installErr }
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
				t.Fatal(err)
			}
			text := out.String()
			if l, d := savedLayout(t, rec.wizard); l != "by-project" || d != c.saved {
				t.Fatalf("saved %q %q, want by-project %q\n%s", l, d, c.saved, text)
			}
			if got := strings.Contains(text, "Dispatcher for new workspaces"); got != c.harnessAsk {
				t.Fatalf("harness question shown %v, want %v\n%s", got, c.harnessAsk, text)
			}
			if (checks > 0) != c.harnessAsk {
				t.Fatalf("tmux checked %d times, harness asked %v", checks, c.harnessAsk)
			}
			if ran != c.ranInstall {
				t.Fatalf("package command ran %v, want %v", ran, c.ranInstall)
			}
			if !strings.Contains(text, "       layout          "+c.review+"\n") {
				t.Fatalf("review row %q missing:\n%s", c.review, text)
			}
			if got := strings.Contains(text, "       tmux            "); got != (c.tmuxRow != "") {
				t.Fatalf("tmux review row shown %v, want %q\n%s", got, c.tmuxRow, text)
			}
			if c.tmuxRow != "" && !strings.Contains(text, "       tmux            "+c.tmuxRow+"\n") {
				t.Fatalf("tmux row %q missing:\n%s", c.tmuxRow, text)
			}
			if !strings.Contains(text, installer.MarkLine("    layout        "+c.installing, "✓")) {
				t.Fatalf("Installing row %q missing:\n%s", c.installing, text)
			}
			if got := strings.Count(text, "▲ "+installer.NoTmuxNote); got != map[bool]int{true: 1, false: 0}[c.warned] {
				t.Fatalf("the no-tmux warning shown %d times, want warned=%v\n%s", got, c.warned, text)
			}
			if asked := strings.Count(text, "Use a dispatcher? (recommended) [Y/n] "); strings.HasPrefix(c.answers, "yes") && asked != 3 || strings.HasPrefix(c.answers, "nope") && asked != 2 {
				t.Fatalf("the question was asked %d times:\n%s", asked, text)
			}
		})
	}
}

// A failed install must not leave a harness saved, even for a moment before the failure.
func TestInstallApplyNeverSavesAHarnessBeforeTmuxIsThere(t *testing.T) {
	rec, _ := layoutWizard(t, "", false, nil)
	rec.wizard.RunPackage = func([]string) error {
		if d, err := os.ReadFile(workspaces.DispatcherPath(rec.wizard.StateDir)); err == nil && strings.TrimSpace(string(d)) != "none" {
			t.Errorf("a harness %q was saved while tmux was still not installed", d)
		}
		return errors.New("no network")
	}
	_, err := rec.wizard.ApplyLayout(installer.Choices{Layout: installer.LayoutByProject, Dispatcher: "Codex", TmuxInstall: []string{"brew", "install", "tmux"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, d := savedLayout(t, rec.wizard); d != "none" {
		t.Fatalf("saved %q", d)
	}
}

func TestInstallSimpleSavesNoDispatcherFile(t *testing.T) {
	rec, out := layoutWizard(t, "y\n1\nlater\nlater\ny\n", true, nil)
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(workspaces.DispatcherPath(rec.wizard.StateDir)); !os.IsNotExist(err) {
		t.Fatalf("Simple wrote a dispatcher file: %v", err)
	}
	if strings.Contains(out.String(), "Use a dispatcher?") {
		t.Fatalf("Simple asked about a dispatcher:\n%s", out)
	}
}

func TestInstallReplacesLegacyDispatcherDefault(t *testing.T) {
	rec, _ := layoutWizard(t, "", true, nil)
	os.MkdirAll(rec.wizard.StateDir, 0700)
	old := filepath.Join(rec.wizard.StateDir, "coordinator")
	if err := statedir.WriteFile(old, "Codex\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.wizard.ApplyLayout(installer.Choices{Layout: installer.LayoutByProject, Dispatcher: "OMP"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("legacy default would conflict after install: %v", err)
	}
	_, saved := savedLayout(t, rec.wizard)
	if saved != "OMP" {
		t.Fatalf("saved %q", saved)
	}
}

// helperSource writes a version folder whose helpers folder holds one file.
func helperSource(t *testing.T, content string) string {
	t.Helper()
	versionDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(versionDir, "helpers"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(versionDir, "helpers", "walkie-transcribe"), []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return versionDir
}

// helpersHome is a home whose entry folder already holds working helpers.
func helpersHome(t *testing.T, content string) (home, target string) {
	t.Helper()
	home = t.TempDir()
	target = filepath.Join(home, ".local", "bin", "helpers")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "walkie-transcribe"), []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return home, target
}

func failRenameWhen(t *testing.T, fail func(from, to string) bool) {
	t.Helper()
	saved := wiring.RenameFile
	t.Cleanup(func() { wiring.RenameFile = saved })
	wiring.RenameFile = func(from, to string) error {
		if fail(from, to) {
			return errors.New("rename cut")
		}
		return saved(from, to)
	}
}

func mustMissing(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s should not exist: %v", p, err)
		}
	}
}

func mustHold(t *testing.T, path, want string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != want {
		t.Fatalf("%s holds %q (%v), want %q", path, data, err, want)
	}
}

func TestInstallHelpersSwapIsUndoable(t *testing.T) {
	cases := []struct {
		name string
		fail func(target string) func(from, to string) bool
	}{
		{"the new folder cannot move in", func(target string) func(from, to string) bool {
			return func(from, to string) bool { return from == target+".new" && to == target }
		}},
		{"the old folder cannot move aside", func(target string) func(from, to string) bool {
			return func(from, to string) bool { return from == target && to == target+".old" }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home, target := helpersHome(t, "helper 1")
			failRenameWhen(t, tc.fail(target))
			if err := installer.InstallHelpers(helperSource(t, "helper 2"), home); err == nil {
				t.Fatal("the swap should fail")
			}
			mustHold(t, filepath.Join(target, "walkie-transcribe"), "helper 1")
			mustMissing(t, target+".old", target+".new")
		})
	}
	t.Run("a good swap leaves no old folder", func(t *testing.T) {
		home, target := helpersHome(t, "helper 1")
		if err := installer.InstallHelpers(helperSource(t, "helper 2"), home); err != nil {
			t.Fatal(err)
		}
		mustHold(t, filepath.Join(target, "walkie-transcribe"), "helper 2")
		mustMissing(t, target+".old", target+".new")
	})
	t.Run("a first install has nothing to put back", func(t *testing.T) {
		home := t.TempDir()
		target := filepath.Join(home, ".local", "bin", "helpers")
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		failRenameWhen(t, func(from, to string) bool { return to == target })
		if err := installer.InstallHelpers(helperSource(t, "helper 2"), home); err == nil {
			t.Fatal("the swap should fail")
		}
		mustMissing(t, target, target+".old", target+".new")
	})
}

func TestInstallHelpersRecoversStaleOld(t *testing.T) {
	stale := func(t *testing.T, target string) {
		t.Helper()
		if err := os.MkdirAll(target+".old", 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target+".old", "walkie-transcribe"), []byte("crashed"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("target there: the old folder is removed", func(t *testing.T) {
		home, target := helpersHome(t, "helper 1")
		stale(t, target)
		if err := installer.InstallHelpers(helperSource(t, "helper 2"), home); err != nil {
			t.Fatal(err)
		}
		mustHold(t, filepath.Join(target, "walkie-transcribe"), "helper 2")
		mustMissing(t, target+".old")
	})
	t.Run("target missing: the old folder is renamed back", func(t *testing.T) {
		home, target := helpersHome(t, "unused")
		if err := os.RemoveAll(target); err != nil {
			t.Fatal(err)
		}
		stale(t, target)
		// The swap fails after the recovery, so the recovered folder is what is left.
		failRenameWhen(t, func(from, to string) bool { return from == target+".new" })
		if err := installer.InstallHelpers(helperSource(t, "helper 2"), home); err == nil {
			t.Fatal("the swap should fail")
		}
		mustHold(t, filepath.Join(target, "walkie-transcribe"), "crashed")
		mustMissing(t, target+".old", target+".new")
	})
	t.Run("a version without helpers still clears the old folder", func(t *testing.T) {
		home, target := helpersHome(t, "helper 1")
		stale(t, target)
		if err := installer.InstallHelpers(t.TempDir(), home); err != nil {
			t.Fatal(err)
		}
		mustMissing(t, target, target+".old")
	})
}

func TestInstallRemovesTheStagedReleaseArchive(t *testing.T) {
	rec := newWizardHarness(t, "")
	staged := filepath.Join(t.TempDir(), "walkie_1.0.0_bundle.tar.gz")
	if err := os.WriteFile(staged, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec.wizard.FetchRelease = func(context.Context) (string, string, error) { return staged, "1.0.0", nil }
	var placed string
	rec.wizard.InstallPackage = func(bundle, home, version string) error {
		placed = bundle
		return nil
	}
	if _, _, err := rec.wizard.Apply(context.Background(), installer.Choices{Harnesses: []string{"Codex"}, Pairing: "later"}, nil); err != nil {
		t.Fatal(err)
	}
	if placed != staged {
		t.Fatalf("package placed from %q, want the staged archive", placed)
	}
	mustMissing(t, staged)
}

func TestInstallKeepsTheBundleTheUserNamed(t *testing.T) {
	rec := newWizardHarness(t, "")
	bundle := filepath.Join(t.TempDir(), "walkie_1.0.0_bundle.tar.gz")
	if err := os.WriteFile(bundle, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rec.wizard.Apply(context.Background(), installer.Choices{Bundle: bundle, Harnesses: []string{"Codex"}, Pairing: "later"}, nil); err != nil {
		t.Fatal(err)
	}
	mustHold(t, bundle, "archive")
}

func TestInstallQuestionAsksAgain(t *testing.T) {
	const question = "Install for all of them? [Y/n/back]"
	rest := "\nlater\ny\n"
	// Only y, Y or an empty answer picks every harness at once. back starts over.
	for _, ans := range []string{"y", "Y", "", "back"} {
		script := ans + "\n\n" + rest
		if ans == "back" {
			script = "back\ny\n\n" + rest
		}
		rec := newWizardHarness(t, script)
		var out bytes.Buffer
		rec.wizard.Out = &out
		got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
		if err != nil {
			t.Fatalf("answer %q: wizard: %v", ans, err)
		}
		if len(got.Harnesses) != 2 {
			t.Fatalf("answer %q: harnesses %v, want both", ans, got.Harnesses)
		}
		want := 1
		if ans == "back" {
			want = 2
		}
		if n := strings.Count(out.String(), question); n != want {
			t.Fatalf("answer %q: asked %d times, want %d", ans, n, want)
		}
	}
	// Anything else asks the same question again, then n picks by hand.
	for _, ans := range []string{"no", "NO", "nope", "yes", "x", "yy"} {
		rec := newWizardHarness(t, ans+"\nn\nopencode\n\n"+rest)
		var out bytes.Buffer
		rec.wizard.Out = &out
		got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
		if err != nil {
			t.Fatalf("answer %q: wizard: %v", ans, err)
		}
		if len(got.Harnesses) != 1 || got.Harnesses[0] != "OpenCode" {
			t.Fatalf("answer %q: harnesses %v, want only OpenCode", ans, got.Harnesses)
		}
		if n := strings.Count(out.String(), question); n != 2 {
			t.Fatalf("answer %q: asked %d times, want 2", ans, n)
		}
	}
	// A closed input in the middle of the loop is a cancel, not an endless loop.
	rec := newWizardHarness(t, "no\n")
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err == nil {
		t.Fatal("closed input after an unknown answer should end the wizard")
	}
}

// TestInstallNumberedChoices checks that pairing and the dispatcher list numbered options,
// and that a number, Enter or the old word all pick the same thing.
func TestInstallNumberedChoices(t *testing.T) {
	const phoneQuestion = "Phone, digits only"
	pairing := []struct {
		name, answer, want string
		paired, asksPhone  bool
		warns              bool
	}{
		{name: "enter is later", answer: "", want: "later"},
		{name: "1 is new", answer: "1\ny\nabc", asksPhone: true, want: "later", warns: true},
		{name: "2 is later", answer: "2", want: "later"},
		{name: "old word in any case", answer: "NEW\ny\nabc", asksPhone: true, want: "later", warns: true},
		{name: "out of range", answer: "3", want: "later", warns: true},
		{name: "zero", answer: "0", want: "later", warns: true},
		{name: "negative", answer: "-1", want: "later", warns: true},
		{name: "junk", answer: "maybe", want: "later", warns: true},
		{name: "paired 1 is reuse", paired: true, answer: "1", want: "reuse"},
		{name: "paired word reuse", paired: true, answer: "Reuse", want: "reuse"},
		{name: "paired 2 is new", paired: true, answer: "2\ny\nabc", asksPhone: true, want: "later", warns: true},
		{name: "paired enter is later", paired: true, answer: "", want: "later"},
		{name: "paired out of range", paired: true, answer: "4", want: "later", warns: true},
	}
	for _, c := range pairing {
		t.Run("pairing "+c.name, func(t *testing.T) {
			base := newWizardHarness(t, "")
			if c.paired {
				os.MkdirAll(base.wizard.StateDir, 0700)
				os.WriteFile(filepath.Join(base.wizard.StateDir, "self"), []byte("self\n"), 0600)
			}
			var out bytes.Buffer
			answers := "y\n\n" + c.answer + "\nlater\nn\n"
			rec := (&wizardH{home: base.home, in: strings.NewReader(answers), out: &out, dir: base.wizard.StateDir}).wizard()
			got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			if err != nil {
				t.Fatalf("wizard: %v\n%s", err, out.String())
			}
			if got.Pairing != c.want {
				t.Fatalf("pairing = %q, want %q\n%s", got.Pairing, c.want, out.String())
			}
			text := out.String()
			if strings.Contains(text, phoneQuestion) != c.asksPhone {
				t.Fatalf("phone question shown = %v, want %v\n%s", !c.asksPhone, c.asksPhone, text)
			}
			if strings.Contains(text, "▲") != c.warns {
				t.Fatalf("warning shown = %v, want %v\n%s", !c.warns, c.warns, text)
			}
			wantList := []string{"1) new ", "2) later ", "Choose 1-2 [2]:"}
			if c.paired {
				wantList = []string{"1) reuse ", "2) new ", "3) later ", "Choose 1-3 [3]:"}
			}
			for _, w := range wantList {
				if !strings.Contains(text, w) {
					t.Fatalf("output lacks %q:\n%s", w, text)
				}
			}
			if !c.paired && strings.Contains(text, ") reuse ") {
				t.Fatalf("reuse listed with no saved connection:\n%s", text)
			}
		})
	}

	dispatcher := []struct {
		name, answer, want string
		warns              bool
	}{
		{name: "enter is the first", answer: "", want: "Claude Code"},
		{name: "1 is the first", answer: "1", want: "Claude Code"},
		{name: "2 is the second", answer: "2", want: "OpenCode"},
		{name: "old word", answer: "opencode", want: "OpenCode"},
		{name: "out of range", answer: "3", want: "Claude Code", warns: true},
		{name: "zero", answer: "0", want: "Claude Code", warns: true},
		{name: "negative", answer: "-1", want: "Claude Code", warns: true},
		{name: "junk", answer: "nobody", want: "Claude Code", warns: true},
	}
	for _, c := range dispatcher {
		t.Run("dispatcher "+c.name, func(t *testing.T) {
			rec, out := layoutWizard(t, "y\n2\ny\n"+c.answer+"\nlater\nlater\nn\n", true, nil)
			got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			if err != nil {
				t.Fatalf("wizard: %v\n%s", err, out.String())
			}
			if got.Dispatcher != c.want {
				t.Fatalf("dispatcher = %q, want %q\n%s", got.Dispatcher, c.want, out.String())
			}
			text := out.String()
			if strings.Contains(text, "not one of your agents") != c.warns {
				t.Fatalf("warning shown = %v, want %v\n%s", !c.warns, c.warns, text)
			}
			for _, w := range []string{"1) Claude Code", "2) OpenCode", "Choose 1-2 [1]:"} {
				if !strings.Contains(text, w) {
					t.Fatalf("output lacks %q:\n%s", w, text)
				}
			}
		})
	}
}

// TestInstallFourStepsKeepsSettings checks the four-step flow: sleep turns on only for a
// first install, nothing the user set before changes, and the review shows each setting as
// the machine will have it.
func TestInstallFourStepsKeepsSettings(t *testing.T) {
	const (
		sleepOn  = "keep awake      on    off: walkie sleep off"
		sleepOff = "keep awake      off   on:  walkie sleep on"
		lidOn    = "lid closed      on    off: walkie sleep lid off"
		lidOff   = "lid closed      off   on:  walkie sleep lid on"
		loginOn  = "start at login  on    off: walkie login off"
		loginOff = "start at login  off   on:  walkie login on"
	)
	cases := []struct {
		name                   string
		first                  bool
		sleep, lid, login, mac bool
		wantWrites             []string
		wantLines              []string
		wantMissing            []string
	}{
		{name: "first install turns sleep on", first: true, wantWrites: []string{"sleep on"},
			wantLines: []string{sleepOn, loginOff}, wantMissing: []string{"lid closed"}},
		{name: "first install keeps lid and login", first: true, lid: true, login: true, mac: true, wantWrites: []string{"sleep on"},
			wantLines: []string{sleepOn, lidOn, loginOn}},
		{name: "re-run keeps sleep off", wantLines: []string{sleepOff, loginOff}},
		{name: "re-run with lid off on a Mac", mac: true, sleep: true, wantLines: []string{sleepOn, lidOff}},
		{name: "re-run keeps everything on", sleep: true, lid: true, login: true, mac: true,
			wantLines: []string{sleepOn, lidOn, loginOn}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := newWizardHarness(t, "")
			state := base.wizard.StateDir
			os.MkdirAll(state, 0700)
			if !c.first {
				os.MkdirAll(filepath.Join(base.home, ".local", "share", "walkie"), 0700)
			}
			if c.sleep {
				statedir.WriteFile(filepath.Join(state, "sleep-prevention"), "on\n")
			}
			if c.lid {
				statedir.WriteFile(filepath.Join(state, "sleep-lid"), "on\n")
			}
			// A Mac with the hold off and keep awake on meets the lid question; no keeps the
			// row as this case expects.
			lid := ""
			if c.mac && !c.lid && (c.first || c.sleep) {
				lid = "n\n"
			}
			var out bytes.Buffer
			rec := (&wizardH{home: base.home, in: strings.NewReader("y\n\n" + lid + "later\nlater\ny\n"), out: &out, dir: state}).wizard()
			rec.wizard.LidSupported = func() bool { return c.mac }
			rec.wizard.LoginActive = func() bool { return c.login }
			got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			if err != nil || !got.Applied {
				t.Fatalf("wizard did not apply: %v\n%s", err, out.String())
			}
			text := out.String()
			last := -1
			for _, heading := range []string{"1  Coding agents", "2  Connect WhatsApp", "3  Phone alerts", "4  Review and apply"} {
				i := strings.Index(text, heading)
				if i <= last {
					t.Fatalf("missing or unordered heading %q:\n%s", heading, text)
				}
				last = i
			}
			for _, gone := range []string{"  5  ", "Check this computer", "continue?", "Keep the machine awake", "Start walkie at login?", "lid closed while on charger?", "Voice notes (", "Read voice messages"} {
				if strings.Contains(text, gone) {
					t.Fatalf("output still has %q:\n%s", gone, text)
				}
			}
			for _, line := range c.wantLines {
				if !strings.Contains(text, line) {
					t.Fatalf("review lacks %q:\n%s", line, text)
				}
			}
			for _, line := range c.wantMissing {
				if strings.Contains(text, line) {
					t.Fatalf("review has %q:\n%s", line, text)
				}
			}
			var settings []string
			for _, w := range rec.written {
				if w == "sleep on" || w == "lid on" || w == "login on" {
					settings = append(settings, w)
				}
			}
			if !slices.Equal(settings, c.wantWrites) {
				t.Fatalf("setting writes = %v, want %v", settings, c.wantWrites)
			}
		})
	}
}

// TestInstallVoiceReadinessLine checks that the review and the end guide say what a voice
// note transcribe would meet here, and never print a configured transcriber command.
func TestInstallVoiceReadinessLine(t *testing.T) {
	const secret = "sk-test-not-a-real-key"
	cases := []struct {
		name, transcriber string
		native, ffmpeg    bool
		review, guide     string
	}{
		{name: "transcriber set", transcriber: "my-transcriber --key " + secret + "\n",
			review: "voice notes: ready (your transcriber)", guide: "voice notes: ready (your transcriber)"},
		{name: "blank transcriber is not set", transcriber: " \n",
			review: "voice notes: not available here; voice notes arrive as files and the agent asks for text",
			guide:  "voice notes: not available here; voice notes arrive as files and the agent asks for text"},
		{name: "not macOS",
			review: "voice notes: not available here; voice notes arrive as files and the agent asks for text",
			guide:  "voice notes: not available here; voice notes arrive as files and the agent asks for text"},
		{name: "macOS without ffmpeg", native: true,
			review: "voice notes: need ffmpeg; install it with brew install ffmpeg",
			guide:  "voice notes: need ffmpeg; install it with brew install ffmpeg"},
		{name: "macOS with ffmpeg", native: true, ffmpeg: true,
			review: "voice notes: macOS will ask for Speech Recognition after you apply",
			guide:  "voice notes: ready; macOS asks for Speech Recognition the first time"},
	}
	for _, c := range cases {
		for _, fails := range []bool{false, true} {
			for _, color := range []bool{false, true} {
				base := newWizardHarness(t, "")
				state := base.wizard.StateDir
				os.MkdirAll(state, 0700)
				if c.transcriber != "" {
					statedir.WriteFile(filepath.Join(state, "transcriber"), c.transcriber)
				}
				var out bytes.Buffer
				rec := (&wizardH{home: base.home, in: strings.NewReader("y\n\nlater\nlater\ny\n"), out: &out, dir: state}).wizard()
				rec.wizard.Color = color
				native, ffmpeg := c.native, c.ffmpeg
				rec.wizard.VoiceNative = func() bool { return native }
				rec.wizard.VoiceFFmpeg = func() bool { return ffmpeg }
				if fails {
					rec.wizard.ApplyIntegrations = func(string, []string) ([]string, []string, error) {
						return nil, nil, errors.New("disk full")
					}
				}
				_, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
				if (err != nil) != fails {
					t.Fatalf("%s fails=%v: err %v", c.name, fails, err)
				}
				text := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(out.String(), "")
				i := strings.Index(text, "Next steps")
				if i < 0 {
					t.Fatalf("%s fails=%v: no guide:\n%s", c.name, fails, text)
				}
				review, guide := text[:i], text[i:]
				if !reviewHas(review, c.review) {
					t.Fatalf("%s fails=%v color=%v: review lacks %q:\n%s", c.name, fails, color, c.review, review)
				}
				// Only something the user can do becomes a step, and a failed install shows
				// only the fix.
				if got, want := hasVoiceStep(guide, c.guide), !fails && voiceActionable(c.guide); got != want {
					t.Fatalf("%s fails=%v color=%v: voice step shown %v, want %v:\n%s", c.name, fails, color, got, want, guide)
				}
				if strings.Contains(text, secret) || strings.Contains(text, "my-transcriber") {
					t.Fatalf("%s: the transcriber command was printed:\n%s", c.name, text)
				}
			}
		}
	}
}

// TestInstallFirstInstallSurvivesFailures checks that a first install keeps its sleep default
// when a later step fails, and that only a paired or used state folder makes it a re-run.
func TestInstallFirstInstallSurvivesFailures(t *testing.T) {
	const script = "y\n\nlater\nlater\ny\n"
	boom := errors.New("disk full")
	runs := func(t *testing.T, answers string, prepare func(base *wizardHarness, state string), fail func(w *installer.Wizard)) (sleepFile bool, guide string, err error) {
		t.Helper()
		base := newWizardHarness(t, "")
		state := base.wizard.StateDir
		if prepare != nil {
			prepare(base, state)
		}
		var out bytes.Buffer
		rec := (&wizardH{home: base.home, in: strings.NewReader(answers), out: &out, dir: state}).wizard()
		// The real sleep switch, so the file and the review show what was written.
		rec.wizard.ApplySleep = cmdline.NewWizard(&cmdline.CLI{Env: clienv.Env{Dir: state}}).ApplySleep
		if fail != nil {
			fail(rec.wizard)
		}
		_, err = rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
		if i := strings.Index(out.String(), "After installation"); i >= 0 {
			guide = out.String()[i:]
		}
		return statedir.FileExists(filepath.Join(state, "sleep-prevention")), guide, err
	}

	failures := map[string]func(w *installer.Wizard){
		"release fetch": func(w *installer.Wizard) {
			w.FetchRelease = func(context.Context) (string, string, error) { return "", "", boom }
		},
		"package": func(w *installer.Wizard) {
			w.InstallPackage = func(string, string, string) error { return boom }
		},
		"integrations": func(w *installer.Wizard) {
			w.ApplyIntegrations = func(string, []string) ([]string, []string, error) { return nil, nil, boom }
		},
	}
	for name, fail := range failures {
		t.Run("failure at "+name, func(t *testing.T) {
			sleepFile, guide, err := runs(t, script, nil, fail)
			if err == nil {
				t.Fatal("the install did not fail")
			}
			if !sleepFile {
				t.Fatalf("sleep file %v, guide:\n%s", sleepFile, guide)
			}
		})
	}
	t.Run("failure at layout", func(t *testing.T) {
		// A folder where the layout file goes makes the layout write fail.
		sleepFile, guide, err := runs(t, script, func(_ *wizardHarness, state string) {
			if err := os.MkdirAll(installer.LayoutPath(state), 0700); err != nil {
				t.Fatal(err)
			}
		}, nil)
		if err == nil {
			t.Fatal("the install did not fail")
		}
		if !sleepFile {
			t.Fatalf("sleep file %v, guide:\n%s", sleepFile, guide)
		}
	})

	shapes := []struct {
		name      string
		prepare   func(t *testing.T, state string)
		wantSleep bool
	}{
		{"missing state folder", nil, true},
		{"empty state folder", func(t *testing.T, state string) { mustMkdir(t, state) }, true},
		{"only a lock file", func(t *testing.T, state string) { mustWrite(t, filepath.Join(state, "walkie.lock")) }, true},
		{"only a log file", func(t *testing.T, state string) { mustWrite(t, filepath.Join(state, "walkie.log")) }, true},
		{"self file", func(t *testing.T, state string) { mustWrite(t, filepath.Join(state, "self")) }, false},
		{"sessions folder", func(t *testing.T, state string) { mustMkdir(t, filepath.Join(state, "sessions")) }, false},
	}
	for _, s := range shapes {
		t.Run("state folder: "+s.name, func(t *testing.T) {
			sleepFile, _, err := runs(t, script, func(_ *wizardHarness, state string) {
				if s.prepare != nil {
					s.prepare(t, state)
				}
			}, nil)
			if err != nil {
				t.Fatalf("wizard: %v", err)
			}
			if sleepFile != s.wantSleep {
				t.Fatalf("sleep file %v, want %v", sleepFile, s.wantSleep)
			}
		})
	}
	t.Run("no at the review writes nothing", func(t *testing.T) {
		// The input ends at the review question.
		sleepFile, _, _ := runs(t, "y\n\nlater\nlater\n", nil, nil)
		if sleepFile {
			t.Fatal("a closed input wrote the sleep file")
		}
	})
}

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte("x\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// TestInstallAsksSpeechOnce checks that install asks macOS for Speech Recognition only after a
// yes and a good apply, only when voice notes would work, and only when nobody answered yet.
func TestInstallAsksSpeechOnce(t *testing.T) {
	const (
		reviewAsk = "voice notes: macOS will ask for Speech Recognition after you apply"
		ready     = "voice notes: ready\n"
		off       = "voice notes: Speech Recognition is off; turn it on in System Settings > Privacy & Security > Speech Recognition"
		later     = "voice notes: ready; macOS asks for Speech Recognition the first time"
	)
	cases := []struct {
		name, status, answer string
		authErr              error
		native, ffmpeg, fail bool
		transcriber          bool
		answers              string
		wantCalls            []string
		wantReview, wantLine string
	}{
		{name: "not asked yet and allowed", native: true, ffmpeg: true, status: "not-determined", answer: "authorized",
			wantCalls: []string{"--authorization-status", "--request-authorization"}, wantReview: reviewAsk, wantLine: ready},
		{name: "not asked yet and denied", native: true, ffmpeg: true, status: "not-determined", answer: "denied",
			wantCalls: []string{"--authorization-status", "--request-authorization"}, wantReview: reviewAsk, wantLine: off},
		{name: "no answer in time", native: true, ffmpeg: true, status: "not-determined", answer: "not-determined",
			wantCalls: []string{"--authorization-status", "--request-authorization"}, wantReview: reviewAsk, wantLine: later},
		{name: "already allowed", native: true, ffmpeg: true, status: "authorized",
			wantCalls: []string{"--authorization-status"}, wantReview: reviewAsk, wantLine: ready},
		{name: "already denied", native: true, ffmpeg: true, status: "denied",
			wantCalls: []string{"--authorization-status"}, wantReview: reviewAsk, wantLine: off},
		{name: "restricted", native: true, ffmpeg: true, status: "restricted",
			wantCalls: []string{"--authorization-status"}, wantReview: reviewAsk, wantLine: off},
		{name: "helper error", native: true, ffmpeg: true, authErr: errors.New("helper missing"),
			wantCalls: []string{"--authorization-status"}, wantReview: reviewAsk, wantLine: later},
		{name: "no at the review", native: true, ffmpeg: true, status: "not-determined", answers: "y\n\nlater\nlater\nn\n",
			wantReview: reviewAsk},
		{name: "failed apply", native: true, ffmpeg: true, status: "not-determined", fail: true,
			wantReview: reviewAsk, wantLine: later},
		{name: "no ffmpeg", native: true, wantLine: "voice notes: need ffmpeg"},
		{name: "not macOS", wantLine: "voice notes: not available here"},
		{name: "own transcriber", native: true, ffmpeg: true, transcriber: true, wantLine: "voice notes: ready (your transcriber)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := newWizardHarness(t, "")
			state := base.wizard.StateDir
			os.MkdirAll(state, 0700)
			if c.transcriber {
				statedir.WriteFile(filepath.Join(state, "transcriber"), "my-tx\n")
			}
			answers := c.answers
			if answers == "" {
				answers = "y\n\nlater\nlater\ny\n"
			}
			var out bytes.Buffer
			rec := (&wizardH{home: base.home, in: strings.NewReader(answers), out: &out, dir: state}).wizard()
			rec.wizard.VoiceNative = func() bool { return c.native }
			rec.wizard.VoiceFFmpeg = func() bool { return c.ffmpeg }
			var calls []string
			rec.wizard.SpeechAuth = func(arg string) (string, error) {
				calls = append(calls, arg)
				if c.authErr != nil {
					return "", c.authErr
				}
				if arg == "--request-authorization" {
					return c.answer, nil
				}
				return c.status, nil
			}
			if c.fail {
				rec.wizard.ApplyIntegrations = func(string, []string) ([]string, []string, error) {
					return nil, nil, errors.New("disk full")
				}
			}
			rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			text := out.String()
			if !slices.Equal(calls, c.wantCalls) {
				t.Fatalf("helper calls %v, want %v\n%s", calls, c.wantCalls, text)
			}
			// A user who waits on the macOS prompt must see why the install paused.
			asked := slices.Contains(calls, "--request-authorization")
			if strings.Contains(text, "macOS is asking for Speech Recognition") != asked {
				t.Fatalf("waiting line shown = %v, want %v\n%s", !asked, asked, text)
			}
			if c.wantReview != "" && !reviewHas(text, c.wantReview) {
				t.Fatalf("review lacks %q:\n%s", c.wantReview, text)
			}
			if c.wantLine != "" {
				i := strings.Index(text, "Next steps")
				if i < 0 || hasVoiceStep(text[i:], c.wantLine) != voiceActionable(c.wantLine) {
					t.Fatalf("voice step for %q wrong:\n%s", c.wantLine, text)
				}
			}
		})
	}
}

// collapseAnswers walk steps 1 to 3 with defaults where they are safe, then decline the apply.
const collapseAnswers = "y\n\n\n3\nn\nn\nn\nn\n"

// On a terminal each later step starts on a cleared screen that shows what was already
// chosen, one line a step. Scrollback is never cleared.
func TestWizardCollapsesFinishedStepsOnATerminal(t *testing.T) {
	rec := newWizardHarness(t, collapseAnswers)
	var out bytes.Buffer
	rec.wizard.Out, rec.wizard.Screen = &out, true
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if n := strings.Count(got, installer.ClearScreen); n != 3 {
		t.Fatalf("cleared %d times, want 3 (before steps 2, 3 and 4): %q", n, got)
	}
	if strings.Contains(got, "\x1b[3J") {
		t.Fatal("the wizard cleared the scrollback")
	}
	last := got[strings.LastIndex(got, installer.ClearScreen):]
	for _, step := range []string{"1  Coding agents", "2  WhatsApp", "3  Phone alerts"} {
		i := strings.Index(last, step)
		if i < 0 {
			t.Fatalf("step 4 screen lacks the %q summary: %s", step, last)
		}
		line := last[i:]
		line = line[:strings.Index(line, "\n")]
		if !strings.HasSuffix(line, "✓") || strings.Count(last, step) != 1 {
			t.Fatalf("summary line %q must end with one ✓ and show once", line)
		}
	}
}

// Piped or in a test, nothing is cleared: each step prints its summary line when it ends.
func TestWizardPrintsSummaryLinesWithoutClearingWhenPiped(t *testing.T) {
	rec := newWizardHarness(t, collapseAnswers)
	var out bytes.Buffer
	rec.wizard.Out = &out
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, "\x1b[") {
		t.Fatalf("a piped run printed a terminal code: %q", got)
	}
	for _, step := range []string{"  1  Coding agents  ", "  2  WhatsApp", "  3  Phone alerts   "} {
		n := 0
		for _, line := range strings.Split(got, "\n") {
			if strings.HasPrefix(line, step) && strings.HasSuffix(line, "✓") {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("want one %q summary line, got %d: %s", step, n, got)
		}
	}
}

// Going back to step 1 starts over, so its old summary line must not stay on screen.
func TestWizardBackDropsTheStepSummary(t *testing.T) {
	rec := newWizardHarness(t, "back\n"+collapseAnswers)
	var out bytes.Buffer
	rec.wizard.Out, rec.wizard.Screen = &out, true
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatal(err)
	}
	last := out.String()[strings.LastIndex(out.String(), installer.ClearScreen):]
	if n := strings.Count(last, "1  Coding agents"); n != 1 {
		t.Fatalf("step 1 summary shows %d times after back, want 1: %s", n, last)
	}
}

// Steps 1 to 3 read as the spec draws them: the step name, an indented body, aligned
// options and the question last. Each block must appear whole, so a drift shows.
func TestWizardStepsOneToThreeReadCleanly(t *testing.T) {
	rec := newWizardHarness(t, collapseAnswers)
	var out bytes.Buffer
	rec.wizard.Out = &out
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, block := range []string{
		"  1  Coding agents\n" +
			"     Walkie connects to the coding agents on this computer.\n\n" +
			"     this computer   " + releases.CurrentTarget() + "\n" +
			"     agents found    Claude Code, OpenCode\n\n" +
			"     Install for all of them? [Y/n/back] ",
		"     How should Walkie organise your sessions?\n\n" +
			"     1) Simple       one \"Walkie\" community, a group per session\n" +
			"     2) By project   a community per Git repository, a group per\n" +
			"                     session; a dispatcher agent is optional\n\n" +
			"     Choose 1 or 2 [1]: ",
		"  2  Connect WhatsApp\n" +
			"     Link Walkie to your WhatsApp account.\n\n" +
			"     1) new     link now with your phone number\n" +
			"     2) later   link later; a saved connection stays\n\n" +
			"     WhatsApp pairing? Choose 1-2 [2]: ",
		"  3  Phone alerts\n" +
			"     Walkie sends from your own WhatsApp account, so your phone\n" +
			"     does not ring. ntfy is a free push app that does.\n" +
			"     Reading and replying in WhatsApp works without it.\n\n" +
			"     1) ntfy     the free ntfy.sh service (recommended)\n" +
			"     2) custom   your own ntfy server\n" +
			"     3) later    set up later; saved settings stay\n\n" +
			"     Phone alerts? Choose 1-3 [1]: ",
	} {
		if !strings.Contains(got, block) {
			t.Errorf("output lacks this block:\n%s\n--- got ---\n%s", block, got)
		}
	}
	// Step 4 has its own task; everything before it must fit.
	before, _, _ := strings.Cut(got, "4  Review and apply")
	for _, line := range strings.Split(before, "\n") {
		if n := len([]rune(line)); n > installer.LineWidth {
			t.Errorf("line of %d columns: %q", n, line)
		}
	}
}

// The follow-up questions keep the step's indent: dispatcher and tmux for By project, the
// risk and the phone for a new pairing. The risk keeps every sentence it has.
func TestWizardFollowUpsKeepTheStepIndent(t *testing.T) {
	rec := newWizardHarness(t, "y\n2\n\n\n1\ny\n62812345678\n3\nn\nn\nn\nn\n")
	rec.wizard.HasTmux = func() bool { return true }
	var out bytes.Buffer
	rec.wizard.Out = &out
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"     Dispatcher for new workspaces? Choose 1-2 [1]: ",
		"     tmux            found\n",
		"     Link a number anyway? [y/N] ",
		"     Phone, digits only with country code, like 62812345678: ",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q\n--- got ---\n%s", want, got)
		}
	}
	for _, sentence := range strings.Split(installer.PairingRisk, "\n") {
		if !strings.Contains(got, sentence) {
			t.Errorf("the risk lost %q", sentence)
		}
	}
}

// reviewRun walks steps 1 to 3 in a home with two unwired agents, says yes to both hook
// files and declines the apply, so the whole review prints and nothing is written.
func reviewRun(t *testing.T, endpoint string) string {
	t.Helper()
	old := buildinfo.TelemetryEndpoint
	buildinfo.TelemetryEndpoint = endpoint
	t.Cleanup(func() { buildinfo.TelemetryEndpoint = old })
	home := t.TempDir()
	for _, rel := range []string{".claude", ".codex"} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0700); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	rec := (&wizardH{home: home, in: strings.NewReader("y\n\n\n3\ny\ny\nn\n"), out: &out, dir: filepath.Join(home, ".local", "state", "walkie")}).wizard()
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// The review groups its facts, asks about hooks under one preamble, and fits 80 columns.
func TestWizardReviewGroupsItsFacts(t *testing.T) {
	got := reviewRun(t, "")
	for _, block := range []string{
		"  4  Review and apply\n     Nothing changes until you say yes.\n\n",
		"     Install\n" +
			"       version         0.0.0\n" +
			"       app folder      ~/.local/share/walkie\n" +
			"       agents          Claude Code, Codex\n" +
			"       terminals       found: tmux\n" +
			"       layout          Simple\n\n",
		"     WhatsApp\n" +
			"       pairing         later\n" +
			"       phone alerts    later\n\n",
		"     This computer\n" +
			"       keep awake      on    off: walkie sleep off\n",
		"       start at login  off   on:  walkie login on\n",
		"       usage counts    off   (this build sends nothing)\n\n",
		"     Agent hooks  (commands the agent runs to get replies)\n" +
			"       update ~/.claude/settings.json (8 changes, new file)? [Y/n] ",
		"       update ~/.codex/hooks.json (3 changes, new file)? [Y/n] ",
		"     PATH  (where your shell finds commands)\n" +
			"       add this line yourself after the install:\n" +
			"       export PATH=\"$HOME/.local/bin:$PATH\"\n\n",
		"     Apply these changes? [y/N] ",
	} {
		if !strings.Contains(got, block) {
			t.Errorf("review lacks this block:\n%s\n--- got ---\n%s", block, got)
		}
	}
	if n := strings.Count(got, "commands the agent runs"); n != 1 {
		t.Errorf("hooks preamble printed %d times, want once", n)
	}
	review := got[strings.Index(got, "4  Review and apply"):]
	// A piped answer is not echoed, so two questions can share a line here; a person sees each
	// on its own line. Split after each question to measure what a terminal shows.
	review = strings.NewReplacer("[Y/n] ", "[Y/n]\n", "[y/N] ", "[y/N]\n").Replace(review)
	for _, line := range strings.Split(review, "\n") {
		if n := len([]rune(line)); n > installer.LineWidth {
			t.Errorf("review line of %d columns: %q", n, line)
		}
	}
}

// A build that sends usage counts says so in the review, with the command that turns it off.
func TestWizardReviewNamesUsageCounts(t *testing.T) {
	if got := reviewRun(t, "https://example.invalid/exec"); !strings.Contains(got, "       usage counts    on    off: walkie telemetry off\n") {
		t.Fatalf("review lacks the usage counts line:\n%s", got)
	}
}

// install shows usage counts in its review, so it never adds the stderr notice on top.
func TestTelemetryInstallPrintsNoNotice(t *testing.T) {
	telemetryCLIRig(t)
	for _, name := range []string{"fresh", "re-run"} {
		dir := filepath.Join(t.TempDir(), "state")
		if name == "re-run" {
			os.MkdirAll(dir, 0700)
		}
		_, _, errOut := runTestCLI(t, dir, "install", "--help")
		if strings.Contains(errOut, "walkie telemetry off") {
			t.Fatalf("%s: install printed the stderr notice: %q", name, errOut)
		}
	}
	// Any other command still shows it once.
	dir := filepath.Join(t.TempDir(), "state")
	os.MkdirAll(dir, 0700)
	if _, _, errOut := runTestCLI(t, dir, "sleep", "on"); !strings.Contains(errOut, "walkie telemetry off") {
		t.Fatalf("sleep lost its notice: %q", errOut)
	}
}

// A build that sends usage counts says what they hold, since install shows no other notice.
func TestWizardReviewSaysWhatUsageCountsSend(t *testing.T) {
	got := reviewRun(t, "https://example.invalid/exec")
	squash := strings.Join(strings.Fields(got), " ")
	for _, want := range []string{"command names, harness, error kinds, version and OS", "never message text, names, paths or phone numbers"} {
		if !strings.Contains(squash, want) {
			t.Fatalf("review does not say %q:\n%s", want, got)
		}
	}
}

// A finished install records the notice as shown, so a later command does not repeat it.
func TestWizardRecordsTheNoticeAfterApply(t *testing.T) {
	old := buildinfo.TelemetryEndpoint
	buildinfo.TelemetryEndpoint = "https://example.invalid/exec"
	t.Cleanup(func() { buildinfo.TelemetryEndpoint = old })
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("WALKIE_TELEMETRY", "")
	rec := newWizardHarness(t, "y\n\n\n3\ny\n")
	if got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil || !got.Applied {
		t.Fatalf("install did not apply: %v", err)
	}
	if report.NewTelemetryStore(rec.wizard.StateDir).NoticeDue() {
		t.Fatal("the notice is still due after a finished install")
	}
}

// Every apply step that fails gets its own row, so Next steps can point at it.
func TestWizardEveryApplyFailureHasARow(t *testing.T) {
	boom := errors.New("disk full")
	for name, c := range map[string]struct {
		fail func(w *installer.Wizard)
		row  string
	}{
		"sleep": {func(w *installer.Wizard) { w.ApplySleep = func(bool) error { return boom } }, "    keep awake    on"},
		"release fetch": {func(w *installer.Wizard) {
			w.FetchRelease = func(context.Context) (string, string, error) { return "", "", boom }
		}, "    app package"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := newWizardHarness(t, "y\n\n\n3\ny\n")
			var out bytes.Buffer
			rec.wizard.Out = &out
			c.fail(rec.wizard)
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err == nil {
				t.Fatal("the install did not fail")
			}
			got := out.String()
			if !strings.Contains(got, installer.MarkLine(c.row, "✗")+"\n"+strings.Repeat(" ", installer.ResultColumn)+"disk full\n") {
				t.Fatalf("no failed row for %s:\n%s", name, got)
			}
		})
	}
}

// A dumb terminal cannot take a clear, so it gets the piped layout.
func TestWizardDumbTerminalIsNoScreen(t *testing.T) {
	tty, err := os.Open(os.DevNull)
	if err != nil {
		t.Skip("no device file to stand in for a terminal")
	}
	defer tty.Close()
	if !cmdline.IsScreen(tty, "xterm-256color") {
		t.Skip("the null device does not read as a terminal here")
	}
	if cmdline.IsScreen(tty, "dumb") {
		t.Fatal("TERM=dumb counted as a screen")
	}
}

// A warning shown inside a step stays on screen after the step shrinks to one line.
func TestWizardKeepsAStepWarningAfterTheClear(t *testing.T) {
	rec := newWizardHarness(t, "y\n\n1\ny\nabc\n3\nn\nn\nn\n")
	var out bytes.Buffer
	rec.wizard.Out, rec.wizard.Screen = &out, true
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	clears := strings.Split(got, installer.ClearScreen)
	if len(clears) < 3 || !strings.Contains(clears[2], "that is not a phone number; pairing later") {
		t.Fatalf("the warning did not survive the clear:\n%q", got)
	}
}

// Group headings are bold only; the accent color is for choices.
func TestWizardGroupHeadingsAreBoldOnly(t *testing.T) {
	out := runWizardOutput(t, wizardAnswersWithWarning, true)
	if !strings.Contains(out, "\x1b[1m     PATH  (where your shell finds commands)\x1b[0m") {
		t.Fatalf("PATH heading not plain bold:\n%q", out)
	}
}

// screenBefore runs the wizard on a terminal and returns the top of the screen that opens the
// step named next, down to that step's title.
func screenBefore(t *testing.T, answers, next string) string {
	t.Helper()
	rec := newWizardHarness(t, answers)
	var out bytes.Buffer
	rec.wizard.Out, rec.wizard.Screen = &out, true
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatal(err)
	}
	screens := strings.Split(out.String(), installer.ClearScreen)
	for i := len(screens) - 1; i >= 0; i-- {
		if j := strings.Index(screens[i], next+"\n"); j >= 0 {
			return screens[i][:j]
		}
	}
	t.Fatalf("no %q screen:\n%q", next, out.String())
	return ""
}

// A cleared screen repeats only the warnings of the step just answered, each once.
func TestWizardShowsOnlyWarningsThatStillApply(t *testing.T) {
	for name, c := range map[string]struct {
		answers, next string
		want          []string
	}{
		"risk accepted": {"y\n\n1\ny\n62812345678\n3\nn\nn\nn\n", "3  Phone alerts", nil},
		"risk declined": {"y\n\n1\nn\n3\nn\nn\nn\n", "3  Phone alerts", []string{"not accepted; pairing later"}},
		"bad phone":     {"y\n\n1\ny\nabc\n3\nn\nn\nn\n", "3  Phone alerts", []string{"that is not a phone number; pairing later"}},
		"two typos":     {"x\nx\ny\n\n2\n3\nn\nn\nn\n", "2  Connect WhatsApp", []string{"answer y, n or back"}},
		"back":          {"x\nback\ny\n\n2\n3\nn\nn\nn\n", "2  Connect WhatsApp", nil},
	} {
		t.Run(name, func(t *testing.T) {
			screen := screenBefore(t, c.answers, c.next)
			var got []string
			for _, line := range strings.Split(screen, "\n") {
				if _, note, ok := strings.Cut(line, "▲ "); ok {
					got = append(got, note)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("warnings before %s %q, want %q:\n%s", c.next, got, c.want, screen)
			}
		})
	}
}

// terminalsExplained is what step 1 says about multiplexers, word for word.
const terminalsExplained = "     Run your agents inside Herdr (TUI or app), Rex or tmux. Walkie can\n" +
	"     then type into them from your phone: resume a paused session, start\n" +
	"     /new, and see whether an agent is working. Terminal.app opens agents\n" +
	"     from the phone too, but cannot resume or /new them.\n"

// terminalCases is every mix of programs on PATH and platform the terminals row can meet.
// row is the value after "terminals"; install says whether Next steps ask to install one.
var terminalCases = []struct {
	name     string
	programs []string
	mac      bool
	row      string
	install  bool
}{
	{"none", nil, false, "none of Herdr, Rex or tmux found", true},
	{"none on macOS", nil, true, "none of Herdr, Rex or tmux found", true},
	{"only herdr", []string{"herdr"}, false, "found: Herdr", false},
	{"only herdr-app", []string{"herdr-app"}, false, "found: Herdr", false},
	{"both Herdr programs", []string{"herdr", "herdr-app"}, false, "found: Herdr", false},
	{"only rex", []string{"rex"}, false, "found: Rex", false},
	{"only tmux", []string{"tmux"}, false, "found: tmux", false},
	{"only tmux on macOS", []string{"tmux"}, true, "found: tmux, Terminal.app", false},
	{"all", []string{"herdr", "herdr-app", "rex", "tmux"}, false, "found: Herdr, Rex, tmux", false},
	{"all on macOS", []string{"herdr", "herdr-app", "rex", "tmux"}, true, "found: Herdr, Rex, tmux, Terminal.app", false},
}

// programsOnPath is a PATH lookup that finds only the named programs.
func programsOnPath(names []string) func(string) bool {
	return func(name string) bool { return slices.Contains(names, name) }
}

// terminalRows returns each "terminals" row of a run with its spaces squeezed, in order.
func terminalRows(out string) []string {
	var rows []string
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "terminals" {
			rows = append(rows, strings.Join(f, " "))
		}
	}
	return rows
}

// Step 1 explains multiplexers after the agents and before the layout question, and shows
// what this computer has, in the fixed order, for every mix. The review repeats the row.
func TestInstallStepOneExplainsMultiplexers(t *testing.T) {
	for _, tc := range terminalCases {
		t.Run(tc.name, func(t *testing.T) {
			// A first install on a Mac meets the lid question after the layout.
			lid := ""
			if tc.mac {
				lid = "n\n"
			}
			var out bytes.Buffer
			rec := newWizardHarness(t, "y\n\n"+lid+"later\nlater\nn\n")
			rec.wizard.Out = &out
			rec.wizard.HasProgram = programsOnPath(tc.programs)
			rec.wizard.LidSupported = func() bool { return tc.mac }
			if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
				t.Fatalf("wizard: %v", err)
			}
			text := out.String()
			agents := strings.Index(text, "agents found")
			explained := strings.Index(text, terminalsExplained)
			layout := strings.Index(text, "How should Walkie organise")
			if explained < 0 || explained < agents || explained > layout {
				t.Fatalf("explanation at %d, agents at %d, layout at %d:\n%s", explained, agents, layout, text)
			}
			rows := terminalRows(text)
			want := "terminals " + tc.row
			if len(rows) != 2 || rows[0] != want || rows[1] != want {
				t.Fatalf("terminals rows %q, want step 1 and review to read %q", rows, want)
			}
			// The step 1 row sits right after the text; the review row is in the Install group.
			firstRow := strings.Index(text, "terminals ")
			review := strings.Index(text, "Review and apply")
			if firstRow < explained || firstRow > layout || strings.LastIndex(text, "terminals ") < review {
				t.Fatalf("rows are not in step 1 and the review:\n%s", text)
			}
			for _, line := range strings.Split(text, "\n") {
				if strings.Contains(line, "terminals") && len([]rune(line)) > installer.LineWidth {
					t.Fatalf("row passes %d columns: %q", installer.LineWidth, line)
				}
			}
		})
	}
}

// The real wizard finds programs with platform.LookProgram, the lookup that launches agents.
func TestInstallWizardFindsProgramsWithLookProgram(t *testing.T) {
	old := platform.LookProgram
	t.Cleanup(func() { platform.LookProgram = old })
	platform.LookProgram = func(name string) (string, error) {
		if name == "herdr-app" {
			return "/stub/herdr-app", nil
		}
		return "", errors.New("not found")
	}
	w := cmdline.NewWizard(&cmdline.CLI{})
	if !w.HasProgram("herdr-app") || w.HasProgram("tmux") {
		t.Fatalf("herdr-app %v, tmux %v", w.HasProgram("herdr-app"), w.HasProgram("tmux"))
	}
}

func TestInstallKeepsTheInstalledVersionWhenNoBundleIsNamed(t *testing.T) {
	rec := newWizardHarness(t, "")
	if err := releases.WriteUpdateState(rec.home, releases.UpdateState{Current: "0.9.0-beta.1"}); err != nil {
		t.Fatal(err)
	}
	seedVersion(t, rec.home, "0.9.0-beta.1")
	var out bytes.Buffer
	rec.wizard.Out = &out
	if got := rec.wizard.PackageVersion(""); got != "0.9.0-beta.1" {
		t.Fatalf("review version %q, want the installed 0.9.0-beta.1", got)
	}
	rec.wizard.FetchRelease = func(context.Context) (string, string, error) {
		t.Fatal("an installed walkie must not download a release")
		return "", "", nil
	}
	placed := false
	rec.wizard.InstallPackage = func(string, string, string) error {
		placed = true
		return nil
	}
	wired := false
	rec.wizard.ApplyIntegrations = func(home string, selected []string) ([]string, []string, error) {
		wired = true
		return selected, nil, nil
	}
	if _, _, err := rec.wizard.Apply(context.Background(), installer.Choices{Harnesses: []string{"Codex"}, Pairing: "later"}, nil); err != nil {
		t.Fatal(err)
	}
	if placed {
		t.Fatal("an installed walkie must not place a package again")
	}
	if !wired {
		t.Fatal("the integrations must still be wired")
	}
	if !strings.Contains(out.String(), "kept 0.9.0-beta.1") {
		t.Fatalf("the app package row must say the version was kept:\n%s", out.String())
	}
}

// seedVersion puts a version's walkie binary where an install leaves it.
func seedVersion(t *testing.T, home, version string) {
	t.Helper()
	dir := filepath.Join(releases.AppVersionsDir(home), version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "walkie"), []byte("bin"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestInstallFetchesWhenTheKeptVersionFolderIsGone(t *testing.T) {
	rec := newWizardHarness(t, "")
	if err := releases.WriteUpdateState(rec.home, releases.UpdateState{Current: "0.9.0-beta.1"}); err != nil {
		t.Fatal(err)
	}
	fetched := false
	rec.wizard.FetchRelease = func(context.Context) (string, string, error) {
		fetched = true
		return "walkie_1.0.0_bundle.tar.gz", "1.0.0", nil
	}
	if _, _, err := rec.wizard.Apply(context.Background(), installer.Choices{Harnesses: []string{"Codex"}, Pairing: "later"}, nil); err != nil {
		t.Fatal(err)
	}
	if !fetched {
		t.Fatal("a version state.json names but nobody placed must be fetched again")
	}
}

func TestInstallPlacesANamedBundleOverAnInstalledVersion(t *testing.T) {
	rec := newWizardHarness(t, "")
	if err := releases.WriteUpdateState(rec.home, releases.UpdateState{Current: "0.9.0-beta.1"}); err != nil {
		t.Fatal(err)
	}
	seedVersion(t, rec.home, "0.9.0-beta.1")
	bundle := filepath.Join(t.TempDir(), "walkie_1.0.0_bundle.tar.gz")
	if err := os.WriteFile(bundle, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	var placed string
	rec.wizard.InstallPackage = func(b, home, version string) error {
		placed = b
		return nil
	}
	if _, _, err := rec.wizard.Apply(context.Background(), installer.Choices{Bundle: bundle, Harnesses: []string{"Codex"}, Pairing: "later"}, nil); err != nil {
		t.Fatal(err)
	}
	if placed != bundle {
		t.Fatalf("placed %q, want the named bundle", placed)
	}
}

func TestInstallVersionForANewMachineOrANamedBundle(t *testing.T) {
	rec := newWizardHarness(t, "")
	if got := rec.wizard.PackageVersion(""); got != "0.0.0" {
		t.Fatalf("new machine version %q, want the 0.0.0 placeholder until the release is fetched", got)
	}
	if err := releases.WriteUpdateState(rec.home, releases.UpdateState{Current: "0.9.0-beta.1"}); err != nil {
		t.Fatal(err)
	}
	if got := rec.wizard.PackageVersion("walkie_1.0.0_bundle.tar.gz"); got != "1.0.0" {
		t.Fatalf("named bundle version %q, want 1.0.0", got)
	}
}

func TestInstallWithACorruptStateStillFetches(t *testing.T) {
	rec := newWizardHarness(t, "")
	if err := os.MkdirAll(filepath.Dir(releases.UpdateStatePath(rec.home)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(releases.UpdateStatePath(rec.home), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	fetched := false
	rec.wizard.FetchRelease = func(context.Context) (string, string, error) {
		fetched = true
		return "walkie_1.0.0_bundle.tar.gz", "1.0.0", nil
	}
	if _, _, err := rec.wizard.Apply(context.Background(), installer.Choices{Harnesses: []string{"Codex"}, Pairing: "later"}, nil); err != nil {
		t.Fatal(err)
	}
	if !fetched {
		t.Fatal("a state.json nobody can read must not count as an installed version")
	}
}

// A no to the hook questions leaves both settings files alone and prints both new hooks in
// the snippets the user merges by hand.
func TestInstallWizardNoPrintsTheFailureHooks(t *testing.T) {
	rec, out := wiringWizard(t, "y\n\nlater\nlater\nn\nn\ny\n")
	claudeSettings := `{"model": "x"}`
	codexSettings := `{"hooks": {}}`
	wiringtest.WriteSettings(t, rec.home, ".claude/settings.json", claudeSettings)
	wiringtest.WriteSettings(t, rec.home, ".codex/hooks.json", codexSettings)
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatalf("wizard: %v", err)
	}
	text := out.String()
	after := text[strings.Index(text, "Next steps"):]
	for _, want := range []string{"\"StopFailure\"", "~/.claude/hooks/walkie-harness-event.sh", "\"PostModelRequest\"", "~/.codex/hooks/walkie-harness-event.sh"} {
		if !strings.Contains(after, want) {
			t.Fatalf("the snippets lack %q:\n%s", want, after)
		}
	}
	for rel, want := range map[string]string{".claude/settings.json": claudeSettings, ".codex/hooks.json": codexSettings} {
		if got := readText(t, filepath.Join(rec.home, rel)); got != want {
			t.Fatalf("a no changed %s to %q", rel, got)
		}
		if backups := backupsOf(t, filepath.Join(rec.home, rel)); len(backups) != 0 {
			t.Fatalf("a no made backups %v", backups)
		}
	}
}
