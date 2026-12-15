package installer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/daemonapi"
	"walkie/internal/platform"
	"walkie/internal/releases"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/wiring"
)

// The installer is three steps of questions, then one review, then one apply. Nothing on disk
// changes until the review is answered with a yes: a cancel, a back or a closed input leaves
// the machine exactly as it was.

// Choices is what the wizard collected.
type Choices struct {
	Bundle string
	// Custom is true for walkie install --custom: every question is asked. Without it the
	// wizard is short and takes a default, or what the machine has saved, for the rest.
	Custom    bool
	Harnesses []string
	Pairing   string // reuse, new, later
	Sleep     bool
	// Lid is a yes to keeping agents running with the lid closed, turned on at apply.
	Lid           bool
	Notifications string
	NotifyServer  string
	// Phone is the account the pairing step uses, empty when pairing is deferred.
	Phone string
	// Layout is simple or by-project. Dispatcher is the canonical harness that coordinates a
	// new workspace, set only for by-project. TmuxFound and TmuxInstall are what the tmux check
	// saw: TmuxInstall is the package command to run at apply, nil when nothing runs.
	Layout      string
	Dispatcher  string
	TmuxFound   bool
	TmuxInstall []string
	Applied     bool
	WizardPath  bool // ~/.local/bin is in PATH already
}

// Wizard is one run of the installer.
type Wizard struct {
	Home string
	// StateDir is the state folder the cli resolved, XDG_STATE_HOME included: the one the
	// daemon reads, so the wizard's choices land where they count.
	StateDir string
	In       *bufio.Scanner
	Out      io.Writer
	// Color is on when Out is a terminal and NO_COLOR is empty.
	Color bool
	// Screen is on when Out is a terminal that can be cleared, so a finished step can
	// shrink to one line. header tops every cleared screen; done holds those lines.
	Screen             bool
	header             string
	done               []string
	NotificationResult string
	NotificationTopic  string
	// Pairing is what the pairing step came to, for the next steps.
	Pairing PairResult
	// LinkedCheck, MakeCommunity and NewCode are what the wait for the WhatsApp link asks of
	// the daemon; CodeLife (asked once per code) and LinkTick are its clock. Seams, so a test
	// never waits real time or starts a daemon.
	LinkedCheck   func() bool
	MakeCommunity func(ctx context.Context) error
	NewCode       func(ctx context.Context, phone, shown string) (PairResult, error)
	CodeLife      func() time.Duration
	LinkTick      time.Duration
	// SendNote sends one text to the account's own chat through the daemon and says
	// whether it went. A seam, so a test never reaches a real WhatsApp.
	SendNote func(text string) bool
	// lidFailed is set when the lid hold could not be turned on, so the next steps say how.
	lidFailed bool
	// notes are the warnings of the step being answered. A cleared screen shows them again,
	// so a reason such as "that is not a phone number" is not wiped with its step.
	notes []string
	// installing is on while apply and the alerts step run. installed keeps every Installing
	// row printed meanwhile, so a guide that is done can be cleared and the rows drawn again.
	installing bool
	installed  []string
	// InstallPackage stages a verified bundle into the versioned app folder and points
	// ~/.local/bin/walkie at it. A seam, so a test never writes to a real home.
	InstallPackage func(bundle, home, version string) error
	// ApplyIntegrations is the harness writer, a seam for the same reason. It also says what
	// it took out, so the wizard can name settings entries that now run a missing file.
	ApplyIntegrations func(home string, selected []string) (written, removed []string, err error)
	// ApplySleep turns on sleep prevention for a first install. A no changes nothing.
	ApplySleep func(enable bool) error
	// LidSupported says whether this machine is a Mac, the only place the lid hold works.
	// A seam, so a test can pick macOS or Linux.
	LidSupported func() bool
	// VoiceNative says whether this platform has the built-in speech helper, and VoiceFFmpeg
	// whether ffmpeg is on PATH. Seams, so a test on any platform can reach every voice line.
	VoiceNative func() bool
	VoiceFFmpeg func() bool
	// SpeechAuth runs the installed speech helper with one argument and returns what it
	// printed. A seam, so a test never asks macOS for a permission.
	SpeechAuth func(arg string) (string, error)
	// speechStatus is the Speech Recognition answer the install got, empty when it asked nothing.
	speechStatus string
	// LoginActive says whether the start-at-login service is installed now. A seam, so a
	// test never reads the real launch folder.
	LoginActive func() bool
	// StartPairing runs the pairing step after consent; "later" and "reuse" leave it out.
	StartPairing func(ctx context.Context, choice, phone string) (PairResult, error)
	// FetchRelease stages the pinned latest release when the user named no bundle.
	FetchRelease func(ctx context.Context) (string, string, error)
	// HasTmux says whether tmux is on PATH, TmuxInstall is the package command that would
	// install it (nil when no known package manager is here), and RunPackage runs that command.
	// Seams, so a test never runs a real package manager.
	HasTmux     func() bool
	TmuxInstall func() []string
	RunPackage  func(argv []string) error
	// HasProgram says whether a program is on PATH, by the same lookup walkie uses to launch
	// agents. A seam, so a test can say which multiplexers this computer has.
	HasProgram func(name string) bool
	// Status asks the daemon for its status, LidPreference and SleepPreference read the saved
	// lid and sleep choices, LidOn turns the lid hold on, and Layout reads the saved layout.
	// Seams, so the wizard never builds the cli itself; each reads the state folder when called.
	Status          func() (daemonapi.Response, error)
	LidPreference   func() bool
	SleepPreference func() bool
	LidOn           func() error
	Layout          func() string
}

