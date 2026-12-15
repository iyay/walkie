package app

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/report"
	"walkie/internal/wire"
)

// budgetAtStart is what the budget limits hold before init below raises them. Package
// variables get their values before any init runs, so this is the production default.
var budgetAtStart = [2]int{chatgroups.CreateHourLimit, chatgroups.CreateDayLimit}

// Old tests make many groups on one test server, and the budget is not what they test. So the
// whole test binary starts with limits nobody reaches; each budget test puts the real ones back.
func init() {
	chatgroups.CreateHourLimit, chatgroups.CreateDayLimit = 1000, 1000
}

// realBudget puts the policy limits back for one test, and the raised ones after it.
func realBudget(t *testing.T) {
	t.Helper()
	oldHour, oldDay := chatgroups.CreateHourLimit, chatgroups.CreateDayLimit
	chatgroups.CreateHourLimit, chatgroups.CreateDayLimit = chatgroups.CreatesPerHour, chatgroups.CreatesPerDay
	t.Cleanup(func() { chatgroups.CreateHourLimit, chatgroups.CreateDayLimit = oldHour, oldDay })
}

// The daemon starts with the policy limits, never the raised test ones.
func TestBudgetDefaultsAreThePolicy(t *testing.T) {
	// This is the one test that names the numbers, so moving them is always a choice made on
	// purpose. The owner raised them from 3 and 10 on 2026-12-11.
	if chatgroups.CreatesPerHour != 6 || chatgroups.CreatesPerDay != 20 {
		t.Fatalf("policy is %d per hour and %d per day, want 6 and 20", chatgroups.CreatesPerHour, chatgroups.CreatesPerDay)
	}
	if budgetAtStart != [2]int{chatgroups.CreatesPerHour, chatgroups.CreatesPerDay} {
		t.Fatalf("the limits start at %v, want the policy %d and %d", budgetAtStart, chatgroups.CreatesPerHour, chatgroups.CreatesPerDay)
	}
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	budgetClock(t, start)
	oldHour, oldDay := chatgroups.CreateHourLimit, chatgroups.CreateDayLimit
	chatgroups.CreateHourLimit, chatgroups.CreateDayLimit = budgetAtStart[0], budgetAtStart[1]
	t.Cleanup(func() { chatgroups.CreateHourLimit, chatgroups.CreateDayLimit = oldHour, oldDay })
	s, wa, _ := newTestServer(t)
	for i := 0; i < chatgroups.CreatesPerHour; i++ {
		if resp := budgetCreate(t, s, "Work"); !resp.OK {
			t.Fatalf("create %d: %+v", i+1, resp)
		}
	}
	wantBudgetRefusal(t, budgetCreate(t, s, "Over"), start.Add(time.Hour))
	if wa.makeCount != chatgroups.CreatesPerHour {
		t.Fatalf("WhatsApp was asked %d times, want %d", wa.makeCount, chatgroups.CreatesPerHour)
	}
}

// budgetClock pins the clock the create budget reads, so a test can stand exactly on the
// edge of an hour or a day.
func budgetClock(t *testing.T, start time.Time) *time.Time {
	t.Helper()
	current := start
	old := chatgroups.CreationClock
	chatgroups.CreationClock = func() time.Time { return current }
	t.Cleanup(func() { chatgroups.CreationClock = old })
	return &current
}

// budgetCreate asks for one session group the way a start does, and confirms it when it was
// made, so the next create is not held by an open attempt.
func budgetCreate(t *testing.T, s *server, name string) daemonapi.Response {
	t.Helper()
	resp := s.handle(wire.Request{Cmd: "mkgroup", Name: name})
	if resp.OK && resp.Attempt != "" {
		if ok := s.handle(wire.Request{Cmd: "groupregistered", To: resp.Attempt}); !ok.OK {
			t.Fatalf("groupregistered %q: %+v", name, ok)
		}
	}
	return resp
}

