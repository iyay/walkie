package resumeall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// A recovery claims a session before it opens any terminal, and every run reads that claim
// first. One harness conversation can be named by more than one session record, so the claim
// is decided under a lock kept per conversation, not per session: two runs, or two records,
// can never both launch it.

// RecoveryChecks are the facts recovery may never guess. Owner says whether session n's
// harness runs; Terminal says whether the terminal a claim launched still runs. AfterRead is
// a test seam that runs between the first owner read and the lock.
type RecoveryChecks struct {
	Owner     func(n int) harnessrt.OwnerLive
	Terminal  func(ctx context.Context, claim RecoveryClaim) harnessrt.OwnerLive
	AfterRead func()
}

// recoveryConversation is the conversation a session names: harness, id, and the scope the id
// is unique in. A Codex thread id is only unique inside its Codex home.
type recoveryConversation struct {
	harness, id, scope string
}

func (conv recoveryConversation) key() string {
	sum := sha256.Sum256([]byte(conv.harness + "\x00" + conv.id + "\x00" + conv.scope))
	return hex.EncodeToString(sum[:8])
}

// conversationOf reads the conversation session n names, and refuses one walkie cannot resume
// exactly or whose id has a shape that could reach outside its own files.
func conversationOf(c *clienv.Env, n int) (recoveryConversation, error) {
	d := c.SessionDir(n)
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		return recoveryConversation{}, fmt.Errorf("session #%d has no record", n)
	}
	conv := recoveryConversation{harness: strings.TrimSpace(statedir.SessionFile(d, "harness")), id: strings.TrimSpace(statedir.SessionFile(d, "harness-id"))}
	resume, ok := harnesskit.RecoveryResume[conv.harness]
	if !ok {
		return recoveryConversation{}, fmt.Errorf("walkie cannot resume a %q conversation exactly", conv.harness)
	}
	if !resume.ID.MatchString(conv.id) {
		return recoveryConversation{}, errors.New("it has no usable conversation id")
	}
	if conv.harness == "Codex" {
		conv.scope = strings.TrimSpace(statedir.SessionFile(d, "codex-home"))
	}
	return conv, nil
}

// conversationRecords lists every session that names conv, lowest number first.
func conversationRecords(c *clienv.Env, conv recoveryConversation) []int {
	var found []int
	for m := 1; m <= statedir.MaxSession; m++ {
		if got, err := conversationOf(c, m); err == nil && got == conv {
			found = append(found, m)
		}
	}
	return found
}

// lockRecovery takes the lock of one conversation, so its claim is decided by one run at a time.
func lockRecovery(ctx context.Context, state, key string) (func(), error) {
	dir := filepath.Join(state, "recovery")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("cannot make the recovery folder: %w", err)
	}
	return statedir.LockPathCtx(ctx, filepath.Join(dir, key+".lock"), "recovery "+key)
}

// ClaimSessionRecovery decides whether session n may be launched, and saves its claim when it
// may. A saved claim is reconciled first. With no claim, a live owner of the conversation wins,
// then the lowest session number, and only once every owner is proved gone.
//
// A launchable answer keeps the conversation's lock: the caller saves the launching stage, or
// decides not to launch, and only then calls release. So a second run can never read a claim
// that is about to launch as one that never will. Every other answer has already let go.
func ClaimSessionRecovery(ctx context.Context, state string, n int, checks RecoveryChecks) (RecoveryResult, func()) {
	c := &clienv.Env{Dir: state}
	conv, err := conversationOf(c, n)
	if err != nil {
		return RecoveryResult{Session: n, State: RecoveryFailed, Reason: err.Error()}, func() {}
	}
	// A live or unknown owner with no claim needs no lock: nothing will be launched for it.
	first := checks.Owner(n)
	if checks.AfterRead != nil {
		checks.AfterRead()
	}
	if _, err := os.Stat(RecoveryClaimPath(c.SessionDir(n))); errors.Is(err, os.ErrNotExist) && first != harnessrt.OwnerGone {
		return ownerResult(n, first), func() {}
	}
	unlock, err := lockRecovery(ctx, state, conv.key())
	if err != nil {
		return RecoveryResult{Session: n, State: RecoveryPending, Reason: err.Error()}, func() {}
	}
	res := claimLocked(c, ctx, n, conv, checks)
	if res.State != RecoveryLaunchable {
		unlock()
		return res, func() {}
	}
	return res, unlock
}

// ownerResult is the answer for a session whose own owner is alive or unknown.
func ownerResult(n int, owner harnessrt.OwnerLive) RecoveryResult {
	if owner == harnessrt.OwnerAlive {
		return RecoveryResult{Session: n, State: RecoveryRunning, Reason: "its harness still runs"}
	}
	return RecoveryResult{Session: n, State: RecoveryPending, Reason: "nobody can tell whether its harness stopped"}
}

