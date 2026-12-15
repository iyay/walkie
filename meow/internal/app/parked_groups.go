package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/lifecycle"
	"walkie/internal/outbound"
	"walkie/internal/parking"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// parkedGroupName is the name a parked group gets, so the phone shows it is free.
func parkedGroupName(k int) string { return fmt.Sprintf("walkie free %d", k) }

// freeParkedNumber is the lowest number no parked group and no claim uses. A list or a claims
// file that cannot be read hands out none, so the close knows to leave the group before it
// renames anything.
func freeParkedNumber(dir string) (int, error) {
	list, err := parking.LoadParked(dir)
	if err != nil {
		return 0, err
	}
	// A claimed group may come back when its start fails, so it keeps its number while
	// it is away.
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return 0, err
	}
	used := make(map[int]bool, len(list)+len(claims))
	for _, g := range list {
		used[g.Number] = true
	}
	for _, c := range claims {
		used[c.Number] = true
	}
	k := 1
	for used[k] {
		k++
	}
	return k, nil
}

// addParked writes g to the parked list. It refuses a bad entry, an id already there, a
// number already used, and leaves the file as it was.
func addParked(dir string, g workspaces.ParkedGroup) error {
	unlock, err := parking.LockParked(dir)
	if err != nil {
		return err
	}
	defer unlock()
	list, err := parking.LoadParked(dir)
	if err != nil {
		return err
	}
	if err := parking.CheckParked(list, g); err != nil {
		return err
	}
	return parking.SaveParked(dir, append(append([]workspaces.ParkedGroup(nil), list...), g))
}

// removeParked drops id from the parked list. An id that is not there is fine, so a retry
// after a cut-short run does no harm.
func removeParked(dir, id string) error {
	unlock, err := parking.LockParked(dir)
	if err != nil {
		return err
	}
	defer unlock()
	list, err := parking.LoadParked(dir)
	if err != nil {
		return err
	}
	kept := make([]workspaces.ParkedGroup, 0, len(list))
	for _, g := range list {
		if g.ID != id {
			kept = append(kept, g)
		}
	}
	if len(kept) == len(list) {
		return nil
	}
	return parking.SaveParked(dir, kept)
}

// claimStaleAfter is how long a start may hold a claim. A start binds its group within
// seconds, so a claim this old belongs to a start that died.
const claimStaleAfter = 10 * time.Minute

// returnStaleClaims runs when the daemon starts. It gives back the groups of starts that died
// before they bound them, so a group is never stuck between the parked list and a session.
// A group some session or pending record names belongs there now, so only its claim goes.
func (s *server) returnStaleClaims(ctx context.Context) {
	claims, err := workspaces.LoadClaims(s.dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: stale claims: %v\n", err)
		return
	}
	named := wsops.SessionGroups(s.dir)
	// A /start group's pending record holds it until its agent binds, however long that takes.
	// Records nobody can read cannot say which group is free, so nothing goes back.
	pending, err := whatsapp.PendingGroupIDs(s.dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: stale claims: %v\n", err)
		return
	}
	now := parking.ClaimClock()
	for _, c := range claims {
		if now.Sub(c.Claimed) < claimStaleAfter {
			continue
		}
		if named[c.ID] || pending[c.ID] {
			if err := parking.DropClaim(s.dir, c.ID); err != nil {
				fmt.Fprintf(os.Stderr, "walkie: stale claim %s: %v\n", c.ID, err)
			}
			continue
		}
		// A group that cannot be given back keeps its claim, so the next daemon start tries again.
		if err := s.giveBack(ctx, c.ID); err != nil {
			fmt.Fprintf(os.Stderr, "walkie: stale claim %s: %v\n", c.ID, err)
		}
	}
}

