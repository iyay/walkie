package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

func uploadCount(wa *fakeWA) int {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	return len(wa.uploads)
}

func TestFileSendQueuesBeforeItUploads(t *testing.T) {
	s, wa, dir := newTestServer(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	a := makeGroup(t, s, "@1")
	doc := filepath.Join(dir, "note.md")
	os.WriteFile(doc, []byte("first version"), 0o600)
	r := s.handle(wire.Request{Cmd: "senddoc", To: a, File: doc})
	wantQueued(t, r)
	if n := uploadCount(wa); n != 0 {
		t.Fatalf("%d uploads at queue time, want none", n)
	}
	// The file changes after it was queued; what goes out is what was queued.
	os.WriteFile(doc, []byte("changed later"), 0o600)
	items, _ := s.out.Items(a)
	if len(items) != 1 || items[0].Kind != delivery.OutboxDocument || items[0].Req.Name != "note.md" {
		t.Fatalf("outbox %+v", items)
	}
	copied, err := os.ReadFile(items[0].Req.File)
	if err != nil || string(copied) != "first version" {
		t.Fatalf("queued copy %q %v", copied, err)
	}
}

func TestBadFileNeverQueues(t *testing.T) {
	s, _, dir := newTestServer(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	a := makeGroup(t, s, "@1")
	notPic := filepath.Join(dir, "x.png")
	os.WriteFile(notPic, []byte("not a picture"), 0o600)
	for _, r := range []wire.Request{{Cmd: "sendimage", To: a, File: notPic}, {Cmd: "senddoc", To: a, File: filepath.Join(dir, "missing.md")}} {
		if got := s.handle(r); got.OK || !strings.HasPrefix(got.Error, "NOT SENT") {
			t.Fatalf("%s: %+v, want NOT SENT", r.Cmd, got)
		}
	}
	if s.out.Count(a) != 0 {
		t.Fatal("a refused file was queued")
	}
}

func TestQueuedFileUploadsAtItsTurn(t *testing.T) {
	s, wa, dir := newTestServer(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	a := makeGroup(t, s, "@1")
	pic := filepath.Join(dir, "shot.png")
	writePicture(t, pic, "png", 3, 2)
	wantQueued(t, s.handle(wire.Request{Cmd: "sendimage", To: a, File: pic}))
	items, _ := s.out.Items(a)
	s.limit = delivery.NewLimiter(60, 60, 60)
	if did, _ := s.sendNext(time.Now()); !did || lastSent(wa) != "image "+a+" image/png 3x2" {
		t.Fatalf("did %v, last %q", did, lastSent(wa))
	}
	if uploadCount(wa) != 1 {
		t.Fatalf("uploads %d, want one at send time", uploadCount(wa))
	}
	if _, err := os.Stat(filepath.Dir(items[0].Req.File)); !os.IsNotExist(err) {
		t.Fatalf("the copy stayed after the send: %v", err)
	}
}

// A file carries the caption it was sent with, straight away or after a wait in the outbox,
// and a file sent with none shows none.
func TestFileCarriesItsCaption(t *testing.T) {
	for _, c := range []struct {
		name    string
		queued  bool
		caption string
	}{
		{"direct, with caption", false, "SPC-0001"},
		{"queued, with caption", true, "SPC-0001"},
		{"direct, no caption", false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			a := makeGroup(t, s, "@1")
			if c.queued {
				s.limit = delivery.NewLimiter(0, 0, 0)
			}
			doc := filepath.Join(dir, "spec.pdf")
			os.WriteFile(doc, []byte("%PDF-1.4"), 0o600)
			parts := map[string]string{}
			if c.caption != "" {
				parts["caption"] = c.caption
			}
			r := s.handle(wire.Request{Cmd: "senddoc", To: a, File: doc, Parts: parts})
			if c.queued {
				wantQueued(t, r)
				s.limit = delivery.NewLimiter(60, 60, 60)
				if did, _ := s.sendNext(time.Now()); !did {
					t.Fatal("the queued file did not go out")
				}
			} else if !r.OK {
				t.Fatalf("send: %+v", r)
			}
			if len(wa.captions) != 1 || wa.captions[0] != c.caption {
				t.Fatalf("captions %q, want [%q]", wa.captions, c.caption)
			}
		})
	}
}

// A file queued behind its text goes out after it, and when the text can never go out the
// file does not go out alone either.
func TestQueuedFileWaitsBehindItsText(t *testing.T) {
	for _, textFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("text fails %v", textFails), func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			s.limit = delivery.NewLimiter(0, 0, 0)
			a := makeGroup(t, s, "@1")
			text := s.handle(wire.Request{Cmd: "send", To: a, Text: "the spec"})
			wantQueued(t, text)
			doc := filepath.Join(dir, "spec.pdf")
			os.WriteFile(doc, []byte("%PDF-1.4"), 0o600)
			wantQueued(t, s.handle(wire.Request{Cmd: "senddoc", To: a, File: doc, Parts: map[string]string{"after": text.ID}}))
			items, _ := s.out.Items(a)
			if len(items) != 2 || items[0].Req.Cmd != "send" || items[1].After != text.ID {
				t.Fatalf("outbox %+v, want the text first and the file linked to it", items)
			}
			s.limit = delivery.NewLimiter(60, 60, 60)
			if textFails {
				wa.mu.Lock()
				wa.sendErr = errors.New("refused")
				wa.mu.Unlock()
			}
			now := time.Now()
			for i := 0; i < outboxTries+1; i++ {
				s.sendNext(now)
				now = now.Add(time.Hour)
			}
			if n := s.out.Count(a); n != 0 {
				t.Fatalf("%d items still wait", n)
			}
			docs := 0
			for _, line := range wa.sent {
				if strings.HasPrefix(line, "doc ") {
					docs++
				}
			}
			if textFails && docs != 0 {
				t.Fatalf("sent %q: the file went out without its text", wa.sent)
			}
			if !textFails && (len(wa.sent) < 2 || !strings.HasPrefix(wa.sent[len(wa.sent)-1], "doc ")) {
				t.Fatalf("sent %q, want the text and then the file", wa.sent)
			}
		})
	}
}

