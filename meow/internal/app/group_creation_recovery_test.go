package app

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/wire"
)

// fixedLocal sets the computer's zone to seven hours east of UTC for one test, so a time that
// must print in local time differs from UTC on every machine. It is set before any daemon starts.
func fixedLocal(t *testing.T) {
	t.Helper()
	old := time.Local
	time.Local = time.FixedZone("WIB", 7*60*60)
	t.Cleanup(func() { time.Local = old })
}

func TestGroupCreateRecoveryStatusAndResolution(t *testing.T) {
	// Status prints the next create in local time, the way the Announcement notice does.
	fixedLocal(t)
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	guard := chatgroups.NewCreationStore(dir, s.phone)

	// Nothing pending, nothing blocked: status says so and asks WhatsApp for nothing.
	code, out, errOut := runTestCLI(t, dir, "group-create", "status")
	if code != 0 || !strings.Contains(out, "not blocked") || !strings.Contains(out, "none") {
		t.Fatalf("status: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.madeNames) != 0 {
		t.Fatalf("status must not create anything: %v", wa.madeNames)
	}

	// An uncertain attempt is what a person resolves; it carries the requested name.
	attempt, err := guard.Begin("mkgroup", "Work")
	if err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runTestCLI(t, dir, "group-create", "status"); code != 0 || !strings.Contains(out, attempt) || !strings.Contains(out, "Work") {
		t.Fatalf("status with an attempt: exit %d, out %q", code, out)
	}

	// A list of groups that cannot be read settles nothing.
	wa.joinedErr = errors.New("offline")
	if code, _, errOut := runTestCLI(t, dir, "group-create", "resolve", attempt, "--group", "120363000000000099@g.us"); code != 1 || !strings.Contains(errOut, "cannot check the account's groups") {
		t.Fatalf("list fails: exit %d, err %q", code, errOut)
	}
	if loaded, _ := guard.Load(); loaded.Attempt != attempt {
		t.Fatalf("a failed list must keep the attempt: %+v", loaded)
	}
	wa.joinedErr = nil

	// A group this account never joined is refused, and the attempt stays.
	if code, _, errOut := runTestCLI(t, dir, "group-create", "resolve", attempt, "--group", "120363000000000099@g.us"); code != 1 || !strings.Contains(errOut, "not in") {
		t.Fatalf("unjoined group: exit %d, err %q", code, errOut)
	}
	if loaded, _ := guard.Load(); loaded.Attempt != attempt {
		t.Fatalf("a refused resolution must keep the attempt: %+v", loaded)
	}

	// A joined group with another name is refused too: a label alone never decides.
	joinedGroup(wa, "120363000000000001@g.us", "Other")
	if code, _, errOut := runTestCLI(t, dir, "group-create", "resolve", attempt, "--group", "120363000000000001@g.us"); code != 1 || !strings.Contains(errOut, "is named Other") {
		t.Fatalf("wrong name: exit %d, err %q", code, errOut)
	}

	// The right group, joined with the requested name, is recorded as walkie's own.
	joinedGroup(wa, "120363000000000001@g.us", "Work")
	code, out, errOut = runTestCLI(t, dir, "group-create", "resolve", attempt, "--group", "120363000000000001@g.us")
	if code != 0 || !strings.Contains(out, "recorded as created") {
		t.Fatalf("resolve: exit %d (%q %q)", code, out, errOut)
	}
	data, err := readGroupsFile(dir)
	if err != nil || !strings.Contains(data, "120363000000000001@g.us") {
		t.Fatalf("the recovered group must be owned: %q %v", data, err)
	}
	if loaded, _ := guard.Load(); loaded.Attempt != "" {
		t.Fatalf("the attempt should be clear: %+v", loaded)
	}
	// A recovered group with no session is kept for explicit cleanup, not attached anywhere.
	orphans, _ := readTextFile(dir, "orphan-groups")
	if !strings.Contains(orphans, "120363000000000001@g.us") {
		t.Fatalf("a recovered group with no session should be kept for cleanup: %q", orphans)
	}

	// Status names the same next time as the create refusal, whatever holds the next create:
	// the hour's budget, the day's budget, a 429 block, or both a block and a budget.
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	dayFull := func(t *testing.T, store *chatgroups.CreationStore, now *time.Time) {
		// A full day spread over the eight hours from 01:05, so every create is in the past,
		// the hour is free and the day is full at 09:05.
		for i := 0; i < chatgroups.CreatesPerDay; i++ {
			*now = start.Add(-8*time.Hour + 5*time.Minute + time.Duration(i)*8*time.Hour/chatgroups.CreatesPerDay)
			if err := store.CountCreate("12036300000000060" + string(rune('0'+i)) + "@g.us"); err != nil {
				t.Fatal(err)
			}
		}
		*now = start.Add(5 * time.Minute)
	}
	for _, tc := range []struct {
		name   string
		order  guardOrder
		setup  func(t *testing.T, store *chatgroups.CreationStore, now *time.Time)
		status string
		refuse string
	}{
		{name: "the hour is full", order: guardOrder{full: true},
			status: "limited until 2026-11-25 17:00:00 +0700 WIB", refuse: "2026-11-25T10:00:00Z"},
		{name: "the day is full", setup: dayFull,
			status: "limited until 2026-11-26 08:05:00 +0700 WIB", refuse: "2026-11-26T01:05:00Z"},
		{name: "a 429 block", order: guardOrder{cooldown: true, cooldownFor: 30 * time.Minute},
			status: "blocked until 2026-11-25 16:35:00 +0700 WIB", refuse: "blocked until 2026-11-25T09:35:00Z"},
		{name: "a block that ends before the budget frees", order: guardOrder{full: true, cooldown: true, cooldownFor: 30 * time.Minute},
			status: "limited until 2026-11-25 17:00:00 +0700 WIB", refuse: "2026-11-25T10:00:00Z"},
		{name: "a block that ends after the budget frees", order: guardOrder{full: true, cooldown: true, cooldownFor: 2 * time.Hour},
			status: "blocked until 2026-11-25 18:05:00 +0700 WIB", refuse: "blocked until 2026-11-25T11:05:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			realBudget(t)
			now := budgetClock(t, start)
			s, _, dir := newTestServer(t)
			serveTest(t, s, dir)
			store := chatgroups.NewCreationStore(dir, s.phone)
			setUpOrder(t, store, now, start, tc.order)
			if tc.setup != nil {
				tc.setup(t, store, now)
			}
			_, out, errOut := runTestCLI(t, dir, "group-create", "status")
			if !strings.Contains(out, tc.status) {
				t.Fatalf("status %q (%q), want %q", out, errOut, tc.status)
			}
			if resp := s.handle(wire.Request{Cmd: "mkgroup", Name: "Next"}); resp.OK || !strings.Contains(resp.Error, tc.refuse) {
				t.Fatalf("refusal %+v, want %q", resp, tc.refuse)
			}
		})
	}
}

