package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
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
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/wiring"
	"walkie/internal/wiring/wiringtest"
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
	t.Run("an answer that is no option", func(t *testing.T) {
		rec := newWizardHarness(t, "y\n\nmaybe\nlater\ny\n")
		var out bytes.Buffer
		rec.wizard.Out = &out
		got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
		if err != nil {
			t.Fatalf("wizard: %v\n%s", err, out.String())
		}
		if got.Pairing != "later" || rec.paired != "later" || rec.phone != "" {
			t.Fatalf("pairing %q (started %q with %q), want later", got.Pairing, rec.paired, rec.phone)
		}
		if text := out.String(); !strings.Contains(text, "not an option; pairing later") || strings.Contains(text, "Phone, digits only") {
			t.Fatalf("want a warning and no phone question:\n%s", text)
		}
	})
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

	// A typo must not install everywhere, so it asks again. back starts step 1 over.
	const question = "Install for all of them? [Y/n/back]"
	for _, tc := range []struct {
		answers string
		agents  []string
	}{
		{"nope\nn\nopencode\n\n\nlater\ny\n", []string{"OpenCode"}},
		{"back\ny\n\n\nlater\ny\n", []string{"Claude Code", "OpenCode"}},
	} {
		rec := newWizardHarness(t, tc.answers)
		var out bytes.Buffer
		rec.wizard.Out = &out
		got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
		if err != nil {
			t.Fatalf("answers %q: wizard: %v", tc.answers, err)
		}
		if !slices.Equal(got.Harnesses, tc.agents) || strings.Count(out.String(), question) != 2 {
			t.Fatalf("answers %q: harnesses %v, want %v after a second question:\n%s", tc.answers, got.Harnesses, tc.agents, out.String())
		}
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
	// A dumb terminal cannot take a clear, so it gets the piped layout.
	if cmdline.IsScreen(tty, "dumb") {
		t.Error("TERM=dumb counted as a screen")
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
	t.Run("input closed at the question", func(t *testing.T) {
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
	})
}

func TestInstallWizardAsksNothingForAFileItCannotWrite(t *testing.T) {
	for name, c := range map[string]struct {
		setup  func(t *testing.T, home string)
		reason string
		// once marks the row whose reason must not be printed a second time.
		once bool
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
		"not JSON": {
			setup: func(t *testing.T, home string) {
				wiringtest.WriteSettings(t, home, ".claude/settings.json", "{")
			},
			reason: "it is not valid hook settings",
			once:   true,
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
			// The snippet comes after the install is reported, and the reason is said once.
			if text := out.String(); strings.Index(text, "merge this into") < strings.Index(text, "Next steps") {
				t.Fatalf("a wiring block came before the install was reported:\n%s", text)
			}
			if c.once && strings.Count(out.String(), c.reason) != 1 {
				t.Fatalf("want the reason once:\n%s", out.String())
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
	t.Run("an entry walkie cannot ask about is named", func(t *testing.T) {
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
	})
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
				statedir.WriteFile(filepath.Join(state, "transcriber"), "my-transcriber --key sk-test-not-a-real-key\n")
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
			// The command can hold a key, so the install never prints it.
			if strings.Contains(text, "my-transcriber") || strings.Contains(text, "sk-test") {
				t.Fatalf("the transcriber command was printed:\n%s", text)
			}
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

// A build that sends usage counts says what they hold, since install shows no other notice.
func TestWizardReviewSaysWhatUsageCountsSend(t *testing.T) {
	got := reviewRun(t, "https://example.invalid/exec")
	squash := strings.Join(strings.Fields(got), " ")
	for _, want := range []string{"command names, harness, error kinds, version and OS", "never message text, names, paths or phone numbers"} {
		if !strings.Contains(squash, want) {
			t.Fatalf("review does not say %q:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "       usage counts    on    off: walkie telemetry off\n") {
		t.Fatalf("review lacks the usage counts line:\n%s", got)
	}
}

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

	// A state.json that names a version nobody placed, or that nobody can read, is not an
	// installed version, so a release is fetched.
	for name, state := range map[string]string{"folder gone": `{"current": "0.9.0-beta.1"}`, "not JSON": "{not json"} {
		rec := newWizardHarness(t, "")
		if err := os.MkdirAll(filepath.Dir(releases.UpdateStatePath(rec.home)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(releases.UpdateStatePath(rec.home), []byte(state), 0o600); err != nil {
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
			t.Fatalf("%s: no release was fetched", name)
		}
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
	var placed, named string
	rec.wizard.InstallPackage = func(b, home, version string) error {
		placed, named = b, version
		return nil
	}
	if _, _, err := rec.wizard.Apply(context.Background(), installer.Choices{Bundle: bundle, Harnesses: []string{"Codex"}, Pairing: "later"}, nil); err != nil {
		t.Fatal(err)
	}
	if placed != bundle {
		t.Fatalf("placed %q, want the named bundle", placed)
	}
	if named != "1.0.0" {
		t.Fatalf("placed as version %q, want 1.0.0 from the archive name", named)
	}
	// The user's own file is never deleted.
	mustHold(t, bundle, "archive")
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
