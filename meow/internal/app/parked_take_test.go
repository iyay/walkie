package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnessrt"
	"walkie/internal/lifecycle"
	"walkie/internal/parking"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// takeRig is a test server with a workspace that has a community, and n parked groups. The
// first one was parked first.
func takeRig(t *testing.T, n int) (*server, *fakeWA, string, string, []string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	if r := s.handle(wire.Request{Cmd: "mkcommunity", Name: "Agents"}); !r.OK {
		t.Fatalf("mkcommunity: %+v", r)
	}
	_, community, err := clienv.GroupsIn(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := workspaces.SaveIn(dir, workspaces.Workspace{ID: parkTestWorkspace, Root: "/repo", Name: "repo", Kind: "git", Community: community}); err != nil {
		t.Fatal(err)
	}
	// Every group is made before the first park: a group asked for while one is parked
	// would take that parked group and make nothing.
	var parked []string
	for i := 0; i < n; i++ {
		parked = append(parked, makeGroup(t, s, "@"+string(rune('1'+i))))
	}
	for _, g := range parked {
		if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK {
			t.Fatalf("park: %+v", r)
		}
	}
	// Park times must differ, so "oldest" has one answer: each group gets its own minute, in
	// the order it was parked.
	list, err := parking.LoadParked(dir)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC)
	timed := make([]workspaces.ParkedGroup, 0, len(list))
	for i, g := range list {
		timed = append(timed, workspaces.ParkedGroup{ID: g.ID, Number: g.Number, Parked: base.Add(time.Duration(i) * time.Minute)})
	}
	if err := parking.SaveParked(dir, timed); err != nil {
		t.Fatal(err)
	}
	wa.mu.Lock()
	wa.calls = nil
	wa.mu.Unlock()
	return s, wa, dir, community, parked
}

func claimIDs(t testing.TB, dir string) []string {
	t.Helper()
	claims, err := workspaces.LoadClaims(dir)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range claims {
		ids = append(ids, c.ID)
	}
	return ids
}

func fakeCalls(wa *fakeWA) []string {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	return slices.Clone(wa.calls)
}

// otherWorkspace is a second workspace with its own community, so a test can park a group
// that only its starts may take.
const otherWorkspace = "ws_0000000b000000b2"

const otherCommunity = "120363000000000940@g.us"

func saveOtherWorkspace(t *testing.T, dir string) {
	t.Helper()
	if err := workspaces.SaveIn(dir, workspaces.Workspace{ID: otherWorkspace, Root: "/other", Name: "other", Kind: "git", Community: otherCommunity}); err != nil {
		t.Fatal(err)
	}
}

// moveGroup puts a group in another community, as a person does on the phone.
func moveGroup(wa *fakeWA, g, community string) {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	if wa.facts == nil {
		wa.facts = map[string]wsops.GroupFacts{}
	}
	f := wa.facts[g]
	f.Parent = community
	wa.facts[g] = f
}

