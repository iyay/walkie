package cmdline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/lifecycle"
	"walkie/internal/ownership"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// Restoring one claimed session: open its harness on its exact conversation in the caller's
// terminal, save what was launched before waiting, and call it restored only once the harness
// proved its claim and a watcher runs. A dead dispatcher or worker keeps its number, role,
// group and the workspace's Announcement; only where it runs changes.

// paneReuser is a backend that can run a recovered agent again in its own recorded pane. Only
// Herdr has it: its spec asks for the agent's own pane back when it holds only a shell.
type paneReuser interface {
	// IdlePane gets the saved place too, so a backend pinned to a server checks that server first.
	IdlePane(ctx context.Context, place workspaces.TerminalPlace, pane string) (terminals.PaneIdle, error)
	RunIn(ctx context.Context, place workspaces.TerminalPlace, pane string, spec terminals.LaunchSpec) (terminals.LaunchResult, error)
}

// SessionRecovery restores claimed sessions into the caller's terminal backend, except a
// session saved in Herdr, which comes back in its own Herdr.
type SessionRecovery struct {
	state   string
	backend terminals.Backend
	run     terminals.TermRun
	// BackendFor makes the backend a saved destination needs.
	BackendFor func(name string) (terminals.Backend, error)
	// Timeout bounds the wait for the harness and its watcher; Poll is how often it looks.
	Timeout time.Duration
	Poll    time.Duration
	Watched func(n int) bool
	// CodexAlive proves a Codex thread runs again: Codex has no hook to show the claim.
	CodexAlive func(home, thread string) (bool, error)
	// Handoff resumes a session whose harness has no hook of its own, which starts its watcher.
	Handoff func(ctx context.Context, n int, harness, id string) error
}

// NewSessionRecovery is a recovery with the real checks. It waits as long as a managed launch.
func NewSessionRecovery(state string, backend terminals.Backend) *SessionRecovery {
	c := &CLI{Env: clienv.Env{Dir: state}}
	return &SessionRecovery{
		state: state, backend: backend, run: terminals.RealTermRun,
		BackendFor: func(name string) (terminals.Backend, error) { return terminals.BackendFor(name, terminals.RealTermRun) },
		Timeout:    launcher.LaunchTimeout, Poll: 200 * time.Millisecond,
		Watched: func(n int) bool { return clienv.Watched(&c.Env, n) }, CodexAlive: harnessrt.ThreadWriterAlive, Handoff: ResumeAs(state),
	}
}

// ResumeAs runs walkie resume for session n as its own harness, as the daemon's wake does. For
// Codex that starts the detached watcher. This process is not that harness, so the resume
// writes none of its own process, pane or PATH onto the session.
func ResumeAs(state string) func(ctx context.Context, n int, harness, id string) error {
	return func(ctx context.Context, n int, harness, id string) error {
		var why bytes.Buffer
		c := &CLI{Env: clienv.Env{Dir: state, Out: io.Discard, Err: &why, OnBehalf: true}}
		if lifecycle.Resume(&c.Env, ctx, []string{strconv.Itoa(n), "--harness", harness, "--harness-id", id}) != 0 {
			return fmt.Errorf("walkie resume %d: %s", n, strings.TrimSpace(why.String()))
		}
		return nil
	}
}