func TestGroupCreateRecoveryNotCreatedKeepsTheCooldown(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	guard := chatgroups.NewCreationStore(dir, s.phone)
	// An uncertain attempt and a running cooldown can both be on record; the resolution ends
	// only the attempt.
	until := time.Now().UTC().Add(20 * time.Minute).Truncate(time.Second)
	if err := guard.Save(chatgroups.GroupCreationGuard{Account: chatgroups.CanonicalAccount(s.phone), Attempt: "gc_open", Operation: "mkgroup", Name: "Work", Phase: chatgroups.CreationPhaseIntent, BlockedUntil: until, Policy: chatgroups.CreationPolicy}); err != nil {
		t.Fatal(err)
	}
	attempt := "gc_open"
	// An id that is not the open attempt settles nothing.
	if code, _, errOut := runTestCLI(t, dir, "group-create", "resolve", "gc_foreign", "--not-created"); code != 1 || !strings.Contains(errOut, "not the open one") {
		t.Fatalf("foreign attempt: exit %d, err %q", code, errOut)
	}
	if loaded, _ := guard.Load(); loaded.Attempt != attempt {
		t.Fatalf("a foreign id must keep the attempt: %+v", loaded)
	}
	// The user checked and nothing was made: the attempt ends, the cooldown does not move.
	code, out, errOut := runTestCLI(t, dir, "group-create", "resolve", attempt, "--not-created")
	if code != 0 || !strings.Contains(out, "duplicate") {
		t.Fatalf("not-created: exit %d (%q %q)", code, out, errOut)
	}
	loaded, err := guard.Load()
	if err != nil || loaded.Attempt != "" || !loaded.BlockedUntil.Equal(until) {
		t.Fatalf("after not-created: %+v %v", loaded, err)
	}
	// And a create is still refused while the cooldown runs, with no upstream call.
	wa := s.wa.(*fakeWA)
	before := len(wa.madeNames)
	if resp := s.handle(wire.Request{Cmd: "mkgroup", Name: "Again"}); resp.OK || !strings.Contains(resp.Error, "blocked until") {
		t.Fatalf("create during cooldown: %+v", resp)
	}
	if len(wa.madeNames) != before {
		t.Fatalf("a blocked create reached WhatsApp: %v", wa.madeNames)
	}
}

