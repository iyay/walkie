package chatgroups

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// The linked account the pin fake answers as: a phone number id and a lid.
func (f *pinWA) Self() (string, string) { return "me@s.whatsapp.net", "me@lid" }

func (f *pinWA) Rename(ctx context.Context, jid, name string) error {
	f.calls = append(f.calls, "rename "+jid+" "+name)
	if f.renameHangs {
		<-ctx.Done()
		return ctx.Err()
	}
	return f.renameErr
}

func TestMadeByUser(t *testing.T) {
	for _, c := range []struct {
		senders []string
		want    bool
	}{
		{nil, false},
		{[]string{""}, false},
		{[]string{"other@s.whatsapp.net", "other@lid"}, false},
		{[]string{"other@lid", "me@lid"}, true},
		{[]string{"me@s.whatsapp.net"}, true},
	} {
		if got := MadeByUser(&pinWA{}, c.senders); got != c.want {
			t.Errorf("MadeByUser(%q) = %v, want %v", c.senders, got, c.want)
		}
	}
}

func TestRenameGroupAndTheTalkingWalkie(t *testing.T) {
	talking := MakingPicture()
	for _, c := range []struct {
		name, title string
		wa          *pinWA
		calls       string
	}{
		{"a plain rename sets no picture", "Session 4", &pinWA{}, "rename g1@g.us Session 4"},
		{"creating shows the W on black", CreatingName, &pinWA{}, "rename g1@g.us " + CreatingName + "; photo g1@g.us"},
		{"a failed rename still shows it", CreatingName, &pinWA{renameErr: errors.New("refused")}, "rename g1@g.us " + CreatingName + "; photo g1@g.us"},
		{"a refused picture keeps the rename", CreatingName, &pinWA{photoErr: errors.New("refused")}, "rename g1@g.us " + CreatingName + "; photo g1@g.us"},
		{"a rename past its time still shows it", CreatingName, &pinWA{renameHangs: true}, "rename g1@g.us " + CreatingName + "; photo g1@g.us"},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := RenameTimeout
			RenameTimeout = 20 * time.Millisecond
			t.Cleanup(func() { RenameTimeout = old })
			RenameGroup(c.wa, "g1@g.us", c.title)
			if got := strings.Join(c.wa.calls, "; "); got != c.calls {
				t.Fatalf("calls %q, want %q", got, c.calls)
			}
			for i, p := range c.wa.photos {
				if !bytes.Equal(p, talking) {
					t.Fatal("the picture is not the W on black")
				}
				// The rename may use up all its time, so the upload must get time of its own.
				if c.wa.photoLeft[i] <= 0 {
					t.Fatalf("picture call had %s left", c.wa.photoLeft[i])
				}
			}
		})
	}
}

func TestShowCreatingOnlyForTheCreatingName(t *testing.T) {
	wa := &pinWA{}
	ShowCreating(context.Background(), wa, "g1@g.us", "Session 4")
	if len(wa.calls) != 0 {
		t.Fatalf("another name set a picture: %v", wa.calls)
	}
	// A caller whose time is gone still gets the picture up: the upload has time of its own.
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	ShowCreating(ended, wa, "g1@g.us", CreatingName)
	ShowTalking(ended, wa, "g2@g.us")
	if got := strings.Join(wa.calls, "; "); got != "photo g1@g.us; photo g2@g.us" {
		t.Fatalf("calls %q", got)
	}
	for _, left := range wa.photoLeft {
		if left <= 0 {
			t.Fatalf("picture call had %s left", left)
		}
	}
}