// ask prints one question and returns the answer, or io.EOF when input ended.
func (w *Wizard) ask(question, fallback string) (string, error) {
	w.prompt(question)
	if !w.In.Scan() {
		return "", io.EOF
	}
	answer := strings.TrimSpace(w.In.Text())
	if answer == "" {
		return fallback, nil
	}
	return answer, nil
}

// option is one numbered choice: the word it stands for and a short line on what it does.
type option struct{ name, about string }

// choose lists the options with numbers and asks for one. Typing is slow on a long word, so a
// number works, and so does the old word, which keeps scripts written for it working. Enter
// picks fallback. unlisted are old words still taken, though not shown. ok is false for any
// other answer, so the caller can warn and fall back.
func (w *Wizard) choose(question string, options []option, fallback string, unlisted ...string) (name string, ok bool, err error) {
	def, width := 1, 0
	for _, o := range options {
		width = max(width, len(o.name))
	}
	// The names are padded to one width, so the meanings start in one column.
	for i, o := range options {
		if o.about == "" {
			w.say(fmt.Sprintf("%d) %s", i+1, o.name))
		} else {
			w.say(fmt.Sprintf("%d) %-*s   %s", i+1, width, o.name, o.about))
		}
		if strings.EqualFold(o.name, fallback) {
			def = i + 1
		}
	}
	fmt.Fprintln(w.Out)
	a, err := w.ask(fmt.Sprintf(Indent+"%s? Choose 1-%d [%d]:", question, len(options), def), fallback)
	if err != nil {
		return "", false, err
	}
	if n, convErr := strconv.Atoi(a); convErr == nil {
		if n < 1 || n > len(options) {
			return "", false, nil
		}
		return options[n-1].name, true, nil
	}
	for _, o := range options {
		if strings.EqualFold(o.name, a) {
			return o.name, true, nil
		}
	}
	for _, word := range unlisted {
		if strings.EqualFold(word, a) {
			return word, true, nil
		}
	}
	return "", false, nil
}

// wizardIntro tells a new user what walkie is before the first question. It prints on every
// run as plain text, wrapped so it fits a normal terminal.
const wizardIntro = `This will install walkie, a WhatsApp channel for your coding agents.
Each agent session gets its own WhatsApp group: it sends you status and
questions there, and your replies in that group go back to that session,
so you can walk away from the terminal.`

