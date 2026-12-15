package chatgroups

import (
	"strings"
	"testing"
	"time"
)

// writeLegacyGuard puts a guard on disk the way the 24-hour policy left it: a deadline counted
// from the refusal and no policy marker.
func writeLegacyGuard(t *testing.T, g *guardTest, refusal time.Time, attempt string) {
	t.Helper()
	legacy := GroupCreationGuard{
		Account:      CanonicalAccount("62800000001"),
		Attempt:      attempt,
		Operation:    "mkgroup",
		Name:         "#1 op • proj",
		Workspace:    "ws_ab12cd34ef56ab78",
		GroupID:      "120363000000000009@g.us",
		Phase:        CreationPhaseBlocked,
		BlockedUntil: refusal.Add(24 * time.Hour),
		Detail:       "info query returned status 429: rate-overlimit",
	}
	if err := g.store.Save(legacy); err != nil {
		t.Fatal(err)
	}
}

func TestGroupCreateBlockUsesThirtyMinutes(t *testing.T) {
	g := newGuardTest(t)
	attempt, err := g.store.Begin("mkgroup", "Work")
	if err != nil {
		t.Fatal(err)
	}
	until, err := g.store.Block(attempt, "rate limit")
	if err != nil {
		t.Fatal(err)
	}
	if got := until.Sub(*g.clock); got != 30*time.Minute {
		t.Fatalf("cooldown ends in %v, want 30m", got)
	}
	saved, err := g.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Policy == "" {
		t.Fatal("the saved block does not say which policy it was written under")
	}
}

func TestLegacyGuardConvertsOnceToTheNewPolicy(t *testing.T) {
	g := newGuardTest(t)
	refusal := (*g.clock).Add(-time.Minute)
	writeLegacyGuard(t, g, refusal, "")

	loaded, err := g.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	want := refusal.Add(30 * time.Minute)
	if !loaded.BlockedUntil.Equal(want) {
		t.Fatalf("converted deadline = %v, want the refusal plus 30m %v", loaded.BlockedUntil, want)
	}
	if !loaded.RefusedAt.Equal(refusal) {
		t.Fatalf("refusal time = %v, want the one derived from the old deadline %v", loaded.RefusedAt, refusal)
	}
	if loaded.Policy == "" || loaded.Repeats != 1 {
		t.Fatalf("the converted guard has policy %q and step %d, want a marker and step 1", loaded.Policy, loaded.Repeats)
	}
	// The converted block still refuses a create before its own deadline.
	if _, err := g.store.Begin("mkgroup", "Early"); err == nil || !strings.Contains(err.Error(), "blocked until") {
		t.Fatalf("a create before the converted deadline: %v", err)
	}
	// A later read, from another process, never shortens the block a second time.
	again := NewCreationStore(g.dir, "62800000001")
	again.Now = func() time.Time { return (*g.clock).Add(10 * time.Minute) }
	reloaded, err := again.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.BlockedUntil.Equal(want) {
		t.Fatalf("a second read moved the deadline to %v, want %v", reloaded.BlockedUntil, want)
	}
}

func TestLegacyGuardAlreadyPastTheNewPolicyPermitsAnExplicitCreate(t *testing.T) {
	g := newGuardTest(t)
	// The refusal is old enough that the 30-minute policy is already over.
	refusal := (*g.clock).Add(-2 * time.Hour)
	writeLegacyGuard(t, g, refusal, "")
	if attempt, err := g.store.Begin("mkgroup", "Later"); err != nil || attempt == "" {
		t.Fatalf("begin after the converted deadline: %q %v", attempt, err)
	}
}

func TestLegacyConversionKeepsAnOpenAttempt(t *testing.T) {
	g := newGuardTest(t)
	// The refusal is old enough that the converted deadline has passed, so only the open
	// attempt can fence the next create.
	refusal := (*g.clock).Add(-time.Hour)
	writeLegacyGuard(t, g, refusal, "gc_ab12cd34ef56")

	loaded, err := g.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Attempt != "gc_ab12cd34ef56" || loaded.Workspace != "ws_ab12cd34ef56ab78" || loaded.GroupID != "120363000000000009@g.us" {
		t.Fatalf("conversion dropped the attempt: %+v", loaded)
	}
	// The open attempt still fences the account until a person resolves it.
	if _, err := g.store.Begin("mkgroup", "Again"); err == nil || !strings.Contains(err.Error(), "gc_ab12cd34ef56") {
		t.Fatalf("begin with an unresolved attempt after conversion: %v", err)
	}
}

func TestAnotherRateLimitAfterExpiryStartsANewBlock(t *testing.T) {
	g := newGuardTest(t)
	attempt, err := g.store.Begin("mkgroup", "First")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.store.Block(attempt, "first refusal"); err != nil {
		t.Fatal(err)
	}
	g.advance(31 * time.Minute)
	next, err := g.store.Begin("mkgroup", "Second")
	if err != nil {
		t.Fatal(err)
	}
	until, err := g.store.Block(next, "second refusal")
	if err != nil {
		t.Fatal(err)
	}
	// The second 429 in a row is step 2 of the cooldown.
	if want := (*g.clock).Add(2 * time.Hour); !until.Equal(want) {
		t.Fatalf("a second refusal ends at %v, want %v", until, want)
	}
	saved, err := g.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Policy != CreationPolicy || !saved.BlockedUntil.Equal(until) {
		t.Fatalf("the second block kept %+v", saved)
	}
}

