package chatgroups

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/whatsapp"
)

// pinWA is a WhatsApp value that sends, pins and sets pictures, and writes down each call.
// The embedded Service is nil, so any other call panics.
type pinWA struct {
	whatsapp.Service
	ids      int
	calls    []string
	sendErr  error
	pinErr   error
	photoErr error
	photos   [][]byte
	// renameErr is what Rename returns; renameHangs makes it wait until its time runs out.
	renameErr   error
	renameHangs bool
	// photoLeft is the time each picture call had left, or -1 when it had no deadline.
	photoLeft []time.Duration
}

func (f *pinWA) NewID() string {
	f.ids++
	return "ID" + strconv.Itoa(f.ids)
}

func (f *pinWA) SendTextID(_ context.Context, to, text, id string) (string, error) {
	f.calls = append(f.calls, "send "+to+" "+id)
	return id, f.sendErr
}

func (f *pinWA) PinMessage(_ context.Context, to, msgID, id string) error {
	f.calls = append(f.calls, "pin "+to+" "+msgID+" "+id)
	return f.pinErr
}

func (f *pinWA) SetGroupPhoto(ctx context.Context, jid string, icon []byte) (string, error) {
	f.calls = append(f.calls, "photo "+jid)
	f.photos = append(f.photos, icon)
	left := time.Duration(-1)
	if deadline, ok := ctx.Deadline(); ok {
		left = time.Until(deadline)
	}
	f.photoLeft = append(f.photoLeft, left)
	return "P1", f.photoErr
}

func TestPinStatusRegistersSendsPinsAndKeepsTheText(t *testing.T) {
	ctx := context.Background()
	read := func(d, name string) string {
		data, _ := os.ReadFile(filepath.Join(d, name))
		return strings.TrimSpace(string(data))
	}

	// A send and a pin that work: both ids are registered first, then status-id and pin-text.
	d := t.TempDir()
	wa := &pinWA{}
	r := PinStatus(ctx, wa, d, "g1@g.us", "body")
	if !r.OK || r.ID != "ID1" || strings.Join(wa.calls, "; ") != "send g1@g.us ID1; pin g1@g.us ID1 ID2" {
		t.Fatalf("pin: %+v, calls %v", r, wa.calls)
	}
	if read(d, "sent-ids") != "ID1\nID2" || read(d, "status-id") != "ID1" || read(d, "pin-text") != "body" {
		t.Fatalf("files: sent-ids %q, status-id %q, pin-text %q", read(d, "sent-ids"), read(d, "status-id"), read(d, "pin-text"))
	}

	// A send that fails: nothing pinned, no status-id, the ids are still registered.
	d = t.TempDir()
	wa = &pinWA{sendErr: errors.New("refused")}
	r = PinStatus(ctx, wa, d, "g1@g.us", "body")
	if r.OK || !strings.HasPrefix(r.Error, "NOT SENT: status message") || len(wa.calls) != 1 || read(d, "status-id") != "" || read(d, "sent-ids") != "ID1\nID2" {
		t.Fatalf("failed send: %+v, calls %v", r, wa.calls)
	}

	// A pin that fails after a send that worked: the id is kept, no pin-text.
	d = t.TempDir()
	wa = &pinWA{pinErr: errors.New("busy")}
	r = PinStatus(ctx, wa, d, "g1@g.us", "body")
	if r.OK || r.ID != "ID1" || !strings.Contains(r.Error, "pin outcome unknown") || read(d, "status-id") != "ID1" || read(d, "pin-text") != "" {
		t.Fatalf("failed pin: %+v, calls %v", r, wa.calls)
	}
}
