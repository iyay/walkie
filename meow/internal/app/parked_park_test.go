package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/parking"
	"walkie/internal/platform"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

const parkTestWorkspace = "ws_0000000a000000a1"

// parkGroupRig is a test server with a community and one session group in it, listed on a
// workspace record the way a worker group is.
func parkGroupRig(t *testing.T) (*server, *fakeWA, string, string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	if r := s.handle(wire.Request{Cmd: "mkcommunity", Name: "Agents"}); !r.OK {
		t.Fatalf("mkcommunity: %+v", r)
	}
	g := makeGroup(t, s, "@1")
	if err := workspaces.SaveIn(dir, workspaces.Workspace{ID: parkTestWorkspace, Root: "/repo", Name: "repo", Kind: "git",
		Groups: []string{g}, GroupsMade: map[string]int64{g: 1}}); err != nil {
		t.Fatal(err)
	}
	wa.calls = nil
	return s, wa, dir, g
}

// wantParkedWhereWhatsAppSays checks that every parked entry names the community WhatsApp
// reports for its group, or none for a group in no community. A start picks a group by that
// name, so a wrong one would hand a group to the wrong workspace.
func wantParkedWhereWhatsAppSays(t *testing.T, wa *fakeWA, dir string) {
	t.Helper()
	list, err := parking.LoadParked(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if parent := wa.facts[p.ID].Parent; p.Community != parent {
			t.Fatalf("%s is parked under %q, WhatsApp says %q", p.ID, p.Community, parent)
		}
	}
}

// wantLeftWithListUnchanged checks the old path ran: a leave and a chat delete, no archive,
// and a parked list that holds what it held before.
func wantLeftWithListUnchanged(t *testing.T, wa *fakeWA, dir, g string, before []workspaces.ParkedGroup) {
	t.Helper()
	wa.mu.Lock()
	calls := slices.Clone(wa.calls)
	wa.mu.Unlock()
	if !slices.Contains(calls, "leave "+g) || !slices.Contains(calls, "delete "+g) {
		t.Fatalf("the old path did not run: %v", calls)
	}
	// The old path takes the group out of its community before it leaves, as it always did.
	if !slices.Contains(calls, "unlink "+g) {
		t.Fatalf("the old path did not unlink the group first: %v", calls)
	}
	if slices.Contains(calls, "archive "+g) {
		t.Fatalf("a group that is left must not be archived: %v", calls)
	}
	// An unreadable list is checked byte for byte by its own case.
	after, err := parking.LoadParked(dir)
	if err != nil {
		return
	}
	if !slices.EqualFunc(after, before, func(a, b workspaces.ParkedGroup) bool {
		return a.ID == b.ID && a.Number == b.Number && a.Parked.Equal(b.Parked)
	}) {
		t.Fatalf("the parked list changed: %v, was %v", after, before)
	}
	wantParkedWhereWhatsAppSays(t, wa, dir)
}

// textInCallsWA puts every text into the fake's call list, so a test sees a text in order
// with the group changes around it.
type textInCallsWA struct{ *fakeWA }

func (w textInCallsWA) SendText(ctx context.Context, to, text string) (string, error) {
	w.record("text " + to + " " + text)
	return w.fakeWA.SendText(ctx, to, text)
}

// The parked note goes out with an id picked first, so this way of sending is caught too.
func (w textInCallsWA) SendTextID(ctx context.Context, to, text, id string) (string, error) {
	w.record("text " + to + " " + text)
	return w.fakeWA.SendTextID(ctx, to, text, id)
}