// wantBudgetRefusal checks the refusal names the next allowed time and both ways out.
func wantBudgetRefusal(t *testing.T, resp daemonapi.Response, next time.Time) {
	t.Helper()
	if resp.OK || resp.ID != "" {
		t.Fatalf("a create over the budget was made: %+v", resp)
	}
	for _, want := range []string{"NOT CREATED:", next.UTC().Format(time.RFC3339), "resume a paused session", "close an idle session"} {
		if !strings.Contains(resp.Error, want) {
			t.Fatalf("refusal %q does not say %q", resp.Error, want)
		}
	}
	if !chatgroups.GuardRefused(resp.Error) {
		t.Fatalf("a start must read the budget refusal as a guard refusal: %q", resp.Error)
	}
}

func TestBudgetRefusesTheCreateOverTheHour(t *testing.T) {
	realBudget(t)
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	now := budgetClock(t, start)
	s, wa, _ := newTestServer(t)
	// Five minutes apart, so every create of a full hour lands well inside it.
	for i := 0; i < chatgroups.CreatesPerHour; i++ {
		*now = start.Add(time.Duration(i) * 5 * time.Minute)
		if resp := budgetCreate(t, s, "Work"); !resp.OK {
			t.Fatalf("create %d inside the budget: %+v", i+1, resp)
		}
	}
	// One moment before the first create is an hour old, the hour is still full.
	*now = start.Add(time.Hour - time.Nanosecond)
	wantBudgetRefusal(t, budgetCreate(t, s, "Over"), start.Add(time.Hour))
	if wa.makeCount != chatgroups.CreatesPerHour {
		t.Fatalf("WhatsApp was asked %d times, want %d", wa.makeCount, chatgroups.CreatesPerHour)
	}
	// A community spends the same budget, so it is refused the same way.
	wantBudgetRefusal(t, s.handle(wire.Request{Cmd: "mkcommunity", Name: "Shared"}), start.Add(time.Hour))
	if wa.makeCount != chatgroups.CreatesPerHour {
		t.Fatalf("a refused community reached WhatsApp: %d calls", wa.makeCount)
	}
	// Exactly an hour after the first create, that create leaves the hour.
	*now = start.Add(time.Hour)
	if resp := budgetCreate(t, s, "Over"); !resp.OK {
		t.Fatalf("create once the first is an hour old: %+v", resp)
	}
	if wa.makeCount != chatgroups.CreatesPerHour+1 {
		t.Fatalf("WhatsApp was asked %d times, want %d", wa.makeCount, chatgroups.CreatesPerHour+1)
	}
}

func TestBudgetRefusesTheCreateOverTheDay(t *testing.T) {
	realBudget(t)
	start := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	now := budgetClock(t, start)
	s, wa, _ := newTestServer(t)
	// An hour apart, so the hour budget never stops these and all of them fall in one day.
	for i := 0; i < chatgroups.CreatesPerDay; i++ {
		*now = start.Add(time.Duration(i) * time.Hour)
		if resp := budgetCreate(t, s, "Work"); !resp.OK {
			t.Fatalf("create %d inside the day: %+v", i+1, resp)
		}
	}
	*now = start.Add(24*time.Hour - time.Nanosecond)
	wantBudgetRefusal(t, budgetCreate(t, s, "Over"), start.Add(24*time.Hour))
	if wa.makeCount != chatgroups.CreatesPerDay {
		t.Fatalf("WhatsApp was asked %d times, want %d", wa.makeCount, chatgroups.CreatesPerDay)
	}
	*now = start.Add(24 * time.Hour)
	if resp := budgetCreate(t, s, "Over"); !resp.OK {
		t.Fatalf("create once the first is a day old: %+v", resp)
	}
}

