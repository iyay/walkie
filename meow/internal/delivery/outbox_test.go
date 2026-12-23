package delivery

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/wire"
)

func TestOutboxRefusesAGroupIDThatIsNotAGroup(t *testing.T) {
	o := NewOutbox(t.TempDir())
	for _, to := range []string{"", "../x@g.us", "someone@s.whatsapp.net", "a/b@g.us"} {
		if _, err := o.Add(OutboxItem{ID: "A1", Kind: OutboxText, Req: wire.Request{Cmd: "send", To: to}}); err == nil {
			t.Fatalf("%q was queued", to)
		}
	}
}

// A sent item leaves its queue, and the items beside it stay.
func TestOutboxDropSent(t *testing.T) {
	o := NewOutbox(t.TempDir())
	const group = "120363000000000001@g.us"
	sent, err := o.Add(OutboxItem{ID: "A1", Kind: OutboxText, Req: wire.Request{Cmd: "send", To: group}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := o.Add(OutboxItem{ID: "A2", Kind: OutboxText, Req: wire.Request{Cmd: "send", To: group}})
	if err != nil {
		t.Fatal(err)
	}
	o.DropSent(sent)
	if o.Has(sent) || !o.Has(other) {
		t.Fatalf("after DropSent: sent there %v, other there %v; want false, true", o.Has(sent), o.Has(other))
	}
	// An item already gone drops quietly and takes nothing else with it.
	o.DropSent(sent)
	if !o.Has(other) {
		t.Fatal("a second DropSent took the other item")
	}
}

// Only an Announcement pin of the same workspace and session counts as waiting.
func TestOutboxAnnouncementPinWaits(t *testing.T) {
	o := NewOutbox(t.TempDir())
	const ann = "120363000000000003@g.us"
	if o.AnnouncementPinWaits(ann, "W1", 1) {
		t.Fatal("an empty outbox has a pin waiting")
	}
	pin := func(id, kind, ws, n string) {
		req := wire.Request{Cmd: "send", To: ann, Parts: map[string]string{"workspace": ws, "session": n}}
		if _, err := o.Add(OutboxItem{ID: id, Kind: kind, Req: req}); err != nil {
			t.Fatal(err)
		}
	}
	pin("P1", OutboxText, "W1", "1")
	pin("P2", OutboxAnnouncementPin, "W2", "1")
	pin("P3", OutboxAnnouncementPin, "W1", "2")
	if o.AnnouncementPinWaits(ann, "W1", 1) {
		t.Fatal("a text, a pin of another workspace or of another session counted as the pin")
	}
	pin("P4", OutboxAnnouncementPin, "W1", "1")
	if !o.AnnouncementPinWaits(ann, "W1", 1) {
		t.Fatal("the pin of workspace W1, session 1 was not found")
	}
}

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

func TestOutboxKeepsItemsInOrder(t *testing.T) {
	o := NewOutbox(t.TempDir())
	for _, id := range []string{"A1", "A2", "A3"} {
		queueText(t, o, outboxGroup, id, "text "+id)
	}
	got := itemIDs(t, o, outboxGroup)
	if len(got) != 3 || got[0] != "A1" || got[1] != "A2" || got[2] != "A3" {
		t.Fatalf("order %v", got)
	}
	items, _ := o.Items(outboxGroup)
	if items[1].Req.Text != "text A2" || items[1].Queued.IsZero() {
		t.Fatalf("item not kept whole: %+v", items[1])
	}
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

func TestOutboxKeepsGroupsApart(t *testing.T) {
	o := NewOutbox(t.TempDir())
	queueText(t, o, outboxGroup, "A1", "a")
	queueText(t, o, outboxOther, "B1", "b")
	if got := itemIDs(t, o, outboxGroup); len(got) != 1 || got[0] != "A1" {
		t.Fatalf("group a %v", got)
	}
	groups, err := o.Groups()
	if err != nil || len(groups) != 2 {
		t.Fatalf("groups %v %v", groups, err)
	}
}

func TestOutboxRemoveAndFail(t *testing.T) {
	dir := t.TempDir()
	o := NewOutbox(dir)
	a := queueText(t, o, outboxGroup, "A1", "a")
	b := queueText(t, o, outboxGroup, "A2", "b")
	if err := o.Remove(a); err != nil {
		t.Fatal(err)
	}
	if err := o.Fail(b); err != nil {
		t.Fatal(err)
	}
	if got := itemIDs(t, o, outboxGroup); len(got) != 0 {
		t.Fatalf("left %v", got)
	}
	// A failed item is kept where the user can read it.
	if _, err := os.Stat(filepath.Join(dir, "outbox", outboxGroup, FailedDir, ItemName(b))); err != nil {
		t.Fatalf("failed item: %v", err)
	}
	if groups, _ := o.Groups(); len(groups) != 0 {
		t.Fatalf("a group with only failed items still listed: %v", groups)
	}
	// A private item can hold secrets, so nothing of it stays.
	secret, err := o.Add(OutboxItem{ID: "A3", Kind: OutboxText, Req: wire.Request{To: outboxGroup, Text: "s3cret", Parts: map[string]string{PrivatePart: "1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Fail(secret); err != nil {
		t.Fatal(err)
	}
	if got := filesWith(t, dir, "s3cret"); len(got) != 0 {
		t.Fatalf("a private item is still on disk: %v", got)
	}
}

// filesWith is every file under dir that holds text.
func filesWith(t *testing.T, dir, text string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), text) {
			found = append(found, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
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
