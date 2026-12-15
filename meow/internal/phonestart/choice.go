package phonestart

import (
	"slices"
	"sort"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// GroupChoice is what an agent in a phone group runs as and where.
type GroupChoice struct{ Harness, Terminal string }

// SortLaunchWords reads every word as a launch word. bad is the first word walkie cannot use
// here, so the user can be told which one it was; it is empty when every word fits. The harness
// or the terminal may still be missing, so a /start can tell a launch with a gap apart from an
// order that only begins with start.
func SortLaunchWords(words, harnesses, terminals []string) (c GroupChoice, t harnesskit.LaunchTuning, bad string) {
	for _, word := range words {
		if !c.take(&t, word, harnesses, terminals) {
			return GroupChoice{}, harnesskit.LaunchTuning{}, word
		}
	}
	// Only a harness with a desktop app can ask for one.
	if _, ok := harnesskit.NativeAppIDs[c.Harness]; c.Harness != "" && c.Terminal == harnesskit.NativeTerminal && !ok {
		return GroupChoice{}, harnesskit.LaunchTuning{}, harnesskit.NativeTerminal
	}
	return c, t, ""
}

// cannotUse is the reason a launch with a word walkie cannot use gets before the message. A long
// word is cut, so the reason stays one short line.
func cannotUse(word string) string {
	return `walkie cannot use "` + brief.HeadTail(word, 40) + `" here.`
}

// take sorts one word by what it is: harness, terminal, effort, then model. A word of the first
// three kinds is never a model, even when it is not offered here, and a kind given twice fails.
func (c *GroupChoice) take(t *harnesskit.LaunchTuning, word string, harnesses, terminals []string) bool {
	if harness, ok := harnesskit.HarnessWords[word]; ok {
		if c.Harness != "" || !slices.Contains(harnesses, harness) {
			return false
		}
		c.Harness = harness
		return true
	}
	if harnesskit.IsTerminalWord(word) {
		if c.Terminal != "" {
			return false
		}
		if word == harnesskit.NativeTerminal || word == "native" {
			c.Terminal = harnesskit.NativeTerminal
			return true
		}
		if !slices.Contains(terminals, word) {
			return false
		}
		c.Terminal = word
		return true
	}
	if slices.Contains(harnesskit.EffortWords, word) {
		if t.Effort != "" {
			return false
		}
		t.Effort = word
		return true
	}
	if t.Model != "" || !harnesskit.IsModelWord(word) {
		return false
	}
	t.Model = word
	return true
}

// HarnessChoices are the harnesses with a launch command. The daemon's PATH is not the user's
// login PATH, so a check there would hide harnesses that run fine in a terminal.
func HarnessChoices(dir string) ([]string, error) {
	cfg, err := launcher.LaunchCommands(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(cfg.Commands))
	for name := range cfg.Commands {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// TerminalChoices are the backends this machine can use. Rex sits off the daemon's PATH, so a
// recorded server stands in for the PATH check. Ghostty runs through osascript, which every Mac
// has, so the app itself is asked for instead.
func TerminalChoices(dir string) []string {
	var names []string
	for _, name := range terminals.Backends {
		var usable bool
		switch name {
		case "rex":
			_, err := terminals.LoadRexServer(dir)
			usable = err == nil
		case "ghostty":
			usable = terminals.GhosttyInstalled()
		default:
			_, err := platform.LookProgram(terminals.BackendPrograms[name])
			usable = err == nil
		}
		if usable {
			names = append(names, name)
		}
	}
	return names
}

// WordFor is the word a user types for a harness.
func WordFor(harness string) string {
	for word, name := range harnesskit.HarnessWords {
		if name == harness {
			return word
		}
	}
	return harness
}

// ChoiceQuestion is the one launch message. Every place that asks for a harness and a terminal
// sends it, so the user sees the same words wherever they typed. why says what was wrong, and
// comes first. The lists hold only what this machine offers, and the caller makes sure each list
// has at least one entry.
func ChoiceQuestion(harnesses, terminals []string, defaults GroupChoice, why string) string {
	// The example uses the workspace's own pair when this machine has it, so it can be sent as is.
	harness, terminal := harnesses[0], terminals[0]
	if slices.Contains(harnesses, defaults.Harness) {
		harness = defaults.Harness
	}
	if slices.Contains(terminals, defaults.Terminal) {
		terminal = defaults.Terminal
	}
	words := make([]string, 0, len(harnesses))
	var apps []string
	for _, h := range harnesses {
		words = append(words, WordFor(h))
		if _, ok := harnesskit.NativeAppIDs[h]; ok {
			apps = append(apps, WordFor(h)+" "+harnesskit.NativeTerminal)
		}
	}
	var sections []string
	if why != "" {
		sections = append(sections, why)
	}
	sections = append(sections,
		"Send /start with a harness and a terminal, like: "+codeWord("/start "+WordFor(harness)+" "+terminal),
		"*Harness*\n"+codeWords(words),
		"*Terminal*\n"+codeWords(terminals))
	if len(apps) > 0 {
		sections = append(sections, "*App*\n"+codeWords(apps))
	}
	sections = append(sections, tuningSections(harnesses, harness, terminal)...)
	// WhatsApp shows a blank line between sections, so each title stands out.
	return strings.Join(sections, "\n\n")
}

// tuningSections tell how to add a model and an effort, and which efforts each offered harness
// takes. A machine with no harness that takes them gets no sections. The example starts with the
// example pair, or with the first harness that takes a model when that one does not.
func tuningSections(harnesses []string, harness, terminal string) []string {
	var efforts []string
	first := ""
	for _, h := range harnesses {
		flags, ok := harnesskit.TuningFlags[h]
		if !ok {
			continue
		}
		if first == "" {
			first = h
		}
		efforts = append(efforts, "*Effort for "+WordFor(h)+"*\n"+codeWords(flags.Efforts))
	}
	if len(efforts) == 0 {
		return nil
	}
	if _, ok := harnesskit.TuningFlags[harness]; !ok {
		harness = first
	}
	model := "<model>"
	if harness == "Claude Code" {
		model = "opus"
	}
	example := "*Model and effort (optional)*\nLike: " + codeWord("/start "+WordFor(harness)+" "+terminal+" "+model+" high")
	return append([]string{example}, efforts...)
}

// codeWord marks text as inline code, so WhatsApp shows it as a word to type.
func codeWord(text string) string { return "`" + text + "`" }

// codeWords marks each word as inline code and lists them with commas.
func codeWords(words []string) string {
	marked := make([]string, 0, len(words))
	for _, w := range words {
		marked = append(marked, codeWord(w))
	}
	return strings.Join(marked, ", ")
}

// SuggestedChoice is the harness and terminal the message shows in its example: the workspace's
// own. It never launches anything by itself. A workspace made with none has neither, so the first
// harness the message offers and the first terminal found stand in.
func SuggestedChoice(w workspaces.Workspace, harnesses, terminals []string) GroupChoice {
	if w.Dispatcher == statedir.NoDispatcher && len(harnesses) > 0 && len(terminals) > 0 {
		return GroupChoice{harnesses[0], terminals[0]}
	}
	return GroupChoice{w.Dispatcher, w.Backend}
}
