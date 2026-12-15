package statedir

import "strings"

// RoleFile is the session file naming the role a managed launch started it for.
const RoleFile = "role"

// NoDispatcher is the dispatcher choice that means no dispatcher at all. It is a word, not a
// harness, so it is kept exactly as written in the install file and in a workspace record.
const NoDispatcher = "none"

// IsDispatcherRole says whether a session was launched as a dispatcher.
func IsDispatcherRole(dir string) bool {
	return SessionRole(dir) == "dispatcher"
}

// CanonicalRole keeps old sessions usable without writing during a read.
func CanonicalRole(role string) string {
	role = strings.TrimSpace(role)
	if role == "coordinator" {
		return "dispatcher"
	}
	return role
}

func SessionRole(dir string) string { return CanonicalRole(SessionFile(dir, RoleFile)) }
