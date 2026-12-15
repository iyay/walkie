package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/parking"
	"walkie/internal/workspaces"
)

// parkedNote tells a person who opens a parked group what it is, asks them to keep it, and
// lists every way to use it again, so nobody has to guess.
const parkedNote = "This group is free. walkie keeps it for the next session, so please do not delete it or leave it.\n\n" +
	"To use it again, pick one:\n" +
	"1. Type `/start` in the community Announcement.\n" +
	"2. Type `/start` here.\n" +
	"3. Unarchive this group, then follow the message walkie sends.\n\n" +
	"From a terminal, `walkie up` takes a free group by itself."

// parkedNoteFor is the note for a group parked in a community. When a workspace owns that
// community, the first sentence names it, so a person about to type /start there knows which
// project the session is for. Otherwise the note stays as it was, so it never names a wrong one.
func parkedNoteFor(dir, community string) string {
	// A workspace record with no community would match an empty one, so an empty one stops here.
	if community == "" {
		return parkedNote
	}
	w, ok := chatgroups.WorkspaceOfCommunity(dir, community)
	if !ok || w.Name == "" {
		return parkedNote
	}
	return strings.Replace(parkedNote, "This group is free.", "This group is free for the `"+w.Name+"` workspace.", 1)
}

var errParkedNoSlot = errors.New("no send slot is free")

// sendParked is the only way a message reaches a parked group. Every other send path
// refuses a group that is not in state/groups, and a parked group is not there. The caller
// holds parkMu. The message goes straight out: one that cannot go now is not kept for later.
func (s *server) sendParked(ctx context.Context, to string, kind parking.ParkedKind, text string) error {
	if kind < parking.ParkedNoteKind || kind > parking.ParkedStartKind {
		return fmt.Errorf("a parked group gets no message of kind %d", kind)
	}
	if !s.parkDressing[to] {
		parked, err := parking.HasParked(s.dir, to)
		if err != nil {
			return err
		}
		if !parked {
			return errors.New("the group is not parked")
		}
	}
	id := s.wa.NewID()
	s.mu.Lock()
	// WhatsApp sends back an echo of this message. While a close parks the group, the closing
	// session still names it, so its id is listed for that session first. Otherwise the echo
	// would reach the session as an order and the paused notice would go into the chat.
	if n := delivery.SessionOfChat(delivery.ReadSessions(s.dir, time.Now()), to); n != 0 {
		if err := delivery.RegisterSent(filepath.Join(s.dir, "sessions", strconv.Itoa(n)), id); err != nil {
			s.mu.Unlock()
			return fmt.Errorf("cannot register message: %w", err)
		}
	}
	// The limiter is used straight, not through takeSlot, since the near-limit warning that
	// takeSlot may add would queue a message into this parked group.
	ok, why := s.limit.Allow(time.Now(), to)
	s.mu.Unlock()
	if !ok {
		fmt.Fprintf(os.Stderr, "walkie: parked group %s: no slot for a message (%s), so it is skipped\n", to, why)
		return errParkedNoSlot
	}
	_, err := s.wa.SendTextID(ctx, to, text, id)
	return err
}

// dressParked turns a group into a parked group: no pin, an empty chat with only the note,
// the dim W as its photo, the free name and an archived chat. The caller holds parkMu. A step that fails is
// logged and the rest still run; the answer lists the steps that failed and says whether the
// archive was one of them, so the entry can record that its archive is still owed. An empty
// pin skips the unpin. The community picks the workspace the note names.
func (s *server) dressParked(ctx context.Context, to, pin, why, community string, k int) (failed []string, archiveOwed bool) {
	if s.parkDressing == nil {
		s.parkDressing = map[string]bool{}
	}
	s.parkDressing[to] = true
	defer delete(s.parkDressing, to)
	soft := func(step string, err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "walkie: park %s: %s failed: %v\n", to, step, err)
			failed = append(failed, step+" failed: "+brief.Line(err.Error()))
		}
	}
	if pin != "" {
		soft("unpin", s.wa.UnpinMessage(ctx, to, pin, s.wa.NewID()))
	}
	soft("clear", s.withApp(ctx, func() error { return s.wa.ClearChat(ctx, to) }))
	note := parkedNoteFor(s.dir, community)
	if why != "" {
		note = why + "\n\n" + note
	}
	soft("note", s.sendParked(ctx, to, parking.ParkedNoteKind, note))
	_, photoErr := s.wa.SetGroupPhoto(ctx, to, chatgroups.FreePicture())
	soft("photo", photoErr)
	soft("rename", s.wa.Rename(ctx, to, parkedGroupName(k)))
	archiveErr := s.withApp(ctx, func() error { return s.wa.Archive(ctx, to) })
	soft("archive", archiveErr)
	return failed, archiveErr != nil
}

// archiveOwedParked archives again each free parked group whose archive failed when it was
// dressed, so one failed call never leaves a free group in the chat list for good. A claimed
// group belongs to a start, which unarchives it on purpose, so it is left alone. A group that
// owes nothing is never archived again: a person may have unarchived it by hand. The mark
// goes only when WhatsApp took the archive. The pass sends no message, so it takes no slot.
func (s *server) archiveOwedParked(ctx context.Context) {
	s.parkMu.Lock()
	defer s.parkMu.Unlock()
	owed, err := owedArchives(s.dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: archive retry: %v\n", err)
		return
	}
	var failed []string
	for _, id := range owed {
		err := s.withApp(ctx, func() error { return s.wa.Archive(ctx, id) })
		if err == nil {
			err = setArchiveOwed(s.dir, id, false)
		}
		if err != nil {
			failed = append(failed, id+": "+brief.Line(err.Error()))
		}
	}
	// One line for the whole pass, so a WhatsApp that keeps refusing does not fill the log.
	if len(failed) > 0 {
		fmt.Fprintf(os.Stderr, "walkie: archive retry: still owed, tried again later: %s\n", strings.Join(failed, "; "))
	}
}

// owedArchives is every free parked group that still owes its archive. A crash can leave a
// claimed group in the list too, so the claims are read as well.
func owedArchives(dir string) ([]string, error) {
	list, err := parking.LoadParked(dir)
	if err != nil {
		return nil, err
	}
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, g := range list {
		if g.ArchiveOwed && !slices.ContainsFunc(claims, func(c workspaces.ParkedClaim) bool { return c.ID == g.ID }) {
			ids = append(ids, g.ID)
		}
	}
	return ids, nil
}

// setArchiveOwed writes whether id still owes its archive into its parked entry and its claim,
// where they are. A group in neither is fine: there is nothing to mark. A file that already
// says so is not written again.
func setArchiveOwed(dir, id string, owed bool) error {
	unlock, err := parking.LockParked(dir)
	if err != nil {
		return err
	}
	defer unlock()
	list, err := parking.LoadParked(dir)
	if err != nil {
		return err
	}
	if at := slices.IndexFunc(list, func(g workspaces.ParkedGroup) bool { return g.ID == id }); at >= 0 && list[at].ArchiveOwed != owed {
		next := slices.Clone(list)
		next[at].ArchiveOwed = owed
		if err := parking.SaveParked(dir, next); err != nil {
			return err
		}
	}
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return err
	}
	if at := slices.IndexFunc(claims, func(c workspaces.ParkedClaim) bool { return c.ID == id }); at >= 0 && claims[at].ArchiveOwed != owed {
		next := slices.Clone(claims)
		next[at].ArchiveOwed = owed
		return parking.SaveClaims(dir, next)
	}
	return nil
}
