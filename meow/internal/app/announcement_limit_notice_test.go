package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"walkie/internal/clienv"
	"walkie/internal/wire"

	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// limitNoticeRig is a workspace with an Announcement on record, ready for one session group.
func limitNoticeRig(t *testing.T, withAnnouncement bool) (*server, *fakeWA, workspaces.Workspace) {
	t.Helper()
	s, wa, _, w := announcementRig(t)
	if !withAnnouncement {
		var err error
		w, err = workspaces.Update(s.dir, w.ID, func(cur *workspaces.Workspace) { cur.Announcement = "" })
		if err != nil {
			t.Fatal(err)
		}
	}
	return s, wa, w
}

// askGroup asks the daemon for one session group of the workspace, the way a start does.
func askGroup(t *testing.T, s *server, w workspaces.Workspace, name string) daemonapi.Response {
	t.Helper()
	return askGroupWith(t, s, w, name, context.Background())
}

// askGroupWith is askGroup with the caller's context, so a test can end the request early.
func askGroupWith(t *testing.T, s *server, w workspaces.Workspace, name string, ctx context.Context) daemonapi.Response {
	t.Helper()
	set, community, err := clienv.GroupsIn(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	return s.workspaceGroup(ctx, wire.Request{Cmd: "mkgroup", To: w.ID, Name: name}, set, community)
}

// assertNoNotice checks that the Announcement outbox is empty and no notice was recorded.
func assertNoNotice(t *testing.T, s *server, w workspaces.Workspace, announce string) {
	t.Helper()
	if got := announcementNotices(t, s, announce); len(got) != 0 {
		t.Fatalf("notices %q, want none", got)
	}
	after, err := workspaces.LoadIn(s.dir, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LimitNoticeName != "" || !after.LimitNoticeUntil.IsZero() {
		t.Fatalf("a notice was recorded: %q %v", after.LimitNoticeName, after.LimitNoticeUntil)
	}
}

// announcementNotices lists the texts waiting in the outbox for the Announcement.
func announcementNotices(t *testing.T, s *server, announce string) []string {
	t.Helper()
	items, err := s.out.Items(announce)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, it := range items {
		texts = append(texts, it.Req.Text)
	}
	return texts
}

func TestLimitNoticeRateLimitPostsNameAndLocalTime(t *testing.T) {
	s, wa, w := limitNoticeRig(t, true)
	wa.makeGroup = func() (string, error) { return "", whatsmeow.ErrIQRateOverLimit }
	if got := askGroup(t, s, w, "lucky-otter"); got.OK {
		t.Fatalf("a rate-limited create passed: %+v", got)
	}
	g, err := chatgroups.NewCreationStore(s.dir, s.phone).Load()
	if err != nil || g.BlockedUntil.IsZero() {
		t.Fatalf("no block saved: %+v %v", g, err)
	}
	want := `Group "lucky-otter" is held by the WhatsApp limit until ` + g.BlockedUntil.Local().Format("15:04") +
		`. Reply here to get a new session once that time passes.`
	if got := announcementNotices(t, s, w.Announcement); len(got) != 1 || got[0] != want {
		t.Fatalf("notices %q, want one %q", got, want)
	}
}

// A broken count refuses every create until a person fixes it on the computer, so the notice
// says that and names no time, even while a cooldown runs beside it.
func TestLimitNoticeBrokenCountSaysFixItOnTheComputer(t *testing.T) {
	want := `Group "lucky-otter" was not made: walkie's create count file is broken, so no group can be made until it is fixed on the computer. Run walkie group-create status there to see the file.`
	for shape := range brokenCounts {
		for _, cooling := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, cooldown %v", shape, cooling), func(t *testing.T) {
				s, wa, w := limitNoticeRig(t, true)
				breakCount(t, s, shape)
				if cooling {
					store := chatgroups.NewCreationStore(s.dir, s.phone)
					g := chatgroups.GroupCreationGuard{Account: chatgroups.CanonicalAccount(s.phone),
						BlockedUntil: time.Now().UTC().Add(20 * time.Minute), Policy: chatgroups.CreationPolicy}
					if err := store.Save(g); err != nil {
						t.Fatal(err)
					}
				}
				if got := askGroup(t, s, w, "lucky-otter"); got.OK || wa.makeCount != 0 {
					t.Fatalf("a broken count let the create through: %+v", got)
				}
				if got := announcementNotices(t, s, w.Announcement); len(got) != 1 || got[0] != want {
					t.Fatalf("notices %q, want one %q", got, want)
				}
			})
		}
	}
}

func TestLimitNoticeEndedRequestPostsNothing(t *testing.T) {
	s, wa, w := limitNoticeRig(t, true)
	wa.makeGroup = func() (string, error) { return "", whatsmeow.ErrIQRateOverLimit }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := askGroupWith(t, s, w, "lucky-otter", ctx)
	if got.OK || got.Error != chatgroups.RequestEndedBeforeCall {
		t.Fatalf("reply %+v, want %q", got, chatgroups.RequestEndedBeforeCall)
	}
	assertNoNotice(t, s, w, w.Announcement)
}

// lowBudgetRig is a limit notice rig on the real budget and a pinned clock, whose WhatsApp hands
// out group ids that never clash with the rig's own groups.
func lowBudgetRig(t *testing.T, start time.Time) (*server, *fakeWA, workspaces.Workspace, *time.Time) {
	t.Helper()
	realBudget(t)
	now := budgetClock(t, start)
	s, wa, w := limitNoticeRig(t, true)
	made := 0
	wa.makeGroup = func() (string, error) {
		made++
		return fmt.Sprintf("1203630000000002%02d@g.us", made), nil
	}
	return s, wa, w, now
}

