package wsops

import (
	"context"
	"sync"

	"walkie/internal/daemonapi"
	"walkie/internal/whatsapp"
)

// afterConnectMu lets one repair pass run at a time, so a quick reconnect never starts a second
// pass over files the first one is still moving.
var afterConnectMu sync.Mutex

// AfterConnect repairs saved records once WhatsApp is connected, since only then can the
// joined groups be read: records of one folder merge, then records of gone groups drop. It
// runs on every connect and changes nothing when nothing is stale.
// A failed read is passed on as no list, so the merge does not trust it.
func AfterConnect(wa whatsapp.Service, dir string) {
	afterConnectMu.Lock()
	defer afterConnectMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	joined, err := JoinedGroups(ctx, wa)
	if err != nil {
		joined = nil
	}
	MergeWorkspaces(dir, joined)
	DropGoneGroups(ctx, wa, dir)
}