// clearLeftMark takes id out of state/left-groups. A group handed to a start is joined, so a
// mark an older start wrote is wrong, and it would make the next close leave the group.
func (s *server) clearLeftMark(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	left, err := clienv.LeftGroups(s.dir)
	if err != nil {
		return fmt.Errorf("cannot read state/left-groups: %w", err)
	}
	if !left[id] {
		return nil
	}
	kept := maps.Clone(left)
	delete(kept, id)
	if err := clienv.SaveLeftGroups(s.dir, kept); err != nil {
		return fmt.Errorf("cannot save state/left-groups: %w", err)
	}
	return nil
}

// claimOldestParked moves the group of the given community that was parked first into the
// claims. An empty community means a group in no community. The claim is written before the
// list, so a crash between the two leaves the group in both and never in neither. It reports
// false when no parked group of that community is free.
func claimOldestParked(dir string, now time.Time, community string) (workspaces.ParkedClaim, bool, error) {
	unlock, err := parking.LockParked(dir)
	if err != nil {
		return workspaces.ParkedClaim{}, false, err
	}
	defer unlock()
	list, err := parking.LoadParked(dir)
	if err != nil {
		return workspaces.ParkedClaim{}, false, err
	}
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return workspaces.ParkedClaim{}, false, err
	}
	// A crash after the claim was written leaves the group in the list too. It belongs to
	// that claim, so it is not handed out again.
	claimed := make(map[string]bool, len(claims))
	for _, c := range claims {
		claimed[c.ID] = true
	}
	// A close cut short after the park leaves its session folder, which still names the group
	// and may still close it. Such a group is not free until that folder is gone.
	held, err := wsops.HeldGroups(dir)
	if err != nil {
		return workspaces.ParkedClaim{}, false, err
	}
	oldest := -1
	for i, g := range list {
		if g.Community == community && !claimed[g.ID] && !held[g.ID] && (oldest < 0 || g.Parked.Before(list[oldest].Parked)) {
			oldest = i
		}
	}
	if oldest < 0 {
		return workspaces.ParkedClaim{}, false, nil
	}
	claim, err := parking.MoveToClaims(dir, list, claims, oldest, now)
	if err != nil {
		return workspaces.ParkedClaim{}, false, err
	}
	return claim, true, nil
}

// returnClaim puts a claimed group back in the parked list with the number and park time it
// had. The list is written before the claim goes, so a crash never loses the group.
func returnClaim(dir, id string) error {
	unlock, err := parking.LockParked(dir)
	if err != nil {
		return err
	}
	defer unlock()
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(claims, func(c workspaces.ParkedClaim) bool { return c.ID == id })
	if at < 0 {
		return nil
	}
	list, err := parking.LoadParked(dir)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(list, func(g workspaces.ParkedGroup) bool { return g.ID == id }) {
		if err := parking.SaveParked(dir, append(slices.Clone(list), claims[at].ParkedGroup)); err != nil {
			return err
		}
	}
	return parking.SaveClaims(dir, slices.Delete(slices.Clone(claims), at, at+1))
}

// takeParked hands a start the oldest parked group of the community it wants. A workspace
// start wants its workspace's community; a start with no workspace wants the shared community
// of state/groups, or a group in no community when none is saved. It runs refresh, drop,
// claim and dress, in that order, and sends no link. An empty id with OK means no parked
// group could be used and a create may follow.
func (s *server) takeParked(ctx context.Context, workspaceID string) daemonapi.Response {
	s.parkMu.Lock()
	defer s.parkMu.Unlock()
	none := func(why string) daemonapi.Response { return daemonapi.Response{OK: true, Status: "none: " + why} }
	s.mu.Lock()
	_, shared, err := clienv.GroupsIn(s.dir)
	s.mu.Unlock()
	if err != nil {
		return none("cannot read state/groups: " + brief.Line(err.Error()))
	}
	want := shared
	if workspaceID != "" {
		w, err := workspaces.LoadIn(s.dir, workspaceID)
		if err != nil {
			return daemonapi.Fail("no such workspace: " + brief.Line(err.Error()))
		}
		if w.Community == "" {
			return none("workspace " + w.ID + " has no community yet")
		}
		want = w.Community
	}
	// A person can move a group on the phone, so WhatsApp is asked where each one is now.
	if err := wsops.RefreshParked(ctx, s.wa, s.dir); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: take a parked group: %v\n", err)
		return none(brief.Line(err.Error()))
	}
	if err := dropUnusableParked(s.dir, shared); err != nil {
		// A list nobody can read must not stop every start. The create budget still guards
		// the create that follows.
		fmt.Fprintf(os.Stderr, "walkie: take a parked group: %v\n", err)
		return none(brief.Line(err.Error()))
	}
	claim, ok, err := claimOldestParked(s.dir, parking.ClaimClock(), want)
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: take a parked group: %v\n", err)
		return none(brief.Line(err.Error()))
	}
	if !ok {
		return none("no parked group of this community is free")
	}
	return s.readyTaken(ctx, claim.ID)
}

