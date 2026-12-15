package cmdline

import (
	"context"
	"fmt"
	"os"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// A session that ran in a desktop app comes back in that app after a restart, never in the
// caller's terminal. For the Codex app the probe proved a way: open the exact thread in the
// saved app, then queue it its own walkie resume. For the Claude app walkie knows no way to reopen
// one exact conversation inside the app, so such a session stays pending and says so.

// codexAppPlace is how a claim records that its launch went to a Codex app, not a terminal.
const codexAppPlace = "codex-app"

// recoverNative restores session n in the app it saved. It runs where RecoverSession would pick a
// terminal, with the claim's lock still held until the open is on record.
func (r *SessionRecovery) recoverNative(ctx context.Context, n int, claim resumeall.RecoveryClaim, app harnessrt.NativeApp, letGo func()) resumeall.RecoveryResult {
	d := statedir.SessionDir(r.state, n)
	fail := func(state resumeall.RecoveryOutcome, format string, args ...any) resumeall.RecoveryResult {
		os.Remove(resumeall.RecoveryClaimPath(d))
		return resumeall.RecoveryResult{Session: n, State: state, Reason: fmt.Sprintf(format, args...)}
	}
	if claim.Harness != "Codex" {
		return fail(resumeall.RecoveryPending, "it ran in the Claude app, and walkie has no proven way to reopen that conversation there; open it in the Claude app and run walkie resume %d", n)
	}
	if _, err := RecoveryHarnessSpec(ctx, r.state, n, claim); err != nil {
		return fail(resumeall.RecoveryFailed, "%v", err)
	}
	if st, err := os.Stat(app.Path); err != nil || !st.IsDir() {
		return fail(resumeall.RecoveryFailed, "session #%d: its Codex app %s is not installed", n, app.Path)
	}
	b, ok := harnessrt.CodexBindingFor(&clienv.Env{Dir: r.state}, n)
	if !ok {
		return fail(resumeall.RecoveryFailed, "session #%d has no Codex home on record", n)
	}
	url := "codex://threads/" + claim.HarnessID
	place := workspaces.TerminalPlace{Backend: codexAppPlace, Container: app.Path}
	claim, err := resumeall.UpdateRecoveryClaim(d, claim.Token, func(cur *resumeall.RecoveryClaim) { cur.Stage, cur.Place = resumeall.RecoveryLaunching, place })
	if err != nil {
		return fail(resumeall.RecoveryFailed, "session #%d: cannot save the recovery claim: %v", n, err)
	}
	// Opening a thread makes nothing new, so a failed open gives the claim back.
	if err := harnessrt.OpenNativeURL(ctx, app.Path, url); err != nil {
		return fail(resumeall.RecoveryFailed, "session #%d: the Codex app did not open its thread: %v", n, err)
	}
	if err := harnessrt.QueueCodexThread(ctx, b.Home, claim.HarnessID, fmt.Sprintf("Run walkie resume %d with $walkie; this thread is session #%d again after a restart.", n, n)); err != nil {
		return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryPending, Claim: claim,
			Reason: fmt.Sprintf("the Codex app shows its thread, but codex queue failed: %v; run walkie resume %d in it", err, n)}
	}
	claim, err = resumeall.UpdateRecoveryClaim(d, claim.Token, func(cur *resumeall.RecoveryClaim) { cur.Stage, cur.Terminal = resumeall.RecoveryLaunched, url })
	if err != nil {
		return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryPending, Claim: claim, Reason: fmt.Sprintf("the thread was asked to resume, but cannot record it: %v", err)}
	}
	letGo()
	if why := r.waitBack(ctx, n, claim); why != "" {
		return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryPending, Claim: claim, Reason: fmt.Sprintf("%s in the Codex app thread %s; check it", why, claim.HarnessID)}
	}
	os.Remove(resumeall.RecoveryClaimPath(d))
	return resumeall.RecoveryResult{Session: n, State: resumeall.RecoveryRestored}
}
