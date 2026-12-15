package harnesskit

import (
	"path/filepath"
	"slices"
	"strings"

	"walkie/internal/statedir"
)

// LaunchModelFile and LaunchEffortFile keep a phone group's model and effort in its session
// folder, so a new agent started for that session later starts the same way.
const (
	LaunchModelFile  = "launch-model"
	LaunchEffortFile = "launch-effort"
)

// SaveLaunchTuning writes only what was chosen, so a session with no choice holds no file.
func SaveLaunchTuning(d string, t LaunchTuning) error {
	for name, value := range map[string]string{LaunchModelFile: t.Model, LaunchEffortFile: t.Effort} {
		if value == "" {
			continue
		}
		if err := statedir.WriteFile(filepath.Join(d, name), value+"\n"); err != nil {
			return err
		}
	}
	return nil
}

func LoadLaunchTuning(d string) LaunchTuning {
	return LaunchTuning{strings.TrimSpace(statedir.SessionFile(d, LaunchModelFile)), strings.TrimSpace(statedir.SessionFile(d, LaunchEffortFile))}
}

// tuningFlag is how one harness takes a model and an effort on its command line.
type tuningFlag struct {
	program, model string
	// effort turns an effort word into the arguments the harness reads.
	effort  func(string) []string
	Efforts []string
}

// TuningFlags are the harnesses that can start with a model and an effort. OpenCode has no such
// flags, so it is not here. The effort lists come from each harness's own help, and Codex's from
// the names built into its binary.
var TuningFlags = map[string]tuningFlag{
	"Claude Code": {"claude", "--model", func(e string) []string { return []string{"--effort", e} }, []string{"low", "medium", "high", "xhigh", "max"}},
	"Codex":       {"codex", "-m", func(e string) []string { return []string{"-c", "model_reasoning_effort=" + e} }, []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}},
	"OMP":         {"omp", "--model", func(e string) []string { return []string{"--thinking", e} }, []string{"off", "minimal", "low", "medium", "high", "xhigh", "max", "auto"}},
	"pi":          {"pi", "--model", func(e string) []string { return []string{"--thinking", e} }, []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}},
}

// TunedCommand is the command a harness starts with for this model and effort, or why it cannot
// take them. With neither it is the command as configured, so a two-word reply launches as before.
func TunedCommand(cfg LaunchConfig, harness, terminal string, t LaunchTuning) ([]string, string) {
	argv, _ := cfg.Command(harness)
	if t == (LaunchTuning{}) {
		return argv, ""
	}
	flags, ok := TuningFlags[harness]
	switch {
	case terminal == NativeTerminal:
		return nil, "The " + harness + " app cannot start with a model or an effort from here."
	case !ok:
		return nil, harness + " cannot start with a model or an effort from here."
	case t.Effort != "" && !slices.Contains(flags.Efforts, t.Effort):
		return nil, harness + " does not take the effort " + t.Effort + ". It takes: " + strings.Join(flags.Efforts, ", ") + "."
	case len(argv) == 0 || filepath.Base(argv[0]) != flags.program:
		// A wrapper like env may not take a flag where walkie would put it.
		return nil, "The launch.json command for " + harness + " does not start " + flags.program + ", so walkie cannot add a model or an effort."
	case t.Model != "" && setsModel(argv):
		return nil, "The launch.json command for " + harness + " already sets a model."
	case t.Effort != "" && setsEffort(argv):
		return nil, "The launch.json command for " + harness + " already sets an effort."
	}
	var extra []string
	if t.Model != "" {
		extra = append(extra, flags.model, t.Model)
	}
	if t.Effort != "" {
		extra = append(extra, flags.effort(t.Effort)...)
	}
	return slices.Concat(argv[:1], extra, argv[1:]), ""
}

// setsModel says whether a command already picks its model, so walkie never adds a second one.
func setsModel(argv []string) bool {
	return slices.ContainsFunc(argv[1:], func(a string) bool {
		return a == "--model" || a == "-m" || strings.HasPrefix(a, "--model=")
	})
}

// setsEffort says whether a command already picks its effort, in any spelling a harness reads.
func setsEffort(argv []string) bool {
	return slices.ContainsFunc(argv[1:], func(a string) bool {
		return a == "--effort" || a == "--thinking" || strings.HasPrefix(a, "--effort=") ||
			strings.HasPrefix(a, "--thinking=") || strings.HasPrefix(a, "model_reasoning_effort=")
	})
}