// readyTaken gets a group a start just claimed ready for its session: no left mark, no old id
// waiting for prune, out of Archived and with an empty chat. The caller holds parkMu. When the
// left mark cannot go, the group goes back to the list and the answer holds no id.
func (s *server) readyTaken(ctx context.Context, to string) daemonapi.Response {
	none := func(why string) daemonapi.Response { return daemonapi.Response{OK: true, Status: "none: " + why} }
	// A group still marked left would be left at its next close with nobody told. So when the
	// mark cannot go, the group goes back to the list untouched and a create may follow.
	if err := s.clearLeftMark(to); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: take %s: %v\n", to, err)
		// A claim that cannot go back now is given back by the stale pass at a later start.
		if err := returnClaim(s.dir, to); err != nil {
			fmt.Fprintf(os.Stderr, "walkie: take %s: give back: %v\n", to, err)
		}
		return none(brief.Line(err.Error()))
	}
	soft := func(step string, err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "walkie: take %s: %s failed: %v\n", to, step, err)
		}
	}
	// The group is live again, so an old id a cut-short close left in orphan-groups must not
	// send prune after it. A failed write is caught later too: prune never leaves a group a
	// claim, a session or a pending record names.
	soft("old id cleanup", lifecycle.RemoveOrphanGroups(s.dir, []string{to}))
	// The group is unarchived on purpose now, so the retry pass must never archive it. A
	// give-back dresses it again and sets the mark afresh.
	soft("archive mark", setArchiveOwed(s.dir, to, false))
	// A failed unarchive leaves the new session's group in Archived. The retry pass tries it
	// again later. A failed clear is only logged: a later clear would wipe the new chat.
	unarchiveErr := s.withApp(ctx, func() error { return s.wa.Unarchive(ctx, to) })
	soft("unarchive", unarchiveErr)
	if unarchiveErr != nil {
		soft("unarchive note", parking.AddUnarchiveOwed(s.dir, to))
	}
	soft("clear", s.withApp(ctx, func() error { return s.wa.ClearChat(ctx, to) }))
	s.countGroupEvents("reuse")
	return daemonapi.Response{OK: true, ID: to, Status: "taken"}
}

// dropUnusableParked takes out of the parked list each free group no start could ever take:
// one in a community no workspace owns that is not the shared community, and one in no
// community while a shared community is saved. Such a group was moved by a person or parked
// by an older build. It is not left and gets no message.
func dropUnusableParked(dir, shared string) error {
	unlock, err := parking.LockParked(dir)
	if err != nil {
		return err
	}
	defer unlock()
	list, err := parking.LoadParked(dir)
	if err != nil {
		return err
	}
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		return err
	}
	kept := make([]workspaces.ParkedGroup, 0, len(list))
	for _, g := range list {
		usable, err := parkedUsable(dir, g, shared)
		if err != nil {
			// A workspace record nobody can read cannot say no, so the group stays.
			fmt.Fprintf(os.Stderr, "walkie: parked group %s: %v\n", g.ID, err)
			usable = true
		}
		// A claim owns its group even when a crash left it in the list too.
		if usable || slices.ContainsFunc(claims, func(c workspaces.ParkedClaim) bool { return c.ID == g.ID }) {
			kept = append(kept, g)
			continue
		}
		fmt.Fprintf(os.Stderr, "walkie: parked group %s is in %q, where no start can take it, so it leaves the parked list\n", g.ID, g.Community)
	}
	if len(kept) == len(list) {
		return nil
	}
	return parking.SaveParked(dir, kept)
}