// claimLocked is the claim decision, made under the conversation's lock. Every record and
// owner is read again here, since another run may have claimed it since the first read.
func claimLocked(c *clienv.Env, ctx context.Context, n int, conv recoveryConversation, checks RecoveryChecks) RecoveryResult {
	fail := func(format string, args ...any) RecoveryResult {
		return RecoveryResult{Session: n, State: RecoveryFailed, Reason: fmt.Sprintf(format, args...)}
	}
	records := conversationRecords(c, conv)
	// A claim on any record of the conversation decides first. One that cannot be read or
	// names something else is never written over.
	for _, m := range records {
		claim, err := LoadRecoveryClaim(c.SessionDir(m))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fail("cannot read the recovery claim of session %d: %v", m, err)
		}
		if claim.Session != m || claim.Harness != conv.harness || claim.HarnessID != conv.id || !RecoveryToken.MatchString(claim.Token) {
			return fail("session %d holds a recovery claim for another conversation", m)
		}
		if m != n {
			return fail("conversation already claimed by session %d", m)
		}
		return reconcileSessionRecovery(c, ctx, n, claim, checks)
	}
	owners := make(map[int]harnessrt.OwnerLive, len(records))
	for _, m := range records {
		owners[m] = checks.Owner(m)
		if owners[m] == harnessrt.OwnerAlive {
			if m == n {
				return ownerResult(n, harnessrt.OwnerAlive)
			}
			return fail("conversation already claimed by session %d", m)
		}
	}
	for _, m := range records {
		if owners[m] == harnessrt.OwnerUnknown {
			if m == n {
				return ownerResult(n, harnessrt.OwnerUnknown)
			}
			return RecoveryResult{Session: n, State: RecoveryPending, Reason: fmt.Sprintf("nobody can tell whether session %d still runs this conversation", m)}
		}
	}
	if len(records) > 0 && records[0] != n {
		return fail("conversation already claimed by session %d", records[0])
	}
	token, err := NewRecoveryToken()
	if err != nil {
		return fail("cannot make a recovery claim: %v", err)
	}
	claim := RecoveryClaim{Session: n, Harness: conv.harness, HarnessID: conv.id, Token: token, Stage: RecoveryClaimed}
	if err := SaveRecoveryClaim(c.SessionDir(n), claim); err != nil {
		return fail("cannot save the recovery claim: %v", err)
	}
	return RecoveryResult{Session: n, State: RecoveryLaunchable, Claim: claim}
}

// reconcileSessionRecovery settles a claim an earlier run left, under the conversation's lock.
// It launches again only when the old terminal is proved gone and no harness owns the
// conversation; every other doubt keeps the claim pending and names what to check.
func reconcileSessionRecovery(c *clienv.Env, ctx context.Context, n int, claim RecoveryClaim, checks RecoveryChecks) RecoveryResult {
	pending := func(format string, args ...any) RecoveryResult {
		return RecoveryResult{Session: n, State: RecoveryPending, Reason: fmt.Sprintf(format, args...), Claim: claim}
	}
	owner := checks.Owner(n)
	if owner == harnessrt.OwnerAlive {
		reason := "its harness still runs"
		if claim.Registered {
			reason = "its harness came back on the saved conversation"
		}
		return RecoveryResult{Session: n, State: RecoveryRunning, Reason: reason, Claim: claim}
	}
	switch claim.Stage {
	case RecoveryClaimed:
		// Nothing was started for this claim, so only the owner decides.
		if owner == harnessrt.OwnerUnknown {
			return pending("nobody can tell whether its harness stopped")
		}
		return RecoveryResult{Session: n, State: RecoveryLaunchable, Claim: claim}
	case RecoveryLaunching:
		return pending("a launch may have started in %s %s; check it before trying again", claim.Place.Backend, claim.Place.Container)
	case RecoveryLaunched:
	default:
		return RecoveryResult{Session: n, State: RecoveryFailed, Reason: fmt.Sprintf("its recovery claim has an unknown stage %q", claim.Stage)}
	}
	terminal := harnessrt.OwnerUnknown
	if checks.Terminal != nil {
		terminal = checks.Terminal(ctx, claim)
	}
	if terminal != harnessrt.OwnerGone {
		return pending("waiting for the harness in %s terminal %s; check it", claim.Place.Backend, claim.Terminal)
	}
	if owner == harnessrt.OwnerUnknown {
		return pending("%s terminal %s is gone, but nobody can tell whether its harness stopped", claim.Place.Backend, claim.Terminal)
	}
	// The terminal and the harness are both proved gone, so the claim starts over.
	fresh := RecoveryClaim{Session: claim.Session, Harness: claim.Harness, HarnessID: claim.HarnessID, Token: claim.Token, Stage: RecoveryClaimed}
	if err := SaveRecoveryClaim(c.SessionDir(n), fresh); err != nil {
		return pending("cannot reset the recovery claim: %v", err)
	}
	return RecoveryResult{Session: n, State: RecoveryLaunchable, Claim: fresh}
}
