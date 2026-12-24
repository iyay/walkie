package chatgroups

import (
	"strconv"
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

	// A legacy guard with an open create keeps it. Its new deadline has passed, so only that
	// create can hold back the next one.
	open := newGuardTest(t)
	writeLegacyGuard(t, open, (*open.clock).Add(-time.Hour), "gc_ab12cd34ef56")
	kept, err := open.store.Load()
	if err != nil || kept.Attempt != "gc_ab12cd34ef56" || kept.Workspace != "ws_ab12cd34ef56ab78" || kept.GroupID != "120363000000000009@g.us" {
		t.Fatalf("conversion dropped the attempt: %+v %v", kept, err)
	}
	if _, err := open.store.Begin("mkgroup", "Again"); err == nil || !strings.Contains(err.Error(), "gc_ab12cd34ef56") {
		t.Fatalf("begin with an unresolved attempt after conversion: %v", err)
	}

	// A block of the 30 minute policy keeps its end time and counts as step 1.
	short := newGuardTest(t)
	refused := (*short.clock).Add(-10 * time.Minute)
	old := GroupCreationGuard{
		Account:      CanonicalAccount("62800000001"),
		Phase:        CreationPhaseBlocked,
		BlockedUntil: refused.Add(30 * time.Minute),
		RefusedAt:    refused,
		Policy:       "30m",
	}
	if err := short.store.Save(old); err != nil {
		t.Fatal(err)
	}
	if got, err := short.store.Load(); err != nil || !got.BlockedUntil.Equal(old.BlockedUntil) || got.Repeats != 1 {
		t.Fatalf("a 30m block loaded as %+v %v, want its deadline %v at step 1", got, err, old.BlockedUntil)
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
// The begin and finish between two 429s, and a group made on the phone, never lose the count.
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
		// A create that ends with no 429 leaves the step as it was.
		attempt, err := g.store.Begin("mkgroup", "Refused")
		if err != nil {
			t.Fatal(err)
		}
		if err := g.store.Finish(attempt); err != nil {
			t.Fatal(err)
		}
		// So does a group the user made on the phone.
		if err := g.store.CountCreate("12036300000000001" + strconv.Itoa(i) + "@g.us"); err != nil {
			t.Fatal(err)
		}
	}
	// Seven days after the last 429 the run is over.
	g.advance(6 * 24 * time.Hour)
	if until := rateLimitOnce(t, g); until.Sub(*g.clock) != 30*time.Minute {
		t.Fatalf("a 429 seven days after the last blocks %v, want 30m", until.Sub(*g.clock))
	}
	// Just inside the seven days, the run still goes on.
	g.advance(7*24*time.Hour - time.Minute)
	if until := rateLimitOnce(t, g); until.Sub(*g.clock) != 2*time.Hour {
		t.Fatalf("a 429 just under seven days after the last blocks %v, want 2h", until.Sub(*g.clock))
	}
}