// Run walks the steps: three on the short path, four with Custom. A closed input, a cancel
// or a back before the review leaves the machine untouched.
func (w *Wizard) Run(ctx context.Context, choices Choices) (Choices, error) {
	// The environment comes first, with no question: an unsupported platform stops here.
	choices.WizardPath = pathHas(filepath.Join(w.Home, ".local", "bin"))
	// Sleep is turned on only for a first install. A re-run keeps what the user chose.
	// A paired or used state folder is a re-run too, even when the app folder is gone.
	choices.Sleep = w.firstInstall()
	// A back to step 1 runs this again, so the answered steps and their warnings start over.
	w.done, w.notes = nil, nil
	w.header = "walkie install"
	if v := w.PackageVersion(choices.Bundle); v != "0.0.0" {
		w.header += "  ·  " + v
	}
	w.title(w.header)
	fmt.Fprintln(w.Out)
	fmt.Fprintln(w.Out, wizardIntro)
	target := releases.CurrentTarget()
	if !releases.Targets[target] {
		return choices, fmt.Errorf("%s is not a supported platform", target)
	}
	detected := wiring.DetectHarnesses(w.Home)
	if len(detected) == 0 {
		return choices, errors.New("no harness found in this home; install one, or run walkie install again after it")
	}

	// Step 1: which harnesses.
	for {
		w.stepTitle(1, "Coding agents")
		w.say("Walkie connects to the coding agents on this computer.")
		fmt.Fprintln(w.Out)
		w.row("this computer", target)
		w.row("agents found", strings.Join(detected, ", "))
		fmt.Fprintln(w.Out)
		// The short wizard has one step before this, so it offers no way back.
		question := "Install for all of them? [Y/n]"
		if choices.Custom {
			question = "Install for all of them? [Y/n/back]"
		}
		a, err := w.ask(Indent+question, "y")
		if err != nil {
			return choices, err
		}
		answer := strings.ToLower(a)
		if answer == "back" && !choices.Custom {
			// The short prompt offers no way back, so the word is a typo there.
			answer = "?"
		}
		switch answer {
		case "back":
			return w.Run(ctx, choices)
		case "n":
			picked, err := w.ask(Indent+"Type the ones to install, separated by commas:", strings.Join(detected, ", "))
			if err != nil {
				return choices, err
			}
			choices.Harnesses = splitHarnesses(picked, detected)
			if len(choices.Harnesses) == 0 {
				return choices, errors.New("no harness selected")
			}
		case "y", "":
			choices.Harnesses = detected
		default:
			// A typo must not install everywhere. Ask again.
			if choices.Custom {
				w.warn("answer y, n or back")
			} else {
				w.warn("answer y or n")
			}
			continue
		}
		break
	}
	if choices.Custom {
		w.explainTerminals()
		if err := w.askLayout(&choices); err != nil {
			return choices, err
		}
		if err := w.askLid(&choices); err != nil {
			return choices, err
		}
	} else {
		w.shortDefaults(&choices)
	}
	// What the screen shows: the short wizard may keep a layout it does not write again.
	shown := w.shownLayout(choices)
	w.stepDone(1, "Coding agents", strings.Join(choices.Harnesses, ", ")+" · "+layoutName(shown.Layout))

	// Step 2: pairing.
	w.startStep()
	w.stepTitle(2, "Connect WhatsApp")
	askStep := w.askLink
	if choices.Custom {
		askStep = w.askPairing
	}
	if err := askStep(&choices); err != nil {
		return choices, err
	}

	pairing := choices.Pairing
	if choices.Phone != "" {
		pairing += " · " + choices.Phone
	}
	if !choices.Custom && choices.Pairing == "reuse" {
		pairing = savedLinkKept
	}
	w.stepDone(2, "WhatsApp", pairing)

	review := 3
	if choices.Custom {
		w.startStep()
		if err := w.askNotifications(&choices, 3); err != nil {
			return choices, err
		}
		w.stepDone(3, "Phone alerts", choices.Notifications)
		review = 4
	}
	// The last step: review before applying anything.
	w.startStep()
	reviewStep := w.shortReview
	if choices.Custom {
		reviewStep = w.customReview
	}
	wiringYes, apply, err := reviewStep(review, choices, shown, pairing)
	if err != nil {
		return choices, err
	}
	if !apply {
		fmt.Fprintln(w.Out, "nothing was changed")
		return choices, nil
	}
	fmt.Fprintln(w.Out)
	w.title("  Installing")
	w.installing = true
	removed, integrated, err := w.Apply(ctx, choices, wiringYes)
	if err == nil {
		choices.Applied = true
		// The review showed what usage counts send, so later commands skip the notice.
		report.NewTelemetryStore(w.StateDir).NoticeDue()
		// The short wizard leaves alerts alone: no test push, no question, no topic note.
		if choices.Custom {
			w.TestNotifications(choices)
		}
	}
	w.installing = false
	// The short wizard leaves the macOS speech prompt for the first voice note.
	if err == nil && choices.Custom {
		w.askSpeech()
	}
	w.PrintGuide(choices, integrated, err)
	// Show unfinished wiring even when a later apply step failed.
	if integrated {
		w.printWiring(choices.Harnesses, removed)
	}
	if err == nil {
		fmt.Fprintln(w.Out)
		fmt.Fprintln(w.Out, w.style(sgrBlue, "✓ walkie is installed"))
	}
	return choices, err
}

