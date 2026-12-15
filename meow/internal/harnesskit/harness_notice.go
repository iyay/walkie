package harnesskit

import (
	"strings"

	"walkie/internal/wire"
)

// CutRunes cuts s to at most n characters, not bytes, so a multi-byte letter is never split.
func CutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// FailureMessage is the text for the session group when its harness fails. gone true means
// the harness died (A). gone false with a record means one turn failed (B). The first line is
// the public push body, so it names the harness and the kind only, never the error text.
// Without a record and with the harness alive there is nothing to say, so it returns "".
func FailureMessage(harness string, gone bool, rec *HarnessError, resume string) string {
	var first string
	var rest []string
	switch {
	case gone:
		first = harness + " stopped."
		if rec != nil {
			rest = append(rest, "- last error: "+rec.Kind)
		}
		if resume != "" {
			rest = append(rest, CutRunes("- start it again: "+resume, wire.MaxLine))
		}
	case rec != nil:
		first = harness + " turn failed: " + rec.Kind + "."
		if text := strings.Join(strings.Fields(rec.Text), " "); text != "" {
			rest = append(rest, CutRunes("- error: "+text, wire.MaxLine), "")
		}
		rest = append(rest, "Reply here to try again.")
	default:
		return ""
	}
	lines := []string{CutRunes("*walkie:* "+first, wire.MaxLine)}
	if len(rest) > 0 {
		lines = append(lines, "")
		lines = append(lines, rest...)
	}
	return strings.Join(lines, "\n")
}

// HarnessResumeCommand is the command walkie exit prints after "resume with:" for the harness
// named in a session's harness file. A name walkie does not list, or no id, gives "" so the
// message has no start-again line to get wrong.
func HarnessResumeCommand(harness, id string) string {
	if id == "" || ShortFor(harness) == "ag" {
		return ""
	}
	return ResumeFor(HarnessTag(harness), id)
}