func TestParkRunsStepsInOrder(t *testing.T) {
	s, wa, dir, g := parkGroupRig(t)
	// The second group is made before the first park: a group asked for while one is parked
	// would take that parked group and make nothing.
	g2 := makeGroup(t, s, "@2")
	s.wa = textInCallsWA{wa}
	wa.calls = nil
	counts := groupCounts(t, s)
	_, community, _ := clienv.GroupsIn(s.dir)
	r := s.handle(wire.Request{Cmd: "park", To: g, Parts: map[string]string{"pin": "PINNED1"}})
	if !r.OK || !strings.HasPrefix(r.Status, "parked") {
		t.Fatalf("park: %+v", r)
	}
	// The group stays in its community: WhatsApp limits links, so a park sends no unlink.
	want := []string{
		"unpin " + g + " PINNED1",
		"clear " + g,
		// The note comes after the clear, so it is the only message, and before the archive,
		// so sending it does not bring the chat back.
		"text " + g + " This group is free. walkie keeps it for the next session, so please do not delete it or leave it.\n\n" +
			"To use it again, pick one:\n" +
			"1. Type `/start` in the community Announcement.\n" +
			"2. Type `/start` here.\n" +
			"3. Unarchive this group, then follow the message walkie sends.\n\n" +
			"From a terminal, `walkie up` takes a free group by itself.",
		"photo " + g,
		"rename " + g + " walkie free 1",
		"archive " + g,
	}
	if !slices.Equal(wa.calls, want) {
		t.Fatalf("steps\n got %v\nwant %v", wa.calls, want)
	}
	// A free group shows the dim W, not the plain WhatsApp default.
	// The rig's community took a picture first, so the park's one is the last.
	if n := len(wa.photos); n == 0 || !slices.Equal(wa.photos[n-1], chatgroups.FreePicture()) {
		t.Fatalf("parked picture: %d set, the last is not the dim W", n)
	}
	list, err := parking.LoadParked(dir)
	if err != nil || len(list) != 1 || list[0].ID != g || list[0].Number != 1 || list[0].Parked.IsZero() || list[0].Community != community {
		t.Fatalf("parked list = %+v %v, want community %s", list, err, community)
	}
	if set, _, _ := clienv.GroupsIn(s.dir); set[g] {
		t.Fatal("a parked group must leave state/groups")
	}
	if w, _ := workspaces.LoadIn(dir, parkTestWorkspace); slices.Contains(w.Groups, g) || w.GroupsMade[g] != 0 {
		t.Fatalf("a parked group must leave the workspace Groups: %+v", w)
	}
	wantParkedWhereWhatsAppSays(t, wa, dir)

	// The next park takes the next free number.
	if r := s.handle(wire.Request{Cmd: "park", To: g2}); !r.OK {
		t.Fatalf("park 2: %+v", r)
	}
	if !slices.Contains(wa.renamed, g2+" walkie free 2") {
		t.Fatalf("second park renamed %v", wa.renamed)
	}
	// No pin was named, so nothing is unpinned.
	for _, c := range wa.calls {
		if strings.HasPrefix(c, "unpin "+g2) {
			t.Fatalf("a park with no pin unpinned: %v", wa.calls)
		}
	}
	// Each park wrote its entry, so each counts one park for the usage report.
	wantGroupCounts(t, counts(), map[string]int{"park": 2})
}

// A park that recorded the group but could not save state/groups comes back and only
// finishes the saves.
func TestParkRetryFinishesTheSaves(t *testing.T) {
	s, wa, dir, g := parkGroupRig(t)
	if err := addParked(dir, workspaces.ParkedGroup{ID: g, Number: 1, Parked: platform.LeaseNow()}); err != nil {
		t.Fatal(err)
	}
	counts := groupCounts(t, s)
	if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK || r.Status != "parked" {
		t.Fatalf("retry: %+v", r)
	}
	// The first try counted its park, so the retry counts none.
	wantGroupCounts(t, counts(), map[string]int{})
	if len(wa.calls) != 0 {
		t.Fatalf("a retry reached WhatsApp again: %v", wa.calls)
	}
	if set, _, _ := clienv.GroupsIn(s.dir); set[g] {
		t.Fatal("the retry must drop the group from state/groups")
	}
	if w, _ := workspaces.LoadIn(dir, parkTestWorkspace); slices.Contains(w.Groups, g) {
		t.Fatalf("the retry must drop the group from the workspace: %v", w.Groups)
	}
}

// A group with no community is parked with no unlink, and its entry names no community.
func TestParkOfGroupInNoCommunityKeepsEmptyCommunityAndSendsNoUnlink(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := makeGroup(t, s, "@1")
	wa.calls = nil
	if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK {
		t.Fatalf("park: %+v", r)
	}
	for _, c := range wa.calls {
		if strings.HasPrefix(c, "unlink ") || strings.HasPrefix(c, "leave ") {
			t.Fatalf("a plain group was unlinked or left: %v", wa.calls)
		}
	}
	list, err := parking.LoadParked(dir)
	if err != nil || len(list) != 1 || list[0].ID != g || list[0].Community != "" {
		t.Fatalf("a plain group must be parked with no community: %+v %v", list, err)
	}
}

