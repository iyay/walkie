package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

func writeDoc(t *testing.T, dir, body string) string {
	t.Helper()
	doc := filepath.Join(dir, "note.md")
	if err := os.WriteFile(doc, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return doc
}

func hasSent(wa *fakeWA, prefix string) bool {
	for _, m := range wa.sent {
		if strings.HasPrefix(m, prefix) {
			return true
		}
	}
	return false
}

// fillTheCap makes two sends to the group while a file uploads. With a cap of 2, the file's
// slot plus these two are more than the cap holds.
func fillTheCap(s *server, to string) func([]byte) {
	return func([]byte) {
		for range 2 {
			s.handle(wire.Request{Cmd: "send", To: to, Text: "fills the cap"})
		}
	}
}

// Another send fills the cap while the file uploads. The file was told it may go, so it goes.
func TestAFileKeepsItsSlotThroughTheUpload(t *testing.T) {
	s, wa, dir := newTestServer(t)
	s.limit = delivery.NewLimiter(2, 60, 60)
	a := makeGroup(t, s, "@1")
	doc := writeDoc(t, dir, "hello")
	wa.onUpload = fillTheCap(s, a)
	r := s.handle(wire.Request{Cmd: "senddoc", To: a, File: doc})
	if !r.OK || r.Status == "queued" {
		t.Fatalf("answer %+v, want the file sent", r)
	}
	if !hasSent(wa, "doc "+a) {
		t.Fatalf("sent %v, want the doc", wa.sent)
	}
	if hour, _ := s.limit.Used(time.Now(), a); hour != 2 {
		t.Fatalf("%d slots used, want 2: one for the file, one for the first text", hour)
	}

	// A picture keeps its slot the same way.
	s, wa, dir = newTestServer(t)
	s.limit = delivery.NewLimiter(2, 60, 60)
	a = makeGroup(t, s, "@1")
	pic := filepath.Join(dir, "p.png")
	writePicture(t, pic, "png", 4, 4)
	wa.onUpload = fillTheCap(s, a)
	if r := s.handle(wire.Request{Cmd: "sendimage", To: a, File: pic}); !r.OK {
		t.Fatalf("answer %+v, want the picture sent", r)
	}
	if len(wa.images) != 1 {
		t.Fatalf("%d pictures sent, want 1", len(wa.images))
	}
}

// A refused upload gives back the slot the file took, and only that one: the text another
// caller sent during the upload keeps its own.
func TestARefusedUploadFreesOnlyItsOwnSlot(t *testing.T) {
	s, wa, dir := newTestServer(t)
	s.limit = delivery.NewLimiter(2, 60, 60)
	a := makeGroup(t, s, "@1")
	wa.uploadErr = os.ErrDeadlineExceeded
	wa.onUpload = func([]byte) {
		s.handle(wire.Request{Cmd: "send", To: a, Text: "another caller"})
	}
	r := s.handle(wire.Request{Cmd: "senddoc", To: a, File: writeDoc(t, dir, "hello")})
	if r.OK || !strings.HasPrefix(r.Error, "NOT SENT") {
		t.Fatalf("answer %+v, want NOT SENT", r)
	}
	if hour, group := s.limit.Used(time.Now(), a); hour != 1 || group != 1 {
		t.Fatalf("slots used %d (group %d), want only the other caller's text", hour, group)
	}
	if hasSent(wa, "doc ") {
		t.Fatalf("sent %v, want no doc", wa.sent)
	}
}
