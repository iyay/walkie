package installer

import (
	"fmt"
	"strings"
)

// lidExplanation comes right above the lid question, so the user knows a yes asks for the
// password before saying it.
const lidExplanation = `     Walkie can keep this Mac awake with the lid closed, so your agents
     keep working. Turning it on asks for your password once.
`

// askLid asks whether to keep agents running with the lid closed. It is asked only where the
// hold can work and would change something: on a Mac, with the hold off and keep awake on.
// Enter and y are yes, n is no, and any other word asks again. Nothing runs here: a yes is
// turned on after the review.
func (w *Wizard) askLid(choices *Choices) error {
	choices.Lid = false
	if !w.LidSupported() || w.LidPreference() || !(choices.Sleep || w.SleepPreference()) {
		return nil
	}
	fmt.Fprintln(w.Out)
	fmt.Fprint(w.Out, lidExplanation)
	for {
		a, err := w.ask(Indent+"Keep agents running with the lid closed? (recommended) [Y/n]", "y")
		if err != nil {
			return err
		}
		switch strings.ToLower(a) {
		case "y":
			choices.Lid = true
			return nil
		case "n":
			return nil
		}
		w.warn("answer y or n")
	}
}

// applyLid turns the hold on after a yes, the way walkie sleep lid on does: sudo asks for the
// password in this terminal. A failure is only a warning, since everything else still works
// with the lid open, and the next steps say how to try again.
func (w *Wizard) applyLid(yes bool) {
	if !yes {
		return
	}
	err := w.LidOn()
	w.lidFailed = err != nil
	w.result("lid closed", "on", err)
}