func TestLeaveRefusesParkedGroup(t *testing.T) {
	s, wa, dir, g := parkGroupRig(t)
	if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK {
		t.Fatalf("park: %+v", r)
	}
	wa.calls = nil
	r := s.handle(wire.Request{Cmd: "leave", To: g})
	if r.OK || !strings.Contains(r.Error, "parked") {
		t.Fatalf("leave of a parked group: %+v", r)
	}
	if len(wa.calls) != 0 {
		t.Fatalf("a refused leave reached WhatsApp: %v", wa.calls)
	}
	// An unreadable list cannot prove the group is not parked, so the leave is refused too.
	g2 := makeGroup(t, s, "@2")
	if err := os.WriteFile(filepath.Join(dir, parking.ParkedGroupsFile), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := s.handle(wire.Request{Cmd: "leave", To: g2}); r.OK || !strings.Contains(r.Error, "parked list") {
		t.Fatalf("leave with an unreadable parked list: %+v", r)
	}
	if slices.Contains(wa.left, g2) {
		t.Fatal("a leave went out while the parked list could not be read")
	}
}

// A workspace remove leaves the free parked groups of its community, one at a time. A leave
// that fails keeps its entry and stops the walk. A group of another community, a claimed group
// and a live group are not touched, and a request with no community does nothing.
func TestParkedLeaveLeavesTheFreeParkedGroupsOfOneCommunity(t *testing.T) {
	s, wa, dir, g := parkGroupRig(t)
	// Both groups are made before the first park: a group asked for while one is parked would
	// take that parked group.
	g2 := makeGroup(t, s, "@2")
	live := makeGroup(t, s, "@3")
	_, community, err := clienv.GroupsIn(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{g, g2} {
		if r := s.handle(wire.Request{Cmd: "park", To: p}); !r.OK || r.Status != "parked" {
			t.Fatalf("park %s: %+v", p, r)
		}
	}
	elsewhere, held, later := "120363000000000962@g.us", "120363000000000963@g.us", "120363000000000964@g.us"
	parkAt(t, dir, elsewhere, otherCommunity, platform.LeaseNow())
	parkAt(t, dir, held, community, platform.LeaseNow())
	parkAt(t, dir, later, community, platform.LeaseNow())
	// A crash after a claim can leave the claimed group in the list too.
	if err := parking.SaveClaims(dir, []workspaces.ParkedClaim{{ParkedGroup: parkedEntry(t, dir, held), Claimed: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	wa.mu.Lock()
	wa.calls = nil
	wa.mu.Unlock()

	if r := s.handle(wire.Request{Cmd: "parkedleave"}); r.OK || len(fakeCalls(wa)) != 0 {
		t.Fatalf("parkedleave with no community = %+v, calls %v; want a refusal that reaches nobody", r, fakeCalls(wa))
	}

	wa.leaveErrFor = map[string]bool{g2: true}
	r := s.handle(wire.Request{Cmd: "parkedleave", To: community})
	if r.OK || !strings.Contains(r.Error, g2) {
		t.Fatalf("parkedleave with a failed leave = %+v, want an error naming %s", r, g2)
	}
	if !slices.Equal(wa.left, []string{g}) {
		t.Fatalf("left %v, want only %s: the walk stops at the failed leave", wa.left, g)
	}
	if got := parkedIDs(t, dir); !slices.Equal(got, []string{g2, elsewhere, held, later}) {
		t.Fatalf("parked list %v, want only the left group gone", got)
	}

	wa.leaveErrFor = nil
	if r := s.handle(wire.Request{Cmd: "parkedleave", To: community}); !r.OK {
		t.Fatalf("second parkedleave: %+v", r)
	}
	if !slices.Equal(wa.left, []string{g, g2, later}) {
		t.Fatalf("left %v, want %s, %s and %s", wa.left, g, g2, later)
	}
	if got := parkedIDs(t, dir); !slices.Equal(got, []string{elsewhere, held}) {
		t.Fatalf("parked list %v, want the other community's and the claimed entry kept", got)
	}
	if got := claimIDs(t, dir); !slices.Equal(got, []string{held}) {
		t.Fatalf("claims %v, want %s kept", got, held)
	}
	calls := fakeCalls(wa)
	// The old leave path takes the group out of its community before it leaves.
	if u, l := slices.Index(calls, "unlink "+g), slices.Index(calls, "leave "+g); u < 0 || u > l {
		t.Fatalf("calls %v, want unlink %s before its leave", calls, g)
	}
	wa.mu.Lock()
	deleted := slices.Clone(wa.deleted)
	wa.mu.Unlock()
	if slices.Contains(calls, "leave "+live) || !slices.Contains(deleted, g) {
		t.Fatalf("calls %v deleted %v: the live group must stay and the left chat must go", calls, deleted)
	}
}

// How many groups are parked is no reason to leave: the first case parks a sixth group. Each
// other case ends on the old path: the group is left and its chat deleted, and the parked list
// holds what it held before.
func TestParkFallsBackToLeave(t *testing.T) {
	t.Run("five parked still parks", func(t *testing.T) {
		s, wa, dir, g := parkGroupRig(t)
		for i := 1; i <= 5; i++ {
			if err := addParked(dir, workspaces.ParkedGroup{ID: parkedTestID(i), Number: i, Parked: platform.LeaseNow()}); err != nil {
				t.Fatal(err)
			}
		}
		r := s.handle(wire.Request{Cmd: "park", To: g})
		if !r.OK || !strings.HasPrefix(r.Status, "parked") {
			t.Fatalf("park with five parked: %+v", r)
		}
		if !slices.Contains(wa.calls, "rename "+g+" walkie free 6") || !slices.Contains(wa.calls, "archive "+g) {
			t.Fatalf("calls %v, want the group renamed walkie free 6 and archived", wa.calls)
		}
		if len(wa.left) != 0 {
			t.Fatalf("a sixth park left the group: %v", wa.left)
		}
		if list, err := parking.LoadParked(dir); err != nil || len(list) != 6 {
			t.Fatalf("parked list = %d entries %v, want 6", len(list), err)
		}
	})
	t.Run("list unreadable", func(t *testing.T) {
		s, wa, dir, g := parkGroupRig(t)
		path := filepath.Join(dir, parking.ParkedGroupsFile)
		if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := s.handle(wire.Request{Cmd: "park", To: g})
		if !r.OK || !strings.HasPrefix(r.Status, "left") {
			t.Fatalf("park with an unreadable list: %+v", r)
		}
		wantLeftWithListUnchanged(t, wa, dir, g, nil)
		if got, _ := os.ReadFile(path); string(got) != "{broken" {
			t.Fatalf("the unreadable list was rewritten: %q", got)
		}
	})
	t.Run("community unknown", func(t *testing.T) {
		s, wa, dir, g := parkGroupRig(t)
		wa.factsErr = errors.New("no answer")
		r := s.handle(wire.Request{Cmd: "park", To: g})
		if !r.OK || !strings.HasPrefix(r.Status, "left") {
			t.Fatalf("park when the community cannot be read: %+v", r)
		}
		wantLeftWithListUnchanged(t, wa, dir, g, nil)
	})
	// No start could take these groups, so parking them would only add a group the next take drops.
	for _, c := range []struct{ name, community string }{
		{"community no workspace owns", "120363000000000960@g.us"},
		{"no community while a shared one is saved", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, wa, dir, g := parkGroupRig(t)
			moveGroup(wa, g, c.community)
			r := s.handle(wire.Request{Cmd: "park", To: g})
			if !r.OK || !strings.HasPrefix(r.Status, "left") || !strings.Contains(r.Status, "community") {
				t.Fatalf("park of a group no start could take: %+v", r)
			}
			if c.community != "" && !strings.Contains(r.Status, c.community) {
				t.Fatalf("the answer does not name the community %s: %+v", c.community, r)
			}
			wantLeftWithListUnchanged(t, wa, dir, g, nil)
		})
	}
	t.Run("left before", func(t *testing.T) {
		// A close whose chat delete failed comes back to finish the old path.
		s, wa, dir, g := parkGroupRig(t)
		wa.deleteErr = true
		if r := s.handle(wire.Request{Cmd: "leave", To: g}); r.OK {
			t.Fatalf("leave with a failed delete: %+v", r)
		}
		wa.deleteErr = false
		wa.calls = nil
		r := s.handle(wire.Request{Cmd: "park", To: g})
		if !r.OK || !strings.HasPrefix(r.Status, "left") || !slices.Contains(wa.calls, "delete "+g) {
			t.Fatalf("park of a group left before: %+v %v", r, wa.calls)
		}
		if ok, _ := parking.HasParked(dir, g); ok {
			t.Fatal("a left group must never be parked")
		}
	})
}

// factsHookWA runs before each community question, so a test can break a file between the
// checks a park makes under the state lock and the check it makes after.
type factsHookWA struct {
	*fakeWA
	before func()
}

func (w *factsHookWA) GroupFacts(ctx context.Context, jid string) (wsops.GroupFacts, error) {
	w.before()
	return w.fakeWA.GroupFacts(ctx, jid)
}

// A group some start could take is parked. When the records that say who could take it cannot
// be read, nobody can say no, so the group is parked too. These cases park rather than leave,
// so they do not fit the fallback table.
func TestParkKeepsAGroupSomeStartCouldTake(t *testing.T) {
	nobodys := "120363000000000961@g.us"
	for _, c := range []struct {
		name, community string
		breakFile       func(t *testing.T, dir string)
	}{
		{"a workspace community that is not the shared one", otherCommunity, nil},
		{"workspace records unreadable", nobodys, func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, workspaces.DirName, otherWorkspace+".json"), []byte("{broken"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"state/groups unreadable", nobodys, func(t *testing.T, dir string) {
			path := filepath.Join(dir, "groups")
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(path, 0o600) })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, wa, dir, g := parkGroupRig(t)
			if c.breakFile == nil {
				saveOtherWorkspace(t, dir)
			}
			moveGroup(wa, g, c.community)
			if c.breakFile != nil {
				s.wa = &factsHookWA{fakeWA: wa, before: func() { c.breakFile(t, dir) }}
			}
			s.handle(wire.Request{Cmd: "park", To: g})
			if e := parkedEntry(t, dir, g); e.ID != g || e.Community != c.community {
				t.Fatalf("entry %+v, want %s parked in %q", e, g, c.community)
			}
			if slices.ContainsFunc(fakeCalls(wa), func(call string) bool { return strings.HasPrefix(call, "leave ") || strings.HasPrefix(call, "unlink ") }) {
				t.Fatalf("a group some start could take was left: %v", fakeCalls(wa))
			}
		})
	}
}

// A soft step that fails still parks the group, and the answer names the step.
func TestParkKeepsGoingPastSoftFailures(t *testing.T) {
	for _, c := range []struct {
		name string
		step string
		set  func(*server, *fakeWA)
	}{
		{"unpin", "unpin", func(_ *server, w *fakeWA) { w.unpinErr = errors.New("unpin refused") }},
		{"clear", "clear", func(_ *server, w *fakeWA) { w.clearErr = errors.New("clear refused") }},
		{"note", "note", func(_ *server, w *fakeWA) { w.sendErr = errors.New("send refused") }},
		// The hourly send limit is used up, so the note is skipped.
		{"note with no slot", "note", func(s *server, _ *fakeWA) { s.limit = delivery.NewLimiter(0, 0, 0) }},
		{"photo", "photo", func(_ *server, w *fakeWA) { w.photoErr = true }},
		{"rename", "rename", func(_ *server, w *fakeWA) { w.renameErr = true }},
		{"archive", "archive", func(_ *server, w *fakeWA) { w.archiveErr = errors.New("archive refused") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, wa, dir, g := parkGroupRig(t)
			// The retry after a park runs at once, so its log lands in the log read below.
			s.background = func(f func()) { f() }
			c.set(s, wa)
			var r daemonapi.Response
			log := stderrOf(t, func() { r = s.handle(wire.Request{Cmd: "park", To: g, Parts: map[string]string{"pin": "PINNED1"}}) })
			if !r.OK || !strings.HasPrefix(r.Status, "parked") || !strings.Contains(r.Status, c.step) {
				t.Fatalf("park with a failed %s: %+v", c.step, r)
			}
			if !strings.Contains(log, c.step) {
				t.Fatalf("the daemon log does not name the %s step: %q", c.step, log)
			}
			if ok, _ := parking.HasParked(dir, g); !ok {
				t.Fatal("the group must still be parked")
			}
			// Only a failed archive leaves the group out of Archived, so only it is owed. The
			// retry right after the park failed too, so the mark is still there.
			if owed := parkedEntry(t, dir, g).ArchiveOwed; owed != (c.step == "archive") {
				t.Fatalf("archive owed = %v after a failed %s", owed, c.step)
			}
			if slices.Contains(wa.left, g) {
				t.Fatal("a parked group was left")
			}
			wantParkedWhereWhatsAppSays(t, wa, dir)
		})
	}
}

// owedRig parks two groups in the shared community, each with its archive still owed, the
// way a park whose archive failed leaves them. The retry and the park run their background
// work at once.
func owedRig(t *testing.T) (*server, *fakeWA, []string, string) {
	t.Helper()
	s, wa, dir, g := parkGroupRig(t)
	s.background = func(f func()) { f() }
	g2 := makeGroup(t, s, "@2")
	// A group asked for while one is parked would take that parked group, so the spare
	// session group a test may park later is made first.
	spare := makeGroup(t, s, "@3")
	wa.archiveErr = errors.New("archive refused")
	for _, to := range []string{g, g2} {
		if r := s.handle(wire.Request{Cmd: "park", To: to}); !r.OK || !strings.HasPrefix(r.Status, "parked") {
			t.Fatalf("park %s: %+v", to, r)
		}
	}
	for _, to := range []string{g, g2} {
		if !parkedEntry(t, dir, to).ArchiveOwed {
			t.Fatalf("%s owes no archive after its archive failed", to)
		}
	}
	wa.archiveErr = nil
	wa.mu.Lock()
	wa.calls, wa.sent = nil, nil
	wa.mu.Unlock()
	return s, wa, []string{g, g2}, spare
}

// archiveCalls is every archive the fake was asked for, in order.
func archiveCalls(wa *fakeWA) []string {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	var got []string
	for _, c := range wa.calls {
		if strings.HasPrefix(c, "archive ") {
			got = append(got, c)
		}
	}
	return got
}

// The retry pass archives each free group that owes it and clears its mark only when
// WhatsApp took the archive. It sends no message, so it takes no send slot.
func TestArchiveRetryArchivesOnlyFreeOwedGroups(t *testing.T) {
	t.Run("both archives work", func(t *testing.T) {
		s, wa, gs, _ := owedRig(t)
		// With no send slot, any message the retry tried would be refused and logged.
		s.limit = delivery.NewLimiter(0, 0, 0)
		log := stderrOf(t, func() { s.archiveOwedParked(context.Background()) })
		if got, want := archiveCalls(wa), []string{"archive " + gs[0], "archive " + gs[1]}; !slices.Equal(got, want) {
			t.Fatalf("archives %v, want %v", got, want)
		}
		for _, g := range gs {
			if parkedEntry(t, s.dir, g).ArchiveOwed {
				t.Fatalf("%s still owes its archive after WhatsApp took it", g)
			}
		}
		if len(wa.sent) != 0 || log != "" {
			t.Fatalf("the retry sent %v and logged %q", wa.sent, log)
		}
		// Nothing is owed now, so a second pass archives nothing again.
		s.archiveOwedParked(context.Background())
		if got := archiveCalls(wa); len(got) != 2 {
			t.Fatalf("a group that owes nothing was archived again: %v", got)
		}
	})
	t.Run("both archives fail", func(t *testing.T) {
		s, wa, gs, _ := owedRig(t)
		wa.archiveErr = errors.New("409 conflict")
		log := stderrOf(t, func() { s.archiveOwedParked(context.Background()) })
		for _, g := range gs {
			if !parkedEntry(t, s.dir, g).ArchiveOwed {
				t.Fatalf("%s lost its mark though the archive failed", g)
			}
			if !strings.Contains(log, g) {
				t.Fatalf("the log does not name %s: %q", g, log)
			}
		}
		if lines := strings.Count(strings.TrimSpace(log), "\n") + 1; lines != 1 {
			t.Fatalf("a pass that failed twice logged %d lines, want one: %q", lines, log)
		}
	})
	t.Run("a claimed group is not retried", func(t *testing.T) {
		s, wa, gs, _ := owedRig(t)
		// A crash between the two saves of a claim leaves the group in the list and the claims.
		if err := parking.SaveClaims(s.dir, []workspaces.ParkedClaim{{ParkedGroup: parkedEntry(t, s.dir, gs[0]), Claimed: time.Now()}}); err != nil {
			t.Fatal(err)
		}
		s.archiveOwedParked(context.Background())
		if got, want := archiveCalls(wa), []string{"archive " + gs[1]}; !slices.Equal(got, want) {
			t.Fatalf("archives %v, want %v", got, want)
		}
		if !parkedEntry(t, s.dir, gs[0]).ArchiveOwed {
			t.Fatal("the claimed group lost its mark")
		}
	})
	t.Run("an entry an older build wrote owes nothing", func(t *testing.T) {
		s, wa, gs, _ := owedRig(t)
		old := `[{"id":"` + gs[0] + `","number":1,"parked":"2026-11-01T10:00:00Z"}]`
		if err := os.WriteFile(filepath.Join(s.dir, parking.ParkedGroupsFile), []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		if e := parkedEntry(t, s.dir, gs[0]); e.ID != gs[0] || e.ArchiveOwed {
			t.Fatalf("old entry loaded as %+v", e)
		}
		s.archiveOwedParked(context.Background())
		if got := archiveCalls(wa); len(got) != 0 {
			t.Fatalf("an entry with no mark was archived: %v", got)
		}
	})
}

// Each later park runs the retry, so a group whose archive failed before is archived then.
func TestParkRetriesAnArchiveOwedEarlier(t *testing.T) {
	s, wa, gs, g3 := owedRig(t)
	if r := s.handle(wire.Request{Cmd: "park", To: g3}); !r.OK || !strings.HasPrefix(r.Status, "parked") {
		t.Fatalf("park: %+v", r)
	}
	for _, g := range gs {
		if !slices.Contains(archiveCalls(wa), "archive "+g) || parkedEntry(t, s.dir, g).ArchiveOwed {
			t.Fatalf("%s was not archived again after the next park: %v", g, archiveCalls(wa))
		}
	}
	if parkedEntry(t, s.dir, g3).ArchiveOwed {
		t.Fatal("the new park's archive worked, so it owes nothing")
	}
}

// A take unarchives its group on purpose, so the claim owes no archive. A give-back dresses
// the group again, and its archive decides the mark the entry gets back.
func TestTakeClearsTheMarkAndGiveBackSetsIt(t *testing.T) {
	for _, failed := range []bool{true, false} {
		s, wa, gs, _ := owedRig(t)
		ctx := context.Background()
		var taken []string
		for range gs {
			r := s.takeParked(ctx, "")
			if !r.OK || r.ID == "" {
				t.Fatalf("take: %+v", r)
			}
			taken = append(taken, r.ID)
		}
		claims, err := workspaces.LoadClaims(s.dir)
		if err != nil || len(claims) != 2 {
			t.Fatalf("claims %v %v", claims, err)
		}
		for _, c := range claims {
			if c.ArchiveOwed {
				t.Fatalf("the claim of %s still owes an archive after the take", c.ID)
			}
		}
		if failed {
			wa.archiveErr = errors.New("archive refused")
		}
		if err := s.giveBack(ctx, taken[0]); err != nil {
			t.Fatal(err)
		}
		if owed := parkedEntry(t, s.dir, taken[0]).ArchiveOwed; owed != failed {
			t.Fatalf("archive failed %v: the group came back owing %v", failed, owed)
		}
	}
}

func TestParkRefusesAnnouncementAndCommunity(t *testing.T) {
	s, wa, dir, _ := parkGroupRig(t)
	_, community, _ := clienv.GroupsIn(s.dir)
	ann := "120363000000000799@g.us"
	if _, err := workspaces.Update(dir, parkTestWorkspace, func(w *workspaces.Workspace) { w.Announcement = ann }); err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]string{"announcement": ann, "community": community, "not a group": "someone@s.whatsapp.net", "unknown group": "120363000000000798@g.us"} {
		wa.calls = nil
		if r := s.handle(wire.Request{Cmd: "park", To: to}); r.OK {
			t.Fatalf("%s: park was not refused: %+v", name, r)
		}
		if len(wa.calls) != 0 {
			t.Fatalf("%s: a refused park reached WhatsApp: %v", name, wa.calls)
		}
		if ok, _ := parking.HasParked(dir, to); ok {
			t.Fatalf("%s: was parked", name)
		}
	}
}

func TestMessageInParkedGroupIsDropped(t *testing.T) {
	s, wa, dir, g := parkGroupRig(t)
	inbox := filepath.Join(dir, "inbox.jsonl")
	// Before the park the group is a session group, so its message is kept.
	s.onMessage(wire.InMsg{Chat: g, ID: "BEFORE1", Text: "hello"})
	if b, _ := os.ReadFile(inbox); !strings.Contains(string(b), "BEFORE1") {
		t.Fatalf("the control message was not kept: %q", b)
	}
	if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK {
		t.Fatalf("park: %+v", r)
	}
	before, _ := os.ReadFile(inbox)
	sent := len(wa.sent)
	// A park that could not save state/groups leaves the group named there, and the parked
	// list still wins.
	set, community, err := clienv.GroupsIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	set[g] = true
	if err := clienv.SaveGroups(dir, set, community); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "STALE1", Text: "build it"})
	s.onReaction(wire.InMsg{Kind: "reaction", Chat: g, ID: "STALE2", Target: "BEFORE1", Text: "👍"})
	s.onMessage(wire.InMsg{Chat: g, ID: "AFTER1", Text: "build it"})
	// An unreadable groups file must not make walkie answer the parked group either.
	if err := os.Chmod(filepath.Join(dir, "groups"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "groups"), 0o600) })
	writeSessionGroup(t, dir, 1, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "AFTER2", Text: "build it"})
	if after, _ := os.ReadFile(inbox); string(after) != string(before) {
		t.Fatalf("a message in a parked group reached the inbox: %q", after)
	}
	if len(wa.sent) != sent {
		t.Fatalf("walkie sent to a parked group: %v", wa.sent[sent:])
	}
}