// parkAt adds a parked entry for group g, parked at the given time, with the next free number.
func parkAt(t *testing.T, dir, g, community string, at time.Time) {
	t.Helper()
	k, err := freeParkedNumber(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := addParked(dir, workspaces.ParkedGroup{ID: g, Number: k, Parked: at, Community: community}); err != nil {
		t.Fatal(err)
	}
}

// parkedEntry is the entry of id in the parked list, or a zero entry.
func parkedEntry(t *testing.T, dir, id string) workspaces.ParkedGroup {
	t.Helper()
	list, err := parking.LoadParked(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range list {
		if g.ID == id {
			return g
		}
	}
	return workspaces.ParkedGroup{}
}

// blockCreates saves a running create cooldown, the way a refused create leaves the guard.
func blockCreates(t *testing.T, s *server) {
	t.Helper()
	now := time.Now().UTC()
	g := chatgroups.GroupCreationGuard{Phase: chatgroups.CreationPhaseBlocked, Policy: chatgroups.CreationPolicy, Repeats: 1, RefusedAt: now, BlockedUntil: now.Add(30 * time.Minute)}
	if err := chatgroups.NewCreationStore(s.dir, s.phone).Save(g); err != nil {
		t.Fatal(err)
	}
}

// An older group of another workspace's community waits, but a start only takes a group of
// the community it wants, and no take sends a link.
func TestTakeParkedGroupTakesTheOldestOfItsCommunity(t *testing.T) {
	s, wa, dir, _, parked := takeRig(t, 2)
	saveOtherWorkspace(t, dir)
	elsewhere := "120363000000000941@g.us"
	moveGroup(wa, elsewhere, otherCommunity)
	parkAt(t, dir, elsewhere, otherCommunity, time.Date(2026, 11, 25, 19, 0, 0, 0, time.UTC))
	counts := groupCounts(t, s)
	r := s.handle(wire.Request{Cmd: "takeparked", To: parkTestWorkspace})
	if !r.OK || r.ID != parked[0] {
		t.Fatalf("take = %+v, want the oldest group of its community %s", r, parked[0])
	}
	wantGroupCounts(t, counts(), map[string]int{"reuse": 1})
	want := []string{"unarchive " + parked[0], "clear " + parked[0]}
	if got := fakeCalls(wa); !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	if got := parkedIDs(t, dir); !slices.Equal(got, []string{parked[1], elsewhere}) {
		t.Fatalf("parked list %v, want %s and %s", got, parked[1], elsewhere)
	}
	if got := claimIDs(t, dir); !slices.Equal(got, []string{parked[0]}) {
		t.Fatalf("claims %v, want %s", got, parked[0])
	}
	if got := orphanIDs(dir); len(got) != 0 {
		t.Fatalf("a take wrote orphan-groups: %v", got)
	}
}

// A start with no workspace wants the shared community of state/groups, and a group in no
// community only when no shared community is saved.
func TestTakeParkedGroupWithNoWorkspaceWantsTheSharedCommunity(t *testing.T) {
	t.Run("a shared community is saved", func(t *testing.T) {
		s, wa, dir, _, parked := takeRig(t, 1)
		saveOtherWorkspace(t, dir)
		elsewhere := "120363000000000941@g.us"
		moveGroup(wa, elsewhere, otherCommunity)
		parkAt(t, dir, elsewhere, otherCommunity, time.Date(2026, 11, 25, 19, 0, 0, 0, time.UTC))
		r := s.handle(wire.Request{Cmd: "takeparked"})
		if !r.OK || r.ID != parked[0] {
			t.Fatalf("take = %+v, want %s", r, parked[0])
		}
		if got := parkedIDs(t, dir); !slices.Equal(got, []string{elsewhere}) {
			t.Fatalf("parked list %v, want %s kept", got, elsewhere)
		}
	})
	t.Run("no shared community is saved", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		g := makeGroup(t, s, "@1")
		if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK {
			t.Fatalf("park: %+v", r)
		}
		saveOtherWorkspace(t, dir)
		elsewhere := "120363000000000941@g.us"
		moveGroup(wa, elsewhere, otherCommunity)
		parkAt(t, dir, elsewhere, otherCommunity, time.Date(2026, 11, 25, 19, 0, 0, 0, time.UTC))
		r := s.handle(wire.Request{Cmd: "takeparked"})
		if !r.OK || r.ID != g {
			t.Fatalf("take = %+v, want the group in no community %s", r, g)
		}
		if got := parkedIDs(t, dir); !slices.Equal(got, []string{elsewhere}) {
			t.Fatalf("parked list %v, want %s kept", got, elsewhere)
		}
	})
}

// The refresh asks WhatsApp where each free entry is before any claim. An entry the older
// code wrote with no community, whose group a person moved, gets the community it is in now.
func TestTakeRefreshCorrectsEveryFreeEntryFirst(t *testing.T) {
	s, wa, dir, community, parked := takeRig(t, 2)
	saveOtherWorkspace(t, dir)
	moveGroup(wa, parked[0], otherCommunity)
	if e := parkedEntry(t, dir, parked[0]); e.Community != "" {
		t.Fatalf("the rig must start from entries with no community: %+v", e)
	}
	r := s.handle(wire.Request{Cmd: "takeparked", To: otherWorkspace})
	if !r.OK || r.ID != parked[0] {
		t.Fatalf("take for the other workspace = %+v, want %s", r, parked[0])
	}
	if e := parkedEntry(t, dir, parked[1]); e.Community != community {
		t.Fatalf("entry %+v, want the community %s written", e, community)
	}
	if r := s.handle(wire.Request{Cmd: "takeparked", To: parkTestWorkspace}); !r.OK || r.ID != parked[1] {
		t.Fatalf("take for the first workspace = %+v, want %s", r, parked[1])
	}
}

// An entry no start could ever match leaves the parked list, with no leave and no message.
func TestTakeDropsEntriesNoStartCanUse(t *testing.T) {
	s, wa, dir, _, parked := takeRig(t, 3)
	nobodys := "120363000000000950@g.us"
	moveGroup(wa, parked[0], nobodys)
	moveGroup(wa, parked[1], "")
	sentBefore := len(wa.sentLines())
	var r daemonapi.Response
	log := stderrOf(t, func() { r = s.handle(wire.Request{Cmd: "takeparked", To: parkTestWorkspace}) })
	if !r.OK || r.ID != parked[2] {
		t.Fatalf("take = %+v, want %s", r, parked[2])
	}
	if got := parkedIDs(t, dir); len(got) != 0 {
		t.Fatalf("parked list %v, want both unusable entries gone", got)
	}
	for _, g := range parked[:2] {
		if !strings.Contains(log, g) {
			t.Fatalf("the log does not name the dropped group %s: %q", g, log)
		}
		for _, line := range wa.sentLines()[sentBefore:] {
			if strings.Contains(line, g) {
				t.Fatalf("a dropped group got %q", line)
			}
		}
	}
	if len(wa.left) != 0 || len(wa.deleted) != 0 {
		t.Fatalf("a dropped group was left %v or deleted %v", wa.left, wa.deleted)
	}
}

// When WhatsApp cannot say where one free entry is, the take hands out nothing, changes
// nothing, and a create follows.
func TestTakeThatCannotAskWhatsAppHandsOutNothing(t *testing.T) {
	s, wa, dir, _, parked := takeRig(t, 1)
	// WhatsApp knows nothing of this group, so asking about it fails.
	parkAt(t, dir, "120363000000000951@g.us", "", time.Date(2026, 11, 25, 21, 0, 0, 0, time.UTC))
	before, err := os.ReadFile(filepath.Join(dir, parking.ParkedGroupsFile))
	if err != nil {
		t.Fatal(err)
	}
	counts := groupCounts(t, s)
	r := s.handle(wire.Request{Cmd: "takeparked", To: parkTestWorkspace})
	if !r.OK || r.ID != "" || !strings.HasPrefix(r.Status, "none") {
		t.Fatalf("take = %+v, want none so a create may follow", r)
	}
	// A take that hands out nothing reused nothing.
	wantGroupCounts(t, counts(), map[string]int{})
	if after, _ := os.ReadFile(filepath.Join(dir, parking.ParkedGroupsFile)); string(after) != string(before) {
		t.Fatalf("the parked list changed:\n%s\nwas\n%s", after, before)
	}
	if len(claimIDs(t, dir)) != 0 || len(fakeCalls(wa)) != 0 {
		t.Fatalf("claims %v calls %v, want none", claimIDs(t, dir), fakeCalls(wa))
	}
	made := len(wa.madeNames)
	got := s.handle(wire.Request{Cmd: "mkgroup", Name: "#2 next"})
	if !got.OK || got.ID == "" || got.ID == parked[0] || len(wa.madeNames) != made+1 {
		t.Fatalf("mkgroup = %+v with %d creates, want one new group", got, len(wa.madeNames)-made)
	}
}

// goneGroupsWA answers the community question for some groups with the error code WhatsApp
// gives for a group a person deleted or left on the phone.
type goneGroupsWA struct {
	*fakeWA
	code int
	gone map[string]bool
}

func (w *goneGroupsWA) GroupFacts(ctx context.Context, jid string) (wsops.GroupFacts, error) {
	if w.gone[jid] {
		return wsops.GroupFacts{}, &whatsmeow.IQError{Code: w.code}
	}
	return w.fakeWA.GroupFacts(ctx, jid)
}

// A person deleted or left a parked group on the phone. Its entry leaves the list with a log
// line and no leave, and the same take hands out the next group of the community. Any other
// error still stops the take. A claimed entry is never asked, so it is never dropped here.
func TestTakeForgetsAParkedGroupThatIsGone(t *testing.T) {
	for _, tc := range []struct {
		code   int
		isGone bool
	}{{404, true}, {403, true}, {400, false}, {500, false}} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			s, wa, dir, community, parked := takeRig(t, 1)
			gone := "120363000000000952@g.us"
			// The gone group was parked first, so a take that kept it would pick it.
			parkAt(t, dir, gone, community, time.Date(2026, 11, 25, 19, 0, 0, 0, time.UTC))
			// A crash after a claim can leave the claimed group in the list too.
			held := "120363000000000953@g.us"
			parkAt(t, dir, held, community, time.Date(2026, 11, 25, 18, 0, 0, 0, time.UTC))
			if err := parking.SaveClaims(dir, []workspaces.ParkedClaim{{ParkedGroup: parkedEntry(t, dir, held), Claimed: time.Now()}}); err != nil {
				t.Fatal(err)
			}
			s.wa = &goneGroupsWA{fakeWA: wa, code: tc.code, gone: map[string]bool{gone: true, held: true}}
			before, err := os.ReadFile(filepath.Join(dir, parking.ParkedGroupsFile))
			if err != nil {
				t.Fatal(err)
			}
			sentBefore := len(wa.sentLines())
			var r daemonapi.Response
			log := stderrOf(t, func() { r = s.handle(wire.Request{Cmd: "takeparked", To: parkTestWorkspace}) })
			if !tc.isGone {
				if !r.OK || r.ID != "" || !strings.HasPrefix(r.Status, "none") {
					t.Fatalf("take = %+v, want none", r)
				}
				if after, _ := os.ReadFile(filepath.Join(dir, parking.ParkedGroupsFile)); string(after) != string(before) {
					t.Fatalf("the parked list changed:\n%s\nwas\n%s", after, before)
				}
				if got := claimIDs(t, dir); !slices.Equal(got, []string{held}) {
					t.Fatalf("claims %v, want only %s", got, held)
				}
				return
			}
			if !r.OK || r.ID != parked[0] {
				t.Fatalf("take = %+v, want the next group %s", r, parked[0])
			}
			if got := parkedIDs(t, dir); !slices.Equal(got, []string{held}) {
				t.Fatalf("parked list %v, want the gone entry out and the claimed one kept", got)
			}
			if !strings.Contains(log, gone) {
				t.Fatalf("the log does not name the gone group %s: %q", gone, log)
			}
			if got := claimIDs(t, dir); !slices.Equal(got, []string{held, parked[0]}) {
				t.Fatalf("claims %v, want %s kept and %s added", got, held, parked[0])
			}
			for _, line := range wa.sentLines()[sentBefore:] {
				if strings.Contains(line, gone) {
					t.Fatalf("the gone group got %q", line)
				}
			}
			if len(wa.left) != 0 || len(wa.deleted) != 0 {
				t.Fatalf("a gone group was left %v or deleted %v", wa.left, wa.deleted)
			}
		})
	}
}

