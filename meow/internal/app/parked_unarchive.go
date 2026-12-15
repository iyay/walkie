package app

import (
	"context"
	"fmt"
	"os"
	"slices"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/parking"
	"walkie/internal/phonestart"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// parkedUnarchiveQuestion is the first line a parked group of a workspace community gets when
// a person takes it out of Archived. The launch message follows it, so they know how a session
// can start there.
const parkedUnarchiveQuestion = "This group is free. Archive it again to keep it for later."

// parkedUnarchiveNoWorkspace is the line any other parked group gets: no workspace owns its
// community, so no session can start there.
const parkedUnarchiveNoWorkspace = "This group is free, but it is in no community of a walkie workspace, so no session can start here. Archive it again to keep it for later."

// sessionArchivedLine is the line a running session's group gets when a person archives it.
// Archiving is an easy slip, so it ends nothing and says how to end the session for real.
const sessionArchivedLine = "This group is archived, but its session is still running. Reply close to end the session, or unarchive the group to keep going."

// onArchiveChange hears a chat archived or unarchived on the phone. A change from a full sync
// replays old state, so it is no hand action and gets nothing. The event handler must not
// wait, so the reading and the send run in the background.
func (s *server) onArchiveChange(chat string, archived, fullSync bool) {
	if fullSync {
		return
	}
	if archived {
		s.background(func() { s.answerSessionArchive(chat) })
		return
	}
	s.background(func() { s.answerUnarchive(chat) })
}

// answerSessionArchive tells a running session's group, archived on the phone, that its
// session goes on. It never touches the session, its folder, state/groups or the parked list.
// walkie archives a group itself only while a park dresses it, and a closing session has its
// stop mark, so neither of those is a hand action.
func (s *server) answerSessionArchive(chat string) {
	s.parkMu.Lock()
	dressing := s.parkDressing[chat]
	owned, err := parking.ParkedOrClaimed(s.dir)
	// A parked group the phone archived is in Archived now, so it owes no archive and the
	// retry pass must not call WhatsApp for it. It still gets no message.
	if err == nil && !dressing && owned[chat] {
		if err := setArchiveOwed(s.dir, chat, false); err != nil {
			fmt.Fprintf(os.Stderr, "walkie: archive %s: the archive mark is not cleared: %v\n", chat, err)
		}
	}
	s.parkMu.Unlock()
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: archive %s: nothing sent: %v\n", chat, err)
		return
	}
	// A parked or claimed group is no session group, even when a close cut short left a
	// folder that names it.
	if dressing || owned[chat] {
		return
	}
	now := time.Now()
	id := s.wa.NewID()
	s.mu.Lock()
	st := delivery.ReadSessions(s.dir, now)
	n := st.Group[chat]
	d := statedir.SessionDir(s.dir, n)
	// Only a running session can be closed, and close is refused in an Announcement, so
	// anywhere else the line would point at a word that does nothing.
	if n == 0 || !slices.Contains(st.Live, n) || st.Announcement[chat] != 0 {
		s.mu.Unlock()
		return
	}
	// WhatsApp sends back an echo of the line. With its id listed for the session, the echo
	// is known as walkie's own and never reaches the agent as an order.
	if err := delivery.RegisterSent(d, id); err != nil {
		s.mu.Unlock()
		fmt.Fprintf(os.Stderr, "walkie: archive %s: cannot register message: %v\n", chat, err)
		return
	}
	ok, why := s.takeSlot(now, chat)
	s.mu.Unlock()
	if !ok {
		fmt.Fprintf(os.Stderr, "walkie: archive %s: no slot for the archive line (%s), so it is skipped\n", chat, why)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	if _, err := s.wa.SendTextID(ctx, chat, sessionArchivedLine, id); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: archive %s: the line was not sent: %v\n", chat, err)
	}
}

// answerUnarchive sends one line into a free parked group a person took out of Archived. A
// group a start has claimed is about to become a session, so it gets nothing. A group that is
// neither claimed nor parked is a session's: its owed unarchive is dropped, with no line. Which
// line is read from the community the parked entry records; WhatsApp is not asked.
func (s *server) answerUnarchive(chat string) {
	s.parkMu.Lock()
	defer s.parkMu.Unlock()
	skip := func(err error) { fmt.Fprintf(os.Stderr, "walkie: unarchive %s: nothing sent: %v\n", chat, err) }
	// A crash can leave a claimed group in the list too, so the claims are read first.
	claimed, err := parking.HasClaim(s.dir, chat)
	if err != nil {
		skip(err)
		return
	}
	if claimed {
		return
	}
	list, err := parking.LoadParked(s.dir)
	if err != nil {
		skip(err)
		return
	}
	at := slices.IndexFunc(list, func(g workspaces.ParkedGroup) bool { return g.ID == chat })
	if at < 0 {
		// A person took a session's group out of Archived, which is what an owed unarchive
		// was for. A failed drop only leaves the id for the retry pass, which then finds
		// the group unarchived and calls WhatsApp once.
		if err := parking.DropUnarchiveOwed(s.dir, chat); err != nil {
			skip(err)
		}
		return
	}
	// An empty community is no community. A workspace that has no community yet must not
	// make it look like one.
	owned := false
	community := list[at].Community
	if community != "" {
		if owned, err = isWorkspaceCommunity(s.dir, community); err != nil {
			skip(err)
			return
		}
	}
	text := parkedUnarchiveNoWorkspace
	if w, ok := chatgroups.WorkspaceOfCommunity(s.dir, community); owned && ok {
		// A bare /start gets the launch message, so the note asks for a session the same way
		// every other place does.
		_, _, message, _ := phonestart.StartChoice(s.dir, w, []string{"/start"})
		text = parkedUnarchiveQuestion + "\n\n" + message
	}
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	if err := s.sendParked(ctx, chat, parking.ParkedUnarchiveKind, text); err != nil {
		skip(err)
	}
}
