package installer

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/push"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/wiring"
	"walkie/internal/workspaces"
)

// The short wizard is what walkie install runs without --custom. It asks which agents, whether
// to link a number, and for the yes at the review. Everything else gets a default on a first
// install and stays as saved on a later run.

// firstInstall says whether this machine never had walkie: no app folder, no linked number
// and no sessions. A paired or used state folder is a re-run even when the app folder is gone.
func (w *Wizard) firstInstall() bool {
	return !statedir.FileExists(filepath.Join(w.Home, ".local", "share", "walkie")) &&
		!statedir.FileExists(filepath.Join(w.StateDir, "self")) &&
		!statedir.FileExists(filepath.Join(w.StateDir, "sessions"))
}

// shortDefaults fills in what the short wizard does not ask. A first install gets By project
// with no dispatcher, so it needs no tmux. A later run keeps the saved layout and dispatcher:
// an empty layout tells apply to write neither. The lid is never changed here, and alerts
// stay as saved.
func (w *Wizard) shortDefaults(choices *Choices) {
	choices.Lid = false
	choices.Layout, choices.Dispatcher, choices.TmuxFound, choices.TmuxInstall = "", "", false, nil
	if w.firstInstall() {
		choices.Layout, choices.Dispatcher = LayoutByProject, dispatcherNone
	}
	choices.Notifications = "later"
	if push.NtfyTopic(w.StateDir) != "" {
		choices.Notifications = "keep"
	}
}

// shownLayout is the layout and dispatcher the screen should name. They are the choices
// themselves, except on a short re-run, where nothing is chosen and the saved ones stay.
func (w *Wizard) shownLayout(choices Choices) Choices {
	if choices.Layout != "" {
		return choices
	}
	choices.Layout = LayoutSimple
	if data, err := os.ReadFile(LayoutPath(w.StateDir)); err == nil && strings.TrimSpace(string(data)) == LayoutByProject {
		choices.Layout = LayoutByProject
	}
	choices.Dispatcher = dispatcherNone
	if data, err := os.ReadFile(workspaces.DispatcherPath(w.StateDir)); err == nil && strings.TrimSpace(string(data)) != "" {
		choices.Dispatcher = strings.TrimSpace(string(data))
	}
	// A saved dispatcher already has its tmux, so the review needs no tmux row for it.
	choices.TmuxFound, choices.TmuxInstall = false, nil
	return choices
}

// savedLinkKept is the WhatsApp row of a short run on a machine that is linked already.
const savedLinkKept = "saved link kept"

// askLink is the pairing step of the short wizard. A machine with a saved link keeps it and is
// asked nothing. Any other machine reads what the link is for and its one risk, then links only
// on a typed y or yes: linking can get the number banned, so no other answer, Enter included,
// may count as a yes.
func (w *Wizard) askLink(choices *Choices) error {
	choices.Phone = ""
	if statedir.FileExists(filepath.Join(w.StateDir, "self")) {
		choices.Pairing = "reuse"
		w.say(savedLinkKept)
		return nil
	}
	choices.Pairing = "later"
	for _, line := range strings.Split(PairingRisk, "\n") {
		w.say(line)
	}
	fmt.Fprintln(w.Out)
	a, err := w.ask(Indent+"Link a number now? Type y to link, Enter to skip:", "")
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "y", "yes":
		choices.Pairing = "new"
		return w.askPhone(choices)
	}
	return nil
}

