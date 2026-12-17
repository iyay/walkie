package terminals

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"walkie/internal/ownership"
	"walkie/internal/workspaces"
)

// The Herdr backend places a workspace's agents in one recorded Herdr workspace: the first
// launch opens it with --no-focus, and later launches create tabs inside that same workspace.
// Every call names its target outright, so nothing depends on which workspace is focused, and a
// Herdr that cannot answer is reported instead of being retried blindly.

// HerdrTerm is the Herdr implementation of Backend.
type HerdrTerm struct {
	Run TermRun
}

func init() {
	registerTerminalBackend("herdr", func(run TermRun) Backend { return &HerdrTerm{Run: run} })
}

// Name is the backend name a record carries.
func (h *HerdrTerm) Name() string { return "herdr" }

// herdrEnvelope is the shape every herdr CLI answer has: an id, a result, or an error.
type herdrEnvelope[T any] struct {
	Result T `json:"result"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// herdrWorkspace is the part of a workspace answer this backend keeps.
type herdrWorkspace struct {
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
}

// herdrPane is the part of a pane or root_pane answer this backend keeps.
type herdrPane struct {
	PaneID string `json:"pane_id"`
	TabID  string `json:"tab_id"`
}

// herdrProcess is one foreground process of a pane.
type herdrProcess struct {
	Argv []string `json:"argv"`
	PID  int      `json:"pid"`
}

// herdr call decodes one CLI answer, and turns an error answer or a body this backend cannot
// read into an error: a malformed answer must never look like a successful launch.
func HerdrCall[T any](ctx context.Context, run TermRun, dir string, argv ...string) (T, error) {
	var zero T
	out, err := run(ctx, argv, dir)
	if err != nil {
		return zero, err
	}
	var env herdrEnvelope[T]
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		return zero, fmt.Errorf("herdr answered something this build cannot read: %v", err)
	}
	if env.Error != nil {
		return zero, fmt.Errorf("herdr refused: %s", env.Error.Message)
	}
	return env.Result, nil
}

// herdrWorkspaceLabel is the stable label the container is created with, so a lost record can
// be found again by a person without guessing.
func herdrWorkspaceLabel(workspaceID string) string {
	return "walkie-" + strings.TrimPrefix(workspaceID, "ws_")
}

// Ensure makes or reuses the recorded Herdr workspace.
func (h *HerdrTerm) Ensure(ctx context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	if place.Container != "" {
		// The recorded container is only reused when Herdr still lists it: a workspace the user
		// closed is gone, and pretending otherwise would place agents in nothing.
		list, err := HerdrCall[struct {
			Workspaces []herdrWorkspace `json:"workspaces"`
		}](ctx, h.Run, "", "herdr", "workspace", "list")
		if err != nil {
			return workspaces.TerminalPlace{}, err
		}
		for _, w := range list.Workspaces {
			if w.WorkspaceID == place.Container {
				return place, nil
			}
		}
		// Herdr answered, and the workspace is not in the list. Forget it, and the code below
		// makes a new one. A failed list returned above, so nothing is made on a guess.
		place.Container = ""
	}
	if place.Root == "" || !filepath.IsAbs(place.Root) {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: a Herdr workspace needs an absolute project folder", ErrBadRecord)
	}
	created, err := HerdrCall[struct {
		Workspace herdrWorkspace `json:"workspace"`
		RootPane  herdrPane      `json:"root_pane"`
	}](ctx, h.Run, "", "herdr", "workspace", "create", "--cwd", place.Root, "--label", herdrWorkspaceLabel(place.Workspace), "--no-focus")
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	if created.Workspace.WorkspaceID == "" || created.RootPane.PaneID == "" {
		// A create with no id may still have opened a workspace, so the caller gets an error it
		// must not resolve by trying again.
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: herdr created no readable workspace", ErrUncertain)
	}
	place.Container = created.Workspace.WorkspaceID
	place.Backend = "herdr"
	return place, nil
}

// Launch opens a tab in the recorded workspace and types the literal command into its pane.
func (h *HerdrTerm) Launch(ctx context.Context, place workspaces.TerminalPlace, spec LaunchSpec) (LaunchResult, error) {
	created, err := HerdrCall[struct {
		Tab      herdrPane `json:"tab"`
		RootPane herdrPane `json:"root_pane"`
	}](ctx, h.Run, "", "herdr", "tab", "create", "--workspace", place.Container, "--cwd", spec.Dir, "--label", spec.Label, "--no-focus")
	if err != nil {
		return LaunchResult{}, err
	}
	pane := created.RootPane.PaneID
	if pane == "" {
		pane = created.Tab.TabID
	}
	if pane == "" {
		return LaunchResult{}, fmt.Errorf("%w: herdr created no readable tab", ErrUncertain)
	}
	res := LaunchResult{Container: place.Container, Terminal: pane, State: LaunchStarted}
	if _, err := h.Run(ctx, []string{"herdr", "pane", "run", pane, ShellLine(LaunchArgv(spec))}, spec.Dir); err != nil {
		// The tab exists and the command may have been typed: nobody may send it twice.
		res.State = LaunchUncertain
		res.Detail = err.Error()
		return res, fmt.Errorf("%w: %v", ErrUncertain, err)
	}
	if pid, ok := h.pid(ctx, pane, spec.Argv); ok {
		res.PID = pid
	}
	return res, nil
}

// pid is the pid of the launched command when Herdr already reports it as a foreground process.
func (h *HerdrTerm) pid(ctx context.Context, pane string, want []string) (int, bool) {
	info, err := HerdrCall[struct {
		ProcessInfo struct {
			Foreground []herdrProcess `json:"foreground_processes"`
		} `json:"process_info"`
	}](ctx, h.Run, "", "herdr", "pane", "process-info", "--pane", pane)
	if err != nil {
		return 0, false
	}
	// The pane runs the launch through env and a shell first, so an exact argv may not show yet.
	// The first foreground process that is not a shell is the agent.
	for _, p := range info.ProcessInfo.Foreground {
		if p.PID > 0 && (sameArgv(p.Argv, want) || sameArgv(p.Argv, nil)) {
			return p.PID, true
		}
	}
	return 0, false
}

// RenameTab puts the name on the one recorded pane.
func (h *HerdrTerm) RenameTab(ctx context.Context, pane PaneRecord, name string, others []PaneRecord) error {
	if _, err := h.Run(ctx, []string{"herdr", "pane", "rename", "--", pane.Pane, name}, ""); err != nil {
		return fmt.Errorf("herdr pane rename: %w", err)
	}
	return nil
}

// Stop closes the one recorded pane after proving it still exists.
func (h *HerdrTerm) Stop(ctx context.Context, place workspaces.TerminalPlace, terminal string, want ownership.Record) (int, error) {
	info, err := HerdrCall[struct {
		ProcessInfo struct {
			Foreground []herdrProcess `json:"foreground_processes"`
		} `json:"process_info"`
	}](ctx, h.Run, "", "herdr", "pane", "process-info", "--pane", terminal)
	if err != nil {
		return 0, fmt.Errorf("%w: herdr no longer has pane %s", ErrBadRecord, terminal)
	}
	var pids []int
	for _, p := range info.ProcessInfo.Foreground {
		if p.PID > 0 {
			pids = append(pids, p.PID)
		}
	}
	// The pane may now hold the user's own work, so it closes only while it runs our launch.
	if err := ownsPane(want, pids); err != nil {
		return 0, err
	}
	if _, err := h.Run(ctx, []string{"herdr", "pane", "close", terminal}, ""); err != nil {
		return 0, err
	}
	return want.Pid, StoppedProcess(ctx, want)
}

// Ready says whether the launched command is still the pane's foreground process. A pane whose
// shell came back has no agent in it, and a pane the CLI says it no longer has is gone. Any other
// failure is an error, never a "not running": a caller that clears a launch record on this answer
// must not act on a backend it could not reach.
func (h *HerdrTerm) Ready(ctx context.Context, place workspaces.TerminalPlace, terminal string) (bool, error) {
	out, err := h.Run(ctx, []string{"herdr", "pane", "process-info", "--pane", terminal}, "")
	if err != nil {
		if herdrErrorCode(out) == "pane_not_found" {
			return false, nil
		}
		return false, fmt.Errorf("herdr cannot report pane %s: %w", terminal, err)
	}
	var env herdrEnvelope[struct {
		ProcessInfo struct {
			Foreground []herdrProcess `json:"foreground_processes"`
		} `json:"process_info"`
	}]
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		return false, fmt.Errorf("herdr answered something this build cannot read: %v", err)
	}
	if env.Error != nil {
		if env.Error.Code == "pane_not_found" {
			return false, nil
		}
		return false, fmt.Errorf("herdr refused: %s", env.Error.Message)
	}
	for _, p := range env.Result.ProcessInfo.Foreground {
		// A bare shell is what the pane falls back to after the agent exits.
		if p.PID > 0 && sameArgv(p.Argv, nil) {
			return true, nil
		}
	}
	return false, nil
}

// herdrErrorCode reads the error code of a refused answer, empty when the answer holds none.
func herdrErrorCode(out string) string {
	var env herdrEnvelope[json.RawMessage]
	if err := json.Unmarshal([]byte(out), &env); err != nil || env.Error == nil {
		return ""
	}
	return env.Error.Code
}

// sameArgv compares an observed argv with the one that was launched. An empty want matches any
// foreground process, which is what a readiness check without its spec needs.
func sameArgv(have, want []string) bool {
	if len(want) == 0 {
		if len(have) == 0 {
			return false
		}
		// A login shell is reported as "-zsh" or "zsh"; neither is an agent.
		name := strings.TrimPrefix(filepath.Base(have[0]), "-")
		switch name {
		case "sh", "zsh", "bash", "fish", "dash", "tcsh":
			return false
		}
		return true
	}
	if len(have) != len(want) {
		return false
	}
	for i := range want {
		if have[i] != want[i] {
			return false
		}
	}
	return true
}

// herdrType types literal text into a pane, then Enter. herdr takes text that starts with - as
// text, and reads a -- as the pane id, so none is passed.
func herdrType(ctx context.Context, run TermRun, pane, text string) error {
	if _, err := run(ctx, []string{"herdr", "pane", "send-text", pane, text}, ""); err != nil {
		return fmt.Errorf("herdr pane send-text: %v", err)
	}
	if _, err := run(ctx, []string{"herdr", "pane", "send-keys", pane, "enter"}, ""); err != nil {
		return fmt.Errorf("herdr pane send-keys: %v", err)
	}
	return nil
}

// IdlePane says what a recorded pane holds now: only a shell, so a recovery may run its agent
// there again; something else, which may be the user's own work; or nothing, when Herdr says the
// pane is gone. A Herdr that cannot answer is an error, never one of the three.
func (h *HerdrTerm) IdlePane(ctx context.Context, _ workspaces.TerminalPlace, pane string) (PaneIdle, error) {
	out, err := h.Run(ctx, []string{"herdr", "pane", "process-info", "--pane", pane}, "")
	if herdrErrorCode(out) == "pane_not_found" {
		return PaneLost, nil
	}
	if err != nil {
		return 0, fmt.Errorf("herdr cannot report pane %s: %w", pane, err)
	}
	var env herdrEnvelope[struct {
		ProcessInfo struct {
			Foreground []herdrProcess `json:"foreground_processes"`
		} `json:"process_info"`
	}]
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		return 0, fmt.Errorf("herdr answered something this build cannot read: %v", err)
	}
	if env.Error != nil {
		return 0, fmt.Errorf("herdr refused: %s", env.Error.Message)
	}
	shell := false
	for _, p := range env.Result.ProcessInfo.Foreground {
		if p.PID <= 0 {
			continue
		}
		if sameArgv(p.Argv, nil) {
			return PaneBusy, nil
		}
		shell = true
	}
	// A pane that shows no process at all proves no shell, so it is not reused.
	if !shell {
		return PaneBusy, nil
	}
	return PaneShell, nil
}

// RunIn types the literal command into a recorded pane that holds only a shell, the same way a
// launch types it into a new tab.
func (h *HerdrTerm) RunIn(ctx context.Context, place workspaces.TerminalPlace, pane string, spec LaunchSpec) (LaunchResult, error) {
	res := LaunchResult{Container: place.Container, Terminal: pane, State: LaunchStarted}
	if _, err := h.Run(ctx, []string{"herdr", "pane", "run", pane, ShellLine(LaunchArgv(spec))}, spec.Dir); err != nil {
		// The command may have been typed: nobody may send it twice.
		res.State = LaunchUncertain
		res.Detail = err.Error()
		return res, fmt.Errorf("%w: %v", ErrUncertain, err)
	}
	if pid, ok := h.pid(ctx, pane, spec.Argv); ok {
		res.PID = pid
	}
	return res, nil
}