// customReview is the review of walkie install --custom: every row, one question per settings
// file, then the apply question, which only a typed y passes. It returns the settings files
// that got a yes and whether to apply.
func (w *Wizard) customReview(step int, choices, shown Choices, pairing string) ([]string, bool, error) {
	w.stepTitle(step, "Review and apply")
	w.say("Nothing changes until you say yes.")
	fmt.Fprintln(w.Out)
	w.group("Install")
	w.field("version", w.PackageVersion(choices.Bundle))
	w.field("app folder", w.homePath(filepath.Join(w.Home, ".local", "share", "walkie")))
	w.field("agents", strings.Join(choices.Harnesses, ", "))
	terminals, _ := w.terminalsFound()
	w.field("terminals", terminals)
	w.reviewLayout(shown)
	fmt.Fprintln(w.Out)
	w.group("WhatsApp")
	w.field("pairing", pairing)
	w.field("phone alerts", choices.Notifications)
	fmt.Fprintln(w.Out)
	w.group("This computer")
	w.reviewSettings(choices)
	w.field("voice notes", strings.TrimPrefix(w.voiceLine(false), "voice notes: "))
	w.field("usage counts", w.usageCounts())
	if on, _ := report.NewTelemetryStore(w.StateDir).Mode(); on {
		// install shows no stderr notice, so this row must say what the counts hold.
		w.field("", "counts command names, harness, error kinds, version and OS; never message text, names, paths or phone numbers.")
	}
	fmt.Fprintln(w.Out)
	wiringYes, err := w.reviewWiring(choices.Harnesses)
	if err != nil {
		return nil, false, err
	}
	if !choices.WizardPath {
		w.group("PATH  (where your shell finds commands)")
		w.say("  add this line yourself after the install:")
		w.say(`  export PATH="$HOME/.local/bin:$PATH"`)
		fmt.Fprintln(w.Out)
	}
	a, err := w.ask(Indent+"Apply these changes? [y/N]", "n")
	if err != nil {
		return nil, false, err
	}
	return wiringYes, strings.ToLower(a) == "y", nil
}

// setting is one choice the wizard no longer asks about: its state after apply and the
// command that changes it.
type setting struct {
	label, change string
	on            bool
}

// settings reads each quiet default from the machine, so a re-run shows what the user has.
// sleepPlanned is true only in the review, before apply, when a first install will turn
// sleep on. After apply the machine alone says, because apply writes sleep first.
// lidPlanned is the same for a yes to the lid question.
func (w *Wizard) settings(sleepPlanned, lidPlanned bool) []setting {
	sleep := sleepPlanned || w.SleepPreference()
	rows := []setting{pick(sleep, "keep awake", "walkie sleep off", "walkie sleep on")}
	if w.LidSupported() {
		rows = append(rows, pick(lidPlanned || w.LidPreference(), "lid closed", "walkie sleep lid off", "walkie sleep lid on"))
	}
	return append(rows, pick(w.LoginActive(), "start at login", "walkie login off", "walkie login on"))
}

// pick builds the row for the state the setting is in.
func pick(on bool, label, offChange, onChange string) setting {
	if on {
		return setting{label: label, on: true, change: offChange}
	}
	return setting{label: label, change: onChange}
}

