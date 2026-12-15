package resumeall

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/launcher"
	"walkie/internal/statedir"
)

// RecoveryFor is the session a recovery reopened for this caller, or zero. It is proved three
// ways: the claim in the caller's environment, the claim saved on the session, and the
// session's own harness and conversation id. harnesses lists who may ask.
func RecoveryFor(c *clienv.Env, harnessID string, harnesses ...string) (int, RecoveryClaim) {
	num, token, _ := strings.Cut(os.Getenv(launcher.RecoveryEnv), ":")
	n, err := strconv.Atoi(num)
	if err != nil || n < 1 || n > statedir.MaxSession || !RecoveryToken.MatchString(token) || harnessID == "" {
		return 0, RecoveryClaim{}
	}
	d := c.SessionDir(n)
	claim, err := LoadRecoveryClaim(d)
	if err != nil || claim.Session != n || claim.Token != token || claim.HarnessID != harnessID {
		return 0, RecoveryClaim{}
	}
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if harness != claim.Harness || strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != harnessID {
		return 0, RecoveryClaim{}
	}
	for _, name := range harnesses {
		if name == harness {
			return n, claim
		}
	}
	return 0, RecoveryClaim{}
}

// RegisterRecovery records on the claim that its harness came up. A failed write leaves the
// recovery pending, which only makes the next resume all look again.
func RegisterRecovery(c *clienv.Env, n int, claim RecoveryClaim) {
	if claim.Registered {
		return
	}
	if _, err := UpdateRecoveryClaim(c.SessionDir(n), claim.Token, func(cur *RecoveryClaim) { cur.Registered = true }); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: session #%d: cannot record the recovery: %v\n", n, err)
	}
}
