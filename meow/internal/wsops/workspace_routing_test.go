package wsops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// annWA is a WhatsApp value that sends, pins and unpins, and writes down each call. The
// embedded Service is nil, so any other call panics.
type annWA struct {
	whatsapp.Service
	ids      int
	calls    []string
	sendErr  error
	pinErr   error
	unpinErr error
}

func (f *annWA) NewID() string {
	f.ids++
	return "ID" + strconv.Itoa(f.ids)
}

func (f *annWA) SendTextID(_ context.Context, to, text, id string) (string, error) {
	f.calls = append(f.calls, "send "+to+" "+id)
	return id, f.sendErr
}

func (f *annWA) PinMessage(_ context.Context, to, msgID, id string) error {
	f.calls = append(f.calls, "pin "+to+" "+msgID)
	return f.pinErr
}

func (f *annWA) UnpinMessage(_ context.Context, to, msgID, id string) error {
	f.calls = append(f.calls, "unpin "+to+" "+msgID)
	return f.unpinErr
}

func TestRecordAndPinAnnouncementRecordsBeforeItSends(t *testing.T) {
	ctx := context.Background()
	const wsID = "ws_ab12cd34ef56ab78"
	setup := func(t *testing.T, oldPin string) string {
		t.Helper()
		dir := t.TempDir()
		w := workspaces.Workspace{ID: wsID, Root: t.TempDir(), Name: "proj", Kind: "dir", Announcement: "a1@g.us", AnnouncementPinID: oldPin}
		if err := workspaces.SaveIn(dir, w); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "sessions", "4"), 0700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	record := func(t *testing.T, dir string) workspaces.Workspace {
		t.Helper()
		w, err := workspaces.LoadIn(dir, wsID)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}

	// A send and pin that work: the old pin comes down, the ids are registered and quiet, the
	// new id is recorded.
	dir := setup(t, "OLD")
	wa := &annWA{}
	status, warning := RecordAndPinAnnouncement(ctx, wa, dir, wsID, "a1@g.us", 4)
	if status != "pinned" || warning != "" || strings.Join(wa.calls, "; ") != "unpin a1@g.us OLD; send a1@g.us ID2; pin a1@g.us ID2" {
		t.Fatalf("pinned: %q %q, calls %v", status, warning, wa.calls)
	}
	if w := record(t, dir); w.AnnouncementPin != 4 || w.AnnouncementPinID != "ID2" {
		t.Fatalf("record %+v", w)
	}
	d := filepath.Join(dir, "sessions", "4")
	if ids, _ := os.ReadFile(filepath.Join(d, "sent-ids")); string(ids) != "ID2\nID3\n" {
		t.Fatalf("sent-ids %q", ids)
	}
	if q, _ := os.ReadFile(filepath.Join(d, "quiet-ids")); strings.TrimSpace(string(q)) != "ID2" {
		t.Fatalf("quiet-ids %q", q)
	}

	// An old pin that will not come down: the new one still goes and the warning says so.
	dir = setup(t, "OLD")
	wa = &annWA{unpinErr: errors.New("gone")}
	status, warning = RecordAndPinAnnouncement(ctx, wa, dir, wsID, "a1@g.us", 4)
	if status != "pinned" || !strings.HasPrefix(warning, "Announcement old pin") || record(t, dir).AnnouncementPinID != "ID2" {
		t.Fatalf("unpin refused: %q %q, calls %v", status, warning, wa.calls)
	}

	// A send that fails: the attempt stays recorded with no id, nothing is pinned.
	dir = setup(t, "")
	wa = &annWA{sendErr: errors.New("refused")}
	status, warning = RecordAndPinAnnouncement(ctx, wa, dir, wsID, "a1@g.us", 4)
	if w := record(t, dir); status != "failed" || !strings.HasPrefix(warning, "Announcement pin text send") || len(wa.calls) != 1 || w.AnnouncementPin != 4 || w.AnnouncementPinID != "" {
		t.Fatalf("failed send: %q %q, calls %v, record %+v", status, warning, wa.calls, w)
	}

	// A pin that fails after the send worked.
	dir = setup(t, "")
	wa = &annWA{pinErr: errors.New("busy")}
	status, warning = RecordAndPinAnnouncement(ctx, wa, dir, wsID, "a1@g.us", 4)
	if status != "text-sent" || !strings.HasPrefix(warning, "Announcement line pin") || record(t, dir).AnnouncementPinID != "" {
		t.Fatalf("failed pin: %q %q, calls %v", status, warning, wa.calls)
	}

	// A workspace record that cannot be updated: no call to WhatsApp.
	wa = &annWA{}
	status, warning = RecordAndPinAnnouncement(ctx, wa, t.TempDir(), wsID, "a1@g.us", 4)
	if status != "failed" || !strings.HasPrefix(warning, "Announcement pin record") || len(wa.calls) != 0 {
		t.Fatalf("no record: %q %q, calls %v", status, warning, wa.calls)
	}
}

func TestAnnouncementPinBodySaysUnknownForAMissingModel(t *testing.T) {
	body := AnnouncementPinBody(t.TempDir(), "proj", 4)
	if !strings.Contains(body, "proj") || !strings.Contains(body, "unknown") {
		t.Fatalf("body %q", body)
	}
}