// shortReview is the review of the short wizard: six kinds of row and one question. Its yes is
// the yes for the install and for every settings file the hooks row counted, so it returns
// those files. Enter and y apply, n does not, and any other word asks again, so a typo never
// picks a side. Nothing is written here.
func (w *Wizard) shortReview(step int, choices, shown Choices, pairing string) ([]string, bool, error) {
	w.stepTitle(step, "Review")
	w.say("Nothing changes until you say yes.")
	fmt.Fprintln(w.Out)
	w.field("agents", strings.Join(choices.Harnesses, ", "))
	w.reviewLayout(shown)
	if choices.Phone != "" {
		pairing = "link " + choices.Phone
	}
	w.field("WhatsApp", pairing)
	files := w.hooksRow(choices.Harnesses)
	awake := w.settings(choices.Sleep, false)[0]
	w.field(awake.label, fmt.Sprintf("%-5s %-4s %s", brief.OnOff(awake.on), brief.OnOff(!awake.on)+":", awake.change))
	w.field("usage counts", w.usageCounts())
	if on, _ := report.NewTelemetryStore(w.StateDir).Mode(); on {
		// install shows no stderr notice, so this row must say what the counts hold.
		w.field("", "counts command names, harness, error kinds, version and OS; never message text, names, paths or phone numbers.")
	}
	fmt.Fprintln(w.Out)
	if !choices.WizardPath {
		w.group("PATH  (where your shell finds commands)")
		w.say("  add this line yourself after the install:")
		w.say(`  export PATH="$HOME/.local/bin:$PATH"`)
		fmt.Fprintln(w.Out)
	}
	for {
		a, err := w.ask(Indent+"Apply? [Y/n]", "y")
		if err != nil {
			return nil, false, err
		}
		switch strings.ToLower(strings.TrimSpace(a)) {
		case "y", "yes":
			return files, true, nil
		case "n", "no":
			return nil, false, nil
		}
		w.warn("answer y or n")
	}
}

// shortGuideMax is how many next steps the short wizard shows.
const shortGuideMax = 3

// startStep is the next step that starts a first session in one agent. Codex gets its sandbox
// flag and the hook trust in the same line, because walkie cannot send from Codex without them.
func startStep(harness string) string {
	switch harness {
	case "Codex":
		return "Start a session: run codex --yolo in a repo, open /hooks and trust the walkie hook, then run $walkie start."
	case "omp", "pi":
		return "Start a session: open a repo in " + harness + " and run /skill:walkie start."
	case "OpenCode":
		return "Start a session: open a repo in OpenCode and run /walkie."
	}
	return "Start a session: open a repo in " + harness + " and run /walkie start."
}

// shortSteps is what the short wizard leaves the user to do, at most shortGuideMax items. The
// order is the order of need, so the cut only ever drops the later, optional ones: fix a failed
// install, link WhatsApp, finish or merge the agent hooks, start a session, more options.
func (w *Wizard) shortSteps(choices Choices, integrated bool, installErr error) []string {
	var steps []string
	mergeStep := integrated && len(wiring.MissingWiring(w.Home, choices.Harnesses)) != 0
	if installErr != nil {
		steps = append(steps, "Fix the error above, then run walkie install again.")
	} else {
		steps = append(steps, w.pairingSteps(choices)...)
		if !integrated || !w.integrationsPresent(choices.Harnesses) {
			steps = append(steps, "Run walkie install again to finish the agent integrations.")
		}
	}
	if mergeStep {
		steps = append(steps, "Merge the hook settings shown below into each file.")
	}
	if installErr == nil {
		if len(choices.Harnesses) != 0 {
			steps = append(steps, startStep(choices.Harnesses[0]))
		}
		steps = append(steps, "More options: walkie install --custom.")
	}
	if len(steps) > shortGuideMax {
		steps = steps[:shortGuideMax]
	}
	return steps
}

// hooksRow prints the one hooks row of the short review and returns the settings files the
// yes will write. A file walkie will not write is not counted: it gets its own line with the
// reason, and its hooks come as a snippet after the install.
func (w *Wizard) hooksRow(harnesses []string) []string {
	var files []string
	// left is each file walkie will not write, with the reason.
	var left [][2]string
	for _, c := range wiring.Changes(w.Home, harnesses) {
		if c.Reason != "" {
			left = append(left, [2]string{c.Settings, c.Reason})
			continue
		}
		files = append(files, c.Settings)
	}
	switch len(files) {
	case 0:
		w.field("hooks", "nothing to change")
	case 1:
		w.field("hooks", "1 settings file; a changed file keeps a backup")
	default:
		w.field("hooks", fmt.Sprintf("%d settings files; a changed file keeps a backup", len(files)))
	}
	for _, c := range left {
		w.notWritten(c[0], c[1])
	}
	return files
}
