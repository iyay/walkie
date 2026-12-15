package launcher

import (
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// WorkerPinText is the intro of a workspace worker group. The group icon already shows the
// harness, so the harness is left out. A worker sits in a workspace, so the project line is
// labeled Workspace; a plain session's pin keeps Repository. The group name already holds the
// session number, so the first line is a tag of where the agent runs and the project.
func WorkerPinText(n int, name, project, runsIn, dir, branch, model string) string {
	return "[" + pinTag(runsIn) + "] " + project + "\n\n" +
		"- *Session ID:* " + pinSessionID(n, name) + "\n" +
		"- *Runs in:* " + runsIn + "\n" +
		"- *Workspace:* " + project + "\n" +
		"- *Dir:* " + PinCode(dir) + "\n" +
		"- *Branch:* " + PinCode(branch) + "\n" +
		"- *Model:* " + PinModel(model) + "\n\n" +
		"Reply here to give orders.\n" + PinLastLine
}

// DispatcherPinText is the intro the workspace Announcement pins for its dispatcher. It matches
// a worker pin, but the first line names the dispatcher and its number, since the Announcement
// name holds neither, and there is no Branch line, since a dispatcher works on no branch.
func DispatcherPinText(n int, name, project, runsIn, dir, model string) string {
	return "[" + pinTag(runsIn) + "] dispatcher #" + strconv.Itoa(n) + "\n\n" +
		"- *Session ID:* " + pinSessionID(n, name) + "\n" +
		"- *Runs in:* " + runsIn + "\n" +
		"- *Workspace:* " + project + "\n" +
		"- *Dir:* " + PinCode(dir) + "\n" +
		"- *Model:* " + PinModel(model) + "\n\n" +
		"Reply here to give orders.\n" + PinLastLine
}

// PinText is the one message a new session's group gets. The first line is a tag of where the
// agent runs and the project: the group name holds the word and number, and a bullet names the
// harness. The bullet lines carry what the user asks a session for, and the last two say how to
// use the group, since no other start message comes.
func PinText(n int, name, harness, project, runsIn, dir, branch, model string) string {
	return "[" + pinTag(runsIn) + "] " + project + "\n\n" +
		"- *Session ID:* " + pinSessionID(n, name) + "\n" +
		"- *Coding Agent:* " + harness + "\n" +
		"- *Runs in:* " + runsIn + "\n" +
		"- *Repository:* " + project + "\n" +
		"- *Dir:* " + PinCode(dir) + "\n" +
		"- *Branch:* " + PinCode(branch) + "\n" +
		"- *Model:* " + PinModel(model) + "\n\n" +
		"Reply here to give orders.\n" + PinLastLine
}

// pinSessionID is the session number, then its name word when it has one. A name that is
// empty or holds odd characters is left out, so a bad name file cannot break the pin.
func pinSessionID(n int, name string) string {
	if IntroValueOK(name) {
		return "#" + strconv.Itoa(n) + " " + strings.TrimSpace(name)
	}
	return "#" + strconv.Itoa(n)
}

// PinCode wraps a value people copy, like a folder or a branch, so WhatsApp shows it as code.
func PinCode(value string) string { return "`" + value + "`" }

// pinTags are the short lower case names on the first line of a pin, by Runs in value. A place
// with no tag here, like another terminal, gets its own name in lower case.
var pinTags = map[string]string{
	"Rex": "rex", "Terminal": "terminal.app", "tmux": "tmux", "Herdr app": "herdr.app",
	"herdr": "herdr", "Codex app": "codex.app", "Claude app": "claude.app",
}

// pinTag is the tag of a Runs in value for the first line of a pin.
func pinTag(runsIn string) string {
	if tag, ok := pinTags[runsIn]; ok {
		return tag
	}
	return strings.ToLower(runsIn)
}

// NativeAppNames are the apps a pin can name, by bundle id. walkie runs agents in terminals and
// in these apps, so the pin says which one a session lives in.
var NativeAppNames = map[string]string{
	"com.anthropic.claudefordesktop": "Claude app",
	"com.openai.codex":               "Codex app",
}

// paneNames are the terminals walkie types into, by pane backend.
var paneNames = map[string]string{"rex": "Rex", "herdr": "herdr", "herdr-app": "Herdr app", "tmux": "tmux"}

// RunsIn says where session d's agent runs, for its pin. The value the start saved comes first,
// then the app it started in, then the terminal of its pane. A file that cannot be read, or a
// place walkie does not know, says unknown, so the pin never guesses.
func RunsIn(d string) string {
	// The start saves the value it pinned, so a later /new pin says the same even when the app
	// file was never written.
	if saved := pinSafe(statedir.SessionFile(d, "runs-in")); saved != "" {
		return saved
	}
	if app, err := harnessrt.SessionNativeApp(d); err == nil {
		if name, ok := NativeAppNames[app.BundleID]; ok {
			return name
		}
	}
	rec, ok := terminals.SessionPane(d)
	if !ok {
		return "unknown"
	}
	if name, ok := paneNames[rec.Backend]; ok {
		return name
	}
	if rec.TermProgram == "Apple_Terminal" {
		return "Terminal"
	}
	if name := pinSafe(rec.TermProgram); name != "" {
		return name
	}
	return "unknown"
}

// pinSafe is a value from the environment or a file made fit for a pin. The server refuses a
// pin with control characters or the two Unicode line breaks, so they are dropped.
func pinSafe(value string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, value))
}

// PinLastLine tells a new group how to use it, with the words in backticks so they stand out.
const PinLastLine = "Send `?` for status, `/resume` to wake a paused session, or `/help` for every command."

// OldPinLastLine is how pins ended before help was named. A pin saved then is posted again by
// /new, so this line is swapped for PinLastLine there.
const OldPinLastLine = "Send ? for status, or resume to wake a paused session."

// effortSep sits between the model and the effort level, like "opus · max".
const effortSep = " · "

// PinModel is the model alone. The effort a harness reports is not reliable, so a pin never
// shows it.
func PinModel(model string) string {
	m, _, _ := strings.Cut(model, effortSep)
	return m
}

// PinDir is the start folder as the pin writes it. A phone line is short, so the home folder
// becomes ~ and a deep path keeps only its first and last folder.
func PinDir(path, home string) string {
	if path == "" {
		return "unknown"
	}
	// The server refuses a pin with control characters, so a folder name cannot bring one in.
	path = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, path)
	// HOME may end in a slash and still name the home folder.
	if home != "" {
		home = filepath.Clean(home)
	}
	prefix, rest := "/", strings.TrimPrefix(path, "/")
	if home != "" && (path == home || strings.HasPrefix(path, home+"/")) {
		prefix, rest = "~/", strings.TrimPrefix(path[len(home):], "/")
	}
	if rest == "" {
		if prefix == "~/" {
			return "~"
		}
		return "/"
	}
	parts := strings.Split(rest, "/")
	if len(parts) > 2 {
		return prefix + parts[0] + "/…/" + parts[len(parts)-1]
	}
	return prefix + rest
}
