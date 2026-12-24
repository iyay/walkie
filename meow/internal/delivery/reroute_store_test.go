package delivery

import (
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
	doc := heldItem("src-a", "same text")
	doc.Attachment = &wire.Attachment{Kind: "document", Path: "/m/a.pdf"}
	doc.Forwarded = true
	a, err := rs.Hold(doc, testOrigin)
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
	if got.Payload.Attachment == nil || got.Payload.Attachment.Path != "/m/a.pdf" || !got.Payload.Forwarded {
		t.Fatalf("payload %+v lost its attachment or forwarded flag", got.Payload)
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
