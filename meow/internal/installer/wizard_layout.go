package installer

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

const (
	// dispatcherNone is what the dispatcher file holds when new workspaces get no dispatcher.
	dispatcherNone = "none"
	// NoTmuxNote is the one warning for every way a wanted dispatcher ends up without tmux.
	NoTmuxNote = "no tmux, so no dispatcher; run walkie install again after installing tmux"
)

// layoutName is the layout as people read it on screen.
func layoutName(layout string) string {
	if layout == LayoutByProject {
		return "By project"
	}
	return "Simple"
}

const layoutQuestion = `     How should Walkie organise your sessions?

     1) Simple       one "Walkie" community, a group per session
     2) By project   a community per Git repository, a group per
                     session; a dispatcher agent is optional

`

// dispatcherExplanation comes right above the yes or no question, so the user reads what a
// dispatcher is and what it can do before answering. The blank lines keep it easy to scan.
const dispatcherExplanation = `     Dispatcher (optional)
     One agent in the project's Announcement. Ask it there
     instead of opening each group:

       "what is every session doing?"
       "tell #2 to run the tests"
       "start a Codex session for the API"

     Needs tmux.

`

// askLayout asks the layout, and for By project whether to use a dispatcher and, on yes, its
// harness and tmux. It only collects answers: nothing is saved or installed until the review
// says yes.
func (w *Wizard) askLayout(choices *Choices) error {
	fmt.Fprintln(w.Out)
	fmt.Fprint(w.Out, layoutQuestion)
	a, err := w.ask(Indent+"Choose 1 or 2 [1]:", "1")
	if err != nil {
		return err
	}
	switch strings.TrimSpace(a) {
	case "1":
		choices.Layout = LayoutSimple
	case "2":
		choices.Layout = LayoutByProject
	default:
		w.warn("not an option; Simple")
		choices.Layout = LayoutSimple
	}
	choices.Dispatcher, choices.TmuxFound, choices.TmuxInstall = "", false, nil
	if choices.Layout != LayoutByProject {
		return nil
	}
	use, err := w.askUseDispatcher()
	if err != nil {
		return err
	}
	if !use {
		choices.Dispatcher = dispatcherNone
		return nil
	}
	if err := w.askDispatcher(choices); err != nil {
		return err
	}
	return w.askTmux(choices)
}

// askUseDispatcher explains the dispatcher and asks for a yes or a no. Enter and y are yes,
// n is no, and any other word asks again, so a typo never picks a side.
func (w *Wizard) askUseDispatcher() (bool, error) {
	fmt.Fprintln(w.Out)
	fmt.Fprint(w.Out, dispatcherExplanation)
	for {
		a, err := w.ask(Indent+"Use a dispatcher? (recommended) [Y/n]", "y")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(a) {
		case "y":
			return true, nil
		case "n":
			return false, nil
		}
		w.warn("answer y or n")
	}
}

// askDispatcher offers only the harnesses picked in step 1, since only they get the walkie
// skill a dispatcher needs, and keeps the canonical name workspace records use.
func (w *Wizard) askDispatcher(choices *Choices) error {
	var names []option
	for _, h := range choices.Harnesses {
		names = append(names, option{name: CanonicalHarness(h)})
	}
	fmt.Fprintln(w.Out)
	a, ok, err := w.choose("Dispatcher for new workspaces", names, names[0].name)
	if err != nil {
		return err
	}
	if !ok {
		w.warn("not one of your agents; " + names[0].name)
		a = names[0].name
	}
	choices.Dispatcher = a
	return nil
}

// askTmux checks for tmux and, when it is missing, offers the install command for the package
// manager found. A dispatcher cannot run without tmux, so when tmux cannot be had the choice
// turns into no dispatcher, with one warning, and the install still finishes.
func (w *Wizard) askTmux(choices *Choices) error {
	if w.HasTmux() {
		choices.TmuxFound = true
		w.row("tmux", "found")
		return nil
	}
	cmd := w.TmuxInstall()
	if cmd == nil {
		choices.Dispatcher = dispatcherNone
		w.warn(NoTmuxNote)
		return nil
	}
	a, err := w.ask(fmt.Sprintf(Indent+"tmux is missing. Run %s after the review? [y/N]", strings.Join(cmd, " ")), "n")
	if err != nil {
		return err
	}
	if strings.ToLower(a) == "y" {
		choices.TmuxInstall = cmd
		return nil
	}
	choices.Dispatcher = dispatcherNone
	w.warn(NoTmuxNote)
	return nil
}

// reviewLayout prints the layout rows of the review: the layout, and for By project the
// dispatcher with it and tmux on its own row, so a long install command never wraps it. With
// no dispatcher, tmux is not needed, so it gets no row.
func (w *Wizard) reviewLayout(choices Choices) {
	if choices.Layout != LayoutByProject {
		w.field("layout", "Simple")
		return
	}
	if choices.Dispatcher == dispatcherNone {
		w.field("layout", "By project · no dispatcher")
		return
	}
	w.field("layout", "By project · dispatcher "+choices.Dispatcher)
	switch {
	case choices.TmuxFound:
		w.field("tmux", "found")
	case choices.TmuxInstall != nil:
		w.field("tmux", "install with "+strings.Join(choices.TmuxInstall, " "))
	}
}

// ApplyLayout saves the layout and dispatcher and runs the tmux install the user said yes to.
// A failed tmux install is not an error: sessions still work, but the dispatcher cannot run,
// so it is saved as none with the warning, and noDispatcher tells the caller to say so.
func (w *Wizard) ApplyLayout(choices Choices) (noDispatcher bool, err error) {
	if choices.Layout == "" {
		return false, nil
	}
	// A first install has no state folder yet.
	if err := os.MkdirAll(w.StateDir, 0700); err != nil {
		return false, err
	}
	if err := statedir.WriteFile(LayoutPath(w.StateDir), choices.Layout+"\n"); err != nil {
		return false, err
	}
	if choices.Layout != LayoutByProject {
		return false, nil
	}
	dispatcher := choices.Dispatcher
	// The install runs before the harness is saved, so a failed or stopped install never
	// leaves a harness behind that has no tmux to run in.
	if choices.TmuxInstall != nil {
		if err := w.RunPackage(choices.TmuxInstall); err != nil {
			w.detail(fmt.Sprintf("tmux install failed: %v", err))
			w.warn(NoTmuxNote)
			dispatcher, noDispatcher = dispatcherNone, true
		}
	}
	if err := statedir.WriteFile(workspaces.DispatcherPath(w.StateDir), dispatcher+"\n"); err != nil {
		return noDispatcher, err
	}
	// A changed default must not conflict with the previous install's setting.
	if err := os.Remove(filepath.Join(w.StateDir, "coordinator")); err != nil && !os.IsNotExist(err) {
		return noDispatcher, fmt.Errorf("cannot retire legacy dispatcher default: %w", err)
	}
	return noDispatcher, nil
}
