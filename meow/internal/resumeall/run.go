package resumeall

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// walkie resume all brings back every recorded session after a restart. Each session is
// settled on its own: a broken one fails with its reason and the rest go on. Nothing new is
// made for it: no group, no workspace, no conversation.

// RecoverAll is one resume all run. Every outside fact is a field, so a test fakes each one.
type RecoverAll struct {
	C *clienv.Env
	// Caller is the terminal the user runs resume all in, checked before anything launches.
	Caller func(ctx context.Context) (terminals.Backend, error)
	Owner  func(n int) harnessrt.OwnerLive
	// Watched says whether a watcher runs; ResumeLive resumes a live harness's watcher through
	// the path walkie resume already uses for a session someone else owns.
	Watched    func(n int) bool
	ResumeLive func(ctx context.Context, n int) error
	// Restore opens a claimed dead session in the caller's terminal (recover_launch.go).
	Restore func(ctx context.Context, backend terminals.Backend, claimed RecoveryResult, release func()) (RecoveryResult, string)
}

// NewRecoverAll makes a run. A var, so a test swaps it; package cmdline sets it in init because
// the real run calls resume, which leads back here.
var NewRecoverAll func(c *clienv.Env) *RecoverAll

// ResumeAll runs walkie resume all and prints one line per session, then the counts. It exits
// zero only when every session is restored or already running.
func ResumeAll(c *clienv.Env, ctx context.Context) int {
	return NewRecoverAll(c).run(ctx)
}

func (a *RecoverAll) run(ctx context.Context) int {
	order := a.order()
	if len(order) == 0 {
		fmt.Fprintln(a.C.Out, "nothing to resume: walkie has no recorded sessions")
		return 0
	}
	backend, callerErr := a.Caller(ctx)
	counts := map[RecoveryOutcome]int{}
	said := map[string]bool{}
	for _, n := range order {
		res, moved := a.one(ctx, n, backend, callerErr)
		if moved != "" && !said[moved] {
			said[moved] = true
			fmt.Fprintln(a.C.Out, moved)
		}
		line := fmt.Sprintf("#%d %s", n, res.State)
		if res.Reason != "" {
			line += ": " + res.Reason
		}
		fmt.Fprintln(a.C.Out, line)
		counts[res.State]++
	}
	fmt.Fprintf(a.C.Out, "restored %d, already running %d, pending %d, failed %d\n",
		counts[RecoveryRestored], counts[RecoveryRunning], counts[RecoveryPending], counts[RecoveryFailed])
	if counts[RecoveryPending]+counts[RecoveryFailed] > 0 {
		return 1
	}
	return 0
}

// order lists every recorded session, paused ones too. Sessions of one workspace stay
// together, its dispatcher first, so workers come back after it is settled either way.
func (a *RecoverAll) order() []int {
	var sessions []int
	for n := 1; n <= statedir.MaxSession; n++ {
		if a.C.SessionExists(n) {
			sessions = append(sessions, n)
		}
	}
	first := map[string]int{}
	for _, n := range sessions {
		ws := strings.TrimSpace(statedir.SessionFile(a.C.SessionDir(n), workspaces.File))
		if _, ok := first[ws]; !ok {
			first[ws] = n
		}
	}
	rank := func(n int) (int, int) {
		d := a.C.SessionDir(n)
		role := 1
		if statedir.SessionRole(d) == "dispatcher" {
			role = 0
		}
		return first[strings.TrimSpace(statedir.SessionFile(d, workspaces.File))], role
	}
	slices.SortStableFunc(sessions, func(x, y int) int {
		wx, rx := rank(x)
		wy, ry := rank(y)
		if wx != wy {
			return wx - wy
		}
		if rx != ry {
			return rx - ry
		}
		return x - y
	})
	return sessions
}

