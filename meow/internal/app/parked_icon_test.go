package app

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/parking"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// oldLookRig parks two groups and takes the look off both entries, the way a park by a build
// before the new icons left them. Neither owes an archive.
func oldLookRig(t *testing.T) (*server, *fakeWA, []string) {
	t.Helper()
	s, wa, gs, _ := owedRig(t)
	list, err := parking.LoadParked(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	next := slices.Clone(list)
	for i := range next {
		next[i].Look, next[i].ArchiveOwed = "", false
	}
	if err := parking.SaveParked(s.dir, next); err != nil {
		t.Fatal(err)
	}
	return s, wa, gs
}

// setParkedLook writes one look on one parked entry.
func setParkedLook(t *testing.T, dir, id, look string) {
	t.Helper()
	list, err := parking.LoadParked(dir)
	if err != nil {
		t.Fatal(err)
	}
	next := slices.Clone(list)
	for i := range next {
		if next[i].ID == id {
			next[i].Look = look
		}
	}
	if err := parking.SaveParked(dir, next); err != nil {
		t.Fatal(err)
	}
}

// A free parked group of an older look gets the dim W once, one group a sweep, and goes back
// into the archive. A claimed group and a group of the current look are left alone.
func TestParkedIconSweep(t *testing.T) {
	ctx := context.Background()
	t.Run("an entry with no look is painted once and archived", func(t *testing.T) {
		s, wa, gs := oldLookRig(t)
		setParkedLook(t, s.dir, gs[1], chatgroups.IconLook)
		s.sweepParkedIcons(ctx)
		s.sweepParkedIcons(ctx)
		if got := photosOf(wa, gs[0]); got != 1 {
			t.Fatalf("%d uploads to the old entry, want 1", got)
		}
		if !bytes.Equal(lastPhoto(wa), chatgroups.FreePicture()) {
			t.Fatal("the upload is not the free group picture")
		}
		if got, want := archiveCalls(wa), []string{"archive " + gs[0]}; !slices.Equal(got, want) {
			t.Fatalf("archives %v, want %v", got, want)
		}
		if e := parkedEntry(t, s.dir, gs[0]); e.Look != chatgroups.IconLook || e.ArchiveOwed {
			t.Fatalf("entry after the repaint: %+v", e)
		}
		if got := photosOf(wa, gs[1]); got != 0 {
			t.Fatalf("%d uploads to an entry of the current look, want 0", got)
		}
	})
	t.Run("two old entries take one upload a sweep", func(t *testing.T) {
		s, wa, gs := oldLookRig(t)
		s.sweepParkedIcons(ctx)
		if got := photosOf(wa, gs[0]) + photosOf(wa, gs[1]); got != 1 {
			t.Fatalf("%d uploads in the first sweep, want 1", got)
		}
		s.sweepParkedIcons(ctx)
		s.sweepParkedIcons(ctx)
		if a, b := photosOf(wa, gs[0]), photosOf(wa, gs[1]); a != 1 || b != 1 {
			t.Fatalf("uploads %d and %d after three sweeps, want 1 and 1", a, b)
		}
	})
	t.Run("a claimed group is skipped", func(t *testing.T) {
		s, wa, gs := oldLookRig(t)
		// A crash can leave a claimed group in the list too.
		claim := workspaces.ParkedClaim{ParkedGroup: parkedEntry(t, s.dir, gs[0]), Claimed: time.Now()}
		if err := parking.SaveClaims(s.dir, []workspaces.ParkedClaim{claim}); err != nil {
			t.Fatal(err)
		}
		s.sweepParkedIcons(ctx)
		if a, b := photosOf(wa, gs[0]), photosOf(wa, gs[1]); a != 0 || b != 1 {
			t.Fatalf("uploads %d to the claimed group and %d to the free one, want 0 and 1", a, b)
		}
	})
	t.Run("a refused upload is not sent again", func(t *testing.T) {
		s, wa, gs := oldLookRig(t)
		setParkedLook(t, s.dir, gs[1], chatgroups.IconLook)
		wa.photoIQ = 403
		s.sweepParkedIcons(ctx)
		s.sweepParkedIcons(ctx)
		if got := photosOf(wa, gs[0]); got != 1 {
			t.Fatalf("%d uploads to a refusing group, want 1", got)
		}
		if got := parkedEntry(t, s.dir, gs[0]).Look; got != chatgroups.IconLook {
			t.Fatalf("look %q after a refusal, want the current one", got)
		}
		if got := archiveCalls(wa); len(got) != 0 {
			t.Fatalf("archived %v after a refused upload", got)
		}
	})
	t.Run("a failed upload is tried again", func(t *testing.T) {
		s, wa, gs := oldLookRig(t)
		setParkedLook(t, s.dir, gs[1], chatgroups.IconLook)
		wa.photoErr = true
		s.sweepParkedIcons(ctx)
		if got := parkedEntry(t, s.dir, gs[0]).Look; got != "" {
			t.Fatalf("look %q after a failed upload, want none", got)
		}
		wa.photoErr = false
		s.sweepParkedIcons(ctx)
		if got := photosOf(wa, gs[0]); got != 2 {
			t.Fatalf("%d upload tries, want 2", got)
		}
		if got := parkedEntry(t, s.dir, gs[0]).Look; got != chatgroups.IconLook {
			t.Fatalf("look %q after the retry, want the current one", got)
		}
	})
	t.Run("a failed archive is owed", func(t *testing.T) {
		s, wa, gs := oldLookRig(t)
		wa.archiveErr = errors.New("archive refused")
		s.sweepParkedIcons(ctx)
		if e := parkedEntry(t, s.dir, gs[0]); e.Look != chatgroups.IconLook || !e.ArchiveOwed {
			t.Fatalf("entry after a failed archive: %+v", e)
		}
	})
	t.Run("nothing before WhatsApp is connected", func(t *testing.T) {
		s, wa, gs := oldLookRig(t)
		wa.offline = true
		s.sweepParkedIcons(ctx)
		if got := photosOf(wa, gs[0]) + photosOf(wa, gs[1]); got != 0 {
			t.Fatalf("%d uploads while offline", got)
		}
	})
}

// A park that set its photo saves the current look, so the sweep never paints it again. A
// park whose photo failed saves none, so the sweep sets it later.
func TestParkSavesTheLookOfItsPhoto(t *testing.T) {
	for _, c := range []struct {
		name     string
		photoErr bool
		want     string
	}{
		{"the photo worked", false, chatgroups.IconLook},
		{"the photo failed", true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, wa, dir, g := parkGroupRig(t)
			wa.photoErr = c.photoErr
			if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK {
				t.Fatalf("park: %+v", r)
			}
			if got := parkedEntry(t, dir, g).Look; got != c.want {
				t.Fatalf("look %q, want %q", got, c.want)
			}
		})
	}
}