// readGroupsFile is the daemon's owned groups file.
func readGroupsFile(dir string) (string, error) { return readTextFile(dir, "groups") }

// readTextFile reads one state file, empty when it is missing.
func readTextFile(dir, name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	return string(data), err
}

func TestGroupCreateRecoveryCommunityAndKnownGroup(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	guard := chatgroups.NewCreationStore(dir, s.phone)

	// A community attempt is recorded as the community, never as a plain group or an orphan.
	attempt, err := guard.Begin("mkcommunity", "Agents")
	if err != nil {
		t.Fatal(err)
	}
	joinedGroup(wa, "120363000000000042@g.us", "Agents")
	code, out, errOut := runTestCLI(t, dir, "group-create", "resolve", attempt, "--group", "120363000000000042@g.us")
	if code != 0 {
		t.Fatalf("community resolve: exit %d (%q %q)", code, out, errOut)
	}
	groups, _ := readTextFile(dir, "groups")
	if !strings.Contains(groups, "community 120363000000000042@g.us") {
		t.Fatalf("the community must be recorded as the community: %q", groups)
	}
	if orphans, _ := readTextFile(dir, "orphan-groups"); strings.Contains(orphans, "120363000000000042@g.us") {
		t.Fatalf("a community must not be queued for deletion: %q", orphans)
	}

	// An attempt that already returned a group cannot be declared not created.
	attempt2, err := guard.Begin("mkgroup", "Work")
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Created(attempt2, "120363000000000001@g.us"); err != nil {
		t.Fatal(err)
	}
	// The account still has that group, so "not created" would discard it.
	joinedGroup(wa, "120363000000000001@g.us", "Work")
	if code, _, errOut := runTestCLI(t, dir, "group-create", "resolve", attempt2, "--not-created"); code != 1 || !strings.Contains(errOut, "returned group") {
		t.Fatalf("not-created with a known group: exit %d, err %q", code, errOut)
	}
	if loaded, _ := guard.Load(); loaded.Attempt != attempt2 {
		t.Fatalf("a refused resolution must keep the attempt: %+v", loaded)
	}
}

func TestGroupCreateRecoveryDeletedOrRenamedGroup(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	guard := chatgroups.NewCreationStore(dir, s.phone)

	// The user deleted the stray group in WhatsApp: "not created" is now the honest answer,
	// and the guard must not wedge every later start.
	attempt, err := guard.Begin("mkgroup", "Work")
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Created(attempt, "120363000000000001@g.us"); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, dir, "group-create", "resolve", attempt, "--not-created"); code != 0 || !strings.Contains(out, "not created") {
		t.Fatalf("deleted group: exit %d (%q %q)", code, out, errOut)
	}
	if loaded, _ := guard.Load(); loaded.Attempt != "" {
		t.Fatalf("the attempt should be clear: %+v", loaded)
	}

	// A renamed group is still this attempt's group: the id the daemon recorded decides.
	attempt2, err := guard.Begin("mkgroup", "Work")
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Created(attempt2, "120363000000000002@g.us"); err != nil {
		t.Fatal(err)
	}
	joinedGroup(wa, "120363000000000002@g.us", "Work renamed")
	if code, out, errOut := runTestCLI(t, dir, "group-create", "resolve", attempt2, "--group", "120363000000000002@g.us"); code != 0 {
		t.Fatalf("renamed group: exit %d (%q %q)", code, out, errOut)
	}
	groups, _ := readTextFile(dir, "groups")
	if !strings.Contains(groups, "120363000000000002@g.us") {
		t.Fatalf("the renamed group must be owned: %q", groups)
	}
}