// voiceLine says what a voice note transcribe would meet here, in the order voicenote.TranscribeWith
// checks. installed is false in the review, before apply puts the speech helper in place.
// A configured transcriber is never printed: its file often holds an API key.
func (w *Wizard) voiceLine(installed bool) string {
	switch {
	case strings.TrimSpace(statedir.SessionFile(w.StateDir, "transcriber")) != "":
		return "voice notes: ready (your transcriber)"
	case !w.VoiceNative():
		return "voice notes: not available here; voice notes arrive as files and the agent asks for text"
	case !w.VoiceFFmpeg():
		return "voice notes: need ffmpeg; install it with brew install ffmpeg"
	case !installed:
		return "voice notes: macOS will ask for Speech Recognition after you apply"
	}
	switch w.speechStatus {
	case "authorized":
		return "voice notes: ready"
	case "denied", "restricted":
		return "voice notes: Speech Recognition is off; turn it on in System Settings > Privacy & Security > Speech Recognition"
	}
	return "voice notes: ready; macOS asks for Speech Recognition the first time"
}

// askSpeech asks macOS for Speech Recognition once, right after a good install, when voice
// notes would use the built-in speech helper. The macOS prompt is the user's own choice, and
// a machine that answered before is never asked again.
func (w *Wizard) askSpeech() {
	if strings.TrimSpace(statedir.SessionFile(w.StateDir, "transcriber")) != "" || !w.VoiceNative() || !w.VoiceFFmpeg() {
		return
	}
	status, err := w.SpeechAuth("--authorization-status")
	if err == nil && status == "not-determined" {
		// The prompt can wait two minutes for an answer, so say why the install paused.
		w.fact(Indent + "macOS is asking for Speech Recognition; answer the prompt on screen")
		status, err = w.SpeechAuth("--request-authorization")
	}
	if err != nil {
		return
	}
	w.speechStatus = status
}

// reviewSettings lists the quiet defaults with what each one means, so nothing is a surprise.
func (w *Wizard) reviewSettings(choices Choices) {
	for _, r := range w.settings(choices.Sleep, choices.Lid) {
		w.field(r.label, fmt.Sprintf("%-5s %-4s %s", brief.OnOff(r.on), brief.OnOff(!r.on)+":", r.change))
	}
}

// usageCounts is the review's telemetry row: whether this install sends daily usage counts
// and how to change that. It stands in for the notice other commands print on stderr.
func (w *Wizard) usageCounts() string {
	on, source := report.NewTelemetryStore(w.StateDir).Mode()
	switch {
	case on:
		return "on    off: walkie telemetry off"
	case source == "no endpoint in this build":
		return "off   (this build sends nothing)"
	case source == "environment":
		return "off   (DO_NOT_TRACK or WALKIE_TELEMETRY)"
	}
	return "off   on:  walkie telemetry on"
}

// reviewWiring asks, for each settings file the install would change, whether walkie may
// write it, and returns the files that got a yes. The settings belong to the user, so a
// file walkie cannot safely write gets no question: it keeps the line that says its
// snippet comes after the install.
func (w *Wizard) reviewWiring(harnesses []string) ([]string, error) {
	var yes []string
	changes := wiring.Changes(w.Home, harnesses)
	if len(changes) == 0 {
		return nil, nil
	}
	w.group("Agent hooks  (commands the agent runs to get replies)")
	defer fmt.Fprintln(w.Out)
	for _, c := range changes {
		if c.Reason != "" {
			w.notWritten(c.Settings, c.Reason)
			continue
		}
		kept := "backup kept"
		if !c.Exists {
			kept = "new file"
		}
		a, err := w.ask(fmt.Sprintf(Indent+"  update %s (%s, %s)? [Y/n]", w.homePath(c.Settings), wiring.ChangeCount(c.Count), kept), "y")
		if err != nil {
			return nil, err
		}
		// This yes lets walkie change a file the user owns, so only a clear yes counts.
		switch strings.ToLower(a) {
		case "y", "yes":
			yes = append(yes, c.Settings)
		}
	}
	return yes, nil
}

// notWritten says that walkie will not write a settings file and why, so its hooks come as a
// snippet to merge after the install.
func (w *Wizard) notWritten(settings, reason string) {
	w.say("  " + w.homePath(settings) + ": not written")
	for _, line := range wrapWords(reason+"; its hooks are shown after the install", LineWidth-len(Indent)-4) {
		w.say("    " + line)
	}
}

