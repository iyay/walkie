package resumeall

// RecoveryOutcome is what a claim decided for one session.
type RecoveryOutcome string

const (
	RecoveryRunning    RecoveryOutcome = "already running"
	RecoveryLaunchable RecoveryOutcome = "launchable"
	RecoveryPending    RecoveryOutcome = "pending"
	RecoveryFailed     RecoveryOutcome = "failed"
)

// The stages of a claim. claimed means nothing was started yet. launching is saved right before
// the terminal opens, so a crash there reads as "a harness may run". launched holds the
// terminal walkie opened.
const (
	RecoveryClaimed   = "claimed"
	RecoveryLaunching = "launching"
	RecoveryLaunched  = "launched"
)

// RecoveryResult is the answer for one session. Claim is set when a claim is saved on it.
type RecoveryResult struct {
	Session int
	State   RecoveryOutcome
	Reason  string
	Claim   RecoveryClaim
}

// RecoveryRestored is a session whose harness and watcher are both back.
const RecoveryRestored RecoveryOutcome = "restored"
