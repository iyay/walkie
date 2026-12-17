package terminals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/ownership"
	"walkie/internal/workspaces"
)

// The Herdr app is its own backend, apart from the Herdr TUI: its terminals run in herdr-core
// (hc), and the window (herdr-app) shows them in spaces and tabs. A launch makes a visible shell
// tab with herdr-app, then types the literal harness command into that terminal with hc. Every
// call is pinned to the core walkie recorded, by its id, so a different core is never touched.

// HerdrAppTerm is the Herdr app implementation of Backend.
type HerdrAppTerm struct {
	Run TermRun
}

func init() {
	registerTerminalBackend("herdr-app", func(run TermRun) Backend { return &HerdrAppTerm{Run: run} })
}

// Name is the backend name a record carries.
func (h *HerdrAppTerm) Name() string { return "herdr-app" }

// hcTerminal is the part of an hc terminal answer this backend reads.
type hcTerminal struct {
	Address    string            `json:"address"`
	PID        int               `json:"pid"`
	State      string            `json:"state"`
	Labels     map[string]string `json:"labels"`
	Foreground *struct {
		PID  int      `json:"pid"`
		Name string   `json:"name"`
		Argv []string `json:"argv"`
	} `json:"foreground"`
}

// coreID is the id of the herdr-core that answers now.
func coreID(ctx context.Context, run TermRun) (string, error) {
	out, err := run(ctx, []string{"hc", "server", "status", "--json"}, "")
	if err != nil {
		return "", fmt.Errorf("herdr-core cannot answer: %w", err)
	}
	var status struct {
		Core struct {
			ID string `json:"id"`
		} `json:"core"`
	}
	if json.Unmarshal([]byte(out), &status) != nil || status.Core.ID == "" {
		return "", errors.New("herdr-core answered something this build cannot read")
	}
	return status.Core.ID, nil
}

// sameCore refuses a place recorded on another core.
func (h *HerdrAppTerm) sameCore(ctx context.Context, place workspaces.TerminalPlace) (string, error) {
	id, err := coreID(ctx, h.Run)
	if err != nil {
		return "", err
	}
	if place.Socket != "" && place.Socket != id {
		return "", fmt.Errorf("%w: a different herdr-core answers (%s, recorded %s)", ErrForeign, id, place.Socket)
	}
	return id, nil
}

// appDo runs one herdr-app command and reads what it made. An error answer is a refusal.
func appDo(ctx context.Context, run TermRun, args ...string) (map[string]string, error) {
	out, err := run(ctx, append([]string{"herdr-app", "do"}, args...), "")
	var made map[string]any
	if json.Unmarshal([]byte(out), &made) != nil {
		if err != nil {
			return nil, fmt.Errorf("herdr-app %s: %w", args[0], err)
		}
		return nil, fmt.Errorf("herdr-app %s answered something this build cannot read", args[0])
	}
	if msg, ok := made["error"].(string); ok {
		return nil, fmt.Errorf("herdr-app %s refused: %s", args[0], msg)
	}
	ids := map[string]string{}
	for key, value := range made {
		if s, ok := value.(string); ok {
			ids[key] = s
		}
	}
	return ids, nil
}

// Ensure reuses the recorded space while the recorded core still lists terminals in it, and
// makes a new visible space when the core answers it holds none.
func (h *HerdrAppTerm) Ensure(ctx context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	id, err := h.sameCore(ctx, place)
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	if place.Container != "" {
		out, err := h.Run(ctx, []string{"hc", "ls", "--json", "--label", "herdr.space=" + place.Container}, "")
		if err != nil {
			return workspaces.TerminalPlace{}, fmt.Errorf("herdr-core cannot list space %s: %w", place.Container, err)
		}
		var list struct {
			Terminals []hcTerminal `json:"terminals"`
		}
		if json.Unmarshal([]byte(out), &list) != nil {
			return workspaces.TerminalPlace{}, errors.New("herdr-core answered something this build cannot read")
		}
		if len(list.Terminals) > 0 {
			place.Socket = id
			return place, nil
		}
		// The core answered and holds nothing in that space: it is gone.
		place.Container = ""
	}
	if place.Root == "" || !filepath.IsAbs(place.Root) {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: a Herdr app space needs an absolute project folder", ErrBadRecord)
	}
	made, err := appDo(ctx, h.Run, "space.new", "--name", herdrWorkspaceLabel(place.Workspace), "--folder", place.Root)
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	if made["space"] == "" {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: herdr-app made no readable space", ErrUncertain)
	}
	place.Container, place.Socket, place.Backend = made["space"], id, "herdr-app"
	return place, nil
}

// Launch opens one visible shell tab in the space and types the literal command into it.
func (h *HerdrAppTerm) Launch(ctx context.Context, place workspaces.TerminalPlace, spec LaunchSpec) (LaunchResult, error) {
	if _, err := h.sameCore(ctx, place); err != nil {
		return LaunchResult{}, err
	}
	made, err := appDo(ctx, h.Run, "tab.new", "--space", place.Container, "--folder", spec.Dir, "--name", spec.Label)
	if err != nil {
		return LaunchResult{}, err
	}
	if made["terminal"] == "" {
		return LaunchResult{}, fmt.Errorf("%w: herdr-app made a tab with no readable terminal", ErrUncertain)
	}
	return h.RunIn(ctx, place, made["terminal"], spec)
}

