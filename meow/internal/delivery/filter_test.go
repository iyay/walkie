package delivery

import (
	"testing"
	"time"

	"walkie/internal/wire"
)

// Fake ids only. They stand for the linked account and two groups walkie made.
const self = "62800000001@s.whatsapp.net"
const selfLID = "100000000000001@lid"

var groups = map[string]bool{"120363000000000001@g.us": true, "120363000000000002@g.us": true}

func TestAllowedTarget(t *testing.T) {
	cases := []struct {
		jid  string
		want bool
	}{
		{self, false}, // the self chat is no longer a channel
		{selfLID, false},
		{"120363000000000001@g.us", true},
		{"120363000000000002@g.us", true},
		{"628111111111@s.whatsapp.net", false}, // another person
		{"120363000000000009@g.us", false},     // a group walkie did not make
		{"status@broadcast", false},
		{"1234@broadcast", false},
		{"", false},
		{"@s.whatsapp.net", false},
		{"62800000001", false},                  // no server part
		{"62800000001@g.us", false},             // self number dressed as a group
		{"62800000001:5@s.whatsapp.net", false}, // a device of the linked account
		{"628111111111:5@s.whatsapp.net", false},
	}
	for _, c := range cases {
		if got := AllowedTarget(c.jid, groups); got != c.want {
			t.Errorf("AllowedTarget(%q) = %v, want %v", c.jid, got, c.want)
		}
	}
}

func TestKeepIncoming(t *testing.T) {
	cases := []struct {
		chat string
		want bool
	}{
		{self, false},
		{selfLID, false},
		{"120363000000000001@g.us", true},
		{"628111111111@s.whatsapp.net", false},
		{"120363000000000009@g.us", false},
		{"status@broadcast", false},
		{"", false},
	}
	for _, c := range cases {
		if got := KeepIncoming(c.chat, groups); got != c.want {
			t.Errorf("KeepIncoming(%q) = %v, want %v", c.chat, got, c.want)
		}
	}
}

func TestLimiter(t *testing.T) {
	start := time.Date(2026, 10, 25, 7, 0, 0, 0, time.UTC)
	const a = "one@g.us"
	l := NewLimiter(60, 10, 60)

	// Ten in the first minute pass; the eleventh is refused by the minute limit.
	for i := 0; i < 10; i++ {
		if ok, _ := l.Allow(start.Add(time.Duration(i)*time.Second), a); !ok {
			t.Fatalf("send %d in the first minute refused", i+1)
		}
	}
	if ok, why := l.Allow(start.Add(30*time.Second), a); ok || why != "10 per minute" {
		t.Fatalf("11th send in a minute: ok=%v why=%q", ok, why)
	}
	// A refused send takes no slot, and the minute frees up as time passes.
	if ok, _ := l.Allow(start.Add(61*time.Second), a); !ok {
		t.Fatal("send after the minute passed refused")
	}

	// Fill the hour to 60, one send a minute after the first burst.
	sent := 11
	for m := 2; sent < 60; m++ {
		if ok, why := l.Allow(start.Add(time.Duration(m)*time.Minute), a); !ok {
			t.Fatalf("send %d refused early: %s", sent+1, why)
		}
		sent++
	}
	if ok, why := l.Allow(start.Add(55*time.Minute), a); ok || why != "60 per hour" {
		t.Fatalf("61st send in an hour: ok=%v why=%q", ok, why)
	}
	// An hour after the first sends, slots come back.
	if ok, _ := l.Allow(start.Add(61*time.Minute), a); !ok {
		t.Fatal("send an hour later refused")
	}
}

func TestLimiterWindowEdges(t *testing.T) {
	start := time.Date(2026, 10, 25, 7, 0, 0, 0, time.UTC)
	const a = "one@g.us"
	at := func(d time.Duration) time.Time { return start.Add(d) }

	t.Run("a full minute cap frees exactly 60 seconds after the send", func(t *testing.T) {
		l := NewLimiter(60, 1, 60)
		l.Allow(at(0), a)
		if ok, why := l.Allow(at(59*time.Second), a); ok || why != "1 per minute" {
			t.Fatalf("send 59s after the first: ok=%v why=%q", ok, why)
		}
		if ok, why := l.Allow(at(60*time.Second), a); !ok {
			t.Fatalf("send at exactly 60s refused: %s", why)
		}
	})

	t.Run("a full hour cap still refuses one second before the hour is up", func(t *testing.T) {
		l := NewLimiter(2, 10, 60)
		l.Allow(at(0), a)
		l.Allow(at(time.Minute), a)
		if ok, why := l.Allow(at(time.Hour-time.Second), a); ok || why != "2 per hour" {
			t.Fatalf("send at 59m59s: ok=%v why=%q", ok, why)
		}
		if ok, why := l.Allow(at(time.Hour), a); !ok {
			t.Fatalf("send at exactly 60m refused: %s", why)
		}
	})
}

