package app

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"walkie/internal/cmdline"
	"walkie/internal/terminals"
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

// The subcommands and flags people need are named, the ones the old help left out included.
func TestHelpNamesEverySubcommand(t *testing.T) {
	for _, want := range []string{
		"link [<phone> [--accept-risk]]",
		"--dispatcher <harness>", "--replace-dispatcher <n>", "--launch <group>/<token>", "--replace-app",
		"resume all", "close <n|all>", "--custom",
		"workspace init --dispatcher <harness>", "workspace status", "workspace dispatcher <harness>",
		"workspace backend <name>", "workspace remove [--workspace <id>] [--yes]",
		"agent start <n> [harness]", "agent stop <n>", "agent stop --launch <workspace> <token>",
		"sleep lid on|off|status", "login on|off|status|plan", "shell [on|off]",
		"feedback configure --endpoint <https-url> < token-file", "feedback status", "feedback retry <id>",
		"reroute list", "--feedback-invite", "exit --status <operation-id>", "recover [--backup <archive>] [--dir <state>]",
		`peer <from> <to> [--fyi] "<text>"`, `peer <from> <to> --order <id> ["<note>"]`,
	} {
		if !strings.Contains(cmdline.UsageText, want) {
			t.Errorf("the help lacks %q", want)
		}
	}
}

// Every terminal the code can record is in the help, so a new backend cannot ship unlisted.
// Only the sentence that lists the backends counts: names like herdr and terminal also show up
// in other lines, so a search of the whole help would pass when one is dropped from the list.
func TestHelpNamesEveryBackend(t *testing.T) {
	const start = "A backend is"
	lines := strings.Split(cmdline.UsageText, "\n")
	first := -1
	for i, line := range lines {
		if strings.Contains(line, start) {
			first = i
			break
		}
	}
	if first < 0 {
		t.Fatalf("the help has no %q sentence", start)
	}
	// The sentence wraps onto the next lines that sit at the description column. The next
	// command starts further left, so it ends the sentence.
	indent := strings.Repeat(" ", cmdline.HelpColumn)
	sentence := lines[first][strings.Index(lines[first], start):]
	for _, line := range lines[first+1:] {
		if !strings.HasPrefix(line, indent) || strings.Contains(sentence, ".") {
			break
		}
		sentence += " " + strings.TrimSpace(line)
	}
	if end := strings.Index(sentence, "."); end >= 0 {
		sentence = sentence[:end]
	}
	named := map[string]bool{}
	list := strings.NewReplacer(",", " ", " or ", " ").Replace(strings.TrimPrefix(sentence, start))
	for _, name := range strings.Fields(list) {
		named[name] = true
	}
	for _, backend := range terminals.Backends {
		if !named[backend] {
			t.Errorf("the backend sentence %q does not name the backend %q", sentence, backend)
		}
	}
}

// What a person can do from the phone is in its own section, since no command shows it.
func TestHelpSaysWhatWorksFromWhatsApp(t *testing.T) {
	i := strings.Index(cmdline.UsageText, "\nIn WhatsApp\n")
	if i < 0 {
		t.Fatal("the help has no In WhatsApp section")
	}
	section := cmdline.UsageText[i:]
	for _, want := range []string{"?", "resume", "/new", "/feedback <text>", "voice note", "photo", "forward", "emoji", "codex herdr", "claude app", "Announcement", "/stop", "/context", "/compact", "/hold", "/help"} {
		if !strings.Contains(section, want) {
			t.Errorf("the In WhatsApp section lacks %q", want)
		}
	}
}

// The help reads as sections with one wide command column, and no line is wider than a
// normal terminal.
func TestHelpLayout(t *testing.T) {
	for _, title := range []string{"Get started", "Sessions", "Projects (By project)", "Settings", "In WhatsApp", "For agents", "Maintenance"} {
		if !strings.Contains(cmdline.UsageText, "\n"+title+"\n") {
			t.Errorf("the help has no %q section", title)
		}
	}
	for _, line := range strings.Split(cmdline.UsageText, "\n") {
		if len([]rune(line)) > 88 {
			t.Errorf("line passes 88 columns: %q", line)
		}
		// A description starts at the column on every line that has one, so all line up.
		if strings.HasPrefix(line, "  ") {
			if gap := regexp.MustCompile(`\S(\s{2,})\S`).FindStringSubmatchIndex(line); gap != nil && gap[3] != cmdline.HelpColumn {
				t.Errorf("a description starts at %d, not %d: %q", gap[3], cmdline.HelpColumn, line)
			}
		}
	}
	if !strings.Contains(cmdline.UsageText, "run walkie install again") {
		t.Error("the help does not say where every setting is shown")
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