// RecoverSession restores one session resumeall.ClaimSessionRecovery found launchable. release
// lets go of the conversation's lock; it is called once the launch is on record, so no other run
// can read the claim as one that will never launch. It returns the result and, when the workspace
// moved to the caller's backend, a line that names the old and the new one.
func (r *SessionRecovery) RecoverSession(ctx context.Context, claimed resumeall.RecoveryResult, release func()) (resumeall.RecoveryResult, string) {
	released := false
	letGo := func() {
		if !released {
			released = true
			release()
		}
	}
	defer letGo()
	n, claim := claimed.Session, claimed.Claim
	c := &CLI{Env: clienv.Env{Dir: r.state}}
	d := c.SessionDir(n)
	// Nothing was started yet, so a failure here gives the claim back.
	fail := func(format string, args ...any) (resumeall.RecoveryResult, string) {
		os.Remove(resumeall.RecoveryClaimPath(d))
		return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryFailed, Reason: fmt.Sprintf(format, args...)}, ""
	}
	if claimed.State != resumeall.RecoveryLaunchable {
		return claimed, ""
	}
	// A session that ran in a desktop app comes back in that app, never in a terminal.
	if app, ok, err := harnessrt.SavedNativeApp(d); err != nil {
		return fail("session #%d: %v", n, err)
	} else if ok {
		return r.recoverNative(ctx, n, claim, app, letGo), ""
	}
	spec, err := RecoveryHarnessSpec(ctx, r.state, n, claim)
	if err != nil {
		return fail("%v", err)
	}
	wsID := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
	if wsID == "" {
		return fail("session #%d has no workspace record", n)
	}
	w, err := workspaces.LoadIn(r.state, wsID)
	if err != nil {
		return fail("session #%d: %v", n, err)
	}
	if w.Removing {
		return fail("session #%d: %v", n, workspaces.ErrRemoving(w.ID))
	}
	saved, savedPane, err := resumeall.SavedDestination(r.state, w, n)
	if err != nil {
		return fail("session #%d: %v", n, err)
	}
	unlock, err := wsops.LockWorkspaceLaunch(ctx, r.state, w.ID)
	if err != nil {
		return fail("session #%d: %v", n, err)
	}
	unlocked := false
	unlockLaunch := func() {
		if !unlocked {
			unlocked = true
			unlock()
		}
	}
	defer unlockLaunch()
	backend, place, reuse, transition := r.backend, workspaces.TerminalPlace{}, "", ""
	if resumeall.KeepsItsHerdr(saved.Backend) {
		var reachable bool
		if backend, place, reuse, reachable, err = r.herdrDestination(ctx, w, saved, savedPane); err != nil {
			if !reachable {
				// Nothing opened, so the claim goes back and a later run starts fresh.
				os.Remove(resumeall.RecoveryClaimPath(d))
				return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryPending,
					Reason: fmt.Sprintf("its saved Herdr cannot be reached: %v; check it, then run walkie resume all again", err)}, ""
			}
			return fail("session #%d: %v", n, err)
		}
	} else {
		if backend == nil {
			return fail("session #%d: walkie has no terminal to open it in", n)
		}
		if place, transition, err = r.destination(ctx, c, w); err != nil {
			return fail("session #%d: %v", n, err)
		}
	}
	// The stage is saved before the terminal opens, so a crash in between reads as "a harness
	// may run there", never as a claim free to launch again.
	claim, err = resumeall.UpdateRecoveryClaim(d, claim.Token, func(cur *resumeall.RecoveryClaim) { cur.Stage, cur.Place = resumeall.RecoveryLaunching, place })
	if err != nil {
		return fail("session #%d: cannot save the recovery claim: %v", n, err)
	}
	var res terminals.LaunchResult
	if reuse != "" {
		res, err = backend.(paneReuser).RunIn(ctx, place, reuse, spec)
	} else {
		res, err = backend.Launch(ctx, place, spec)
	}
	if err != nil {
		if launcher.ErrorsIsUncertain(err) {
			// The launch may have opened its own window. The claim and the reason name that
			// window, so a person checks the place the agent may run in. The tab is not saved,
			// since nothing proves the agent runs in it.
			if res.Container != "" {
				place = terminals.PlaceAfterLaunch(place, res)
				saved, saveErr := resumeall.UpdateRecoveryClaim(d, claim.Token, func(cur *resumeall.RecoveryClaim) {
					cur.Place = place
				})
				if saveErr != nil {
					return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryPending, Claim: claim,
						Reason: fmt.Sprintf("the launch in %s %s may have started: %v; cannot record that window: %v; check it before trying again", place.Backend, place.Container, err, saveErr)}, transition
				}
				claim = saved
			}
			return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryPending, Claim: claim,
				Reason: fmt.Sprintf("the launch in %s %s may have started: %v; check it before trying again", place.Backend, place.Container, err)}, transition
		}
		return fail("session #%d: the launch failed: %v", n, err)
	}
	// The agent may have opened in another container than the one it was given, and its own
	// checks must look there.
	place = terminals.PlaceAfterLaunch(place, res)
	// The harness may have registered already; the update keeps that.
	start := ownership.LaunchedStart(res.PID)
	launched, err := resumeall.UpdateRecoveryClaim(d, claim.Token, func(cur *resumeall.RecoveryClaim) {
		cur.Stage, cur.Terminal, cur.PID, cur.Start, cur.Place = resumeall.RecoveryLaunched, res.Terminal, res.PID, start, place
	})
	if err != nil {
		return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryPending, Claim: claim,
			Reason: fmt.Sprintf("started in %s terminal %s, but cannot record it: %v; check it", place.Backend, res.Terminal, err)}, transition
	}
	claim = launched
	letGo()
	unlockLaunch()
	// The tab is on record, so a failed command now leaves a working tab, never a second one.
	if claim.Harness == "OpenCode" {
		launcher.SendOpencodeLaunch(r.state, claim.HarnessID, spec, nil)
		defer launcher.OpencodeSends.Wait()
	}
	if why := r.waitBack(ctx, n, claim); why != "" {
		return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryPending, Claim: claim,
			Reason: fmt.Sprintf("%s in %s terminal %s; check it", why, place.Backend, res.Terminal)}, transition
	}
	reason := ""
	if err := r.recordAgent(w.ID, n, place, res); err != nil {
		reason = fmt.Sprintf("restored, but its terminal is not on the workspace record: %v", err)
	}
	os.Remove(resumeall.RecoveryClaimPath(d))
	return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryRestored, Reason: reason}, transition
}