// lowBudgetText is the notice for one create left until the given time.
func lowBudgetText(until time.Time) string {
	return `Only one new group is left in walkie's budget until ` + until.Local().Format("15:04") +
		`. Stop making groups on the phone: type /start to get a session.`
}

// askGroups makes n creates through the workspace, five minutes apart from start, so all of
// them land inside one hour.
func askGroups(t *testing.T, s *server, w workspaces.Workspace, now *time.Time, start time.Time, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		*now = start.Add(time.Duration(i) * 5 * time.Minute)
		if got := askGroup(t, s, w, "work"); !got.OK {
			t.Fatalf("create %d: %+v", i+1, got)
		}
	}
}

func TestLimitNoticeOneCreateLeftInTheHour(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	s, _, w, now := lowBudgetRig(t, start)
	askGroups(t, s, w, now, start, chatgroups.CreatesPerHour-2)
	if got := announcementNotices(t, s, w.Announcement); len(got) != 0 {
		t.Fatalf("notices %q with two creates left", got)
	}
	*now = start.Add(time.Duration(chatgroups.CreatesPerHour-2) * 5 * time.Minute)
	askGroup(t, s, w, "next-to-last")
	// The hour frees a create once the first one is an hour old.
	want := lowBudgetText(start.Add(time.Hour))
	if got := announcementNotices(t, s, w.Announcement); len(got) != 1 || got[0] != want {
		t.Fatalf("notices %q, want one %q", got, want)
	}
	// The last create of the hour leaves none, which is the refusal's job, not this notice's.
	*now = start.Add(time.Duration(chatgroups.CreatesPerHour-1) * 5 * time.Minute)
	askGroup(t, s, w, "last")
	if got := announcementNotices(t, s, w.Announcement); len(got) != 1 {
		t.Fatalf("notices %q, want still one", got)
	}
}

// A budget refusal has its own true text; it is never the unknown outcome one.
func TestLimitNoticeBudgetRefusalSaysWhenTheNextCreateIsAllowed(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	s, wa, w, now := lowBudgetRig(t, start)
	for i := 0; i < chatgroups.CreatesPerHour; i++ {
		*now = start.Add(time.Duration(i) * time.Minute)
		askGroup(t, s, w, "work")
	}
	*now = start.Add(5 * time.Minute)
	if got := askGroup(t, s, w, "lucky-otter"); got.OK || wa.makeCount != chatgroups.CreatesPerHour {
		t.Fatalf("a create over the budget passed: %+v, %d calls", got, wa.makeCount)
	}
	want := `Group "lucky-otter" was not made: walkie's create budget is used up until ` + start.Add(time.Hour).Local().Format("15:04") +
		`. Resume a paused session, or close an idle session so its group is parked.`
	got := announcementNotices(t, s, w.Announcement)
	if len(got) != 2 || got[1] != want {
		t.Fatalf("notices %q, want the low notice then %q", got, want)
	}
	// The same refusal again is not repeated.
	askGroup(t, s, w, "lucky-otter")
	if got := announcementNotices(t, s, w.Announcement); len(got) != 2 {
		t.Fatalf("notices %q, want still two", got)
	}
}

// A cooldown can run while a create attempt is still open, as an older build left it after a
// rate-limited link-back. When the cooldown ends the attempt still refuses, so the
// Announcement must not name that time.
func TestLimitNoticeCooldownWithAnOpenAttemptPostsResolveText(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	s, wa, w, now := lowBudgetRig(t, start)
	wa.makeGroup = func() (string, error) { return "", errors.New("context deadline exceeded") }
	askGroup(t, s, w, "first")
	store := chatgroups.NewCreationStore(s.dir, s.phone)
	g, err := store.Load()
	if err != nil || g.Attempt == "" {
		t.Fatalf("the timed out create left no open attempt: %+v %v", g, err)
	}
	*now = start.Add(time.Minute)
	// The guard is saved as it is, the open attempt kept beside the cooldown.
	g.Phase, g.Policy, g.Repeats = chatgroups.CreationPhaseBlocked, chatgroups.CreationPolicy, 1
	g.RefusedAt, g.BlockedUntil = now.UTC(), now.Add(30*time.Minute).UTC()
	if err := store.Save(g); err != nil {
		t.Fatal(err)
	}
	*now = start.Add(2 * time.Minute)
	resp := askGroup(t, s, w, "next")
	want := "NOT CREATED: group creation attempt " + g.Attempt + " is unresolved; resolve it with walkie group-create"
	if resp.OK || resp.Error != want {
		t.Fatalf("refusal %q, want %q", resp.Error, want)
	}
	notices := announcementNotices(t, s, w.Announcement)
	wantNotice := `Group "next" was not made: the last group create has an unknown outcome. Run walkie group-create resolve on the computer first.`
	if len(notices) == 0 || notices[len(notices)-1] != wantNotice {
		t.Fatalf("notices %q, want the last one %q", notices, wantNotice)
	}
}

func nameSession(t *testing.T, dir string, n int, name string) {
	t.Helper()
	if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, n), "name"), name+"\n"); err != nil {
		t.Fatal(err)
	}
}