func TestTwoTakesAtOnceGetDifferentGroups(t *testing.T) {
	s, _, dir, _, parked := takeRig(t, 2)
	serveTest(t, s, dir)
	got := make([]string, 2)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, err := newCLI(dir).Ask(wire.Request{Cmd: "takeparked", To: parkTestWorkspace})
			if err == nil && r.OK {
				got[i] = r.ID
			}
		}(i)
	}
	wg.Wait()
	slices.Sort(got)
	want := slices.Clone(parked)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("two takes got %v, want one each of %v", got, want)
	}
	if left := parkedIDs(t, dir); len(left) != 0 {
		t.Fatalf("parked list after two takes: %v", left)
	}
}

// A start with no workspace takes a free parked group before anything else, so a gone simple
// community or a running cooldown never costs a create or a refusal.
func TestTakeParkedGroupWithNoWorkspaceBeforeTheCommunityCheck(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("cooldown %v", blocked), func(t *testing.T) {
			s, wa, dir, community, parked := takeRig(t, 1)
			wa.subErrFor = map[string]error{community: &whatsmeow.IQError{Code: 404, Text: "item-not-found"}}
			if blocked {
				blockCreates(t, s)
			}
			made := len(wa.madeNames)
			r := s.handle(wire.Request{Cmd: "mkgroup", Name: "#2 next"})
			if !r.OK || r.ID != parked[0] || r.Status != "taken" {
				t.Fatalf("mkgroup = %+v, want the parked group %s", r, parked[0])
			}
			if len(wa.madeNames) != made {
				t.Fatalf("a start made %v while a parked group was free", wa.madeNames[made:])
			}
			if len(parkedIDs(t, dir)) != 0 {
				t.Fatalf("parked %v, want the group taken", parkedIDs(t, dir))
			}
		})
	}
}

