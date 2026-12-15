package chatgroups

import "testing"

// Every NOT CREATED line the daemon sends from createGroup is a refusal of the guard, except the
// one for a request that ended before the call: that one leaves the guard clear.
func TestGuardRefusedFollowsTheDaemonLines(t *testing.T) {
	for why, want := range map[string]bool{
		"NOT CREATED: group creation attempt a1 is unresolved; resolve it with walkie group-create":     true,
		"NOT CREATED: rate limited, and the guard could not be saved: disk full":                        true,
		"NOT CREATED: WhatsApp rate-limited group creation until 2026-11-03T04:08:15Z; do not retry":    true,
		"NOT CREATED: the outcome is unknown (timeout); resolve it with walkie group-create resolve a1": true,
		RequestEndedBeforeCall:                                 false,
		"workspace ws_ab12cd34ef56ab78: no Announcement found": false,
	} {
		if got := GuardRefused(why); got != want {
			t.Errorf("GuardRefused(%q) = %v, want %v", why, got, want)
		}
	}
}
