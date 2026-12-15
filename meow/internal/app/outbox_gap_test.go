package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

// retryGapAfter queues one document, makes its upload fail, and says how far the clock moved
// during the upload. It returns the try start and the item as the outbox keeps it afterwards.
func retryGapAfter(t *testing.T, uploadTook time.Duration) (time.Time, delivery.OutboxItem) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	a := makeGroup(t, s, "@1")
	doc := filepath.Join(dir, "note.md")
	os.WriteFile(doc, []byte("slow one"), 0o600)
	wantQueued(t, s.handle(wire.Request{Cmd: "senddoc", To: a, File: doc}))
	s.limit = delivery.NewLimiter(60, 60, 60)

	start := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	fake := start
	old := outboxClock
	outboxClock = func() time.Time { return fake }
	t.Cleanup(func() { outboxClock = old })
	wa.mu.Lock()
	wa.uploadErr = errors.New("upload refused")
	// The clock moves while the file uploads, like a slow connection would.
	wa.onUpload = func([]byte) { fake = fake.Add(uploadTook) }
	wa.mu.Unlock()

	if did, _ := s.sendNext(start); !did {
		t.Fatal("sendNext did nothing, want one try")
	}
	items, _ := s.out.Items(a)
	if len(items) != 1 {
		t.Fatalf("outbox %+v, want the item kept for a retry", items)
	}
	return start, items[0]
}

func TestARetryAfterASlowUploadWaitsItsFullGap(t *testing.T) {
	start, it := retryGapAfter(t, 10*time.Minute)
	want := start.Add(10*time.Minute + outboxRetryGap)
	if !it.NotBefore.Equal(want) {
		t.Fatalf("NotBefore %v, want %v: the gap must count from when the try ended", it.NotBefore, want)
	}
}

func TestARetryAfterAQuickFailureKeepsItsGap(t *testing.T) {
	start, it := retryGapAfter(t, 0)
	want := start.Add(outboxRetryGap)
	if !it.NotBefore.Equal(want) {
		t.Fatalf("NotBefore %v, want %v", it.NotBefore, want)
	}
}
