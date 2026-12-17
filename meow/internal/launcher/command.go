// Package launcher builds the command that starts an agent, starts opencode with its session
// and writes the pin text of a session.
package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"walkie/internal/harnesskit"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// LaunchConfigPath is where the user lists the command each harness starts with, as an argv.
func LaunchConfigPath(dir string) string { return filepath.Join(dir, "launch.json") }

// BuiltInLaunch is the command each harness starts with when launch.json names none. A managed
// launch runs with nobody at its terminal, so its command carries the harness's flag that turns
// permission prompts off: Claude Code, OMP and OpenCode each have one, and Codex needs --yolo
// because its sandbox blocks walkie. pi asks no approval, so it starts bare. OpenCode gets its
// session through its own API, and PrepareOpencode appends it after the flag. A launch.json entry
// replaces the command but still gets this flag (withNoPermissionFlag). Agent has no program of
// its own, so it has no entry and a workspace never launches one.
var BuiltInLaunch = map[string][]string{
	"Claude Code": {"claude", "--dangerously-skip-permissions", "/walkie start"},
	"Codex":       {"codex", "--yolo", "$walkie start"},
	"OMP":         {"omp", "--yolo", "/skill:walkie start"},
	"pi":          {"pi", "/skill:walkie start"},
	"OpenCode":    {"opencode", "--yolo"},
}

// LaunchNotes gets the line about a launch.json entry walkie leaves without its flag. A test swaps it.
var LaunchNotes io.Writer = os.Stderr

// LaunchCommands is the launch command per harness: the built-in one, unless launch.json names
// another. A launch.json that cannot be read is an error, never a silent fallback.
func LaunchCommands(dir string) (harnesskit.LaunchConfig, error) {
	cfg := harnesskit.LaunchConfig{LoginPath: LoadLoginPath(dir), Commands: make(map[string][]string, len(BuiltInLaunch)), Override: map[string]bool{}}
	for harness, argv := range BuiltInLaunch {
		cfg.Commands[harness] = slices.Clone(argv)
	}
	data, err := os.ReadFile(LaunchConfigPath(dir))
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return harnesskit.LaunchConfig{}, err
	}
	var file map[string][]string
	if err := json.Unmarshal(data, &file); err != nil {
		return harnesskit.LaunchConfig{}, fmt.Errorf("%s is not readable: %v", LaunchConfigPath(dir), err)
	}
	for harness, argv := range file {
		if len(argv) == 0 {
			return harnesskit.LaunchConfig{}, fmt.Errorf("%s names no command for %s", LaunchConfigPath(dir), harness)
		}
		cfg.Commands[harness] = withNoPermissionFlag(dir, harness, argv)
		cfg.Override[harness] = true
	}
	return cfg, nil
}

// NoPermissionFlag is, per harness, its own program and the flag that turns permission prompts
// off, then the other spellings that do the same. pi asks nothing, so it is not here.
var NoPermissionFlag = map[string]struct {
	program string
	Flags   []string
}{
	"Claude Code": {"claude", []string{"--dangerously-skip-permissions", "--permission-mode=bypassPermissions"}},
	"Codex":       {"codex", []string{"--yolo", "--dangerously-bypass-approvals-and-sandbox"}},
	"OMP":         {"omp", []string{"--yolo"}},
	"OpenCode":    {"opencode", []string{"--yolo"}},
}

// withNoPermissionFlag puts the harness's flag right after the program when a launch.json entry
// lacks it. A managed launch has nobody at its terminal, so a prompt there would wait forever.
// A program walkie does not know, like env or a wrapper script, may not take the flag where
// walkie would put it, so it runs as given and one line says so.
func withNoPermissionFlag(dir, harness string, argv []string) []string {
	want, ok := NoPermissionFlag[harness]
	if !ok {
		return argv
	}
	for i, arg := range argv {
		if slices.Contains(want.Flags, arg) {
			return argv
		}
		// Claude Code also takes the mode as two words.
		if arg == "--permission-mode" && i+1 < len(argv) && argv[i+1] == "bypassPermissions" {
			return argv
		}
	}
	if filepath.Base(argv[0]) != want.program {
		fmt.Fprintf(LaunchNotes, "%s: the %s command does not start %s, so walkie cannot add %s; it runs as given\n", LaunchConfigPath(dir), harness, want.program, want.Flags[0])
		return argv
	}
	return slices.Concat(argv[:1], []string{want.Flags[0]}, argv[1:])
}