// destination is the container the caller's backend opens the tab in, made ready and saved. A
// workspace on another backend moves to the caller's first. Agents still running on the old one
// keep a copy of their place, so their own checks stay where they run.
func (r *SessionRecovery) destination(ctx context.Context, c *CLI, w workspaces.Workspace) (workspaces.TerminalPlace, string, error) {
	name := r.backend.Name()
	transition := ""
	if w.Backend != name {
		old, err := terminals.LoadPlaceIn(r.state, w.ID)
		if err != nil && !os.IsNotExist(err) {
			return workspaces.TerminalPlace{}, "", err
		}
		if err == nil {
			if err := terminals.KeepOldLaunchPlaces(r.state, w.ID, old); err != nil {
				return workspaces.TerminalPlace{}, "", err
			}
		}
		if err := wsops.SwapWorkspaceBackend(&c.Env, w, name); err != nil {
			return workspaces.TerminalPlace{}, "", err
		}
		transition = fmt.Sprintf("workspace %s: backend %s -> %s", w.Name, brief.OrUnknown(w.Backend), name)
		if w, err = workspaces.LoadIn(r.state, w.ID); err != nil {
			return workspaces.TerminalPlace{}, transition, err
		}
	}
	place, err := terminals.LoadPlaceIn(r.state, w.ID)
	if err != nil && !os.IsNotExist(err) {
		return workspaces.TerminalPlace{}, transition, err
	}
	if place.Workspace == "" {
		place = terminals.NewPlace(r.state, w, name)
	}
	// A Rex workspace opens every agent in its first Rex space, not one more space.
	if name == "rex" {
		place, err = terminals.RexLaunchPlace(ctx, r.run, r.state, w, r.backend, place)
	} else {
		place, err = r.backend.Ensure(ctx, place)
	}
	if err != nil {
		return workspaces.TerminalPlace{}, transition, err
	}
	if err := terminals.SavePlaceIn(r.state, place); err != nil {
		return workspaces.TerminalPlace{}, transition, err
	}
	return place, transition, nil
}

