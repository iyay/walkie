package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"walkie/internal/clienv"
	"walkie/internal/wire"

	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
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

func TestLimitNoticeSameNameSameBlockIsNotRepeated(t *testing.T) {
	s, wa, w := limitNoticeRig(t, true)
	wa.makeGroup = func() (string, error) { return "", whatsmeow.ErrIQRateOverLimit }
	askGroup(t, s, w, "lucky-otter")
	if got := askGroup(t, s, w, "lucky-otter"); got.OK {
		t.Fatalf("a blocked create passed: %+v", got)
	}
	if got := announcementNotices(t, s, w.Announcement); len(got) != 1 {
		t.Fatalf("notices %q, want one", got)
	}
}

func TestLimitNoticeOtherNameInSameBlockGetsItsOwnNotice(t *testing.T) {
	s, wa, w := limitNoticeRig(t, true)
	wa.makeGroup = func() (string, error) { return "", whatsmeow.ErrIQRateOverLimit }
	askGroup(t, s, w, "lucky-otter")
	askGroup(t, s, w, "brave-heron")
	got := announcementNotices(t, s, w.Announcement)
	if len(got) != 2 || !strings.Contains(got[1], `"brave-heron"`) {
		t.Fatalf("notices %q, want a second one for brave-heron", got)
	}
}

