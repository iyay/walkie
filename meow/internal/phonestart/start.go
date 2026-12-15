package phonestart

import (
	"strings"

	"walkie/internal/brief"
	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/workspaces"
)

// StartChoice turns the words of a /start into the launch for workspace w, by the same rules
// wherever /start was typed. A refusal is the text the chat gets instead. owed says every word
// was a launch word, so the refusal is owed even to a start that was not sure: "start claude"
// is the command, and it is told what is missing rather than passed to the agent.
func StartChoice(dir string, w workspaces.Workspace, words []string) (c GroupChoice, tuning harnesskit.LaunchTuning, refusal string, owed bool) {
	harnesses, err := HarnessChoices(dir)
	if err != nil {
		return c, tuning, "Cannot read the launch commands: " + brief.Line(err.Error()), false
	}
	terminals := TerminalChoices(dir)
	// The message below names the first harness and terminal, so with none of either there
	// is nothing to ask about: the chat hears what is missing instead.
	if len(harnesses) == 0 || len(terminals) == 0 {
		return c, tuning, NothingToLaunch(harnesses, terminals), false
	}
	defaults := SuggestedChoice(w, harnesses, terminals)
	c, tuning, bad := SortLaunchWords(words[1:], harnesses, terminals)
	if bad != "" {
		return GroupChoice{}, harnesskit.LaunchTuning{}, ChoiceQuestion(harnesses, terminals, defaults, cannotUse(bad)), false
	}
	// walkie never picks a harness or a terminal the user did not name, so a gap gets the
	// message and no group is taken.
	if c.Harness == "" || c.Terminal == "" {
		return GroupChoice{}, harnesskit.LaunchTuning{}, ChoiceQuestion(harnesses, terminals, defaults, ""), true
	}
	// The harness may not take the model or effort it was given, the same check a phone
	// group's answer gets before its launch.
	cfg, err := launcher.LaunchCommands(dir)
	if err != nil {
		return c, tuning, "Cannot read the launch commands: " + brief.Line(err.Error()), true
	}
	if _, why := harnesskit.TunedCommand(cfg, c.Harness, c.Terminal, tuning); why != "" {
		return c, tuning, ChoiceQuestion(harnesses, terminals, defaults, why), true
	}
	return c, tuning, "", false
}

// NothingToLaunch tells a /start that this machine offers no harness or no terminal, and
// names the words that can be added.
func NothingToLaunch(harnesses, terminals []string) string {
	words := make([]string, 0, len(harnesses))
	for _, h := range harnesses {
		words = append(words, WordFor(h))
	}
	lines := []string{"This workspace has nothing to launch with. Send /start with a harness and a terminal."}
	if len(words) > 0 {
		lines = append(lines, "Harness: "+strings.Join(words, ", "))
	} else {
		lines = append(lines, "No harness walkie can launch is set up on this machine.")
	}
	if len(terminals) > 0 {
		lines = append(lines, "Terminal: "+strings.Join(terminals, ", "))
	} else {
		lines = append(lines, "No terminal walkie can use was found on this machine.")
	}
	return strings.Join(lines, "\n")
}