// withoutSessionVars is env with every terminals.SessionVars entry left out and all else kept.
func withoutSessionVars(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(terminals.SessionVars, name)
	})
}

// AgentSpec is the literal launch for one role: the configured argv, the project folder, and the
// identity the started agent must inherit.
func AgentSpec(cfg harnesskit.LaunchConfig, harness, dir, workspaceID, role, launch string) (terminals.LaunchSpec, error) {
	role = statedir.CanonicalRole(role)
	argv, ok := cfg.Command(harness)
	if !ok {
		return terminals.LaunchSpec{}, fmt.Errorf("no launch command for %s in %s", harness, LaunchConfigPath(dir))
	}
	// A snapshot can restore another pane's group and launch identity.
	if harness == "Codex" && filepath.Base(argv[0]) == "codex" {
		argv = slices.Concat(argv[:1], []string{"--disable", "shell_snapshot"}, argv[1:])
		argv = ExclusiveCodexArgv(argv, cfg.LoginPath)
	}
	return terminals.LaunchSpec{
		Dir:   dir,
		Argv:  append([]string(nil), argv...),
		Label: harness + " " + role,
		Env: map[string]string{
			"WALKIE_HARNESS":   harness,
			"WALKIE_WORKSPACE": workspaceID,
			"WALKIE_ROLE":      role,
			"WALKIE_LAUNCH":    launch,
		},
	}, nil
}

// LaunchTimeout bounds one managed registration in the CLI; a var so a test can shorten it.
var LaunchTimeout = 3 * time.Minute

// ErrorsIsUncertain says whether a launch may have started something. Every backend wraps the
// one sentinel, so the check never depends on how an error is worded.
func ErrorsIsUncertain(err error) bool {
	return errors.Is(err, terminals.ErrUncertain)
}

var CodexNoDaemonSupport = probeCodexNoDaemon

// codexProbeTimeout is how long the help probe may run. A healthy codex prints its help at once,
// so 3 s is far more than it needs, and a stuck one still never holds up a launch for long.
const codexProbeTimeout = 3 * time.Second

// Older CLIs keep their existing launch; never trial an unsupported flag at startup.
func probeCodexNoDaemon(exe string) bool {
	return probeCodexNoDaemonWithin(exe, codexProbeTimeout)
}

// probeCodexNoDaemonWithin is probeCodexNoDaemon with the limit named, so a test can use a short one.
func probeCodexNoDaemonWithin(exe string, limit time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--help")
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	return err == nil && slices.Contains(strings.Fields(string(out)), "--no-daemon")
}

func ExclusiveCodexArgv(argv []string, loginPath string) []string {
	if len(argv) == 0 || filepath.Base(argv[0]) != "codex" {
		return argv
	}
	for _, arg := range argv[1:] {
		if arg == "--no-daemon" || arg == "--remote" || strings.HasPrefix(arg, "--remote=") || arg == "app" || arg == "app-server" {
			return argv
		}
	}
	exe := argv[0]
	if !filepath.IsAbs(exe) {
		if exe != "codex" {
			return argv
		}
		var ok bool
		exe, ok = platform.FindOnPath(exe, loginPath)
		if !ok {
			return argv
		}
	}
	if !CodexNoDaemonSupport(exe) {
		return argv
	}
	// Execute the exact binary whose help we checked, not another login shell's codex.
	return slices.Concat([]string{exe, "--no-daemon"}, argv[1:])
}