// rateLimitOnce is one 429 on a create: an intent, then the block.
func rateLimitOnce(t *testing.T, g *guardTest) time.Time {
	t.Helper()
	attempt, err := g.store.Begin("mkgroup", "Work")
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	until, err := g.store.Block(attempt, "rate limit")
	if err != nil {
		t.Fatal(err)
	}
	return until
}

// Each 429 in a row blocks longer: 30 minutes, 2 hours, then 24 hours for the third and later.
// The begin and finish between two 429s never lose the count.
func TestGroupCreateCooldownGrowsWithRepeats(t *testing.T) {
	g := newGuardTest(t)
	for i, want := range []time.Duration{30 * time.Minute, 2 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		until := rateLimitOnce(t, g)
		if got := until.Sub(*g.clock); got != want {
			t.Fatalf("429 number %d blocks %v, want %v", i+1, got, want)
		}
		saved, err := g.store.Load()
		if err != nil || saved.Repeats != i+1 || saved.Policy != CreationPolicy {
			t.Fatalf("after 429 number %d the guard holds %+v %v", i+1, saved, err)
		}
		g.advance(want)
	}
}

// A begin that ends with no 429, cleared by finish, keeps the count for the next 429.
func TestGroupCreateRepeatCountSurvivesBeginAndFinish(t *testing.T) {
	g := newGuardTest(t)
	rateLimitOnce(t, g)
	g.advance(30 * time.Minute)
	attempt, err := g.store.Begin("mkgroup", "Refused")
	if err != nil {
		t.Fatal(err)
	}
	if saved, _ := g.store.Load(); saved.Repeats != 1 {
		t.Fatalf("begin lost the count: %+v", saved)
	}
	if err := g.store.Finish(attempt); err != nil {
		t.Fatal(err)
	}
	if saved, _ := g.store.Load(); saved.Repeats != 1 {
		t.Fatalf("finish lost the count: %+v", saved)
	}
	if until := rateLimitOnce(t, g); until.Sub(*g.clock) != 2*time.Hour {
		t.Fatalf("the second 429 blocks %v, want 2h", until.Sub(*g.clock))
	}
}

// A group WhatsApp handed back for walkie's own create ends the run of 429s.
func TestGroupCreateRepeatCountResetsOnAWalkieCreate(t *testing.T) {
	g := newGuardTest(t)
	rateLimitOnce(t, g)
	g.advance(30 * time.Minute)
	rateLimitOnce(t, g)
	g.advance(2 * time.Hour)
	attempt, err := g.store.Begin("mkgroup", "Works")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.store.Created(attempt, "120363000000000011@g.us"); err != nil {
		t.Fatal(err)
	}
	if saved, _ := g.store.Load(); saved.Repeats != 0 {
		t.Fatalf("created kept the count: %+v", saved)
	}
	if err := g.store.Finish(attempt); err != nil {
		t.Fatal(err)
	}
	if until := rateLimitOnce(t, g); until.Sub(*g.clock) != 30*time.Minute {
		t.Fatalf("a 429 after a walkie create blocks %v, want 30m", until.Sub(*g.clock))
	}
}

// A group made on the phone is not walkie's create, so the run of 429s goes on.
func TestGroupCreateRepeatCountKeepsOnAPhoneCreate(t *testing.T) {
	g := newGuardTest(t)
	rateLimitOnce(t, g)
	g.advance(30 * time.Minute)
	if err := g.store.CountCreate("120363000000000012@g.us"); err != nil {
		t.Fatal(err)
	}
	if until := rateLimitOnce(t, g); until.Sub(*g.clock) != 2*time.Hour {
		t.Fatalf("a 429 after a phone create blocks %v, want 2h", until.Sub(*g.clock))
	}
}

// Seven days after the last 429 the run is over; one moment before, it still counts.
func TestGroupCreateRepeatCountResetsSevenDaysAfterTheLast429(t *testing.T) {
	g := newGuardTest(t)
	rateLimitOnce(t, g)
	g.advance(7*24*time.Hour - time.Nanosecond)
	if until := rateLimitOnce(t, g); until.Sub(*g.clock) != 2*time.Hour {
		t.Fatalf("a 429 just inside seven days blocks %v, want 2h", until.Sub(*g.clock))
	}
	g.advance(7 * 24 * time.Hour)
	if until := rateLimitOnce(t, g); until.Sub(*g.clock) != 30*time.Minute {
		t.Fatalf("a 429 seven days after the last blocks %v, want 30m", until.Sub(*g.clock))
	}
	if saved, _ := g.store.Load(); saved.Repeats != 1 {
		t.Fatalf("the count after a reset is %d, want 1", saved.Repeats)
	}
}

// A 30-minute block from the build before keeps its deadline and counts as step 1.
func TestThirtyMinuteGuardKeepsItsDeadline(t *testing.T) {
	g := newGuardTest(t)
	refusal := (*g.clock).Add(-10 * time.Minute)
	old := GroupCreationGuard{
		Account:      CanonicalAccount("62800000001"),
		Phase:        CreationPhaseBlocked,
		BlockedUntil: refusal.Add(30 * time.Minute),
		RefusedAt:    refusal,
		Policy:       "30m",
	}
	if err := g.store.Save(old); err != nil {
		t.Fatal(err)
	}
	loaded, err := g.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.BlockedUntil.Equal(old.BlockedUntil) || loaded.Repeats != 1 {
		t.Fatalf("a 30m block loaded as %+v, want its deadline %v at step 1", loaded, old.BlockedUntil)
	}
	g.advance(20 * time.Minute)
	if until := rateLimitOnce(t, g); until.Sub(*g.clock) != 2*time.Hour {
		t.Fatalf("the next 429 blocks %v, want 2h", until.Sub(*g.clock))
	}
}
