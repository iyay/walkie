package resumeall

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// RecoveryToken is the shape of a claim's secret, so it is safe in a file and in argv.
var RecoveryToken = regexp.MustCompile(`^[0-9a-f]{32}$`)

// RecoveryClaim is the mark a recovery leaves on a session before it opens a terminal. The
// reopened harness proves itself against it, and sets Registered once it came up.
type RecoveryClaim struct {
	Session    int    `json:"session"`
	Harness    string `json:"harness"`
	HarnessID  string `json:"harness_id"`
	Token      string `json:"token"`
	Registered bool   `json:"registered,omitempty"`
	// Stage is how far the launch got: claimed, launching or launched (state.go). The
	// place, terminal and process stay saved until the harness registers, so a later run can
	// check that terminal instead of opening a second one.
	Stage    string                   `json:"stage"`
	Place    workspaces.TerminalPlace `json:"place,omitzero"`
	Terminal string                   `json:"terminal,omitempty"`
	PID      int                      `json:"pid,omitempty"`
	Start    int64                    `json:"start,omitempty"`
}

// EnvValue is what launcher.RecoveryEnv holds for this claim.
func (claim RecoveryClaim) EnvValue() string {
	return strconv.Itoa(claim.Session) + ":" + claim.Token
}

func RecoveryClaimPath(d string) string { return filepath.Join(d, "recover.json") }

// LoadRecoveryClaim reads the claim saved on a session. A file that cannot be read is an error,
// so a broken claim never counts as proof.
func LoadRecoveryClaim(d string) (RecoveryClaim, error) {
	data, err := os.ReadFile(RecoveryClaimPath(d))
	if err != nil {
		return RecoveryClaim{}, err
	}
	var claim RecoveryClaim
	if err := json.Unmarshal(data, &claim); err != nil {
		return RecoveryClaim{}, fmt.Errorf("%s is not readable: %v", RecoveryClaimPath(d), err)
	}
	return claim, nil
}

// SaveRecoveryClaim writes the claim whole, so a reader never sees half of one.
func SaveRecoveryClaim(d string, claim RecoveryClaim) error {
	data, err := json.Marshal(claim)
	if err != nil {
		return err
	}
	return ownership.WriteBinding(RecoveryClaimPath(d), string(data)+"\n")
}

// UpdateRecoveryClaim changes the claim saved on a session while holding its lock, so the
// harness that registers and the launch that records its terminal never write over each other.
// The change only applies to the claim with this token; any other claim is left as it is.
func UpdateRecoveryClaim(d, token string, change func(*RecoveryClaim)) (RecoveryClaim, error) {
	unlock, err := statedir.LockPathCtx(context.Background(), RecoveryClaimPath(d)+".lock", "a recovery claim")
	if err != nil {
		return RecoveryClaim{}, err
	}
	defer unlock()
	claim, err := LoadRecoveryClaim(d)
	if err != nil {
		return RecoveryClaim{}, err
	}
	if claim.Token != token {
		return RecoveryClaim{}, errors.New("the recovery claim was replaced")
	}
	change(&claim)
	return claim, SaveRecoveryClaim(d, claim)
}

// HasRecoveryClaim says whether a recovery holds session n. Such a session keeps its exact
// conversation, so nothing may move it to a new one. A claim that cannot be checked counts.
func HasRecoveryClaim(d string) bool {
	_, err := os.Stat(RecoveryClaimPath(d))
	return !errors.Is(err, os.ErrNotExist)
}

// NewRecoveryToken is a claim's secret: 16 random bytes in hex.
func NewRecoveryToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