// lifecycle.FreeDead writes the group id to orphan-groups before it asks for the park. When its CLI is cut
// short after the park, the id stays. The next start takes that group, so the take ends the old
// id, and prune never leaves the group the new session talks in.
func TestTakeOfAGroupACutShortFreeDeadLeftInOrphanGroups(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	old := makeGroup(t, s, "#9 old")
	if err := workspaces.AddOrphanGroup(dir, old); err != nil {
		t.Fatal(err)
	}
	if r := s.handle(wire.Request{Cmd: "park", To: old}); !r.OK {
		t.Fatalf("park: %+v", r)
	}
	startSession(t, dir, "work")
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); got != old {
		t.Fatalf("the next start got %s, want the parked group %s", got, old)
	}
	if got := orphanIDs(dir); len(got) != 0 {
		t.Fatalf("orphan-groups %v after the take, want the old id gone", got)
	}
	c := newCLI(dir)
	var out strings.Builder
	c.Out = &out
	if rc := lifecycle.PruneLeftovers(&c.Env, context.Background()); rc != 0 || len(wa.left) != 0 {
		t.Fatalf("prune leftovers: exit %d, left %v, output %q", rc, wa.left, out.String())
	}
}

// A start that took a parked group but cannot save it in its session folder hands it back, so
// the group is parked again and is never an old group to leave.
func TestTakeReturnsTheGroupWhenTheSessionCannotSaveIt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	g := makeGroup(t, s, "#9 old")
	if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK {
		t.Fatalf("park: %+v", r)
	}
	d := statedir.SessionDir(dir, 1)
	// A session folder nobody may write to makes the save fail. A group file that cannot be
	// read would stop the take itself, so the folder stays readable.
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(d, 0o700) })
	c := newCLI(dir)
	var errOut strings.Builder
	c.Out, c.Err = &errOut, &errOut
	err := lifecycle.MakeGroup(&c.Env, context.Background(), 1, "work", d, harnessrt.Identity{Name: "Claude Code"}, "")
	if err == nil || !strings.Contains(err.Error(), "cannot save group "+g) {
		t.Fatalf("lifecycle.MakeGroup = %v, want the save failure for %s", err, g)
	}
	if got := parkedIDs(t, dir); !slices.Equal(got, []string{g}) {
		t.Fatalf("parked %v, want %s back", got, g)
	}
	if len(claimIDs(t, dir)) != 0 || len(orphanIDs(dir)) != 0 || len(wa.left) != 0 {
		t.Fatalf("claims %v orphans %v left %v, want all empty", claimIDs(t, dir), orphanIDs(dir), wa.left)
	}
}

