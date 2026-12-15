package terminals

import (
	"strings"
)

// A launch that never joins its group gets one notice (SPC-0261). The screen of its terminal
// can hold tokens or private paths, so only lines that look like an error are sent, and only
// a few short ones.
const (
	unboundLinesMax = 3
	UnboundLineMax  = 200
)

// unboundWords mark a screen line as an error worth showing. They are matched in lower case.
var unboundWords = []string{"error", "failed", "not found", "login", "api key", "denied"}

// UnboundFacts is what the notice can say about a launch that has not joined.
type UnboundFacts struct {
	Harness, Terminal string
	// Screen is the captured screen. It is read only when Readable is set.
	Screen   string
	Readable bool
	// Gone says the launch terminal is closed.
	Gone bool
	// OneHarness says no other harness can be picked, so the group goes back to the archive.
	OneHarness bool
	// Choices is the harness question to end with when another harness can be picked.
	Choices string
}

// UnboundErrorLines picks the first few error lines in the tail of a screen capture, oldest
// first: the first error is most often the cause of the ones after it.
func UnboundErrorLines(vt string) []string {
	var out []string
	for _, l := range ScreenTailLines(vt) {
		line := strings.TrimSpace(l.Full)
		if !holdsUnboundWord(strings.ToLower(line)) {
			continue
		}
		if r := []rune(line); len(r) > UnboundLineMax {
			line = string(r[:UnboundLineMax])
		}
		out = append(out, line)
		if len(out) == unboundLinesMax {
			break
		}
	}
	return out
}

func holdsUnboundWord(lower string) bool {
	for _, w := range unboundWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// UnboundNotice is the one message a group gets when its agent has not joined in time.
func UnboundNotice(f UnboundFacts) string {
	sections := []string{"The " + f.Harness + " agent has not joined after 3 minutes."}
	switch {
	case f.Gone:
		sections = append(sections, "Its "+f.Terminal+" terminal is closed, so the agent stopped before it could join.")
	case !f.Readable:
		sections = append(sections, "walkie cannot read its "+f.Terminal+" terminal. Check it there.")
	default:
		if lines := UnboundErrorLines(f.Screen); len(lines) > 0 {
			sections = append(sections, "Its "+f.Terminal+" terminal shows:\n> "+strings.Join(lines, "\n> "))
		} else {
			sections = append(sections, "Its "+f.Terminal+" terminal shows no error. Check it there.")
		}
	}
	if f.OneHarness {
		sections = append(sections, "No other harness is installed here, so this group goes back to the archive. "+
			"Fix it in that terminal, then unarchive this group and send /start.")
	} else if f.Choices != "" {
		sections = append(sections, f.Choices)
	}
	// WhatsApp shows a blank line between sections.
	return strings.Join(sections, "\n\n")
}