// RunIn types the literal command into one terminal of the space, a new tab's or a restored
// shell's. A send that fails may still have typed it, so nobody may send it twice.
func (h *HerdrAppTerm) RunIn(ctx context.Context, place workspaces.TerminalPlace, terminal string, spec LaunchSpec) (LaunchResult, error) {
	// A terminal id only means something on its own core; another core may hold the user's shell
	// under the same id.
	if _, err := h.sameCore(ctx, place); err != nil {
		return LaunchResult{}, err
	}
	res := LaunchResult{Container: place.Container, Terminal: terminal, State: LaunchStarted}
	if _, err := h.Run(ctx, []string{"hc", "send", terminal, ShellLine(LaunchArgv(spec))}, spec.Dir); err != nil {
		res.State = LaunchUncertain
		res.Detail = err.Error()
		return res, fmt.Errorf("%w: %v", ErrUncertain, err)
	}
	if t, err := h.Get(ctx, terminal); err == nil && t.Foreground != nil && (sameArgv(t.Foreground.Argv, spec.Argv) || sameArgv(t.Foreground.Argv, nil)) {
		res.PID = t.Foreground.PID
	}
	return res, nil
}

// errHCNoTerminal is the core saying it has no such terminal.
var errHCNoTerminal = errors.New("herdr-core has no such terminal")

// get reads one terminal. A core that answers it has none is errHCNoTerminal.
func (h *HerdrAppTerm) Get(ctx context.Context, terminal string) (hcTerminal, error) {
	out, err := h.Run(ctx, []string{"hc", "get", terminal, "--json"}, "")
	if err != nil {
		// hc prints its not_found answer on stderr, which the runner keeps in the error.
		if text := strings.ToLower(out + " " + err.Error()); strings.Contains(text, `"not_found"`) || strings.Contains(text, "no terminal") {
			return hcTerminal{}, errHCNoTerminal
		}
		return hcTerminal{}, fmt.Errorf("herdr-core cannot report terminal %s: %w", terminal, err)
	}
	var t hcTerminal
	if json.Unmarshal([]byte(out), &t) != nil || t.Address != terminal {
		return hcTerminal{}, errors.New("herdr-core answered something this build cannot read")
	}
	return t, nil
}

// IdlePane says what a recorded terminal holds now, for a recovery that may run its agent there.
// It asks only the core the place was recorded on.
func (h *HerdrAppTerm) IdlePane(ctx context.Context, place workspaces.TerminalPlace, terminal string) (PaneIdle, error) {
	if _, err := h.sameCore(ctx, place); err != nil {
		return 0, err
	}
	t, err := h.Get(ctx, terminal)
	switch {
	case errors.Is(err, errHCNoTerminal):
		return PaneLost, nil
	case err != nil:
		return 0, err
	case t.State == "finished" || t.Foreground == nil:
		return PaneLost, nil
	case sameArgv(t.Foreground.Argv, nil):
		return PaneBusy, nil
	}
	return PaneShell, nil
}

// Ready says whether an agent, not a shell, still runs in the terminal on the recorded core.
func (h *HerdrAppTerm) Ready(ctx context.Context, place workspaces.TerminalPlace, terminal string) (bool, error) {
	if _, err := h.sameCore(ctx, place); err != nil {
		return false, err
	}
	t, err := h.Get(ctx, terminal)
	switch {
	case errors.Is(err, errHCNoTerminal):
		return false, nil
	case err != nil:
		return false, err
	}
	return t.State == "live" && t.Foreground != nil && sameArgv(t.Foreground.Argv, nil), nil
}

// Stop ends the terminal's program only while it still runs the launched process.
func (h *HerdrAppTerm) Stop(ctx context.Context, place workspaces.TerminalPlace, terminal string, want ownership.Record) (int, error) {
	if _, err := h.sameCore(ctx, place); err != nil {
		return 0, err
	}
	t, err := h.Get(ctx, terminal)
	if err != nil {
		return 0, fmt.Errorf("%w: herdr-core no longer has terminal %s", ErrBadRecord, terminal)
	}
	var pids []int
	if t.Foreground != nil && t.Foreground.PID > 0 {
		pids = append(pids, t.Foreground.PID)
	}
	if t.PID > 0 {
		pids = append(pids, t.PID)
	}
	if err := ownsPane(want, pids); err != nil {
		return 0, err
	}
	if _, err := h.Run(ctx, []string{"hc", "kill", terminal}, ""); err != nil {
		return 0, err
	}
	return want.Pid, StoppedProcess(ctx, want)
}

// verifiedAppPane keeps a Herdr app pane record only when the core proves this process runs in
// that terminal, and pins it to that core. HC_TERMINAL_ID alone proves nothing.
func verifiedAppPane(ctx context.Context, run TermRun, rec PaneRecord) PaneRecord {
	none := PaneRecord{TermProgram: rec.TermProgram}
	id, err := coreID(ctx, run)
	if err != nil {
		return none
	}
	t, err := (&HerdrAppTerm{Run: run}).Get(ctx, rec.Pane)
	if err != nil || t.PID <= 0 || !RunsBelow(os.Getpid(), t.PID) {
		return none
	}
	rec.Socket = id
	return rec
}