// A queued file waits behind its queued text. When only the file fails, the text that already
// went out stays sent and the file alone is set aside.
func TestQueuedFileFailsAfterItsTextWentOut(t *testing.T) {
	s, wa, dir, group := sendTestSession(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	doc := filepath.Join(dir, "note.md")
	os.WriteFile(doc, []byte("x"), 0o600)
	code, out, _ := runTestCLI(t, dir, "send", "1", "--doc", doc, "the note")
	if code != 0 || !strings.HasPrefix(out, "queued meow ") || strings.Contains(out, "went out") {
		t.Fatalf("exit %d, out %q", code, out)
	}
	items, _ := s.out.Items(group)
	if len(items) != 2 || items[0].Req.Cmd != "send" || items[1].After != items[0].ID {
		t.Fatalf("outbox %+v, want the text first and the file linked to it", items)
	}
	s.limit = delivery.NewLimiter(60, 60, 60)
	wa.mu.Lock()
	wa.uploadErr = errors.New("upload refused")
	wa.mu.Unlock()
	now := time.Now()
	for i := 0; i < outboxTries+1; i++ {
		s.sendNext(now)
		now = now.Add(time.Hour)
	}
	if n := s.out.Count(group); n != 0 {
		t.Fatalf("%d items still wait", n)
	}
	failed, _ := filepath.Glob(filepath.Join(s.dir, "outbox", group, delivery.FailedDir, "*.json"))
	if len(failed) != 1 || len(wa.sent) != 1 || strings.HasPrefix(wa.sent[0], "doc ") {
		t.Fatalf("failed %v sent %q, want the text sent and only the file set aside", failed, wa.sent)
	}
}

func TestFileWithTextNeedsRoomForBoth(t *testing.T) {
	s, _, dir, group := sendTestSession(t)
	s.limit = delivery.NewLimiter(0, 0, 0)
	// The filler goes straight into the group's outbox folder, as queued sends would leave it.
	// A real send costs a synced write each, which is slow for 199 of them.
	folder, err := s.out.GroupDir(group)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < delivery.OutboxCap-1; i++ {
		it := delivery.OutboxItem{Seq: i + 1, ID: fmt.Sprintf("F%d", i), Kind: delivery.OutboxText, Queued: time.Now(),
			Req: wire.Request{Cmd: "send", To: group, Text: "x"}}
		data, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, delivery.ItemName(it)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n := s.out.Count(group); n != delivery.OutboxCap-1 {
		t.Fatalf("%d filler items waiting, want %d", n, delivery.OutboxCap-1)
	}
	doc := filepath.Join(dir, "note.md")
	os.WriteFile(doc, []byte("x"), 0o600)
	code, out, _ := runTestCLI(t, dir, "send", "1", "--doc", doc, "the note")
	if code == 0 || !strings.Contains(out, "NOT SENT: queue full") || strings.Contains(out, "went out") {
		t.Fatalf("exit %d, out %q", code, out)
	}
	if n := s.out.Count(group); n != delivery.OutboxCap-1 {
		t.Fatalf("%d waiting, want the file not queued", n)
	}
}

// The phone shows a preview only for a document whose mime type it knows, so a PDF must not
// go out as a plain byte stream. Both the direct send and the queued send are checked.
func TestDocMimeFollowsExtension(t *testing.T) {
	cases := []struct{ name, mime string }{
		{"spec.pdf", "application/pdf"},
		{"SPEC.PDF", "application/pdf"},
		{"spec.md", "application/octet-stream"},
		{"notes.txt", "application/octet-stream"},
		{"README", "application/octet-stream"},
		{"x.pdf.txt", "application/octet-stream"},
	}
	for _, queued := range []bool{false, true} {
		for _, c := range cases {
			s, wa, dir := newTestServer(t)
			a := makeGroup(t, s, "@1")
			doc := filepath.Join(dir, c.name)
			os.WriteFile(doc, []byte("x"), 0o600)
			if queued {
				s.limit = delivery.NewLimiter(0, 0, 0)
				wantQueued(t, s.handle(wire.Request{Cmd: "senddoc", To: a, File: doc}))
				s.limit = delivery.NewLimiter(60, 60, 60)
				if did, _ := s.sendNext(time.Now()); !did {
					t.Fatalf("queued %s did not go out", c.name)
				}
			} else if r := s.handle(wire.Request{Cmd: "senddoc", To: a, File: doc}); !r.OK {
				t.Fatalf("senddoc %s: %+v", c.name, r)
			}
			wa.mu.Lock()
			got := wa.docMimes
			wa.mu.Unlock()
			if len(got) != 1 || got[0] != c.mime {
				t.Fatalf("queued %v, %s went out as %v, want %s", queued, c.name, got, c.mime)
			}
		}
	}
}
