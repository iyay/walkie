package wsops

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/daemonapi"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// Stopping a managed agent is a user act, never something a peer message can ask for. The
// request names one session; that session must be recorded as this workspace's dispatcher or
// its worker, and only the terminal recorded for that role is stopped. A backend that cannot
// prove it stopped the right process reports that instead of a false success.

// ManagedStop handles Cmd "agentstop": Parts {"session": "<n>"}.
func ManagedStop(ctx context.Context, dir string, r wire.Request) daemonapi.Response {
	if token, ok := r.Parts["launch"]; ok {
		if _, both := r.Parts["session"]; both {
			return daemonapi.Fail("agentstop names a session or a launch, not both")
		}
		return ForgetLaunch(dir, r.Parts["workspace"], token)
	}
	n, err := strconv.Atoi(strings.TrimSpace(r.Parts["session"]))
	if err != nil || n <= 0 || len(r.Parts["session"]) > 4 {
		return daemonapi.Fail("agentstop needs a session number")
	}
	w, err := WorkspaceOfSession(dir, n)
	if err != nil {
		return daemonapi.Fail(brief.Line(err.Error()))
	}
	role := statedir.SessionRole(statedir.SessionDir(dir, n))
	terminal := ""
	want := ownership.Record{Pid: w.DispatcherPID, Start: w.DispatcherStart}
	switch {
	case role == "dispatcher" && w.DispatcherSession == n:
		terminal = w.DispatcherTerminal
	case role == "dispatcher" && w.DispatcherSession == 0 && w.DispatcherTerminal != "" && w.DispatcherStage == "detached":
		// A close detached the binding but left the harness running, so the workspace's one
		// dispatcher terminal is still the agent the user means. Any other stage belongs to a
		// later launch this session never started.
		terminal = w.DispatcherTerminal
	case role == "worker" && w.WorkerOf(n) >= 0:
		e := w.Workers[w.WorkerOf(n)]
		terminal = e.Terminal
		want = ownership.Record{Pid: e.PID, Start: e.Start}
	default:
		return daemonapi.Fail("session #" + strconv.Itoa(n) + " is not a managed agent of workspace " + w.ID)
	}
	if terminal == "" {
		// An unresolved launch may have started something, so it is never called "not running".
		if role == "dispatcher" && w.DispatcherStage == "uncertain" {
			return daemonapi.Fail("the dispatcher launch outcome is unknown; check " + w.Root + " before acting")
		}
		// A worker with no terminal still has its session, and the session's owner says whether
		// it runs. Walkie cannot stop it, so its entry goes only once the owner is seen gone.
		if role == "worker" {
			d := statedir.SessionDir(dir, n)
			if alive, known := harnessrt.HarnessOwnerAlive(d, strings.TrimSpace(statedir.SessionFile(d, "harness"))); alive || !known {
				e := w.Workers[w.WorkerOf(n)]
				if alive {
					return daemonapi.Fail("session #" + strconv.Itoa(n) + " still runs and has no terminal walkie can stop; stop it by hand, then run this again")
				}
				return daemonapi.Fail("walkie cannot tell whether session #" + strconv.Itoa(n) + " runs and has no terminal to stop; check it, then run walkie agent stop --launch " + w.ID + " " + e.Launch)
			}
		}
		// A dispatcher can run on in a pane walkie has no record of. Its own harness says so,
		// and then forgetting it would let the next start launch a second one.
		if role == "dispatcher" {
			if _, alive := DispatcherSessionAlive(dir, n); alive {
				return daemonapi.Fail("session #" + strconv.Itoa(n) + " still runs and has no terminal walkie can stop; stop it by hand, then run this again")
			}
		}
		// Nothing runs, so the record is only stale: drop what this role held, and say so.
		_, err := workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) {
			if role == "dispatcher" && cur.DispatcherSession == n {
				cur.ForgetDispatcherBinding(n)
			} else if i := cur.WorkerOf(n); role == "worker" && i >= 0 {
				cur.DropWorker(i)
			}
		})
		if err != nil {
			return daemonapi.Fail("cannot clear the record of session #" + strconv.Itoa(n) + ": " + brief.Line(err.Error()))
		}
		return daemonapi.Response{OK: true, Status: "not running", Parts: map[string]string{"workspace": w.ID}}
	}
	entry := workspaces.WorkerEntry{}
	if i := w.WorkerOf(n); role == "worker" && i >= 0 {
		entry = w.Workers[i]
	}
	var backend terminals.Backend
	var place workspaces.TerminalPlace
	if role == "worker" {
		backend, place, err = terminals.WorkerTerminal(dir, w, entry)
	} else {
		var dest workspaces.TerminalPlace
		if dest, err = terminals.LoadPlaceIn(dir, w.ID); err == nil {
			backend, place, err = terminals.LaunchTerminal(w.DispatcherPlace, dest, w.ID)
		}
	}
	if err != nil {
		return daemonapi.Fail("workspace " + w.ID + " has no recorded terminal: " + brief.Line(err.Error()))
	}
	// A launch that could not read its pid, a record from an older build, or a launch process
	// that is gone after a restart leaves the session's own harness process as the one to prove,
	// since that is what runs the pane now. A live launch process stays.
	stale := want.Pid <= 0 || want.Start == 0
	if !stale {
		if alive, why := ownership.State(want); !alive && why == "" {
			stale = true
		}
	}
	if stale {
		if rec, ok := ownership.SessionHarnessPID(statedir.SessionDir(dir, n)); ok {
			want = rec
		}
	}
	pid, err := backend.Stop(ctx, place, terminal, want)
	if err != nil {
		// The process may still run: the record stays, and the caller is told nothing stopped.
		return daemonapi.Fail("not stopped: " + brief.Line(err.Error()))
	}
	// Only the stopped role's fields change, on the record as it is now: a worker may have
	// registered while the backend call ran.
	_, err = workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) {
		if role == "dispatcher" {
			if cur.DispatcherSession != w.DispatcherSession || cur.DispatcherTerminal != w.DispatcherTerminal || cur.DispatcherPID != w.DispatcherPID || cur.DispatcherStart != w.DispatcherStart {
				return
			}
			cur.DispatcherTerminal = ""
			cur.DispatcherPID = 0
			cur.DispatcherStart = 0
			cur.DispatcherPlace = workspaces.TerminalPlace{}
			// The binding goes with the process: a later launch waits for and binds the new one.
			cur.ForgetDispatcherBinding(w.DispatcherSession)
			cur.DispatcherStage = "stopped"
		} else if i := cur.WorkerOf(n); i >= 0 {
			// Only the named worker goes; every other worker keeps running and stays on record.
			cur.DropWorker(i)
		}
	})
	if err != nil {
		return daemonapi.Fail("stopped process " + strconv.Itoa(pid) + " but the record was not updated: " + brief.Line(err.Error()))
	}
	return daemonapi.Response{OK: true, ID: terminal, Status: "stopped", Parts: map[string]string{"workspace": w.ID, "pid": strconv.Itoa(pid)}}
}

