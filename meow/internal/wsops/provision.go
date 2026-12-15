package wsops

import (
	"context"
	"errors"
	"time"
)

// Stage* are the recorded stages of one workspace.
const (
	// StageCommunity means the community exists and its id is on record.
	StageCommunity = "community"
	// StageAnnouncement means one verified default subgroup is on record too.
	StageAnnouncement = "announcement"
)

// GroupFacts is what the daemon checks about a group before it trusts it. A title or a label
// never proves ownership; the parent and the default-subgroup mark do.
type GroupFacts struct {
	Name    string
	Parent  string
	Default bool
	// Topic is the group description.
	Topic string
	// Owner is the account that made the group, so walkie takes only the user's own groups.
	// OwnerPN is the same account as a phone number, for a group WhatsApp reports by LID.
	Owner, OwnerPN string
}

// GroupDirectory is the part of WhatsApp provisioning reads. It is separate from
// whatsapp.Service so an adapter without these calls reports that instead of pretending.
type GroupDirectory interface {
	SubGroups(ctx context.Context, community string) ([]string, error)
	GroupFacts(ctx context.Context, jid string) (GroupFacts, error)
}

// WorkerNow is the clock a worker deadline is judged by. A test replaces it.
var WorkerNow = time.Now

// SleepWorkerWait waits out a worker deadline and honors cancellation. A test replaces it so
// no test spends the delay.
var SleepWorkerWait = func(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// ErrGroupMoved says WhatsApp has the group in another community than the workspace's, so a
// start that took a parked group knows to give it back and make its own.
var ErrGroupMoved = errors.New("the group is in another community")
