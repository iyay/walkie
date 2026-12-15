package clienv

// GroupEnd is what a close does with the session's group. Every caller must name one, so a
// new caller cannot slip onto the wrong path by default.
type GroupEnd int

const (
	// ParkGroup keeps the group for a later session: cleared, renamed, unlinked and archived.
	ParkGroup GroupEnd = iota + 1
	// LeaveGroup leaves the group and deletes its chat, as every close did before parking.
	LeaveGroup
	// GroupGone is for a group WhatsApp no longer has. There is nothing to leave or park, so
	// the close only stops the watcher and forgets the session.
	GroupGone
)
