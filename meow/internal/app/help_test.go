package app

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"walkie/internal/cmdline"
)

// hookCommands are run by the hooks and the old launchd plist, never typed by a person, so
// the help leaves them out.
var hookCommands = map[string]bool{
	"serve": true, "integrations": true, "ask-guard": true, "permission-guard": true,
	"watch-guard": true, "resume-hint": true, "new-session": true, "channel-hint": true,
	"watch-target": true, "harness-event": true, "skill-seen": true,
}

// oldNames still run, so old scripts keep working, but the help names the new command.
// walkie setup became walkie link.
var oldNames = map[string]bool{"setup": true}

// helpEntries is every command the help lists: the first word of each line that starts a
// command in a section.
func helpEntries() map[string]bool {
	entries := map[string]bool{}
	for _, line := range strings.Split(cmdline.UsageText, "\n") {
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") {
			entries[strings.Fields(line)[0]] = true
		}
	}
	return entries
}

// switchCommands is every command the CLI's command switch runs, read from the source of the
// switch itself.
func switchCommands(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("../cmdline/cli.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	body = body[strings.Index(body, "func (c *CLI) Run("):]
	body = body[:strings.Index(body, "\n}\n")]
	var names []string
	for _, m := range regexp.MustCompile(`case "([a-z-]+)"`).FindAllStringSubmatch(body, -1) {
		names = append(names, m[1])
	}
	return names
}

// Every command the CLI runs for a person is in the help, so a new command cannot ship
// unlisted. The list comes from the command switch itself.
func TestHelpListsEveryCommand(t *testing.T) {
	entries := helpEntries()
	for _, name := range switchCommands(t) {
		if !hookCommands[name] && !oldNames[name] && !entries[name] {
			t.Errorf("the help does not list %q", name)
		}
	}
	for _, name := range []string{"help", "version"} {
		if !entries[name] {
			t.Errorf("the help does not list %q", name)
		}
	}
	for name := range hookCommands {
		if entries[name] {
			t.Errorf("the help lists the hook command %q", name)
		}
	}
}

// A terminal gets bold titles and accent command names. Anything else gets the plain text, so a
// pipe or a file reads the same as before, and the color never moves a column.
func TestHelpForColorsOnlyWhenAsked(t *testing.T) {
	if got := cmdline.HelpFor(false); got != cmdline.UsageText {
		t.Fatal("plain help is not cmdline.UsageText")
	}
	colored := cmdline.HelpFor(true)
	if got := regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(colored, ""); got != cmdline.UsageText {
		t.Fatal("colored help with its codes taken out is not cmdline.UsageText")
	}
	for _, want := range []string{"\x1b[1mSessions\x1b[0m\n", "  \x1b[1;34mls\x1b[0m ", "      \x1b[1;34m--replace-app\x1b[0m"} {
		if !strings.Contains(colored, want) {
			t.Errorf("colored help lacks %q", want)
		}
	}
	// A wrapped description line belongs to the command above it, so it stays plain.
	for _, line := range strings.Split(colored, "\n") {
		if strings.HasPrefix(line, strings.Repeat(" ", cmdline.HelpColumn)) && strings.Contains(line, "\x1b[") {
			t.Errorf("a wrapped description is colored: %q", line)
		}
	}
	code, out, _ := runTestCLI(t, t.TempDir(), "--help")
	if code != 0 || out != cmdline.UsageText {
		t.Fatalf("--help to a pipe: exit %d, want the plain help", code)
	}
}
