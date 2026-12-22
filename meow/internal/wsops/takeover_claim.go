// Package wsops holds the work on workspaces and sessions that touches many saved files at
// once: takeover claims, the sweep of stranded groups and the merge of workspace records.
package wsops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// A takeover claim is the proof that the daemon asked for one takeover of one session. The
// agent it launches shows the token to walkie start --takeover. The claim works once, for a
// short time, and only while the session still has the owner it had when the claim was made.
// A /new that opens a new agent saves one too, so the hooks can tell that agent has not taken
// the session yet.

// takeoverClaimLife is how long a claim stays good after the daemon made it.
const takeoverClaimLife = 10 * time.Minute

const takeoverClaimsDir = "takeover-claims"

// TakeoverEnv carries the claim's token to the agent walkie opens. WALKIE_LAUNCH cannot: other
// code reads that one as a worker's token.
const TakeoverEnv = "WALKIE_TAKEOVER"

// TakeoverClaim is one saved claim. Model and Effort are what the new agent was asked to start
// with; empty means the harness's own default. A /new claim leaves Harness, Terminal, Model and
// Effort empty, since only a takeover reads them.
type TakeoverClaim struct {
	Token     string    `json:"token"`
	Session   int       `json:"session"`
	HarnessID string    `json:"harness_id"`
	Harness   string    `json:"harness"`
	Terminal  string    `json:"terminal"`
	Model     string    `json:"model,omitempty"`
	Effort    string    `json:"effort,omitempty"`
	MadeAt    time.Time `json:"made_at"`
	Used      bool      `json:"used,omitempty"`
}

// takeoverClaimPath checks the token shape before it becomes part of a file name.
func takeoverClaimPath(state, token string) (string, error) {
	if !workspaces.LaunchTokenShape.MatchString(token) {
		return "", errors.New("a takeover token is 12 hex letters or digits")
	}
	return filepath.Join(state, takeoverClaimsDir, token+".json"), nil
}

// lockTakeoverClaims makes every use of a claim wait for the one before it, so two starts that
// hold the same token cannot both read it as unused.
func lockTakeoverClaims(state string) (func(), error) {
	if err := os.MkdirAll(filepath.Join(state, takeoverClaimsDir), 0o700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), workspaces.OrphanLockWait)
	defer cancel()
	return statedir.LockPathCtx(ctx, filepath.Join(state, takeoverClaimsDir, ".lock"), "the takeover claims")
}

// SaveTakeoverClaim takes no lock: the token is new, so nobody else can hold this file yet.
func SaveTakeoverClaim(state string, claim TakeoverClaim) error {
	path, err := takeoverClaimPath(state, claim.Token)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(claim)
	if err != nil {
		return err
	}
	return statedir.WriteFileSynced(path, data)
}

// goodTakeoverClaim reads the claim for token and changes nothing. A claim that is unknown,
// used, too old or for a session that has another owner now is refused with its own reason.
func goodTakeoverClaim(state, token string, now time.Time) (TakeoverClaim, error) {
	path, err := takeoverClaimPath(state, token)
	if err != nil {
		return TakeoverClaim{}, err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return TakeoverClaim{}, errors.New("no takeover claim has this token")
	}
	if err != nil {
		return TakeoverClaim{}, fmt.Errorf("cannot read the takeover claim: %w", err)
	}
	var claim TakeoverClaim
	if err := json.Unmarshal(data, &claim); err != nil {
		return TakeoverClaim{}, fmt.Errorf("cannot read the takeover claim: %w", err)
	}
	switch {
	case claim.Used:
		return TakeoverClaim{}, errors.New("this takeover claim was already used")
	case now.Sub(claim.MadeAt) > takeoverClaimLife:
		return TakeoverClaim{}, errors.New("this takeover claim expired; ask for the takeover again")
	case strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(state, claim.Session), "harness-id")) != claim.HarnessID:
		return TakeoverClaim{}, fmt.Errorf("session #%d belongs to another agent now", claim.Session)
	}
	return claim, nil
}

// TakeoverPending says whether a start could still use the claim for token. A spent claim says
// no even when the start failed after that, so the agent can tell the user what went wrong. It
// takes no lock, since a hook must not wait and a claim is saved in one step: a read never
// sees half of one.
func TakeoverPending(state, token string, now time.Time) bool {
	_, err := goodTakeoverClaim(state, token, now)
	return err == nil
}

// UseTakeoverClaim spends the claim for token. A claim that fails a check is refused with the
// reason and stays as it was.
func UseTakeoverClaim(state, token string, now time.Time) (TakeoverClaim, error) {
	// The token is checked before the lock, so a bad one makes no folder.
	path, err := takeoverClaimPath(state, token)
	if err != nil {
		return TakeoverClaim{}, err
	}
	unlock, err := lockTakeoverClaims(state)
	if err != nil {
		return TakeoverClaim{}, err
	}
	defer unlock()
	claim, err := goodTakeoverClaim(state, token, now)
	if err != nil {
		return TakeoverClaim{}, err
	}
	claim.Used = true
	out, err := json.Marshal(claim)
	if err != nil {
		return TakeoverClaim{}, err
	}
	if err := statedir.WriteFileSynced(path, out); err != nil {
		return TakeoverClaim{}, fmt.Errorf("cannot mark the takeover claim used: %w", err)
	}
	return claim, nil
}
