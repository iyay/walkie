package cmdline

import (
	"walkie/internal/statedir"
	"walkie/internal/wsops"
)

// A dispatcher is a role on a session, not a special group. Closing it detaches the binding
// and leaves the Announcement group and its community exactly where they are; replacing its
// harness happens only after the old owner is resolved, so two live dispatchers never share
// one Announcement.

// DetachDispatcher clears the binding a closing dispatcher held, and keeps its group.
func DetachDispatcher(state string, n int) error {
	return wsops.DetachDispatcherAt(state, n, statedir.SessionDir(state, n))
}
