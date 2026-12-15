package delivery

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"walkie/internal/wire"
)

func rerouteTestStore(t *testing.T) *RerouteStore {
	t.Helper()
	return NewRerouteStore(t.TempDir())
}

func heldItem(id, text string) Routed {
	return Routed{N: 2, Kind: "ORDER", ID: id, Time: time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC).Unix(), Text: text}
}

var testOrigin = RerouteOrigin{Session: 2, Thread: "thread-dead", Home: "/codex/home", Label: "old work"}

func TestRerouteStoreKeepsEachSourceItsOwnItem(t *testing.T) {
	rs := rerouteTestStore(t)
	a, err := rs.Hold(heldItem("src-a", "same text"), testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	b, err := rs.Hold(heldItem("src-b", "same text"), testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID {
		t.Fatalf("two sources with equal text share item %q", a.ID)
	}
	// A producer retry reuses the item it already persisted.
	again, err := rs.Hold(heldItem("src-a", "same text"), RerouteOrigin{Session: 9, Thread: "thread-new"})
	if err != nil || again.ID != a.ID || again.Origin != testOrigin {
		t.Fatalf("retry: %+v %v, want item %q with its first origin", again, err, a.ID)
	}
	got, err := rs.Load(a.ID)
	if err != nil || got.Payload.Text != "same text" || got.Source != "src-a" || got.State != RerouteHeld {
		t.Fatalf("load: %+v %v", got, err)
	}
	st, err := os.Stat(rs.Path(a.ID))
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("record mode %v %v, want 0600", st, err)
	}
	items, err := rs.List()
	if err != nil || len(items) != 2 {
		t.Fatalf("list: %d items %v, want 2", len(items), err)
	}
}

func TestRerouteStoreKeepsTheFullPayload(t *testing.T) {
	rs := rerouteTestStore(t)
	item := heldItem("src-doc", "read this")
	item.Attachment = &wire.Attachment{Kind: "document", Path: "/m/a.pdf"}
	item.Forwarded = true
	it, err := rs.Hold(item, testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := rs.Load(it.ID)
	if got.Payload.Attachment == nil || got.Payload.Attachment.Path != "/m/a.pdf" || !got.Payload.Forwarded {
		t.Fatalf("payload %+v lost its attachment or forwarded flag", got.Payload)
	}
}

func TestRerouteStoreOffersAreImmutable(t *testing.T) {
	rs := rerouteTestStore(t)
	it, _ := rs.Hold(heldItem("src-a", "x"), testOrigin)
	first := []RerouteCandidate{{Session: 1, Label: "live", Thread: "thread-1", Home: "/h1"}}
	o1, err := rs.Offer(it.ID, first)
	if err != nil {
		t.Fatal(err)
	}
	o2, err := rs.Offer(it.ID, []RerouteCandidate{{Session: 1, Label: "reused", Thread: "thread-9", Home: "/h9"}})
	if err != nil {
		t.Fatal(err)
	}
	if o1.ID == o2.ID {
		t.Fatal("a refresh reused the offer id")
	}
	got, _ := rs.Load(it.ID)
	old, ok := got.FindOffer(o1.ID)
	if !ok || !old.Superseded || old.Candidates[0].Thread != "thread-1" {
		t.Fatalf("old offer %+v %v: it must stay, superseded, with its own snapshot", old, ok)
	}
	cur, ok := got.FindOffer(o2.ID)
	if !ok || cur.Superseded {
		t.Fatalf("new offer %+v %v", cur, ok)
	}
}

func TestRerouteStoreBindsTheNotice(t *testing.T) {
	rs := rerouteTestStore(t)
	it, _ := rs.Hold(heldItem("src-a", "x"), testOrigin)
	o, _ := rs.Offer(it.ID, []RerouteCandidate{{Session: 1, Thread: "thread-1", Home: "/h1"}})
	if err := rs.BindNotice(it.ID, o.ID, "MSG-1"); err != nil {
		t.Fatal(err)
	}
	// An unknown offer binds nothing and leaves the record as it was.
	if err := rs.BindNotice(it.ID, "no-such-offer", "MSG-2"); err == nil {
		t.Fatal("an unknown offer was bound")
	}
	got, _ := rs.Load(it.ID)
	if off, _ := got.FindOffer(o.ID); off.Notice != "MSG-1" {
		t.Fatalf("notice %q", off.Notice)
	}
}

func TestRerouteStoreRefusesBadRecordsAndIDs(t *testing.T) {
	rs := rerouteTestStore(t)
	for _, id := range []string{"", "../x", "a/b", "a\nb"} {
		if _, err := rs.Load(id); err == nil {
			t.Errorf("Load(%q) passed", id)
		}
		if _, err := rs.Hold(heldItem(id, "x"), testOrigin); err == nil {
			t.Errorf("Hold(%q) passed", id)
		}
	}
	if err := os.MkdirAll(rs.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	// A truncated record fails closed and stays on disk for a person to look at.
	if err := os.WriteFile(rs.Path("torn"), []byte(`{"v":1,"id":"torn","payl`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Load("torn"); err == nil {
		t.Fatal("a torn record loaded")
	}
	if _, err := os.Stat(rs.Path("torn")); err != nil {
		t.Fatalf("the torn record was removed: %v", err)
	}
	// A record that is a link is never followed.
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	os.WriteFile(target, []byte(`{"v":1,"id":"linked"}`), 0600)
	if err := os.Symlink(target, rs.Path("linked")); err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Load("linked"); err == nil {
		t.Fatal("a linked record loaded")
	}
	// A list names a bad record and still returns the good ones.
	rs.Hold(heldItem("good", "x"), testOrigin)
	items, err := rs.List()
	if err == nil || len(items) != 1 || items[0].ID != "good" {
		t.Fatalf("list: %d items %v, want the good one and an error", len(items), err)
	}
}

func TestRerouteStoreFailedWriteKeepsTheRecord(t *testing.T) {
	rs := rerouteTestStore(t)
	it, _ := rs.Hold(heldItem("src-a", "x"), testOrigin)
	o, _ := rs.Offer(it.ID, []RerouteCandidate{{Session: 1, Thread: "thread-1", Home: "/h1"}})
	if err := os.Chmod(rs.Dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(rs.Dir, 0700) })
	if _, err := rs.Offer(it.ID, []RerouteCandidate{{Session: 3, Thread: "thread-3", Home: "/h3"}}); err == nil {
		t.Fatal("a write into a read-only folder passed")
	}
	got, err := rs.Load(it.ID)
	if err != nil || len(got.Offers) != 1 || got.Offers[0].ID != o.ID || got.Offers[0].Superseded {
		t.Fatalf("after a failed write: %+v %v, want the record unchanged", got, err)
	}
}

func TestRerouteStoreResolvesAReply(t *testing.T) {
	rs := rerouteTestStore(t)
	a, _ := rs.Hold(heldItem("src-a", "x"), testOrigin)
	oa, _ := rs.Offer(a.ID, []RerouteCandidate{{Session: 1, Thread: "thread-1", Home: "/h1"}})
	rs.BindNotice(a.ID, oa.ID, "MSG-A")

	// One item, one offer: a bare reply picks it.
	if it, off, err := rs.Resolve(""); err != nil || it.ID != a.ID || off.ID != oa.ID {
		t.Fatalf("bare reply with one offer: %v %v %v", it.ID, off.ID, err)
	}

	// After a refresh a bare number is ambiguous, but a quote still names the old offer.
	ob, _ := rs.Offer(a.ID, []RerouteCandidate{{Session: 3, Thread: "thread-3", Home: "/h3"}})
	if _, _, err := rs.Resolve(""); !errors.Is(err, ErrRerouteAmbiguous) {
		t.Fatalf("bare reply after a refresh: %v, want ambiguous", err)
	}
	if it, off, err := rs.Resolve("MSG-A"); err != nil || it.ID != a.ID || off.ID != oa.ID || !off.Superseded {
		t.Fatalf("quoted old notice: %v %+v %v, want the old offer, superseded", it.ID, off, err)
	}
	_ = ob

	// Two items: a bare reply asks which one.
	b, _ := rs.Hold(heldItem("src-b", "y"), testOrigin)
	rs.Offer(b.ID, []RerouteCandidate{{Session: 1, Thread: "thread-1", Home: "/h1"}})
	if _, _, err := rs.Resolve(""); !errors.Is(err, ErrRerouteAmbiguous) {
		t.Fatalf("bare reply with two items: %v, want ambiguous", err)
	}
	if _, _, err := rs.Resolve("MSG-UNKNOWN"); err == nil {
		t.Fatal("an unknown quote resolved")
	}
}