// parkedUsable says whether some start could take g: a workspace start of its community, or a
// start with no workspace when g is in the shared community, or in none while none is saved.
func parkedUsable(dir string, g workspaces.ParkedGroup, shared string) (bool, error) {
	if g.Community == shared {
		return true, nil
	}
	if g.Community == "" {
		return false, nil
	}
	return isWorkspaceCommunity(dir, g.Community)
}

// groupFromParked gives a start its group: a parked one when one can be used, else a create.
// It runs with s.mu let go, since taking a group waits for WhatsApp. The group ends named
// for its session and listed like a group walkie just made.
func (s *server) groupFromParked(ctx context.Context, r wire.Request, workspaceID string) daemonapi.Response {
	taken := s.takeParked(ctx, workspaceID)
	if !taken.OK {
		return taken
	}
	if taken.ID == "" {
		return s.createAfterNoParked(ctx, r, workspaceID)
	}
	to := taken.ID
	if err := s.recordTaken(ctx, r.Name, workspaceID, to); err != nil {
		why := "group " + to + " could not be recorded for its session: " + brief.Line(err.Error())
		if back := s.giveBack(ctx, to); back != nil {
			why += "; it stays claimed: " + brief.Line(back.Error())
			return daemonapi.Fail(why)
		}
		// A person moved the group to another community after the refresh. It is parked
		// again, and this start makes its own group.
		if errors.Is(err, wsops.ErrGroupMoved) {
			return s.createAfterNoParked(ctx, r, workspaceID)
		}
		return daemonapi.Fail(why)
	}
	return daemonapi.Response{OK: true, ID: to, Status: "taken"}
}

// recordTaken names a taken group for its session and lists it like a group walkie just
// made, in state/groups and on its workspace. It runs with s.mu let go, since it waits for
// WhatsApp. On an error the caller gives the group back.
func (s *server) recordTaken(ctx context.Context, name, workspaceID, to string) error {
	if err := s.wa.Rename(ctx, to, name); err != nil {
		// The session keeps the group; only its name on the phone is the parked one.
		fmt.Fprintf(os.Stderr, "walkie: take %s: rename failed: %v\n", to, err)
	}
	// The group keeps the dim W here. groupphoto sets the harness icon, or the
	// W on black when the harness has none, once the session is up.
	s.mu.Lock()
	set, community, err := clienv.GroupsIn(s.dir)
	if err == nil {
		set[to] = true
		err = clienv.SaveGroups(s.dir, set, community)
	}
	s.mu.Unlock()
	if err == nil && workspaceID != "" {
		var w workspaces.Workspace
		if w, err = workspaces.LoadIn(s.dir, workspaceID); err == nil {
			err = wsops.RecordWorkspaceGroup(ctx, s.wa, s.dir, w, to)
		}
	}
	return err
}