// launchToken covers every token walkie writes: NewLaunchToken's hex, "old" from a migrated
// record, and "session-<n>" for a worker that registered with no token. Never a path.
var launchToken = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// ForgetLaunch handles Cmd "agentstop" with Parts {"launch": "<token>", "workspace": "<id>"}. It
// drops a worker entry walkie has no terminal for and cannot see running: an uncertain launch
// that never registered, or a session whose owner nobody can check, like an OpenCode one. The
// user checked it first, as the refusals ask. Tokens like "old" repeat across workspaces, so the
// request names the one workspace status showed it in. A session seen alive is never dropped; an
// entry with a terminal goes through the stop by number, which stops the process.
func ForgetLaunch(state, wsID, token string) daemonapi.Response {
	if !launchToken.MatchString(token) {
		return daemonapi.Fail("a launch token is short lowercase letters, digits and dashes")
	}
	if wsID == "" {
		return daemonapi.Fail("a launch is forgotten in a named workspace")
	}
	// Every check runs under the record lock, so a registration that lands while this waits is
	// seen, and its session is checked before anything goes.
	_, err := workspaces.UpdateCheck(state, wsID, func(cur *workspaces.Workspace) error {
		i := cur.WorkerIndex(token)
		if i < 0 {
			return fmt.Errorf("workspace %s has no launch %s", wsID, token)
		}
		e := cur.Workers[i]
		if e.Terminal != "" {
			return fmt.Errorf("launch %s has a terminal; stop it by its session number", token)
		}
		if e.Session == 0 && e.Stage != "uncertain" {
			return fmt.Errorf("launch %s is still starting", token)
		}
		if e.Session > 0 {
			d := statedir.SessionDir(state, e.Session)
			if alive, _ := harnessrt.HarnessOwnerAlive(d, strings.TrimSpace(statedir.SessionFile(d, "harness"))); alive {
				return fmt.Errorf("session #%d still runs; stop it by hand first", e.Session)
			}
		}
		cur.DropWorker(i)
		return nil
	})
	if err != nil {
		return daemonapi.Fail(brief.Line(err.Error()))
	}
	return daemonapi.Response{OK: true, Status: "forgotten", ID: token, Parts: map[string]string{"workspace": wsID}}
}
