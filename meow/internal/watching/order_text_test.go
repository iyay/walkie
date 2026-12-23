package watching

import (
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
)

// A message in a held package has no line of its own, so its text says that it was scheduled.
func TestHeldPackageMarksAScheduledMessage(t *testing.T) {
	t.Parallel()
	due := time.Date(2026, 12, 23, 2, 0, 0, 0, time.Local)
	item := delivery.Routed{Kind: "ORDER", ID: "M2", Members: []delivery.Routed{
		{Kind: "ORDER", ID: "M1", Time: due.Unix(), Written: due.Add(-90 * time.Minute).Unix(), Text: "yes"},
		{Kind: "ORDER", ID: "M2", Time: due.Unix(), Text: "go"},
	}}
	got := PreparedOrderText(t.TempDir(), item)
	for _, want := range []string{`"text": "[scheduled, written 00:30] yes"`, `"text": "go"`} {
		if !strings.Contains(got, want) {
			t.Errorf("the package lacks %s:\n%s", want, got)
		}
	}
	if item.Members[0].Text != "yes" {
		t.Errorf("the saved text changed to %q", item.Members[0].Text)
	}
}
