// Package brief cuts a text short for a status line, a group note or an error. It needs no
// other package of walkie, so any package can use it.
package brief

import (
	"regexp"
	"strings"
)

// accountID matches the forms in which whatsmeow names an account: a phone number, LID or
// hosted address, with a device or agent part or without, the old @c.us form, and the signal
// address of a session, which is number_agent:device, or number:device when the agent is 0.
// That last form needs six digits or more, so a time like 12:30 or a port is left alone. Group
// ids end in @g.us and are walkie's own, so they do not match.
var accountID = regexp.MustCompile(`[0-9]+([.:_][0-9]+)*@(s\.whatsapp\.net|lid|c\.us|hosted(\.lid)?)\b|\b[0-9]+_[0-9]+:[0-9]+\b|\b[0-9]{6,}:[0-9]+\b`)

// Line keeps a reason short and free of account data. whatsmeow errors name accounts, and a
// reason goes to the log, to the agent and into group notes, so each id becomes <account>. It
// runs before the cut, so the cut never leaves half an id behind.
func Line(text string) string {
	line := strings.TrimSpace(strings.Split(text, "\n")[0])
	return HeadTail(accountID.ReplaceAllString(line, "<account>"), 160)
}

// HeadTail keeps a line no longer than max runes, with its start and its end. The cause of a
// failure usually sits in the last words, after a long path or command, so cutting the end only
// hides the one thing worth reading.
func HeadTail(text string, max int) string {
	r := []rune(text)
	if len(r) <= max {
		return text
	}
	tail := max / 4
	head := max - tail - len(" … ")
	return string(r[:head]) + " … " + string(r[len(r)-tail:])
}

// OrUnknown says unknown for a value nobody recorded.
func OrUnknown(v string) string {
	if v == "" {
		return "unknown"
	}
	return v
}

func OnOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
