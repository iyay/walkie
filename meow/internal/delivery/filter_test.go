package delivery

import (
	"testing"
	"time"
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
		// A second @ or a device part must not hide another server.
		{"62800000001:0@g.us@s.whatsapp.net", false},
	}
	for _, c := range cases {
		if got := AllowedTarget(c.jid, groups); got != c.want {
			t.Errorf("AllowedTarget(%q) = %v, want %v", c.jid, got, c.want)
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
