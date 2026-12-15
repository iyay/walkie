package installer

import (
	"fmt"
	"strings"
)

// terminalsNote is what step 1 says about running agents inside a multiplexer.
var terminalsNote = []string{
	"Run your agents inside Herdr (TUI or app), Rex or tmux. Walkie can",
	"then type into them from your phone: resume a paused session, start",
	"/new, and see whether an agent is working. Terminal.app opens agents",
	"from the phone too, but cannot resume or /new them.",
}

// installMultiplexerStep is the next step when no multiplexer is on this computer.
const installMultiplexerStep = "Install Herdr, Rex or tmux and start your agents inside it, so Walkie can resume them and start /new from your phone."

// terminalsFound lists the terminals this computer has, in the fixed order Herdr, Rex, tmux,
// then Terminal.app. It only looks for programs on PATH: nothing runs and nothing changes.
// hasMultiplexer says whether Herdr, Rex or tmux is among them; Terminal.app is not one.
func (w *Wizard) terminalsFound() (row string, hasMultiplexer bool) {
	var found []string
	if w.HasProgram("herdr") || w.HasProgram("herdr-app") {
		found = append(found, "Herdr")
	}
	if w.HasProgram("rex") {
		found = append(found, "Rex")
	}
	if w.HasProgram("tmux") {
		found = append(found, "tmux")
	}
	if len(found) == 0 {
		return "none of Herdr, Rex or tmux found", false
	}
	// LidSupported is the wizard's is-this-a-Mac check, and Terminal.app is on a Mac only.
	if w.LidSupported() {
		found = append(found, "Terminal.app")
	}
	return "found: " + strings.Join(found, ", "), true
}

// explainTerminals prints the step 1 note and the row of terminals this computer has.
func (w *Wizard) explainTerminals() {
	fmt.Fprintln(w.Out)
	for _, line := range terminalsNote {
		w.say(line)
	}
	fmt.Fprintln(w.Out)
	row, _ := w.terminalsFound()
	w.row("terminals", row)
}