// staleParkRecords puts a parked group back where a park that could not finish its saves
// leaves it: in state/groups and in the workspace Groups list.
func staleParkRecords(t *testing.T, dir, g string) {
	t.Helper()
	set, community, err := clienv.GroupsIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	set[g] = true
	if err := clienv.SaveGroups(dir, set, community); err != nil {
		t.Fatal(err)
	}
	if _, err := workspaces.Update(dir, parkTestWorkspace, func(w *workspaces.Workspace) { w.Groups = append(w.Groups, g) }); err != nil {
		t.Fatal(err)
	}
}

// A daemon start finishes a park that could not save its records: the parked group leaves
// state/groups and the workspace Groups list, and a live group stays in both.
func TestDaemonStartDropsParkedLeftovers(t *testing.T) {
	s, _, dir, g := parkGroupRig(t)
	live := makeGroup(t, s, "@2")
	if _, err := workspaces.Update(dir, parkTestWorkspace, func(w *workspaces.Workspace) { w.Groups = append(w.Groups, live) }); err != nil {
		t.Fatal(err)
	}
	if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK || !strings.HasPrefix(r.Status, "parked") {
		t.Fatalf("park: %+v", r)
	}
	staleParkRecords(t, dir, g)
	named := func() (bool, bool) {
		set, _, err := clienv.GroupsIn(dir)
		w, werr := workspaces.LoadIn(dir, parkTestWorkspace)
		if err != nil || werr != nil {
			t.Fatal(err, werr)
		}
		return set[g] || slices.Contains(w.Groups, g), set[live] && slices.Contains(w.Groups, live)
	}
	// A parked list nobody can read names no group, so the start changes nothing.
	list := filepath.Join(dir, parking.ParkedGroupsFile)
	if err := os.Chmod(list, 0o000); err != nil {
		t.Fatal(err)
	}
	s.dropParkedLeftovers()
	if parked, kept := named(); !parked || !kept {
		t.Fatalf("an unreadable list changed the records: parked named %v, live kept %v", parked, kept)
	}
	if err := os.Chmod(list, 0o600); err != nil {
		t.Fatal(err)
	}
	s.dropParkedLeftovers()
	if parked, kept := named(); parked || !kept {
		t.Fatalf("after the start: parked named %v, live kept %v", parked, kept)
	}
}

// writeSessionGroup makes session n name group g, as a session folder that a failed close left.
func writeSessionGroup(t *testing.T, dir string, n int, g string) {
	t.Helper()
	d := filepath.Join(dir, "sessions", string(rune('0'+n)))
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "group"), []byte(g+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