// spreadAges is n create ages in minutes, from the first age on, step minutes apart.
func spreadAges(n, from, step int) []int {
	var minutes []int
	for i := 0; i < n; i++ {
		minutes = append(minutes, from+i*step)
	}
	return minutes
}

// budgetLine is the status budget line for these counts under the real policy.
func budgetLine(inHour, inDay int) string {
	return "create budget: " + strconv.Itoa(inHour) + " of " + strconv.Itoa(chatgroups.CreatesPerHour) + " this hour, " +
		strconv.Itoa(inDay) + " of " + strconv.Itoa(chatgroups.CreatesPerDay) + " today"
}

// The status shows the create budget the way a create counts it: both counts with their
// limits, and when one is used up, the same time a refused create names. A broken count
// shows the file in place of the numbers and never reads as free.
func TestGroupCreateStatusShowsTheBudget(t *testing.T) {
	fixedLocal(t)
	realBudget(t)
	ago := func(minutes ...int) []time.Time {
		var at []time.Time
		for _, m := range minutes {
			at = append(at, time.Now().Add(-time.Duration(m)*time.Minute))
		}
		return at
	}
	hour, day := chatgroups.CreatesPerHour, chatgroups.CreatesPerDay
	// A full hour sits in its last half hour; a full day sits an hour apart from two hours ago,
	// so none of it is in the hour and all of it is in the day.
	fullHour := spreadAges(hour, 5, 5)
	cases := []struct {
		name    string
		creates []time.Time
		broken  bool
		first   string
		budget  string
	}{
		{"free", ago(120), false, "group creation: not blocked", budgetLine(0, 1)},
		{"hour full", ago(fullHour...), false, "group creation: limited until ", budgetLine(hour, hour)},
		{"day full", ago(spreadAges(day, 120, 60)...), false, "group creation: limited until ", budgetLine(0, day)},
		{"both full", ago(append(spreadAges(day-hour, 120, 60), fullHour...)...), false, "group creation: limited until ", budgetLine(hour, day)},
		{"count unreadable", nil, true, "group creation: limited while the create count cannot be read", "create budget: cannot read "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			serveTest(t, s, dir)
			store := chatgroups.NewCreationStore(dir, s.phone)
			for i, at := range tc.creates {
				store.Now = func() time.Time { return at }
				if err := store.CountCreate("made-" + strconv.Itoa(i) + "@g.us"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.broken {
				if err := os.MkdirAll(filepath.Dir(store.Creates), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(store.Creates, []byte("{not json"), 0600); err != nil {
					t.Fatal(err)
				}
				tc.budget += store.Creates
			}
			code, out, errOut := runTestCLI(t, dir, "group-create", "status")
			lines := strings.Split(out, "\n")
			if code != 0 || len(lines) < 3 || !strings.HasPrefix(lines[0], tc.first) || lines[1] != tc.budget {
				t.Fatalf("status: exit %d, want %q then %q, got %q (%q)", code, tc.first, tc.budget, out, errOut)
			}
			if !strings.Contains(tc.first, "until") {
				return
			}
			// The time the status names is the time a refused create names.
			resp := s.handle(wire.Request{Cmd: "mkgroup", Name: "Work"})
			_, rest, found := strings.Cut(resp.Error, "the next create is allowed at ")
			next, err := time.Parse(time.RFC3339, strings.SplitN(rest, ". ", 2)[0])
			if resp.OK || !found || err != nil {
				t.Fatalf("the create was not refused with a time: %+v", resp)
			}
			if want := tc.first + next.Local().String() + " ("; !strings.HasPrefix(lines[0], want) {
				t.Fatalf("status names %q, the refusal names %q", lines[0], want)
			}
		})
	}
}