// one settles a single session and returns its result and any backend move to report.
func (a *RecoverAll) one(ctx context.Context, n int, backend terminals.Backend, callerErr error) (RecoveryResult, string) {
	d := a.C.SessionDir(n)
	fail := func(format string, args ...any) (RecoveryResult, string) {
		return RecoveryResult{Session: n, State: RecoveryFailed, Reason: fmt.Sprintf(format, args...)}, ""
	}
	if strings.TrimSpace(statedir.SessionFile(d, "group")) == "" {
		return fail("it has no group")
	}
	wsID := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
	if wsID == "" {
		return fail("it has no workspace record")
	}
	w, err := workspaces.LoadIn(a.C.Dir, wsID)
	if err != nil {
		return fail("its workspace %s cannot be read: %v", wsID, err)
	}
	if w.Removing {
		return fail("%v", workspaces.ErrRemoving(w.ID))
	}
	if dir := SessionStartDir(d, w); dir == "" || !isDir(dir) {
		return fail("its saved folder %q is missing", dir)
	}
	// A claim an earlier run left is settled first: its harness may be the live owner now.
	held := HasRecoveryClaim(d)
	if !held && a.Owner(n) == harnessrt.OwnerAlive {
		return a.live(ctx, n, false), ""
	}
	// A session saved in Herdr comes back in its own Herdr, so only the others need the caller.
	saved, _, err := SavedDestination(a.C.Dir, w, n)
	if err != nil {
		return fail("%v", err)
	}
	_, native, err := harnessrt.SavedNativeApp(d)
	if err != nil {
		return fail("%v", err)
	}
	if KeepsItsHerdr(saved.Backend) || native {
		callerErr = nil
	}
	checks := RecoveryChecks{Owner: a.Owner, Terminal: RecoveryTerminal(backend)}
	claimed, release := ClaimSessionRecovery(ctx, a.C.Dir, n, checks)
	switch claimed.State {
	case RecoveryLaunchable:
		if callerErr != nil {
			// Nothing will launch, so the claim goes before the lock does.
			os.Remove(RecoveryClaimPath(d))
			release()
			return fail("%v", callerErr)
		}
		return a.Restore(ctx, backend, claimed, release)
	case RecoveryRunning:
		res := a.live(ctx, n, claimed.Claim.Registered)
		// The harness runs, so no launch is ever needed again for this claim.
		if held && res.State != RecoveryPending {
			os.Remove(RecoveryClaimPath(d))
		}
		return res, ""
	}
	return claimed, ""
}

// live settles a session whose harness runs. A reopened harness that proved its claim and has
// its watcher is restored; any other live harness needs no launch and gets its watcher back
// through the usual path when none runs.
func (a *RecoverAll) live(ctx context.Context, n int, registered bool) RecoveryResult {
	if registered {
		if a.Watched(n) {
			return RecoveryResult{Session: n, State: RecoveryRestored}
		}
		if err := a.ResumeLive(ctx, n); err != nil {
			return RecoveryResult{Session: n, State: RecoveryPending, Reason: fmt.Sprintf("its harness came back, but its watcher did not resume: %v; run walkie resume %d in its terminal", err, n)}
		}
		return RecoveryResult{Session: n, State: RecoveryRestored, Reason: "its watcher was resumed"}
	}
	if a.Watched(n) {
		return RecoveryResult{Session: n, State: RecoveryRunning}
	}
	if err := a.ResumeLive(ctx, n); err != nil {
		return RecoveryResult{Session: n, State: RecoveryFailed, Reason: fmt.Sprintf("its harness runs, but its watcher did not resume: %v", err)}
	}
	return RecoveryResult{Session: n, State: RecoveryRunning, Reason: "its harness runs; its watcher was resumed"}
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// SessionStartDir is the folder a session started in. A dispatcher from before it saved one
// always ran in its workspace root, so that root stands in. A worker may have started in any
// subfolder, so it gets no guess.
func SessionStartDir(d string, w workspaces.Workspace) string {
	if dir := strings.TrimSpace(statedir.SessionFile(d, "start-dir")); dir != "" {
		return dir
	}
	if statedir.IsDispatcherRole(d) {
		return w.Root
	}
	return ""
}