// A group a start is dressing must never be left by an old record that still names it.
func TestLeaveRefusesAClaimedGroup(t *testing.T) {
	s, wa, _, _, parked := takeRig(t, 1)
	if r := s.handle(wire.Request{Cmd: "takeparked"}); !r.OK || r.ID != parked[0] {
		t.Fatalf("take: %+v", r)
	}
	r := s.handle(wire.Request{Cmd: "leave", To: parked[0]})
	if r.OK || !strings.Contains(r.Error, "taken by a starting session") {
		t.Fatalf("leave of a claimed group = %+v, want a refusal that names the claim", r)
	}
	if len(wa.left) != 0 {
		t.Fatalf("a claimed group was left: %v", wa.left)
	}
}

// workerTakeRig is a ready workspace with one worker group that was parked.
func workerTakeRig(t *testing.T) (*server, *fakeWA, workspaces.Workspace, string) {
	t.Helper()
	s, wa, w := limitNoticeRig(t, true)
	// The rig's fake hands every create the same id, so each one here gets its own.
	made := 0
	wa.makeGroup = func() (string, error) {
		made++
		return fmt.Sprintf("1203630000000003%02d@g.us", made), nil
	}
	first := s.handle(wire.Request{Cmd: "workspacegroup", To: w.ID, Name: "@1"})
	if !first.OK || first.ID == "" {
		t.Fatalf("first worker group: %+v", first)
	}
	if r := s.handle(wire.Request{Cmd: "park", To: first.ID}); !r.OK {
		t.Fatalf("park: %+v", r)
	}
	wa.mu.Lock()
	wa.calls = nil
	wa.mu.Unlock()
	return s, wa, w, first.ID
}

func TestWorkspaceGroupTakesAParkedGroupBeforeCreate(t *testing.T) {
	s, wa, w, parked := workerTakeRig(t)
	made := len(wa.madeNames)
	r := s.handle(wire.Request{Cmd: "workspacegroup", To: w.ID, Name: "@2 next"})
	if !r.OK || r.ID != parked {
		t.Fatalf("worker group = %+v, want the parked group %s", r, parked)
	}
	if len(wa.madeNames) != made {
		t.Fatalf("a group was made while one was parked")
	}
	// The rig's park ran in the workspace community, so its note names the workspace.
	note := strings.Replace(parkedNote, "This group is free.", "This group is free for the `"+w.Name+"` workspace.", 1)
	if got := parkedTexts(wa); !slices.Contains(got, "text "+parked+" "+note) {
		t.Fatalf("park notes %v, want one naming workspace %q", got, w.Name)
	}
	// One rename only: a second one would change the group on the phone for nothing.
	renames := slices.DeleteFunc(fakeCalls(wa), func(c string) bool { return !strings.HasPrefix(c, "rename ") })
	if !slices.Equal(renames, []string{"rename " + parked + " @2 next"}) {
		t.Fatalf("renames of the take %v, want one", renames)
	}
	cur, err := workspaces.LoadIn(s.dir, w.ID)
	if err != nil || !slices.Contains(cur.Groups, parked) {
		t.Fatalf("the workspace does not list the taken group: %v %v", cur.Groups, err)
	}
	if set, _, err := clienv.GroupsIn(s.dir); err != nil || !set[parked] {
		t.Fatalf("the taken group is not one of walkie's groups: %v", err)
	}
}

// A take sends nothing the create cooldown guards, so it works while the cooldown runs.
func TestWorkspaceGroupTakesWhileTheCreateCooldownRuns(t *testing.T) {
	s, wa, w, parked := workerTakeRig(t)
	blockCreates(t, s)
	made := len(wa.madeNames)
	r := s.handle(wire.Request{Cmd: "workspacegroup", To: w.ID, Name: "@2 next"})
	if !r.OK || r.ID != parked {
		t.Fatalf("worker group = %+v, want the parked group %s", r, parked)
	}
	if len(wa.madeNames) != made {
		t.Fatalf("a create went out while the cooldown runs")
	}
}