// writeWiring writes each settings file the user said yes to, once the hook files are on
// disk. A file that fails gets a warning and keeps its snippet, which printWiring shows.
func (w *Wizard) writeWiring(harnesses, removed, files []string) {
	for _, path := range files {
		var rows []wiring.Row
		for _, row := range wiring.Table {
			if slices.Contains(harnesses, row.Harness) && filepath.Join(w.Home, row.SettingsRel) == path {
				rows = append(rows, row)
			}
		}
		done, err := wiring.WriteHookWiring(w.Home, path, rows, removed, time.Now())
		if err != nil {
			w.result("hooks", w.homePath(path), err)
			continue
		}
		if done.Changes == 0 {
			continue
		}
		w.result("hooks", w.homePath(path)+"  "+wiring.ChangeCount(done.Changes), nil)
		if !done.Created {
			w.detail("backup " + w.homePath(done.Backup))
		}
	}
}

// printWiring prints what the user must still add to or take out of the harness settings:
// the files they said no to, and the ones walkie could not write.
func (w *Wizard) printWiring(harnesses, removed []string) {
	for _, gap := range wiring.MissingWiring(w.Home, harnesses) {
		fmt.Fprintf(w.Out, "\nmerge this into %s\n%s\n", w.style(sgrBlue, gap.Settings), wiring.Block(gap))
	}
	for _, s := range wiring.StaleWiring(w.Home, removed) {
		fmt.Fprintf(w.Out, "remove the entry that runs %s from %s\n", s.Command, w.style(sgrBlue, s.Settings))
	}
}

// Apply is the only place that writes anything. It reports what the integrations took
// out, and whether they ran at all, so the wiring is shown even when a later step fails.
// wiringYes is the settings files the user let walkie write.
func (w *Wizard) Apply(ctx context.Context, choices Choices, wiringYes []string) (removed []string, integrated bool, err error) {
	// Sleep goes first, so a later failure still leaves the default on.
	if err := w.ApplySleep(choices.Sleep); err != nil {
		w.result("keep awake", "on", err)
		return nil, false, err
	}
	w.applyLid(choices.Lid)
	bundle, version := choices.Bundle, bundleVersion(choices.Bundle)
	if kept := w.installedVersion(); bundle == "" && kept != "" {
		// walkie is already here and the user named no bundle: a re-run to wire hooks must not
		// download, and must never swap a newer local beta for an older stable release.
		w.result("app package", "kept "+kept, nil)
		return w.applyRest(ctx, choices, wiringYes)
	}
	if bundle == "" {
		// No local bundle: stage the exact version the pinned release offers.
		var err error
		bundle, version, err = w.FetchRelease(ctx)
		if err != nil {
			w.result("app package", "", err)
			return nil, false, err
		}
	}
	err = w.InstallPackage(bundle, w.Home, version)
	if choices.Bundle == "" {
		// The staged download is only a copy of what is now placed (or failed to place).
		os.Remove(bundle)
	}
	w.result("app package", "", err)
	if err != nil {
		return nil, false, err
	}
	return w.applyRest(ctx, choices, wiringYes)
}