// When both the hour and the day are full, the refusal names the later of the two times.
func TestBudgetRefusalNamesTheLaterTime(t *testing.T) {
	realBudget(t)
	start := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	now := budgetClock(t, start)
	s, _, _ := newTestServer(t)
	// Creates an hour apart from midnight, then a full hour of them close together from 20:00:
	// the day is full and so is the hour.
	var at []time.Duration
	for i := 0; i < chatgroups.CreatesPerDay-chatgroups.CreatesPerHour; i++ {
		at = append(at, time.Duration(i)*time.Hour)
	}
	for i := 0; i < chatgroups.CreatesPerHour; i++ {
		at = append(at, 20*time.Hour+time.Duration(i)*time.Minute)
	}
	for i, d := range at {
		*now = start.Add(d)
		if resp := budgetCreate(t, s, "Work"); !resp.OK {
			t.Fatalf("create %d: %+v", i+1, resp)
		}
	}
	// The hour frees up at 21:00, the day only at 24:00.
	*now = start.Add(20*time.Hour + 30*time.Minute)
	wantBudgetRefusal(t, budgetCreate(t, s, "Over"), start.Add(24*time.Hour))
}

// Only a group WhatsApp returned counts, and each group id counts once.
func TestBudgetCountsEachReturnedGroupOnce(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	budgetClock(t, start)
	s, wa, dir := newTestServer(t)
	// A definite refusal made no group, so it spends nothing.
	wa.makeGroup = func() (string, error) { return "", &whatsmeow.IQError{Code: 400, Text: "bad-request"} }
	for i := 0; i < 4; i++ {
		if resp := budgetCreate(t, s, "Bad"); resp.OK {
			t.Fatalf("a refused create looked made: %+v", resp)
		}
	}
	store := chatgroups.NewCreationStore(dir, s.phone)
	if got, err := store.LoadCreates(); err != nil || len(got) != 0 {
		t.Fatalf("refused creates were counted: %+v %v", got, err)
	}
	// The same group id counted twice is still one create.
	for i := 0; i < 2; i++ {
		if err := store.CountCreate("120363000000000077@g.us"); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := store.LoadCreates(); err != nil || len(got) != 1 {
		t.Fatalf("one group id counted %d times: %v", len(got), err)
	}
	// An empty id is no group, so it never counts.
	if err := store.CountCreate(""); err == nil {
		t.Fatal("an empty group id was counted")
	}
	wa.makeGroup = nil
	if resp := budgetCreate(t, s, "Work"); !resp.OK {
		t.Fatalf("create: %+v", resp)
	}
	got, err := store.LoadCreates()
	if err != nil || len(got) != 2 || got[1].Group != lastFakeGroup(wa) || !got[1].At.Equal(start) {
		t.Fatalf("the made group was not counted at the time it came back: %+v %v", got, err)
	}
}

// lastFakeGroup is the last id the fake WhatsApp handed out.
func lastFakeGroup(wa *fakeWA) string {
	return "12036300000000000" + string(rune('0'+wa.nextGroup)) + "@g.us"
}

// The count is a file in state/group-create, so a daemon restart keeps it.
func TestBudgetSurvivesARestart(t *testing.T) {
	realBudget(t)
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	budgetClock(t, start)
	s, wa, dir := newTestServer(t)
	for i := 0; i < chatgroups.CreatesPerHour; i++ {
		if resp := budgetCreate(t, s, "Work"); !resp.OK {
			t.Fatalf("create %d: %+v", i+1, resp)
		}
	}
	file := chatgroups.NewCreationStore(dir, s.phone).Creates
	if filepath.Dir(file) != filepath.Join(dir, "group-create") {
		t.Fatalf("the count is saved at %s, not in state/group-create", file)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("the count was not saved: %v", err)
	}
	again := newServer(dir, s.phone, wa, delivery.NewLimiter(60, 10, 60))
	wantBudgetRefusal(t, again.handle(wire.Request{Cmd: "mkgroup", Name: "After restart"}), start.Add(time.Hour))
	if wa.makeCount != chatgroups.CreatesPerHour {
		t.Fatalf("WhatsApp was asked %d times after the restart, want %d", wa.makeCount, chatgroups.CreatesPerHour)
	}
}

// brokenCounts are the count files nobody can trust: each one writes its shape at file.
var brokenCounts = map[string]func(t *testing.T, file string){
	"not JSON": func(t *testing.T, file string) {
		if err := os.WriteFile(file, []byte("{not json"), 0600); err != nil {
			t.Fatal(err)
		}
	},
	"empty": func(t *testing.T, file string) {
		if err := os.WriteFile(file, nil, 0600); err != nil {
			t.Fatal(err)
		}
	},
	"a link": func(t *testing.T, file string) {
		target := file + ".real"
		if err := os.WriteFile(target, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, file); err != nil {
			t.Fatal(err)
		}
	},
}

// breakCount writes one broken shape where the account's count file lives, and gives its path.
func breakCount(t *testing.T, s *server, shape string) string {
	t.Helper()
	file := chatgroups.NewCreationStore(s.dir, s.phone).Creates
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	brokenCounts[shape](t, file)
	return file
}

// A count file nobody can trust refuses every create, the way a broken guard does. The
// refusal names the file and the way out, and no time, since nothing ends it but a person.
func TestBudgetFailsClosedOnABrokenCount(t *testing.T) {
	clock := regexp.MustCompile(`[0-9]:[0-9]`)
	for name := range brokenCounts {
		t.Run(name, func(t *testing.T) {
			s, wa, _ := newTestServer(t)
			file := breakCount(t, s, name)
			resp := s.handle(wire.Request{Cmd: "mkgroup", Name: "Work"})
			if resp.OK || !strings.HasPrefix(resp.Error, "NOT CREATED: the group create count cannot be read") {
				t.Fatalf("a broken count allowed or misnamed the create: %+v", resp)
			}
			if !strings.Contains(resp.Error, "Move "+file+" away to start the count from zero") || clock.MatchString(resp.Error) {
				t.Fatalf("the refusal names no path and way out, or names a time: %q", resp.Error)
			}
			if g, err := chatgroups.NewCreationStore(s.dir, s.phone).Load(); err != nil || g.Attempt != "" {
				t.Fatalf("a refused create wrote an intent: %+v %v", g, err)
			}
			if wa.makeCount != 0 {
				t.Fatalf("a broken count reached WhatsApp: %d calls", wa.makeCount)
			}
			// The way out the refusal names works.
			if err := os.Rename(file, file+".broken"); err != nil {
				t.Fatal(err)
			}
			if resp := s.handle(wire.Request{Cmd: "mkgroup", Name: "Work"}); !resp.OK || wa.makeCount != 1 {
				t.Fatalf("the create after moving the count away: %+v, %d calls", resp, wa.makeCount)
			}
		})
	}
}

// guardOrder is one way the budget, a cooldown and an open attempt can meet when a create
// comes in.
type guardOrder struct {
	full, cooldown, attempt bool
	// cooldownFor is how long the running cooldown has left at 09:05.
	cooldownFor time.Duration
}

// setUpOrder fills the count and the guard for one order, at 09:05. A full budget is a full
// hour of creates a minute apart from 09:00 on, so it frees a create at 10:00.
func setUpOrder(t *testing.T, store *chatgroups.CreationStore, now *time.Time, start time.Time, o guardOrder) {
	t.Helper()
	if o.full {
		for i := 0; i < chatgroups.CreatesPerHour; i++ {
			*now = start.Add(time.Duration(i) * time.Minute)
			if err := store.CountCreate("12036300000000050" + string(rune('0'+i)) + "@g.us"); err != nil {
				t.Fatal(err)
			}
		}
	}
	*now = start.Add(5 * time.Minute)
	g := chatgroups.GroupCreationGuard{}
	if o.cooldown {
		g.Phase, g.Policy, g.Repeats = chatgroups.CreationPhaseBlocked, chatgroups.CreationPolicy, 2
		g.RefusedAt, g.BlockedUntil = now.UTC(), now.Add(o.cooldownFor).UTC()
	}
	if o.attempt {
		g.Attempt, g.Operation, g.Name, g.Phase, g.StartedAt = "gc_0a1b2c3d4e5f6a7b", "mkgroup", "Open", chatgroups.CreationPhaseIntent, now.UTC()
	}
	if o.cooldown || o.attempt {
		if err := store.Save(g); err != nil {
			t.Fatal(err)
		}
	}
}

// guardFile is the guard file as it is on disk, "" when there is none.
func guardFile(t *testing.T, store *chatgroups.CreationStore) string {
	t.Helper()
	data, err := os.ReadFile(store.File)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Every order the budget, a cooldown and an open attempt can meet in gets the one refusal that
// is true: an open attempt keeps today's guard text whatever the budget says, and a time the
// caller hears is never a time at which the same create is still refused.
func TestBudgetNeverHidesTheGuardOrNamesATimeTooEarly(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	budgetEnds := start.Add(time.Hour)
	at := func(d time.Duration) time.Time { return start.Add(5 * time.Minute).Add(d) }
	budgetFull := "NOT CREATED: walkie's own create budget (" + strconv.Itoa(chatgroups.CreatesPerHour) + " per hour, " +
		strconv.Itoa(chatgroups.CreatesPerDay) + " per day) is used up; the next create is allowed at 2026-11-25T10:00:00Z."
	cases := map[string]struct {
		order guardOrder
		// want is the refusal text, or "" when the create is made.
		want string
		// retry is the time the refusal names, zero when it names none. A create at that time
		// must be made.
		retry time.Time
	}{
		"nothing in the way": {guardOrder{}, "", time.Time{}},
		"budget full":        {guardOrder{full: true}, budgetFull, budgetEnds},
		"cooldown":           {guardOrder{cooldown: true, cooldownFor: 30 * time.Minute}, "NOT CREATED: group creation is blocked until 2026-11-25T09:35:00Z", at(30 * time.Minute)},
		"open attempt":       {guardOrder{attempt: true}, "NOT CREATED: group creation attempt gc_0a1b2c3d4e5f6a7b is unresolved; resolve it with walkie group-create", time.Time{}},
		"budget full and a cooldown that ends later": {guardOrder{full: true, cooldown: true, cooldownFor: 2 * time.Hour},
			"NOT CREATED: group creation is blocked until 2026-11-25T11:05:00Z", at(2 * time.Hour)},
		"budget full and a cooldown that ends sooner": {guardOrder{full: true, cooldown: true, cooldownFor: 30 * time.Minute},
			budgetFull, budgetEnds},
		// Both end at 10:00, so either text names a true time; the cooldown's own text stays.
		"budget full and a cooldown that ends with it": {guardOrder{full: true, cooldown: true, cooldownFor: 55 * time.Minute},
			"NOT CREATED: group creation is blocked until 2026-11-25T10:00:00Z", budgetEnds},
		"budget full and an open attempt": {guardOrder{full: true, attempt: true},
			"NOT CREATED: group creation attempt gc_0a1b2c3d4e5f6a7b is unresolved; resolve it with walkie group-create", time.Time{}},
		// A link-back that is rate limited can start a cooldown while an attempt is open. The
		// attempt still refuses when the cooldown ends, so its text wins and no time is named.
		"cooldown and an open attempt": {guardOrder{cooldown: true, attempt: true, cooldownFor: 30 * time.Minute},
			"NOT CREATED: group creation attempt gc_0a1b2c3d4e5f6a7b is unresolved; resolve it with walkie group-create", time.Time{}},
		"budget full, a cooldown and an open attempt": {guardOrder{full: true, cooldown: true, attempt: true, cooldownFor: 30 * time.Minute},
			"NOT CREATED: group creation attempt gc_0a1b2c3d4e5f6a7b is unresolved; resolve it with walkie group-create", time.Time{}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			realBudget(t)
			now := budgetClock(t, start)
			s, wa, dir := newTestServer(t)
			store := chatgroups.NewCreationStore(dir, s.phone)
			setUpOrder(t, store, now, start, c.order)
			before := guardFile(t, store)
			resp := s.handle(wire.Request{Cmd: "mkgroup", Name: "Work"})
			if c.want == "" {
				if !resp.OK {
					t.Fatalf("a create with nothing in the way was refused: %+v", resp)
				}
				return
			}
			if resp.OK || !strings.HasPrefix(resp.Error, c.want) {
				t.Fatalf("refusal\n %q\nwant it to start with\n %q", resp.Error, c.want)
			}
			if len(wa.madeNames) != 0 {
				t.Fatalf("a refused create reached WhatsApp: %q", wa.madeNames)
			}
			if after := guardFile(t, store); after != before {
				t.Fatalf("a refused create changed the guard:\n%s\nwant\n%s", after, before)
			}
			if c.retry.IsZero() {
				return
			}
			*now = c.retry
			if again := s.handle(wire.Request{Cmd: "mkgroup", Name: "Work"}); !again.OK {
				t.Fatalf("at %s, the time the refusal named, the create was still refused: %+v", c.retry.Format(time.RFC3339), again)
			}
		})
	}
}

// An unreadable guard or an unreadable count refuses whatever else is true, and the guard's
// own text wins over the count: a broken guard needs a person, and no budget text hides it.
func TestBudgetBrokenFilesKeepTheGuardText(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	const brokenGuard = "NOT CREATED: group creation is blocked: the group creation guard is unreadable"
	const brokenCount = "NOT CREATED: the group create count cannot be read"
	const unresolved = "NOT CREATED: group creation attempt gc_0a1b2c3d4e5f6a7b is unresolved"
	cases := map[string]struct {
		order                  guardOrder
		breakGuard, breakCount bool
		want                   string
	}{
		"broken guard":                     {guardOrder{}, true, false, brokenGuard},
		"broken guard and a full budget":   {guardOrder{full: true}, true, false, brokenGuard},
		"broken guard and a broken count":  {guardOrder{}, true, true, brokenGuard},
		"broken count":                     {guardOrder{}, false, true, brokenCount},
		"broken count and an open attempt": {guardOrder{attempt: true}, false, true, unresolved},
		// The count could hold a later time than the cooldown, so naming the cooldown's end
		// could name a time at which the create is still refused.
		"broken count and a cooldown": {guardOrder{cooldown: true, cooldownFor: 30 * time.Minute}, false, true, brokenCount},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			realBudget(t)
			now := budgetClock(t, start)
			s, wa, dir := newTestServer(t)
			store := chatgroups.NewCreationStore(dir, s.phone)
			setUpOrder(t, store, now, start, c.order)
			if err := os.MkdirAll(filepath.Dir(store.File), 0700); err != nil {
				t.Fatal(err)
			}
			if c.breakGuard {
				if err := os.WriteFile(store.File, []byte("{not json"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if c.breakCount {
				if err := os.WriteFile(store.Creates, []byte("{not json"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before := guardFile(t, store)
			resp := s.handle(wire.Request{Cmd: "mkgroup", Name: "Work"})
			if resp.OK || !strings.HasPrefix(resp.Error, c.want) {
				t.Fatalf("refusal\n %q\nwant it to start with\n %q", resp.Error, c.want)
			}
			if len(wa.madeNames) != 0 {
				t.Fatalf("a refused create reached WhatsApp: %q", wa.madeNames)
			}
			if after := guardFile(t, store); after != before {
				t.Fatalf("a refused create changed the guard:\n%s\nwant\n%s", after, before)
			}
		})
	}
}

// The reviewer's second case, step by step: two creates, two 429s in a row and a phone create.
// The budget frees a create at 10:00, but the second cooldown runs to 11:33, so 11:33 is the one
// time the caller may hear.
func TestBudgetFullDuringASecondCooldownNamesTheCooldown(t *testing.T) {
	realBudget(t)
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	now := budgetClock(t, start)
	s, wa, _ := newTestServer(t)
	for _, d := range []time.Duration{0, time.Minute} {
		*now = start.Add(d)
		if resp := budgetCreate(t, s, "Work"); !resp.OK {
			t.Fatalf("create: %+v", resp)
		}
	}
	wa.makeGroup = func() (string, error) { return "", whatsmeow.ErrIQRateOverLimit }
	*now = start.Add(2 * time.Minute)
	s.handle(wire.Request{Cmd: "mkgroup", Name: "A"})
	*now = start.Add(33 * time.Minute)
	s.handle(wire.Request{Cmd: "mkgroup", Name: "B"})
	user, _ := s.wa.Self()
	*now = start.Add(34 * time.Minute)
	s.onJoinedGroup(chatgroups.PhoneGroup{ID: "120363000000000401@g.us", Type: "new", Senders: []string{user}})
	wa.makeGroup = nil
	calls := len(wa.madeNames)
	*now = start.Add(35 * time.Minute)
	const want = "NOT CREATED: group creation is blocked until 2026-11-25T11:33:00Z"
	if resp := s.handle(wire.Request{Cmd: "mkgroup", Name: "C"}); resp.OK || resp.Error != want {
		t.Fatalf("refusal %q, want %q", resp.Error, want)
	}
	if len(wa.madeNames) != calls {
		t.Fatalf("a refused create reached WhatsApp: %q", wa.madeNames[calls:])
	}
}

// groupCounts gives the server a telemetry store that counts, and returns a reader of today's
// groups map, so a test sees what the usage report would carry.
func groupCounts(t *testing.T, s *server) func() map[string]int {
	t.Helper()
	store := newTestTelemetryStore(t, s.dir, map[string]string{}, telemetryTestDay(9))
	s.telemetry = store
	return func() map[string]int {
		r, _ := store.Today()
		return r.Groups
	}
}

// wantGroupCounts checks the groups map holds exactly want.
func wantGroupCounts(t *testing.T, got, want map[string]int) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("groups counts %v, want %v", got, want)
	}
	for name, n := range want {
		if got[name] != n {
			t.Fatalf("groups counts %v, want %v", got, want)
		}
	}
}

// A create WhatsApp made counts one create. A 429 counts one create_429 and one hour name and
// one day name from the creates before it. A refused or failed create counts nothing.
func TestBudgetGroupEventsReachTheUsageReport(t *testing.T) {
	realBudget(t)
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	now := budgetClock(t, start)
	s, wa, dir := newTestServer(t)
	counts := groupCounts(t, s)
	// A definite refusal made no group.
	wa.makeGroup = func() (string, error) { return "", &whatsmeow.IQError{Code: 400, Text: "bad-request"} }
	if resp := budgetCreate(t, s, "Bad"); resp.OK {
		t.Fatalf("a refused create looked made: %+v", resp)
	}
	wa.makeGroup = nil
	// Five minutes apart, so a full hour of creates lands well inside it.
	for i := 0; i < chatgroups.CreatesPerHour; i++ {
		*now = start.Add(time.Duration(i) * 5 * time.Minute)
		if resp := budgetCreate(t, s, "Work"); !resp.OK {
			t.Fatalf("create: %+v", resp)
		}
	}
	// The budget refuses the create over the hour, and WhatsApp never hears of it.
	*now = start.Add(time.Duration(chatgroups.CreatesPerHour) * 5 * time.Minute)
	wantBudgetRefusal(t, budgetCreate(t, s, "Over"), start.Add(time.Hour))
	wantGroupCounts(t, counts(), map[string]int{"create": chatgroups.CreatesPerHour})
	// Only the last create is in the hour now, and all of them are in the day.
	*now = start.Add(time.Duration(chatgroups.CreatesPerHour-1)*5*time.Minute + 59*time.Minute)
	saved, err := chatgroups.NewCreationStore(dir, s.phone).LoadCreates()
	if err != nil {
		t.Fatal(err)
	}
	_, dayName := rateLimitBuckets(saved, *now)
	wa.makeGroup = func() (string, error) { return "", whatsmeow.ErrIQRateOverLimit }
	if resp := budgetCreate(t, s, "Limited"); resp.OK {
		t.Fatalf("a rate-limited create looked made: %+v", resp)
	}
	// The cooldown refuses the next one, so nothing more is counted.
	if resp := budgetCreate(t, s, "Again"); resp.OK {
		t.Fatalf("a create in the cooldown looked made: %+v", resp)
	}
	wantGroupCounts(t, counts(), map[string]int{"create": chatgroups.CreatesPerHour, "create_429": 1, "create_429_hour_1": 1, dayName: 1})

	// An unknown outcome may or may not have made a group, so it counts nothing.
	s2, wa2, _ := newTestServer(t)
	counts2 := groupCounts(t, s2)
	wa2.makeGroup = func() (string, error) { return "", errors.New("timeout") }
	if resp := budgetCreate(t, s2, "Unknown"); resp.OK {
		t.Fatalf("an unknown outcome looked made: %+v", resp)
	}
	wantGroupCounts(t, counts2(), map[string]int{})
}

// A telemetry store that cannot write must not stop a create or change its answer.
func TestBudgetCreateGoesOnWhenTelemetryCannotWrite(t *testing.T) {
	s, wa, dir := newTestServer(t)
	groupCounts(t, s)
	// A file where the telemetry folder should be makes every count fail.
	if err := os.WriteFile(filepath.Join(dir, "telemetry"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	resp := budgetCreate(t, s, "Work")
	if !resp.OK || resp.ID != lastFakeGroup(wa) {
		t.Fatalf("create with broken telemetry: %+v", resp)
	}
}

// The hour and day names follow the creates saved before the 429: hour 0, 1, 2, 3 and more;
// day up to 2, 3 to 5, 6 to 8, 9 and more. A create exactly an hour old has left the hour, and
// one a day old has left the day.
func TestBudgetRateLimitBucketsFollowTheCreatesBefore(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		hour, day         int
		wantHour, wantDay string
	}{
		{0, 0, "create_429_hour_0", "create_429_day_0_2"},
		{1, 2, "create_429_hour_1", "create_429_day_0_2"},
		{2, 3, "create_429_hour_2", "create_429_day_3_5"},
		{3, 5, "create_429_hour_3plus", "create_429_day_3_5"},
		{0, 6, "create_429_hour_0", "create_429_day_6_8"},
		{4, 8, "create_429_hour_3plus", "create_429_day_6_8"},
		{3, 9, "create_429_hour_3plus", "create_429_day_9plus"},
		{9, 12, "create_429_hour_3plus", "create_429_day_9plus"},
	}
	for _, c := range cases {
		var creates []chatgroups.CreateRecord
		for i := 0; i < c.hour; i++ {
			creates = append(creates, chatgroups.CreateRecord{Group: "h" + strconv.Itoa(i), At: now.Add(-time.Duration(i+1) * time.Minute)})
		}
		for i := c.hour; i < c.day; i++ {
			creates = append(creates, chatgroups.CreateRecord{Group: "d" + strconv.Itoa(i), At: now.Add(-time.Hour - time.Duration(i)*time.Minute)})
		}
		// The first day create is exactly an hour old, so it counts in the day only. This one is
		// exactly a day old, so it counts in neither.
		creates = append(creates, chatgroups.CreateRecord{Group: "old", At: now.Add(-24 * time.Hour)})
		hour, day := rateLimitBuckets(creates, now)
		if hour != c.wantHour || day != c.wantDay {
			t.Errorf("%d in the hour, %d in the day: got %s and %s, want %s and %s", c.hour, c.day, hour, day, c.wantHour, c.wantDay)
		}
	}
}

func newTestTelemetryStore(t *testing.T, dir string, env map[string]string, clock *telemetryClock) *report.TelemetryStore {
	t.Helper()
	s := report.NewTelemetryStore(dir)
	s.Endpoint = telemetryTestEndpoint
	s.Getenv = func(key string) string { return env[key] }
	s.Now = clock.now
	s.Goos, s.Goarch = "darwin", "arm64"
	return s
}

// telemetryClock lets a test move the day forward without waiting.
type telemetryClock struct{ at time.Time }

func (c *telemetryClock) now() time.Time { return c.at }

func telemetryTestDay(day int) *telemetryClock {
	return &telemetryClock{at: time.Date(2026, 11, day, 12, 0, 0, 0, time.Local)}
}

const telemetryTestEndpoint = "https://telemetry.example.workers.dev/"