// A workspace start takes only a group of its own community. With the only parked group in
// another workspace's community it creates, and that group stays parked.
func TestWorkspaceGroupCreatesWhenItsCommunityHasNoParkedGroup(t *testing.T) {
	s, wa, w, parked := workerTakeRig(t)
	saveOtherWorkspace(t, s.dir)
	moveGroup(wa, parked, otherCommunity)
	made := len(wa.madeNames)
	r := s.handle(wire.Request{Cmd: "workspacegroup", To: w.ID, Name: "@2 next"})
	if !r.OK || r.ID == "" || r.ID == parked || len(wa.madeNames) != made+1 {
		t.Fatalf("worker group = %+v with %d creates, want one new group", r, len(wa.madeNames)-made)
	}
	if e := parkedEntry(t, s.dir, parked); e.ID != parked || e.Community != otherCommunity {
		t.Fatalf("entry %+v, want %s parked under %s", e, parked, otherCommunity)
	}
}

// The live bug: a group is parked, the daemon restarts, a start takes the group, and its next
// close must park it again, not leave it. An older build may have marked it left already, so
// the take must clear that mark.
func TestTakeAfterARestartKeepsTheGroupParkable(t *testing.T) {
	s, wa, w, parked := workerTakeRig(t)
	inbox := `{"kind":"msg","chat":"` + parked + `","id":"A","time":1}` + "\n"
	if err := os.WriteFile(filepath.Join(s.dir, "inbox.jsonl"), []byte(inbox), 0600); err != nil {
		t.Fatal(err)
	}
	s.backfillLeft()
	if got := leftGroups(t, s.dir); strings.Contains(got, parked) {
		t.Fatalf("the start marked the parked group left: %q", got)
	}
	// This stands for the mark an older build wrote at its start.
	if err := os.WriteFile(filepath.Join(s.dir, "left-groups"), []byte(parked+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := s.handle(wire.Request{Cmd: "workspacegroup", To: w.ID, Name: "@2 next"}); !r.OK || r.ID != parked {
		t.Fatalf("worker group = %+v, want the parked group %s", r, parked)
	}
	if got := leftGroups(t, s.dir); strings.Contains(got, parked) {
		t.Fatalf("the taken group is still marked left: %q", got)
	}
	r := s.handle(wire.Request{Cmd: "park", To: parked})
	if !r.OK || !strings.HasPrefix(r.Status, "parked") {
		t.Fatalf("park after the take = %+v, want parked", r)
	}
	if len(wa.left) != 0 {
		t.Fatalf("the group was left: %v", wa.left)
	}
}

// A take that hands out nothing must not touch left-groups at all: the marks of other groups
// decide what later closes leave.
func TestTakeThatHandsOutNothingKeepsLeftGroups(t *testing.T) {
	s, wa, w, parked := workerTakeRig(t)
	saveOtherWorkspace(t, s.dir)
	moveGroup(wa, parked, otherCommunity)
	before := []byte(parked + "\n120363000000000505@g.us\n")
	if err := os.WriteFile(filepath.Join(s.dir, "left-groups"), before, 0600); err != nil {
		t.Fatal(err)
	}
	if r := s.takeParked(context.Background(), w.ID); r.ID != "" {
		t.Fatalf("take = %+v, want nothing handed out", r)
	}
	after, err := os.ReadFile(filepath.Join(s.dir, "left-groups"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("left-groups %q, want %q", after, before)
	}
}

// When the take cannot clear the left mark, the group would be left at its next close and
// nobody would know. So the take gives the claim back and hands out nothing.
func TestTakeThatCannotClearTheLeftMarkHandsOutNothing(t *testing.T) {
	for _, c := range []struct {
		name  string
		block func(t *testing.T, dir, g string)
	}{
		{"left-groups cannot be read", func(t *testing.T, dir, g string) {
			if err := os.Mkdir(filepath.Join(dir, "left-groups"), 0700); err != nil {
				t.Fatal(err)
			}
		}},
		{"left-groups cannot be written", func(t *testing.T, dir, g string) {
			if err := os.WriteFile(filepath.Join(dir, "left-groups"), []byte(g+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "left-groups.tmp"), 0700); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, wa, w, parked := workerTakeRig(t)
			c.block(t, s.dir, parked)
			r := s.takeParked(context.Background(), w.ID)
			if !r.OK || r.ID != "" || !strings.HasPrefix(r.Status, "none:") {
				t.Fatalf("take = %+v, want none", r)
			}
			if got := parkedIDs(t, s.dir); !slices.Equal(got, []string{parked}) {
				t.Fatalf("parked %v, want %s back", got, parked)
			}
			if len(claimIDs(t, s.dir)) != 0 {
				t.Fatalf("claims %v, want none", claimIDs(t, s.dir))
			}
			if calls := fakeCalls(wa); slices.Contains(calls, "unarchive "+parked) {
				t.Fatalf("the group was unarchived for a take that failed: %v", calls)
			}
		})
	}
}

// The session saved the group as its own, so the claim is over.
func TestParkedBoundEndsTheClaim(t *testing.T) {
	s, _, dir, _, parked := takeRig(t, 1)
	if r := s.handle(wire.Request{Cmd: "takeparked"}); r.ID != parked[0] {
		t.Fatalf("take: %+v", r)
	}
	if r := s.handle(wire.Request{Cmd: "parkedbound", To: parked[0]}); !r.OK {
		t.Fatalf("parkedbound: %+v", r)
	}
	if len(claimIDs(t, dir)) != 0 || len(parkedIDs(t, dir)) != 0 {
		t.Fatalf("claims %v parked %v, want both empty", claimIDs(t, dir), parkedIDs(t, dir))
	}
}

// wantDressedAsParked checks that group g got the whole dress of a parked group, in order,
// with no unlink: it stays in its community. The note names the workspace the group is in.
func wantDressedAsParked(t *testing.T, calls []string, g string, k int, workspaceName string) {
	t.Helper()
	note := strings.Replace(parkedNote, "This group is free.", "This group is free for the `"+workspaceName+"` workspace.", 1)
	want := []string{
		"clear " + g,
		"text " + g + " " + note,
		"photo " + g,
		"rename " + g + " " + parkedGroupName(k),
		"archive " + g,
	}
	var got []string
	for _, c := range calls {
		if strings.Contains(c, g) {
			got = append(got, c)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("dress of %s\n got %v\nwant %v", g, got, want)
	}
}

// A start that fails after the take gives the group back, dressed as a parked group again:
// free name, no photo, a cleared chat with the note, and archived. It stays in its community.
func TestParkedReturnGivesTheGroupBack(t *testing.T) {
	s, wa, w, parked := workerTakeRig(t)
	if r := s.handle(wire.Request{Cmd: "workspacegroup", To: w.ID, Name: "@2 next"}); r.ID != parked {
		t.Fatalf("take: %+v", r)
	}
	s.wa = textInCallsWA{wa}
	wa.mu.Lock()
	wa.calls = nil
	wa.mu.Unlock()
	if r := s.handle(wire.Request{Cmd: "parkedreturn", To: parked}); !r.OK {
		t.Fatalf("parkedreturn: %+v", r)
	}
	wantDressedAsParked(t, fakeCalls(wa), parked, 1, w.Name)
	if got := parkedIDs(t, s.dir); !slices.Equal(got, []string{parked}) {
		t.Fatalf("parked list %v, want %s", got, parked)
	}
	if len(claimIDs(t, s.dir)) != 0 || len(orphanIDs(s.dir)) != 0 {
		t.Fatalf("claims %v orphans %v, want both empty", claimIDs(t, s.dir), orphanIDs(s.dir))
	}
	if set, _, _ := clienv.GroupsIn(s.dir); set[parked] {
		t.Fatalf("a returned group is still one of walkie's live groups")
	}
	cur, _ := workspaces.LoadIn(s.dir, w.ID)
	if slices.Contains(cur.Groups, parked) {
		t.Fatalf("the workspace still lists the returned group")
	}
	wantParkedWhereWhatsAppSays(t, wa, s.dir)
}

// A group a person moves to another community after the take's refresh fails the workspace
// check. It is given back, dressed as parked, and the start creates a group instead.
func TestWorkspaceGroupGivesBackAGroupThatMovedAndCreates(t *testing.T) {
	s, wa, w, parked := workerTakeRig(t)
	saveOtherWorkspace(t, s.dir)
	// The take clears the chat after its refresh and before the record, so the move lands
	// in between.
	wa.onClear = func(jid string) {
		if jid == parked {
			moveGroup(wa, parked, otherCommunity)
		}
	}
	made := len(wa.madeNames)
	r := s.handle(wire.Request{Cmd: "workspacegroup", To: w.ID, Name: "@2 next"})
	if !r.OK || r.ID == "" || r.ID == parked || len(wa.madeNames) != made+1 {
		t.Fatalf("worker group = %+v with %d creates, want one new group", r, len(wa.madeNames)-made)
	}
	if got := parkedIDs(t, s.dir); !slices.Equal(got, []string{parked}) {
		t.Fatalf("parked list %v, want %s given back", got, parked)
	}
	if len(claimIDs(t, s.dir)) != 0 {
		t.Fatalf("claims %v, want none", claimIDs(t, s.dir))
	}
	if calls := fakeCalls(wa); !slices.Contains(calls, "rename "+parked+" "+parkedGroupName(1)) {
		t.Fatalf("the moved group was not dressed as parked again: %v", calls)
	}
	if set, _, _ := clienv.GroupsIn(s.dir); set[parked] {
		t.Fatalf("a given back group is still one of walkie's live groups")
	}
	if cur, _ := workspaces.LoadIn(s.dir, w.ID); slices.Contains(cur.Groups, parked) {
		t.Fatalf("the workspace lists the moved group")
	}
}

// A claim that no session bound within 10 minutes belongs to a start that died. The pass at
// daemon start gives such a group back; a younger claim, or one a session names, keeps its
// group out of the parked list.
func TestStaleClaimReturnsToParked(t *testing.T) {
	rows := []struct {
		name       string
		age        time.Duration
		named      bool
		pending    bool
		archiveErr bool
		breakFile  bool
		// returned says the group ends parked; claimed says the claim is still there.
		returned, claimed bool
	}{
		{name: "exactly 10 minutes old and no session names it", age: 10 * time.Minute, returned: true},
		{name: "one nanosecond younger stays claimed", age: 10*time.Minute - time.Nanosecond, claimed: true},
		{name: "a session names its group", age: time.Hour, named: true},
		{name: "a pending record still waits for its agent there", age: time.Hour, pending: true},
		{name: "a dress step fails and the group still goes back", age: time.Hour, archiveErr: true, returned: true},
		{name: "the claims cannot be read", age: time.Hour, breakFile: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			s, wa, w, parked := workerTakeRig(t)
			at := time.Unix(1_800_000_000, 0)
			old := parking.ClaimClock
			parking.ClaimClock = func() time.Time { return at }
			t.Cleanup(func() { parking.ClaimClock = old })
			if r := s.handle(wire.Request{Cmd: "workspacegroup", To: w.ID, Name: "@2 next"}); r.ID != parked {
				t.Fatalf("take: %+v", r)
			}
			if row.named {
				if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(s.dir, 2), "group"), parked+"\n"); err != nil {
					t.Fatal(err)
				}
			}
			if row.pending {
				if err := chatgroups.SavePendingGroup(s.dir, chatgroups.PendingGroup{Group: parked, Workspace: w.ID}); err != nil {
					t.Fatal(err)
				}
			}
			if row.breakFile {
				if err := os.WriteFile(filepath.Join(s.dir, workspaces.ParkedClaimsFile), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if row.archiveErr {
				wa.archiveErr = errors.New("archive refused")
			}
			s.wa = textInCallsWA{wa}
			wa.mu.Lock()
			wa.calls = nil
			wa.mu.Unlock()
			parking.ClaimClock = func() time.Time { return at.Add(row.age) }

			log := stderrOf(t, func() { s.returnStaleClaims(context.Background()) })
			if row.archiveErr && !strings.Contains(log, "archive") {
				t.Fatalf("the failed dress step is not in the log: %q", log)
			}

			if row.breakFile {
				if len(fakeCalls(wa)) != 0 || len(parkedIDs(t, s.dir)) != 0 {
					t.Fatalf("an unreadable claim file still moved the group: calls %v", fakeCalls(wa))
				}
				return
			}
			if got := slices.Contains(parkedIDs(t, s.dir), parked); got != row.returned {
				t.Fatalf("group parked = %v, want %v", got, row.returned)
			}
			if got := slices.Contains(claimIDs(t, s.dir), parked); got != row.claimed {
				t.Fatalf("group claimed = %v, want %v", got, row.claimed)
			}
			if len(orphanIDs(s.dir)) != 0 || len(wa.left) != 0 {
				t.Fatalf("a claimed group went to orphan-groups %v or was left %v", orphanIDs(s.dir), wa.left)
			}
			calls := fakeCalls(wa)
			cur, err := workspaces.LoadIn(s.dir, w.ID)
			if err != nil {
				t.Fatal(err)
			}
			if row.returned {
				wantDressedAsParked(t, calls, parked, 1, w.Name)
				if slices.Contains(cur.Groups, parked) {
					t.Fatalf("the workspace still lists the returned group")
				}
				wantParkedWhereWhatsAppSays(t, wa, s.dir)
				return
			}
			if slices.Contains(calls, "archive "+parked) {
				t.Fatalf("a group that stays with its start was archived: %v", calls)
			}
			if !slices.Contains(cur.Groups, parked) {
				t.Fatalf("the workspace lost a group that stays with its start")
			}
			if row.claimed && row.age < 10*time.Minute {
				// A second start must not get a group whose claim is still young.
				if r := s.handle(wire.Request{Cmd: "workspacegroup", To: w.ID, Name: "@3 next"}); r.ID == parked {
					t.Fatalf("a second start got the claimed group: %+v", r)
				}
			}
		})
	}
}