func TestLimiterGroupShare(t *testing.T) {
	start := time.Date(2026, 10, 25, 7, 0, 0, 0, time.UTC)
	const a, b = "one@g.us", "two@g.us"
	at := func(d time.Duration) time.Time { return start.Add(d) }

	t.Run("a full share in one group never refuses another group", func(t *testing.T) {
		l := NewLimiter(60, 10, 3)
		for i := 0; i < 3; i++ {
			if ok, why := l.Allow(at(time.Duration(i)*time.Minute), a); !ok {
				t.Fatalf("send %d to a refused: %s", i+1, why)
			}
		}
		if ok, why := l.Allow(at(3*time.Minute), a); ok || why != "3 per hour for this group" {
			t.Fatalf("4th send to a: ok=%v why=%q", ok, why)
		}
		if ok, why := l.Allow(at(3*time.Minute), b); !ok {
			t.Fatalf("send to b refused by a's share: %s", why)
		}
	})

	t.Run("a group slot frees exactly 60 minutes after its send", func(t *testing.T) {
		l := NewLimiter(60, 10, 3)
		for i := 0; i < 3; i++ {
			l.Allow(at(time.Duration(i)*time.Minute), a)
		}
		if ok, _ := l.Allow(at(60*time.Minute-time.Second), a); ok {
			t.Fatal("slot freed one second early")
		}
		if ok, why := l.Allow(at(60*time.Minute), a); !ok {
			t.Fatalf("slot not freed at 60 minutes: %s", why)
		}
		// The refused send above took no slot: a's sends are now at 1m, 2m and 60m,
		// so the 1m one frees at 61m and the next send fits.
		if ok, _ := l.Allow(at(60*time.Minute+time.Second), a); ok {
			t.Fatal("share was full again at 60m, send must be refused")
		}
		if ok, why := l.Allow(at(61*time.Minute), a); !ok {
			t.Fatalf("a refused send kept a slot: %s", why)
		}
	})

	t.Run("a send refused by the minute cap takes no group slot", func(t *testing.T) {
		l := NewLimiter(60, 2, 3)
		l.Allow(at(0), a)
		l.Allow(at(time.Second), a)
		if ok, why := l.Allow(at(2*time.Second), a); ok || why != "2 per minute" {
			t.Fatalf("3rd send in a minute: ok=%v why=%q", ok, why)
		}
		if ok, why := l.Allow(at(61*time.Second), a); !ok {
			t.Fatalf("send after the minute refused: %s", why)
		}
		if ok, why := l.Allow(at(2*time.Minute), a); ok || why != "3 per hour for this group" {
			t.Fatalf("4th send in an hour: ok=%v why=%q", ok, why)
		}
	})

	t.Run("a send refused by the hour cap takes no group slot", func(t *testing.T) {
		l := NewLimiter(2, 10, 2)
		l.Allow(at(0), a)
		l.Allow(at(time.Minute), a)
		if ok, why := l.Allow(at(2*time.Minute), b); ok || why != "2 per hour" {
			t.Fatalf("send over the hour cap: ok=%v why=%q", ok, why)
		}
		if ok, why := l.Allow(at(60*time.Minute), b); !ok {
			t.Fatalf("b refused after a slot freed: %s", why)
		}
		if ok, why := l.Allow(at(61*time.Minute), b); !ok {
			t.Fatalf("b's refused send kept a group slot: %s", why)
		}
	})

	t.Run("a send refused by a group share takes no hour or minute slot", func(t *testing.T) {
		l := NewLimiter(4, 10, 3)
		for i := 0; i < 3; i++ {
			l.Allow(at(time.Duration(i)*time.Minute), a)
		}
		if ok, _ := l.Allow(at(3*time.Minute), a); ok {
			t.Fatal("4th send to a passed")
		}
		if ok, why := l.Allow(at(4*time.Minute), b); !ok {
			t.Fatalf("refused send to a took a hour slot: %s", why)
		}
		if ok, why := l.Allow(at(5*time.Minute), b); ok || why != "4 per hour" {
			t.Fatalf("5th send in the hour: ok=%v why=%q", ok, why)
		}
	})
}

func TestMalformedTargetsRefused(t *testing.T) {
	// The filter and the sender must read an id the same way: anything with a second @ or a
	// device part hiding another server is refused outright.
	for _, jid := range []string{
		"62800000001:0@g.us@s.whatsapp.net",
		"62800000001:0@lid@s.whatsapp.net",
		"62800000001:0@broadcast@s.whatsapp.net",
		"100000000000001:0@s.whatsapp.net@lid",
		"62800000001@@s.whatsapp.net",
		"62800000001.5@s.whatsapp.net",
	} {
		if AllowedTarget(jid, groups) {
			t.Errorf("AllowedTarget(%q) = true, want false", jid)
		}
	}
}

