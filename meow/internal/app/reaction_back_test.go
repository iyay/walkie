package app

import (
	"strings"
	"testing"
	"time"
)

// The notice must name when the cap that dropped the reaction frees a slot, not when the oldest
// reaction of all leaves the hour.
func TestTheReactionNoticeNamesWhenItsCapFrees(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.Local)
	cases := []struct {
		name   string
		count  int
		limit  int
		holder int
	}{
		{"a check mark dropped for the full cap names the oldest reaction", 60, 60, 0},
		{"a thinking mark dropped for its lower cap names the reaction that holds its slot", 45, 30, 45 - 30},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, _, _ := newTestServer(t)
			group := ownGroup(t, s)
			recent := make([]time.Time, c.count)
			for i := range recent {
				recent[i] = now.Add(-time.Duration(c.count-i) * time.Minute)
			}
			s.tellReactionCap(group, recent, c.limit, now)
			items, err := s.out.Items(group)
			if err != nil || len(items) != 1 {
				t.Fatalf("want one queued notice, got %d items, err %v", len(items), err)
			}
			want := recent[c.holder].Add(time.Hour).Format("15:04")
			if got := items[0].Req.Text; !strings.Contains(got, "come back about "+want+".") {
				t.Fatalf("notice %q does not name %s", got, want)
			}
		})
	}
}
