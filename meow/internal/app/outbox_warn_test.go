package app

import (
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

const nearLimitPrefix = "*walkie:* send limit almost used ("

func warnings(t *testing.T, s *server, group string) []delivery.OutboxItem {
	t.Helper()
	items, _ := s.out.Items(group)
	var out []delivery.OutboxItem
	for _, it := range items {
		if strings.HasPrefix(it.Req.Text, nearLimitPrefix) {
			out = append(out, it)
		}
	}
	return out
}

func TestNearLimitWarnsTheGroupOnce(t *testing.T) {
	s, _, dir := newTestServer(t)
	// A share of 10: the 8th send reaches 80 percent.
	s.limit = delivery.NewLimiter(120, 120, 10)
	a := makeGroup(t, s, "@1")
	liveSession(t, dir, 1, a)
	for i := 1; i <= 7; i++ {
		s.handle(wire.Request{Cmd: "send", To: a, Text: "x"})
		if w := warnings(t, s, a); len(w) != 0 {
			t.Fatalf("send %d below 80 percent warned: %+v", i, w)
		}
	}
	s.handle(wire.Request{Cmd: "send", To: a, Text: "x"})
	w := warnings(t, s, a)
	if len(w) != 1 || !strings.HasPrefix(w[0].Req.Text, nearLimitPrefix+"8 of 10 this hour); more sends wait in the queue from about ") {
		t.Fatalf("warnings %+v, want one for 8 of 10", w)
	}
	if it := w[0]; len(it.Closes) != 0 || it.Req.Parts["progress"] != "" || it.Req.Parts["close"] != "" {
		t.Fatalf("the warning closes or moves something: %+v", it)
	}
	s.handle(wire.Request{Cmd: "send", To: a, Text: "x"})
	if w := warnings(t, s, a); len(w) != 1 {
		t.Fatalf("warned again in the same hour: %+v", w)
	}
}

func TestNearLimitOnTheGlobalCapWarnsEveryLiveSession(t *testing.T) {
	s, _, dir := newTestServer(t)
	s.limit = delivery.NewLimiter(5, 120, 120)
	a := makeGroup(t, s, "@1")
	b := makeGroup(t, s, "@2")
	idle := makeGroup(t, s, "@3")
	liveSession(t, dir, 1, a)
	liveSession(t, dir, 2, b)
	for i := 0; i < 4; i++ {
		s.handle(wire.Request{Cmd: "send", To: a, Text: "x"})
	}
	for _, g := range []string{a, b} {
		if w := warnings(t, s, g); len(w) != 1 || !strings.Contains(w[0].Req.Text, "(4 of 5 this hour)") {
			t.Fatalf("group %s warnings %+v, want one", g, w)
		}
	}
	if w := warnings(t, s, idle); len(w) != 0 {
		t.Fatalf("a group with no live session was warned: %+v", w)
	}
}

func TestNearLimitWarningCount(t *testing.T) {
	for _, tc := range []struct {
		name             string
		hour, day, share int // the limiter's caps
		warnedAgo        time.Duration
		want             int
	}{
		{name: "warns again an hour later", hour: 120, day: 120, share: 5, warnedAgo: 61 * time.Minute, want: 1},
		// The 4th send brings the hour cap and the group share to 80 percent at once.
		{name: "both caps near warns once", hour: 5, day: 120, share: 5, want: 1},
		{name: "a share of 4 is too small to warn before it is full", hour: 120, day: 120, share: 4, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			s.limit = delivery.NewLimiter(tc.hour, tc.day, tc.share)
			a := makeGroup(t, s, "@1")
			liveSession(t, dir, 1, a)
			if tc.warnedAgo != 0 {
				s.warned = map[string]time.Time{a: time.Now().Add(-tc.warnedAgo)}
			}
			for i := 0; i < 4; i++ {
				s.handle(wire.Request{Cmd: "send", To: a, Text: "x"})
			}
			if w := warnings(t, s, a); len(w) != tc.want {
				t.Fatalf("warnings %+v, want %d", w, tc.want)
			}
		})
	}
}