func TestDigitsOnly(t *testing.T) {
	for in, want := range map[string]string{"+62 800-000-001": "62800000001", "62800000001": "62800000001", "": ""} {
		if got := DigitsOnly(in); got != want {
			t.Errorf("DigitsOnly(%q) = %q, want %q", in, got, want)
		}
	}
}

// The time a queued send is told counts every send ahead of it, so a long queue says later.
func TestNextSlotCountsTheSendsAhead(t *testing.T) {
	start := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	l := NewLimiter(2, 60, 60)
	l.Allow(start, "a@g.us")
	l.Allow(start.Add(10*time.Minute), "a@g.us")
	now := start.Add(20 * time.Minute)
	for _, tc := range []struct {
		ahead int
		want  time.Time
	}{
		{1, start.Add(time.Hour)},        // the oldest slot frees first
		{2, start.Add(70 * time.Minute)}, // then the second
		{3, start.Add(2 * time.Hour)},    // a third waits a whole extra hour
	} {
		if got := l.NextSlot(now, "a@g.us", tc.ahead, 1); !got.Equal(tc.want) {
			t.Fatalf("%d ahead: %v, want %v", tc.ahead, got, tc.want)
		}
	}
	if got := NewLimiter(2, 60, 60).NextSlot(now, "a@g.us", 1, 1); !got.Equal(now) {
		t.Fatalf("room now: %v, want now", got)
	}
	// The group's own share counts the sends ahead in that group only.
	g := NewLimiter(60, 60, 1)
	g.Allow(start, "b@g.us")
	if got := g.NextSlot(now, "b@g.us", 1, 1); !got.Equal(start.Add(time.Hour)) {
		t.Fatalf("group share: %v", got)
	}
}

// An hour and a minute of wall time later, a full group share has room again.
func TestLimiterGroupShareFreesAfterAnHourOfWallTime(t *testing.T) {
	start := time.Now()
	l := NewLimiter(60, 10, 1)
	if ok, why := l.Allow(start, "one@g.us"); !ok {
		t.Fatalf("first send refused: %s", why)
	}
	if ok, why := l.Allow(start.Round(0).Add(61*time.Minute), "one@g.us"); !ok {
		t.Fatalf("a send an hour and a minute later was refused: %s", why)
	}
}

// The "about HH:MM" guesses read only live slots: a slot stamped before a clock was set back
// neither delays the next send nor names the oldest slot.
func TestSlotGuessesSkipSlotsAheadOfNow(t *testing.T) {
	now := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	l := NewLimiter(1, 10, 10)
	l.Sent = []time.Time{now.Add(2 * time.Hour), now.Add(-30 * time.Minute)}
	if got, want := l.NextSlot(now, "", 1, 0), now.Add(30*time.Minute); !got.Equal(want) {
		t.Fatalf("NextSlot %v, want %v from the live slot only", got, want)
	}
	if got, want := l.Oldest(now, ""), now.Add(-30*time.Minute); !got.Equal(want) {
		t.Fatalf("Oldest %v, want the live slot %v", got, want)
	}
}

// A refused file gives back the one slot it took, in the total count and in its group, and
// nothing else.
func TestLimiterGiveBack(t *testing.T) {
	const a, b = "120363000000000001@g.us", "120363000000000002@g.us"
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t1 := t0.Add(time.Second)
	fresh := func() *Limiter {
		l := NewLimiter(100, 100, 100)
		l.Sent = []time.Time{t0, t1, t1}
		l.ByGroup[a] = []time.Time{t0, t1}
		l.ByGroup[b] = []time.Time{t1}
		return l
	}
	for _, c := range []struct {
		name           string
		r              wire.Request
		sent, inA, inB int
	}{
		{"a request with no slot takes nothing", wire.Request{To: a}, 3, 2, 1},
		{"the slot of the request leaves both counts", wire.Request{To: a, SlotAt: t1}, 2, 1, 1},
		{"a slot no send holds takes nothing", wire.Request{To: a, SlotAt: t1.Add(time.Hour)}, 3, 2, 1},
		{"a slot of another group stays in that group", wire.Request{To: b, SlotAt: t0}, 2, 2, 1},
	} {
		l := fresh()
		l.GiveBack(c.r)
		if len(l.Sent) != c.sent || len(l.ByGroup[a]) != c.inA || len(l.ByGroup[b]) != c.inB {
			t.Fatalf("%s: sent %d, group a %d, group b %d; want %d, %d, %d", c.name, len(l.Sent), len(l.ByGroup[a]), len(l.ByGroup[b]), c.sent, c.inA, c.inB)
		}
	}
}
