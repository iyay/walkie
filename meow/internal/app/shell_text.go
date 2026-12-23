package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/wire"
)

// shellLimit is how long a command from WhatsApp may run. A test suite or a build fits in it, and
// a command that never ends does not keep the session's one place for ever.
const shellLimit = 10 * time.Minute

// errShellStopped says the user ended the command with !stop.
var errShellStopped = errors.New("stopped by the user")

// shellWord is the command of a ! message, and whether the message is one. The ! has to touch the
// command, so "! important" and "!!!" still reach the agent.
func shellWord(m wire.InMsg) (command string, ok bool) {
	command, ok = strings.CutPrefix(strings.TrimSpace(m.Text), "!")
	first, _ := utf8.DecodeRuneInString(command)
	if !ok || !typedAlone(m) || command == "" || unicode.IsSpace(first) || first == '!' || first == '?' {
		return "", false
	}
	return command, true
}

// isShellStop says whether the command is the word that ends the running one.
func isShellStop(command string) bool { return strings.EqualFold(command, "stop") }

// straightQuotes sets back the quotes a phone makes curly while the user types.
var straightQuotes = strings.NewReplacer("“", `"`, "”", `"`, "‘", "'", "’", "'")

// asTyped is the command before the phone changed it. A phone turns -- into one long dash, which
// can start a flag or stand alone, but never sits inside a word.
func asTyped(command string) string {
	var b strings.Builder
	before := ' '
	for _, r := range straightQuotes.Replace(command) {
		if (r == '—' || r == '–') && unicode.IsSpace(before) {
			b.WriteString("--")
		} else {
			b.WriteRune(r)
		}
		before = r
	}
	return b.String()
}

// stopsTheDaemon says whether the command is a walkie command that can end the daemon, and the
// command with it. It guards against a mistake only: a command can hide what it runs.
func stopsTheDaemon(command string) bool {
	words := strings.Fields(command)
	if len(words) < 2 || filepath.Base(words[0]) != "walkie" {
		return false
	}
	switch words[1] {
	case "update", "install", "login":
		return true
	case "daemon":
		return len(words) < 3 || words[2] != "status"
	}
	return false
}

// shellRanMax is how much of a command the reply repeats. The quote above it shows the start too.
const shellRanMax = 500

// shellReply is what the user reads about a command that ended. ran is the command when the phone
// had changed it, and empty when it ran as it came.
func shellReply(r launcher.ShellResult, ran string) string {
	head := "*!* " + shellEnd(r)
	output := plainOutput(r.Output)
	if output == "" {
		head += ", no output"
	}
	if ran != "" {
		cut := harnesskit.CutRunes(ran, shellRanMax)
		if cut != ran {
			cut += "…"
		}
		head += "\nran: " + cut
	}
	if output == "" {
		return head
	}
	open, end := "\n```\n", "\n```"
	if strings.Contains(output, "```") {
		// A fence inside would end the block early.
		open, end = "\n", ""
	}
	return head + open + lastLines(output, r.Dropped, wire.MaxText-utf8.RuneCountInString(head+open+end)) + end
}

// shellEnd is how a command ended and how long it took.
func shellEnd(r launcher.ShellResult) string {
	switch {
	case errors.Is(r.Cut, context.DeadlineExceeded):
		return fmt.Sprintf("stopped at the %d minute limit", int(shellLimit/time.Minute))
	case r.Cut != nil:
		return "stopped after " + tookText(r.Took)
	}
	return fmt.Sprintf("exit %d · %s", r.Exit, tookText(r.Took))
}

// tookText is a time a person reads at a glance.
func tookText(d time.Duration) string {
	switch {
	case d < 10*time.Second:
		return fmt.Sprintf("%.1f s", d.Seconds())
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	}
	return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
}

// escapeCode is a color, a title or another order to a terminal.
var escapeCode = regexp.MustCompile(`\x1b(\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)?|[ -/]*[0-~])`)

// plainOutput is the output as text a chat can show.
func plainOutput(output []byte) string {
	text := string(escapeCode.ReplaceAll(bytes.ToValidUTF8(output, []byte("\ufffd")), nil))
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		// A progress bar writes over its own line, and a terminal shows only the last state.
		line = strings.TrimRight(line, "\r")
		lines[i] = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) && r != '\t' {
				return -1
			}
			return r
		}, line[strings.LastIndexByte(line, '\r')+1:])
	}
	text = strings.Join(lines, "\n")
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return strings.Trim(text, "\n")
}

// leftOutRoom is kept free for the line that says how many lines are missing.
const leftOutRoom = 40

// lastLines is the end of text in at most room characters, since errors stand at the end. When
// something is missing before it, the first line says how many lines. dropped of them were gone
// before text was made.
func lastLines(text string, dropped, room int) string {
	runes := []rune(text)
	if len(runes) > room || dropped > 0 && len(runes) > room-leftOutRoom {
		cut := len(runes) - (room - leftOutRoom)
		// Start at a whole line, unless that would leave out most of what fits.
		for i := cut - 1; i < cut+room/2; i++ {
			if runes[i] == '\n' {
				cut = i + 1
				break
			}
		}
		dropped += strings.Count(string(runes[:cut]), "\n")
		runes = runes[cut:]
	} else if dropped == 0 {
		return text
	}
	switch dropped {
	case 0:
		return "…\n" + string(runes)
	case 1:
		return "… 1 line before this\n" + string(runes)
	}
	return fmt.Sprintf("… %d lines before this\n%s", dropped, string(runes))
}