// createAfterNoParked makes the group the old way, with the checks a create always had.
func (s *server) createAfterNoParked(ctx context.Context, r wire.Request, workspaceID string) daemonapi.Response {
	if workspaceID != "" {
		w, err := workspaces.LoadIn(s.dir, workspaceID)
		if err != nil {
			return daemonapi.Fail("no such workspace: " + brief.Line(err.Error()))
		}
		wait := time.Duration(0)
		if w.WorkerAfter > 0 {
			wait = max(0, time.Unix(w.WorkerAfter, 0).Sub(wsops.WorkerNow()))
		}
		return s.workspaceGroupAfterWait(ctx, r, w, wait)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	set, community, err := clienv.GroupsIn(s.dir)
	if err != nil {
		return daemonapi.Fail("NOT SENT: cannot read state/groups: " + err.Error())
	}
	live, resp := s.simpleCommunity(ctx, set, community)
	if !resp.OK {
		return resp
	}
	if live != "" {
		community = live
	}
	return s.createGroup(ctx, r, set, community, community, false)
}

// giveBack returns a taken group to the parked list when its start failed. It gets the same
// dress as a park, so it never waits in the list looking like a session, and it stays in its
// community. A dress step that fails is logged and the group still goes back.
func (s *server) giveBack(ctx context.Context, to string) error {
	s.parkMu.Lock()
	defer s.parkMu.Unlock()
	claims, err := workspaces.LoadClaims(s.dir)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(claims, func(c workspaces.ParkedClaim) bool { return c.ID == to })
	if at < 0 {
		return errors.New("no start holds this group")
	}
	// A taken group carries no pin of its own yet, so there is none to unpin.
	_, owed := s.dressParked(ctx, to, "", "", claims[at].Community, claims[at].Number)
	// The mark goes on the claim first, so the entry the claim turns back into carries it.
	if err := setArchiveOwed(s.dir, to, owed); err != nil {
		return err
	}
	if err := returnClaim(s.dir, to); err != nil {
		return err
	}
	if resp := s.dropParked(to, nil); !resp.OK {
		return errors.New(resp.Error)
	}
	return nil
}

// parkedNow is the parked list as a set, for a gate that routes a message or a send. A park
// that could not save its records leaves the group named in state/groups or a workspace, and
// nothing may reach it then. A list nobody can read proves nothing, so it gives no group and
// each gate answers the way it did before groups were parked.
func parkedNow(dir string) map[string]bool {
	list, err := parking.LoadParked(dir)
	if err != nil {
		return nil
	}
	ids := make(map[string]bool, len(list))
	for _, g := range list {
		ids[g.ID] = true
	}
	return ids
}

// parkLocked runs under s.mu. It turns away what may never be parked and hands the WhatsApp
// steps to parkAfter, which runs with s.mu let go, the way a leave deletes its chat.
func (s *server) parkLocked(ctx context.Context, r wire.Request, set map[string]bool, community string) daemonapi.Response {
	to := r.To
	if !strings.HasSuffix(to, "@g.us") {
		return daemonapi.Fail("not a group walkie made")
	}
	_, isAnn, err := chatgroups.AnnouncementWorkspace(s.dir, to)
	if err != nil {
		return daemonapi.Fail("cannot tell whether this is a workspace Announcement, so it is not parked: " + brief.Line(err.Error()))
	}
	if isAnn {
		return daemonapi.Fail("the Announcement of a workspace is never parked")
	}
	isCommunity, err := isWorkspaceCommunity(s.dir, to)
	if err != nil {
		return daemonapi.Fail("cannot tell whether this is a community, so it is not parked: " + brief.Line(err.Error()))
	}
	if to == community || isCommunity {
		return daemonapi.Fail("a community is never parked")
	}
	left, err := clienv.LeftGroups(s.dir)
	if err != nil {
		return daemonapi.Fail("cannot read state/left-groups: " + err.Error())
	}
	pin := strings.TrimSpace(r.Parts["pin"])
	// why is the reason a caller wants above the parked note, since the park clears the chat
	// first and a message sent before it would be gone.
	why := strings.TrimSpace(r.Parts["why"])
	return daemonapi.Response{After: func() daemonapi.Response {
		// A group walkie began to leave is finished the old way. Its leave may have gone out
		// already, and a group that is not joined cannot be parked.
		if left[to] {
			return s.parkFallback(ctx, to, "it was left before")
		}
		resp := s.parkAfter(ctx, to, pin, why, set[to])
		// A park is a good moment to try again an archive that failed before. It runs after
		// parkAfter let go of parkMu, and only when some group owes one, so most parks start
		// nothing. A list nobody can read owes nothing here: the pass could not read it either.
		if resp.OK && strings.HasPrefix(resp.Status, "parked") {
			if owed, err := owedArchives(s.dir); err == nil && len(owed) > 0 {
				s.background(func() {
					ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
					defer cancel()
					s.archiveOwedParked(ctx)
				})
			}
		}
		return resp
	}}
}

// parkAfter runs the park steps in the spec order. A step that only tidies the chat may fail
// and the group is still parked. A list nobody can read or a community WhatsApp cannot name
// leaves the group the old way, since the list must name the right community.
func (s *server) parkAfter(ctx context.Context, to, pin, why string, live bool) daemonapi.Response {
	s.parkMu.Lock()
	defer s.parkMu.Unlock()
	parked, err := parking.HasParked(s.dir, to)
	if err != nil {
		return s.parkFallback(ctx, to, err.Error())
	}
	// A park that recorded the group but could not finish its saves comes back here.
	if parked {
		return s.dropParked(to, nil)
	}
	if !live {
		return daemonapi.Fail("not a group walkie made")
	}
	k, err := freeParkedNumber(s.dir)
	if err != nil {
		return s.parkFallback(ctx, to, err.Error())
	}
	// WhatsApp is asked which community the group is in, since a group made on the phone or
	// moved with attach may be in one that no record names.
	d, ok := s.wa.(wsops.GroupDirectory)
	if !ok {
		return s.parkFallback(ctx, to, "this WhatsApp connection cannot tell the group's community")
	}
	facts, err := d.GroupFacts(ctx, to)
	if err != nil {
		return s.parkFallback(ctx, to, "cannot tell the group's community: "+brief.Line(err.Error()))
	}
	// A group no start could take would only sit in the list until the next take drops it,
	// so it is left. The take uses the same rule, so the two never disagree. When the records
	// cannot be read nobody can say no, so the group is parked.
	s.mu.Lock()
	_, shared, err := clienv.GroupsIn(s.dir)
	s.mu.Unlock()
	if err == nil {
		usable, err := parkedUsable(s.dir, workspaces.ParkedGroup{ID: to, Community: facts.Parent}, shared)
		if err == nil && !usable {
			return s.parkFallback(ctx, to, fmt.Sprintf("no start could take a group in community %q", facts.Parent))
		}
	}
	s.setAsideForPark(to)
	// The group stays in its community. WhatsApp limits links, so a park never unlinks it.
	failed, owed := s.dressParked(ctx, to, pin, why, facts.Parent, k)
	// When the record cannot be written the group is not parked, so the close fails and its
	// retry parks it again.
	// A park whose photo step failed saves no look, so the icon sweep sets the photo later.
	look := chatgroups.IconLook
	if slices.ContainsFunc(failed, func(f string) bool { return strings.HasPrefix(f, "photo failed") }) {
		look = ""
	}
	if err := addParked(s.dir, workspaces.ParkedGroup{ID: to, Number: k, Parked: time.Now(), Community: facts.Parent, ArchiveOwed: owed, Look: look}); err != nil {
		return daemonapi.Fail("cannot record the park of " + to + ": " + brief.Line(err.Error()))
	}
	// The entry is written, so the group is parked. A retry of the saves below finds the entry
	// and comes back early, so it never counts this park twice.
	s.countGroupEvents("park")
	return s.dropParked(to, failed)
}

// setAsideForPark keeps the sends that still wait for a group being parked in failed/. They
// belong to the closing session, and sent later they would land in the group even after a new
// session took it. It runs before the chat is cleared.
func (s *server) setAsideForPark(to string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := delivery.SessionOfChat(delivery.ReadSessions(s.dir, time.Now()), to)
	outbound.SetAsideGroup(s.dir, &s.orders, s.out, n, to, "its group was parked")
}

// dropParked takes a parked group out of state/groups and out of every workspace's Groups, so
// no session, send or message route names it again.
func (s *server) dropParked(to string, failed []string) daemonapi.Response {
	s.mu.Lock()
	set, community, err := clienv.GroupsIn(s.dir)
	if err == nil && set[to] {
		delete(set, to)
		err = clienv.SaveGroups(s.dir, set, community)
	}
	s.mu.Unlock()
	if err != nil {
		return daemonapi.Fail("parked " + to + " but state/groups not saved: " + err.Error())
	}
	if err := parking.DropWorkspaceGroup(s.dir, to); err != nil {
		return daemonapi.Fail("parked " + to + " but the workspace record not saved: " + brief.Line(err.Error()))
	}
	return daemonapi.Response{OK: true, Status: strings.Join(append([]string{"parked"}, failed...), "; ")}
}

// dropParkedLeftovers runs when the daemon starts. A park that could not finish its saves
// left a parked group named in state/groups or a workspace Groups list, so it is taken out of
// both. A list nobody can read names no group, so nothing changes then.
func (s *server) dropParkedLeftovers() {
	s.parkMu.Lock()
	defer s.parkMu.Unlock()
	list, err := parking.LoadParked(s.dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: parked leftovers: %v\n", err)
		return
	}
	for _, g := range list {
		if r := s.dropParked(g.ID, nil); !r.OK {
			fmt.Fprintf(os.Stderr, "walkie: parked leftovers: %s\n", r.Error)
		}
	}
}

// parkFallback leaves the group and deletes its chat, the way a close did before parking. The
// answer starts with "left", so the caller can say which one happened.
func (s *server) parkFallback(ctx context.Context, to, why string) daemonapi.Response {
	fmt.Fprintf(os.Stderr, "walkie: park %s: %s; leaving it\n", to, why)
	resp := s.handleCtx(ctx, wire.Request{Cmd: "leave", To: to, ParkFallback: true})
	if resp.OK {
		resp.Status = strings.Join(slices.DeleteFunc([]string{"left: " + why, resp.Status}, func(p string) bool { return p == "" }), "; ")
	}
	return resp
}

// leaveParkedOf leaves each free parked group whose entry names community, the old way, so a
// workspace remove takes none of them away with the community. An entry goes only after its
// leave worked. A leave that fails keeps its entry and ends the walk, so the remove stops and
// its next run tries again. A claimed group belongs to a start that is running, so it stays.
func (s *server) leaveParkedOf(ctx context.Context, community string) daemonapi.Response {
	s.parkMu.Lock()
	defer s.parkMu.Unlock()
	list, err := parking.LoadParked(s.dir)
	if err != nil {
		return daemonapi.Fail(brief.Line(err.Error()))
	}
	claims, err := workspaces.LoadClaims(s.dir)
	if err != nil {
		return daemonapi.Fail(brief.Line(err.Error()))
	}
	var left []string
	for _, g := range list {
		if g.Community != community || slices.ContainsFunc(claims, func(c workspaces.ParkedClaim) bool { return c.ID == g.ID }) {
			continue
		}
		if resp := s.handleCtx(ctx, wire.Request{Cmd: "leave", To: g.ID, ParkedLeave: community}); !resp.OK {
			return daemonapi.Fail("WhatsApp did not let the account leave the parked group " + g.ID + ": " + brief.Line(resp.Error))
		}
		if err := removeParked(s.dir, g.ID); err != nil {
			return daemonapi.Fail("left the parked group " + g.ID + " but the parked list not saved: " + brief.Line(err.Error()))
		}
		left = append(left, g.ID)
	}
	return daemonapi.Response{OK: true, Status: strings.Join(left, " ")}
}

// isWorkspaceCommunity says whether chat is the community of any workspace. A record nobody
// can read cannot say no.
func isWorkspaceCommunity(state, chat string) (bool, error) {
	entries, err := os.ReadDir(filepath.Join(state, workspaces.DirName))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var broken error
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		w, err := workspaces.LoadIn(state, id)
		if err != nil {
			broken = err
			continue
		}
		if w.Community == chat {
			return true, nil
		}
	}
	return false, broken
}