func TestLimitNoticeUnknownOutcomePostsResolveText(t *testing.T) {
	s, wa, w := limitNoticeRig(t, true)
	wa.makeGroup = func() (string, error) { return "", errors.New("timed out") }
	if got := askGroup(t, s, w, "lucky-otter"); got.OK {
		t.Fatalf("an unknown outcome passed: %+v", got)
	}
	want := `Group "lucky-otter" was not made: the last group create has an unknown outcome. Run walkie group-create resolve on the computer first.`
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

func TestLimitNoticeNoAnnouncementPostsNothing(t *testing.T) {
	s, wa, full := limitNoticeRig(t, true)
	// Keep the old Announcement so the test can check nothing went there.
	announce := full.Announcement
	w, err := workspaces.Update(s.dir, full.ID, func(cur *workspaces.Workspace) { cur.Announcement = "" })
	if err != nil {
		t.Fatal(err)
	}
	wa.makeGroup = func() (string, error) { return "", whatsmeow.ErrIQRateOverLimit }
	if got := askGroup(t, s, w, "lucky-otter"); got.OK {
		t.Fatalf("a rate-limited create passed: %+v", got)
	}
	assertNoNotice(t, s, w, announce)
}

func TestLimitNoticeNoDispatcherPostsNothing(t *testing.T) {
	s, wa, full := limitNoticeRig(t, true)
	w, err := workspaces.Update(s.dir, full.ID, func(cur *workspaces.Workspace) { cur.DispatcherSession = 0 })
	if err != nil {
		t.Fatal(err)
	}
	wa.makeGroup = func() (string, error) { return "", whatsmeow.ErrIQRateOverLimit }
	if got := askGroup(t, s, w, "lucky-otter"); got.OK {
		t.Fatalf("a rate-limited create passed: %+v", got)
	}
	assertNoNotice(t, s, w, w.Announcement)
}

func TestLimitNoticeBadRequestPostsNothing(t *testing.T) {
	s, wa, w := limitNoticeRig(t, true)
	wa.makeGroup = func() (string, error) { return "", &whatsmeow.IQError{Code: 400, Text: "bad-request"} }
	if got := askGroup(t, s, w, "lucky-otter"); got.OK {
		t.Fatalf("a refused create passed: %+v", got)
	}
	assertNoNotice(t, s, w, w.Announcement)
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

func TestLimitNoticeSuccessPostsNothing(t *testing.T) {
	s, wa, w := limitNoticeRig(t, true)
	wa.makeGroup = func() (string, error) { return "120363000000000041@g.us", nil }
	askGroup(t, s, w, "lucky-otter")
	if got := announcementNotices(t, s, w.Announcement); len(got) != 0 {
		t.Fatalf("notices %q after a success", got)
	}
}

func TestLimitNoticeRecordKeepsNameAndBlock(t *testing.T) {
	s, wa, w := limitNoticeRig(t, true)
	wa.makeGroup = func() (string, error) { return "", whatsmeow.ErrIQRateOverLimit }
	askGroup(t, s, w, "lucky-otter")
	after, err := workspaces.LoadIn(s.dir, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := chatgroups.NewCreationStore(s.dir, s.phone).Load()
	if after.LimitNoticeName != "lucky-otter" || !after.LimitNoticeUntil.Equal(g.BlockedUntil) {
		t.Fatalf("record %q %v, want lucky-otter %v", after.LimitNoticeName, after.LimitNoticeUntil, g.BlockedUntil)
	}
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

func TestLimitNoticeOneCreateLeftInTheDay(t *testing.T) {
	start := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	s, _, w, now := lowBudgetRig(t, start)
	// An hour apart, so the hour never runs low and every create still falls in one day.
	for i := 0; i < chatgroups.CreatesPerDay-2; i++ {
		*now = start.Add(time.Duration(i) * time.Hour)
		askGroup(t, s, w, "work")
	}
	if got := announcementNotices(t, s, w.Announcement); len(got) != 0 {
		t.Fatalf("notices %q with two creates left in the day", got)
	}
	*now = start.Add(time.Duration(chatgroups.CreatesPerDay-2) * time.Hour)
	askGroup(t, s, w, "work")
	want := lowBudgetText(start.Add(24 * time.Hour))
	if got := announcementNotices(t, s, w.Announcement); len(got) != 1 || got[0] != want {
		t.Fatalf("notices %q, want one %q", got, want)
	}
}

// One notice per budget window for the account: a second look in the same window, from the same
// workspace or another one, posts nothing.
func TestLimitNoticeOncePerWindow(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	s, _, w, now := lowBudgetRig(t, start)
	askGroups(t, s, w, now, start, chatgroups.CreatesPerHour-1)
	other := secondAnnouncement(t, s)
	s.noticeBudgetLow(w.ID)
	s.noticeBudgetLow(other.ID)
	if got := announcementNotices(t, s, w.Announcement); len(got) != 1 {
		t.Fatalf("notices %q, want one", got)
	}
	if got := announcementNotices(t, s, other.Announcement); len(got) != 0 {
		t.Fatalf("the second workspace heard %q in the same window", got)
	}
}

func TestLimitNoticeOneLeftNoDispatcherPostsNothing(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	s, _, full, now := lowBudgetRig(t, start)
	w, err := workspaces.Update(s.dir, full.ID, func(cur *workspaces.Workspace) { cur.DispatcherSession = 0 })
	if err != nil {
		t.Fatal(err)
	}
	askGroups(t, s, w, now, start, chatgroups.CreatesPerHour-1)
	if got := announcementNotices(t, s, w.Announcement); len(got) != 0 {
		t.Fatalf("notices %q with no dispatcher", got)
	}
	// Nothing went out, so no window may silence a later notice.
	if until, err := chatgroups.NewCreationStore(s.dir, s.phone).NoticeWindow(); err != nil || !until.IsZero() {
		t.Fatalf("a window %v was saved with no notice sent: %v", until, err)
	}
}

func TestLimitNoticeOneLeftWithNoWorkspacePostsNothing(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	s, _, w, _ := lowBudgetRig(t, start)
	// One create short of a full hour, the point where a workspace create would bring the notice.
	for i := 0; i < chatgroups.CreatesPerHour-1; i++ {
		if got := budgetCreate(t, s, "work"); !got.OK {
			t.Fatalf("plain create: %+v", got)
		}
	}
	if got := announcementNotices(t, s, w.Announcement); len(got) != 0 {
		t.Fatalf("a create with no workspace posted %q", got)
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

// secondAnnouncement is another workspace with its own Announcement and a bound dispatcher.
func secondAnnouncement(t *testing.T, s *server) workspaces.Workspace {
	t.Helper()
	ws := savedWorkspace(t, s.dir, "other-agent")
	ws.Community = "120363000000000301@g.us"
	ws.Announcement = "120363000000000302@g.us"
	ws.Stage = wsops.StageAnnouncement
	ws.DispatcherSession = 3
	if err := workspaces.SaveIn(s.dir, ws); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(s.dir, "sessions", "3")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"workspace": ws.ID, "group": "120363000000000303@g.us", "role": "dispatcher"} {
		if err := statedir.WriteFile(filepath.Join(d, name), text+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := statedir.WriteFile(filepath.Join(d, "sent-ids"), ""); err != nil {
		t.Fatal(err)
	}
	clienv.TouchSeen(d)
	if delivery.ReadSessions(s.dir, time.Now()).Channel[ws.Announcement] == 0 {
		t.Fatal("the second workspace has no dispatcher on its Announcement")
	}
	return ws
}

// A group made on the phone in the workspace's community is the create the notice warns about,
// so it can bring the notice too.
func TestLimitNoticeOneLeftAfterAPhoneCreate(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	s, _, w, now := lowBudgetRig(t, start)
	askGroups(t, s, w, now, start, chatgroups.CreatesPerHour-2)
	user, _ := s.wa.Self()
	s.background = func(func()) {}
	s.onJoinedGroup(chatgroups.PhoneGroup{ID: "120363000000000401@g.us", Type: "new", Senders: []string{user}, Parent: w.Community})
	want := lowBudgetText(start.Add(time.Hour))
	if got := announcementNotices(t, s, w.Announcement); len(got) != 1 || got[0] != want {
		t.Fatalf("notices %q, want one %q", got, want)
	}
}

// The reviewer's first case: the last create of the hour times out and its join event counts
// it, so the budget is full while the attempt is open. The open attempt needs a person, so the
// caller and the Announcement both hear the resolve text, never the budget's time.
func TestLimitNoticeOpenAttemptWithAFullBudgetPostsResolveText(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	s, wa, w, now := lowBudgetRig(t, start)
	askGroups(t, s, w, now, start, chatgroups.CreatesPerHour-1)
	wa.makeGroup = func() (string, error) { return "", errors.New("context deadline exceeded") }
	*now = start.Add(time.Duration(chatgroups.CreatesPerHour-1) * 5 * time.Minute)
	askGroup(t, s, w, "last")
	user, _ := s.wa.Self()
	s.background = func(func()) {}
	s.onJoinedGroup(chatgroups.PhoneGroup{ID: "120363000000000777@g.us", Type: "new", Senders: []string{user}, Parent: w.Community})
	if got, err := chatgroups.NewCreationStore(s.dir, s.phone).LoadCreates(); err != nil || len(got) != chatgroups.CreatesPerHour {
		t.Fatalf("the hour holds %d creates, want a full %d: %v", len(got), chatgroups.CreatesPerHour, err)
	}
	g, err := chatgroups.NewCreationStore(s.dir, s.phone).Load()
	if err != nil || g.Attempt == "" {
		t.Fatalf("the timed out create left no open attempt: %+v %v", g, err)
	}
	*now = start.Add(time.Duration(chatgroups.CreatesPerHour) * 5 * time.Minute)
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

// A full budget and a longer cooldown: the Announcement names the cooldown's end, the later of
// the two, so the person does not reply at a time that is still refused.
func TestLimitNoticeFullBudgetAndALongerCooldownNamesTheCooldown(t *testing.T) {
	fixedLocal(t)
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	s, wa, w, now := lowBudgetRig(t, start)
	for i := 0; i < chatgroups.CreatesPerHour-1; i++ {
		*now = start.Add(time.Duration(i) * time.Minute)
		askGroup(t, s, w, "work")
	}
	wa.makeGroup = func() (string, error) { return "", whatsmeow.ErrIQRateOverLimit }
	*now = start.Add(2 * time.Minute)
	askGroup(t, s, w, "first-limit")
	*now = start.Add(33 * time.Minute)
	askGroup(t, s, w, "second-limit")
	user, _ := s.wa.Self()
	s.background = func(func()) {}
	*now = start.Add(34 * time.Minute)
	s.onJoinedGroup(chatgroups.PhoneGroup{ID: "120363000000000401@g.us", Type: "new", Senders: []string{user}, Parent: w.Community})
	*now = start.Add(35 * time.Minute)
	askGroup(t, s, w, "lucky-otter")
	until := start.Add(33*time.Minute + 2*time.Hour)
	want := `Group "lucky-otter" is held by the WhatsApp limit until ` + until.Local().Format("15:04") +
		`. Reply here to get a new session once that time passes.`
	notices := announcementNotices(t, s, w.Announcement)
	if len(notices) == 0 || notices[len(notices)-1] != want {
		t.Fatalf("notices %q, want the last one %q", notices, want)
	}
	// Status names the same clock time as the notice, so the phone and the computer agree.
	serveTest(t, s, s.dir)
	_, out, errOut := runTestCLI(t, s.dir, "group-create", "status")
	if !strings.Contains(out, "blocked until "+until.Local().Format("2006-01-02 15:04")) {
		t.Fatalf("status %q (%q), want the notice time %s", out, errOut, until.Local().Format("15:04"))
	}
}