// applyRest is everything after the app package: integrations, hook wiring, layout,
// notifications and pairing. A kept install runs it too, so a re-run still wires hooks.
func (w *Wizard) applyRest(ctx context.Context, choices Choices, wiringYes []string) (removed []string, integrated bool, err error) {
	written, removed, err := w.ApplyIntegrations(w.Home, choices.Harnesses)
	if err != nil {
		w.result("integrations", "did not finish", err)
		for _, path := range written {
			w.detail("already written: " + w.homePath(path))
		}
		if len(wiringYes) != 0 {
			// A settings entry for a hook file that is not there would fail on every run.
			w.warn("the hook settings were not changed, because the integrations did not finish")
		}
		return removed, len(written) != 0, err
	}
	w.writeWiring(choices.Harnesses, removed, wiringYes)
	// The layout goes before the notification setup, so a notification failure cannot drop it.
	noDispatcher, err := w.ApplyLayout(choices)
	if err != nil {
		w.result("layout", layoutName(choices.Layout), err)
		return removed, true, err
	}
	if choices.Layout != "" {
		row := layoutName(choices.Layout)
		if noDispatcher {
			row += " · no dispatcher"
		}
		w.result("layout", row, nil)
	}
	if err := w.prepareNotifications(choices); err != nil {
		w.NotificationResult = "configuration failed; settings need review"
		w.result("phone alerts", choices.Notifications, err)
	} else if choices.Notifications == "ntfy" || choices.Notifications == "custom" {
		w.result("phone alerts", choices.Notifications+" · "+w.NotificationTopic, nil)
	}
	w.Pairing, err = w.StartPairing(ctx, choices.Pairing, choices.Phone)
	if err == nil && choices.Pairing == "new" && w.Pairing.Code != "" {
		// A code is up: wait while the user types it on the phone. What goes wrong here
		// is a warning, since the app is installed either way.
		res, linkErr := w.waitForLink(ctx, choices.Phone, w.Pairing)
		w.Pairing = res
		w.linkRow(res, linkErr)
		w.foldInstalling()
		return removed, true, nil
	}
	switch {
	case err != nil:
		w.result("WhatsApp", "pairing did not finish", err)
	case choices.Pairing == "reuse":
		w.result("WhatsApp", "saved connection", nil)
	case w.Pairing.MeowOff:
		w.offRow(w.Pairing.Off)
	case w.Pairing.Linked:
		w.result("WhatsApp", linkedRow(w.Pairing), nil)
	case w.Pairing.Code != "":
		w.result("WhatsApp", "pairing code  "+w.Pairing.Code, nil)
	case choices.Pairing == "new":
		w.result("WhatsApp", "no pairing code yet", nil)
	}
	return removed, true, err
}

// offRow is the WhatsApp row when the off mark kept the daemon down. A mark the daemon wrote
// puts its line under the row, since the row has no room for the reason and the next step.
func (w *Wizard) offRow(off platform.OffState) {
	if off.Reason == "" {
		w.result("WhatsApp", "not started: walkie daemon is off", nil)
		return
	}
	w.result("WhatsApp", "not started", nil)
	w.detail(off.Line(time.Now()))
}

// bundleVersion is the version a bundle's name carries, lower-cased and stripped.
func bundleVersion(bundle string) string {
	name := filepath.Base(bundle)
	if i := strings.Index(name, "_"); i > 0 && strings.HasPrefix(name, "walkie") {
		parts := strings.Split(name, "_")
		if len(parts) > 1 {
			return parts[1]
		}
	}
	return "0.0.0"
}

// splitHarnesses reads a comma-separated answer and keeps only names that were detected.
func splitHarnesses(answer string, detected []string) []string {
	known := map[string]string{}
	for _, h := range detected {
		known[strings.ToLower(h)] = h
	}
	var out []string
	for _, part := range strings.Split(answer, ",") {
		if h, ok := known[strings.ToLower(strings.TrimSpace(part))]; ok {
			out = append(out, h)
		}
	}
	return out
}

// pathHas says whether dir is on this process's PATH.
func pathHas(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if entry == "" {
			continue
		}
		if e, err := filepath.Abs(entry); err == nil && e == abs {
			return true
		}
	}
	return false
}

// installedVersion is the walkie version already placed on this machine, or "" when there is
// none. A state.json nobody can read counts as none, so the install fetches as before.
func (w *Wizard) installedVersion() string {
	state, err := releases.ReadUpdateState(w.Home)
	if err != nil || state.Current == "" {
		return ""
	}
	// state.json can name a version whose folder is gone. Then the install fetches again, so
	// the missing files come back.
	if !statedir.FileExists(filepath.Join(releases.AppVersionsDir(w.Home), state.Current, "walkie")) {
		return ""
	}
	return state.Current
}

// PackageVersion is the version the review shows. With no bundle named, an installed walkie
// keeps its own version, so a re-run only to wire hooks never shows the 0.0.0 placeholder.
func (w *Wizard) PackageVersion(bundle string) string {
	if bundle == "" {
		if v := w.installedVersion(); v != "" {
			return v
		}
	}
	return bundleVersion(bundle)
}
