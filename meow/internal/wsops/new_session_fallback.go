package wsops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// When walkie cannot prove the agent's pane, it cannot type /new there. In By project the
// session belongs to a workspace, so walkie starts a new agent of the same harness in the same
// kind of terminal instead. The new agent's own walkie start finds WALKIE_SESSION and takes over
// the session (queue.BindLaunchedSession). The old agent keeps running: walkie never signals it.

// LaunchFallback starts the new agent and proves its process first. Only then does it stop the
// session's watcher and record the new agent as the session's harness process, so only that
// agent can bind to the session. A launch it cannot prove leaves the old agent in charge. It
// returns the new agent's terminal and, for tmux, the server socket.
func LaunchFallback(ctx context.Context, dir string, n int, d, wsID, harness string) (string, string, error) {
	w, err := workspaces.LoadIn(dir, wsID)
	if err != nil {
		return "", "", err
	}
	// The new agent opens in the same kind of terminal as the old one, so the user finds it where
	// they already work.
	pane, _ := terminals.SessionPane(d)
	if !fallbackBackends[pane.Backend] {
		return "", "", errors.New("walkie cannot start a new agent for this terminal yet; type /new in the agent's own terminal")
	}
	backend, err := terminals.BackendFor(pane.Backend, terminals.RealTermRun)
	if err != nil {
		return "", "", err
	}
	spec, err := fallbackSpec(dir, n, w, harness, pane.Backend)
	if err != nil {
		return "", "", err
	}
	place, err := FallbackPlace(ctx, dir, w, backend, pane.Backend)
	if err != nil {
		return "", "", err
	}
	// The claim comes last, so a /new refused above leaves none behind.
	if spec.Env[TakeoverEnv], err = claimForFallback(dir, n); err != nil {
		return "", "", err
	}
	// The old watcher keeps answering for the old agent until the new one is proved. A message
	// that comes in during the launch still reaches a live agent, so nothing is lost.
	res, rec, err := launchProved(ctx, backend, place, spec, harness)
	if err != nil {
		// The old agent keeps the session and the new one can never take it. Its claim is spent,
		// so the hooks let it ask the user. A claim that cannot be spent still ends after its 10
		// minutes, so that error changes nothing.
		_, _ = UseTakeoverClaim(dir, spec.Env[TakeoverEnv], time.Now())
		return "", "", err
	}
	clienv.StopWatcherWithReason(&clienv.Env{Dir: dir}, n, fmt.Sprintf("WATCHER STOPPED: /new moved session #%d to a new agent", n))
	data, _ := json.Marshal(rec)
	if err := ownership.WriteBinding(filepath.Join(d, "harness-pid"), string(data)+"\n"); err != nil {
		return "", "", err
	}
	return res.Terminal, place.Socket, nil
}

// launchProved starts the new agent and gives its process. An agent whose process walkie cannot
// prove is an error.
func launchProved(ctx context.Context, backend terminals.Backend, place workspaces.TerminalPlace, spec terminals.LaunchSpec, harness string) (terminals.LaunchResult, ownership.Record, error) {
	res, err := backend.Launch(ctx, place, spec)
	if err != nil {
		return res, ownership.Record{}, unprovedLaunch(res, err)
	}
	// A Ghostty tab starts the agent after its launch answers, so that backend is asked for the
	// process once it runs. Every other launch names it already.
	pid := terminals.LaunchedPID(ctx, backend, res, ownership.HarnessPrograms[harness])
	rec := ownership.Record{Pid: pid, Start: ownership.LaunchedStart(pid)}
	if rec.Pid <= 0 || rec.Start == 0 {
		return res, ownership.Record{}, unprovedLaunch(res, errors.New("the new agent started, but walkie could not prove its process"))
	}
	return res, rec, nil
}

