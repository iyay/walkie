package chatgroups

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/harnessrt"
	"walkie/internal/wire"
)

// wireReq is a groupphoto request for one group and harness.
func wireReq(group, harness string) wire.Request {
	return wire.Request{To: group, Parts: map[string]string{"harness": harness}}
}

func TestGroupPhotoSetsOnlyAnOwnedGroupAndNotesTheIcon(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	d := filepath.Join(dir, "sessions", "2")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "group"), []byte("g1@g.us\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// A group walkie did not make is refused before any call to WhatsApp.
	wa := &pinWA{}
	if r := GroupPhoto(ctx, wa, dir, wireReq("g1@g.us", "Agent"), map[string]bool{}); r.OK || len(wa.calls) != 0 {
		t.Fatalf("not owned: %+v, calls %v", r, wa.calls)
	}

	// A photo that works: the W on black for a harness with no icon, and the icon note.
	r := GroupPhoto(ctx, wa, dir, wireReq("g1@g.us", "Agent"), map[string]bool{"g1@g.us": true})
	if !r.OK || r.ID != "P1" || len(wa.photos) != 1 || string(wa.photos[0]) != string(MakingPicture()) {
		t.Fatalf("photo: %+v, calls %v", r, wa.calls)
	}
	if _, err := os.Stat(filepath.Join(d, "icon")); err != nil {
		t.Fatalf("no icon note: %v", err)
	}

	// A harness with a logo gets the colour of the session that holds the group, here #7, and
	// not the colour the group id alone would pick.
	d7 := filepath.Join(dir, "sessions", "7")
	if err := os.MkdirAll(d7, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d7, "group"), []byte("g7@g.us\n"), 0600); err != nil {
		t.Fatal(err)
	}
	want, _ := harnessrt.HarnessIcon("pi", "g7@g.us", 7)
	if byID, _ := harnessrt.HarnessIcon("pi", "g7@g.us", 0); bytes.Equal(want, byID) {
		t.Fatal("the group id picks the same colour as session 7, so this check proves nothing")
	}
	if r := GroupPhoto(ctx, wa, dir, wireReq("g7@g.us", "pi"), map[string]bool{"g7@g.us": true}); !r.OK || !bytes.Equal(wa.photos[len(wa.photos)-1], want) {
		t.Fatalf("the pi icon is not the one of session 7: %+v", r)
	}

	// A refused call is reported.
	wa = &pinWA{photoErr: errors.New("refused")}
	if r := GroupPhoto(ctx, wa, dir, wireReq("g1@g.us", "Agent"), map[string]bool{"g1@g.us": true}); r.OK || !strings.Contains(r.Error, "kept its icon") {
		t.Fatalf("refused photo: %+v", r)
	}
}
