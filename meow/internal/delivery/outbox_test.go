package delivery

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"walkie/internal/wire"
)

// QueuedETA counts every item waiting, in all groups and in the target group, and asks the
// limiter for the slot after them.
func TestQueuedETA(t *testing.T) {
	const to, other = "123-456@g.us", "789-012@g.us"
	now := time.Now()
	add := func(o *Outbox, id, group string) {
		if _, err := o.Add(OutboxItem{ID: id, Kind: OutboxText, Req: wire.Request{Cmd: "send", To: group}}); err != nil {
			t.Fatal(err)
		}
	}
	o := NewOutbox(t.TempDir())
	limit := NewLimiter(60, 20, 60)
	if got, want := o.QueuedETA(limit, now, to), limit.NextSlot(now, to, 0, 0); !got.Equal(want) {
		t.Fatalf("empty outbox: %v, want %v", got, want)
	}
	add(o, "A1", to)
	add(o, "A2", to)
	add(o, "B1", other)
	if got, want := o.QueuedETA(limit, now, to), limit.NextSlot(now, to, 3, 2); !got.Equal(want) {
		t.Fatalf("three waiting, two for this group: %v, want %v", got, want)
	}
	// A full hour of sends pushes the slot past the hour.
	for i := 0; i < 60; i++ {
		limit.Sent = append(limit.Sent, now.Add(-time.Minute))
	}
	if got := o.QueuedETA(limit, now, to); !got.After(now.Add(50 * time.Minute)) {
		t.Fatalf("full hour: %v, want past the hour", got)
	}
	// With two sends an hour per group, the two waiting for this group wait for the send that
	// went out 30 minutes ago to leave the hour.
	perGroup := NewLimiter(60, 20, 2)
	perGroup.ByGroup[to] = []time.Time{now.Add(-30 * time.Minute)}
	if got, want := o.QueuedETA(perGroup, now, to), now.Add(30*time.Minute); !got.Equal(want) {
		t.Fatalf("group cap: %v, want %v", got, want)
	}
	// With both sends of the hour used, the third send in line goes two hours after the
	// first one that went out.
	hourly := NewLimiter(2, 60, 60)
	hourly.Allow(now.Add(-20*time.Minute), to)
	hourly.Allow(now.Add(-10*time.Minute), to)
	if got, want := o.QueuedETA(hourly, now, to), now.Add(100*time.Minute); !got.Equal(want) {
		t.Fatalf("three ahead of an hourly cap of two: %v, want %v", got, want)
	}
}

// outboxGroup and outboxOther are group ids shaped like real ones, never a phone number.
const (
	outboxGroup = "120363000000000201@g.us"
	outboxOther = "120363000000000202@g.us"
)

func queueText(t *testing.T, o *Outbox, group, id, text string) OutboxItem {
	t.Helper()
	it, err := o.Add(OutboxItem{ID: id, Kind: OutboxText, Req: wire.Request{Cmd: "send", To: group, Text: text}})
	if err != nil {
		t.Fatalf("add %s: %v", id, err)
	}
	return it
}

func itemIDs(t *testing.T, o *Outbox, group string) []string {
	t.Helper()
	items, err := o.Items(group)
	if err != nil {
		t.Fatalf("items: %v", err)
	}
	var ids []string
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids
}

func TestOutboxRefusesThe201stItem(t *testing.T) {
	o := NewOutbox(t.TempDir())
	for i := 0; i < OutboxCap; i++ {
		queueText(t, o, outboxGroup, "M"+strconv.Itoa(i), "x")
	}
	_, err := o.Add(OutboxItem{ID: "LAST", Kind: OutboxText, Req: wire.Request{Cmd: "send", To: outboxGroup}})
	if !errors.Is(err, ErrQueueFull) {
		t.Fatalf("201st item: %v, want queue full", err)
	}
	// A full group never blocks another one.
	queueText(t, o, outboxOther, "B1", "y")
}

func TestOutboxMovesAnUnreadableItemAside(t *testing.T) {
	dir := t.TempDir()
	o := NewOutbox(dir)
	queueText(t, o, outboxGroup, "A1", "a")
	group := filepath.Join(dir, "outbox", outboxGroup)
	if err := os.WriteFile(filepath.Join(group, "000002-BAD.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	queueText(t, o, outboxGroup, "A3", "c")
	if got := itemIDs(t, o, outboxGroup); len(got) != 2 || got[0] != "A1" || got[1] != "A3" {
		t.Fatalf("items %v", got)
	}
	if _, err := os.Stat(filepath.Join(group, FailedDir, "000002-BAD.json")); err != nil {
		t.Fatalf("broken item not set aside: %v", err)
	}
}

func TestOutboxCleanRemovesCrashLeftovers(t *testing.T) {
	dir := t.TempDir()
	o := NewOutbox(dir)
	kept := queueText(t, o, outboxGroup, "A1", "a")
	group := filepath.Join(dir, "outbox", outboxGroup)
	// A copy folder whose item was never renamed in, a copy folder that has its item, and a
	// temp file from a write that never finished.
	orphan := filepath.Join(group, "000009-GONE")
	owned := filepath.Join(group, "000001-A1")
	for _, d := range []string{orphan, owned} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tmp := filepath.Join(group, ".000002-A2.json.tmp-123")
	if err := os.WriteFile(tmp, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := o.Clean(); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{orphan, tmp} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s still there", gone)
		}
	}
	if _, err := os.Stat(owned); err != nil {
		t.Fatalf("the copy of a real item went: %v", err)
	}
	if got := itemIDs(t, o, outboxGroup); len(got) != 1 || got[0] != kept.ID {
		t.Fatalf("items %v", got)
	}
}