// fallbackSpec is how the new agent for session n starts: its command, folder and variables.
// The caller adds the claim's token.
func fallbackSpec(dir string, n int, w workspaces.Workspace, harness, terminal string) (terminals.LaunchSpec, error) {
	d := statedir.SessionDir(dir, n)
	cfg, err := launcher.LaunchCommands(dir)
	if err != nil {
		return terminals.LaunchSpec{}, err
	}
	// The new agent starts with the model and effort the phone group asked for.
	tuning := harnesskit.LoadLaunchTuning(d)
	if !tuning.FollowsWordRules() {
		return terminals.LaunchSpec{}, errors.New("the session's saved model or effort is not one walkie can pass on; fix or remove " + harnesskit.LaunchModelFile + " and " + harnesskit.LaunchEffortFile + " in its folder")
	}
	argv, why := harnesskit.TunedCommand(cfg, harness, terminal, tuning)
	if why != "" {
		return terminals.LaunchSpec{}, errors.New(why)
	}
	cfg.Commands[harness] = argv
	spec, err := launcher.AgentSpec(cfg, harness, w.Root, w.ID, strings.TrimSpace(statedir.SessionFile(d, statedir.RoleFile)), "")
	if err != nil {
		return terminals.LaunchSpec{}, err
	}
	spec.Env["WALKIE_SESSION"] = strconv.Itoa(n)
	// The daemon's PATH is too short to find a harness.
	if path := launcher.LoadLoginPath(dir); path != "" {
		spec.Env["PATH"] = path
	}
	return spec, nil
}

// claimForFallback saves a takeover claim on session n and gives its token. The hooks hold the
// new agent back while the claim waits. The claim ends when that agent's start gives the
// session a new harness id, or after 10 minutes.
func claimForFallback(dir string, n int) (string, error) {
	token, err := NewLaunchToken()
	if err != nil {
		return "", fmt.Errorf("cannot make a claim for the new agent: %w", err)
	}
	id := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(dir, n), "harness-id"))
	claim := TakeoverClaim{Token: token, Session: n, HarnessID: id, MadeAt: time.Now()}
	if err := SaveTakeoverClaim(dir, claim); err != nil {
		return "", fmt.Errorf("cannot save the claim for the new agent: %w", err)
	}
	return token, nil
}

// UnprovedLaunch is the error for a launch that made a terminal walkie cannot prove. An agent may
// be running there that the user has to close, so the error keeps the terminal's id apart from
// the cause: a reply is cut to fit one chat line, and that cut must never land in the id.
type UnprovedLaunch struct {
	Terminal string
	Err      error
}

func (e *UnprovedLaunch) Error() string {
	return fmt.Sprintf("%v; the session stays with the old agent; close %s if an agent runs there", e.Err, e.Terminal)
}

func (e *UnprovedLaunch) Unwrap() error { return e.Err }

// unprovedLaunch is the error for a launch walkie cannot prove. A launch that made no terminal
// leaves nothing to close, so its cause goes back as it is.
func unprovedLaunch(res terminals.LaunchResult, err error) error {
	if res.Terminal == "" {
		return err
	}
	return &UnprovedLaunch{Terminal: res.Terminal, Err: err}
}

// fallbackBackends are the terminals a pane record can name and a /new fallback can start an
// agent in. A desktop app, or a terminal walkie does not know, has no backend here.
var fallbackBackends = map[string]bool{"tmux": true, "rex": true, "herdr": true, "herdr-app": true, "ghostty": true}

// FallbackPlace is where the new agent opens: the place the workspace saved for this terminal,
// and for Rex the workspace's Rex space. With nothing saved it refuses, since a /new must not
// make a new container the user never asked for. It runs the same chooser as a group made on the
// phone, under the workspace launch lock, so a container that comes back healed is saved once.
func FallbackPlace(ctx context.Context, state string, w workspaces.Workspace, backend terminals.Backend, name string) (workspaces.TerminalPlace, error) {
	unlock, err := LockWorkspaceLaunch(ctx, state, w.ID)
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	defer unlock()
	if name == "rex" {
		_, err = terminals.LoadRexSpace(state, w.ID)
	} else {
		_, err = terminals.LoadPlaceFor(state, w, name)
	}
	if os.IsNotExist(err) {
		return workspaces.TerminalPlace{}, fmt.Errorf("the workspace has no %s place on record, so walkie will not make one", name)
	}
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	return chatgroups.GroupLaunchPlace(ctx, state, w, backend, name)
}