// herdrDestination is where a session saved in Herdr comes back, in that same Herdr: its own
// pane when it holds only a shell, else a new tab of its Herdr workspace, else a new Herdr
// workspace when that one is gone. The workspace's own backend stays as it is. reachable is
// false when Herdr did not answer, so the caller can leave the session pending.
func (r *SessionRecovery) herdrDestination(ctx context.Context, w workspaces.Workspace, saved workspaces.TerminalPlace, pane string) (terminals.Backend, workspaces.TerminalPlace, string, bool, error) {
	backend, err := r.BackendFor(saved.Backend)
	if err != nil {
		return nil, workspaces.TerminalPlace{}, "", true, err
	}
	if reuser, ok := backend.(paneReuser); ok && pane != "" && saved.Container != "" {
		state, err := reuser.IdlePane(ctx, saved, pane)
		if err != nil {
			return nil, workspaces.TerminalPlace{}, "", false, err
		}
		if state == terminals.PaneShell {
			return backend, saved, pane, true, nil
		}
	}
	place, err := backend.Ensure(ctx, saved)
	if err != nil {
		return nil, workspaces.TerminalPlace{}, "", errors.Is(err, terminals.ErrBadRecord), err
	}
	if err := terminals.SavePlaceFor(r.state, place, w.Backend); err != nil {
		return nil, workspaces.TerminalPlace{}, "", true, err
	}
	return backend, place, "", true, nil
}

// waitBack waits for the reopened harness to prove its claim, then for its watcher. It returns
// what is still missing when the time runs out, or "" once both are back.
func (r *SessionRecovery) waitBack(ctx context.Context, n int, claim resumeall.RecoveryClaim) string {
	c := &CLI{Env: clienv.Env{Dir: r.state}}
	d := c.SessionDir(n)
	deadline := time.Now().Add(r.Timeout)
	handed := false
	for {
		cur, err := resumeall.LoadRecoveryClaim(d)
		registered := err == nil && cur.Token == claim.Token && cur.Registered
		// Codex shows no claim; its thread's writer lock is the proof, then walkie resumes it.
		if !registered && claim.Harness == "Codex" {
			b, ok := harnessrt.CodexBindingFor(&c.Env, n)
			if alive, err := r.CodexAlive(b.Home, b.Thread); ok && err == nil && alive {
				resumeall.RegisterRecovery(&c.Env, n, claim)
				registered = true
			}
		}
		if registered && claim.Harness == "Codex" && !handed {
			handed = true
			if err := r.Handoff(ctx, n, claim.Harness, claim.HarnessID); err != nil {
				return fmt.Sprintf("the harness is back, but its watcher did not start: %v", err)
			}
		}
		if registered && r.Watched(n) {
			return ""
		}
		if time.Now().After(deadline) {
			if registered {
				return fmt.Sprintf("the harness is back, but no watcher runs after %s", r.Timeout)
			}
			return fmt.Sprintf("the harness did not come back within %s", r.Timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err().Error()
		case <-time.After(r.Poll):
		}
	}
}

// recordAgent saves where the restored agent runs now on its workspace record, so its later
// liveness, stop and resume checks find it. Its number, role and launch token stay.
func (r *SessionRecovery) recordAgent(wsID string, n int, place workspaces.TerminalPlace, res terminals.LaunchResult) error {
	start := ownership.LaunchedStart(res.PID)
	_, err := workspaces.Update(r.state, wsID, func(cur *workspaces.Workspace) {
		if cur.DispatcherSession == n {
			cur.DispatcherTerminal, cur.DispatcherPID, cur.DispatcherStart = res.Terminal, res.PID, start
			cur.DispatcherStage, cur.DispatcherPlace = "registered", place
			return
		}
		i := cur.WorkerOf(n)
		if i < 0 {
			return
		}
		workers := append([]workspaces.WorkerEntry(nil), cur.Workers...)
		e := workers[i]
		e.Terminal, e.PID, e.Start, e.Stage, e.Place = res.Terminal, res.PID, start, "registered", place
		e.Backend = ""
		if place.Backend != cur.Backend {
			e.Backend = place.Backend
		}
		workers[i] = e
		cur.Workers = workers
	})
	return err
}
