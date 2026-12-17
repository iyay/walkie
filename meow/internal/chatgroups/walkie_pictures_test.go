package chatgroups

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"testing"

	"walkie/internal/harnessrt"
	"walkie/internal/workspaces"
)

// Each picture walkie sets must be a JPEG, or WhatsApp refuses it.
func TestWalkiePicturesAreJPEGs(t *testing.T) {
	community, err := CommunityPicture("ws")
	if err != nil {
		t.Fatal(err)
	}
	// Two names on one colour share one community picture and one idle picture: each is made
	// once for the run.
	sibling := ""
	for i := 0; i < 1000 && sibling == ""; i++ {
		if name := fmt.Sprint("ws", i); CommunityColourIndex(name) == CommunityColourIndex("ws") {
			sibling = name
		}
	}
	if sibling == "" {
		t.Fatal("no name shares the colour of ws")
	}
	again, err := CommunityPicture(sibling)
	if err != nil {
		t.Fatal(err)
	}
	if &community[0] != &again[0] {
		t.Error("the community picture was made again for the same colour")
	}
	idle, err := IdleCommunityPicture("ws")
	if err != nil {
		t.Fatal(err)
	}
	idleAgain, err := IdleCommunityPicture(sibling)
	if err != nil {
		t.Fatal(err)
	}
	if &idle[0] != &idleAgain[0] {
		t.Error("the idle picture was made again for the same colour")
	}
	// What the table serves is what a fresh render gives, for every colour. One subtest per
	// colour keeps each leaf to a few renders, and one slot never answers for another.
	for c := range harnessrt.IconPalette {
		t.Run(fmt.Sprint("colour_", c), func(t *testing.T) {
			name := ""
			for i := 0; i < 1000 && name == ""; i++ {
				if n := fmt.Sprint("ws", i); CommunityColourIndex(n) == c {
					name = n
				}
			}
			if name == "" {
				t.Fatalf("no name has colour %d", c)
			}
			served, err := CommunityPicture(name)
			if err != nil {
				t.Fatal(err)
			}
			servedIdle, err := IdleCommunityPicture(name)
			if err != nil {
				t.Fatal(err)
			}
			fresh, err := logoOn(harnessrt.IconPalette[c], 1)
			if err != nil {
				t.Fatal(err)
			}
			freshIdle, err := DimJPEG(fresh)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(served, fresh) || !bytes.Equal(servedIdle, freshIdle) {
				t.Error("a served picture differs from a fresh render")
			}
		})
	}
	for name, data := range map[string][]byte{"making": MakingPicture(), "free": FreePicture(), "community": community} {
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Errorf("%s is not a JPEG: %v", name, err)
			continue
		}
		// 640 px is the size WhatsApp took for the harness icons.
		if cfg.Width != 640 || cfg.Height != 640 {
			t.Errorf("%s is %dx%d, want 640x640", name, cfg.Width, cfg.Height)
		}
		// WhatsApp took the plain one-pass (baseline) kind before. 0xFFC2 marks the
		// many-pass (progressive) kind; picture data never holds it, so a match is the marker.
		if bytes.Contains(data, []byte{0xFF, 0xC2}) {
			t.Errorf("%s is a progressive JPEG, want baseline", name)
		}
	}
}

// A group being made and a free group both show the glass W on black, with no colour of a
// community. The free one is darker, so a parked group does not look like one that starts.
func TestWalkiePicturesSleepingAndTalkingAreTheirOwn(t *testing.T) {
	brightest := map[string]int{}
	for name, data := range map[string][]byte{"making": MakingPicture(), "free": FreePicture()} {
		img, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r, g, b, _ := img.At(3, 3).RGBA(); r>>8 > 8 || g>>8 > 8 || b>>8 > 8 {
			t.Errorf("%s corner is %d,%d,%d, want black", name, r>>8, g>>8, b>>8)
		}
		for y := 0; y < 640; y += 4 {
			for x := 0; x < 640; x += 4 {
				r, g, b, _ := img.At(x, y).RGBA()
				brightest[name] = max(brightest[name], int(r>>8+g>>8+b>>8)/3)
			}
		}
	}
	if brightest["making"] < 200 {
		t.Errorf("the W of a group being made peaks at %d, want bright glass", brightest["making"])
	}
	if brightest["free"] < 60 || brightest["free"] > brightest["making"]/2 {
		t.Errorf("the free group peaks at %d against %d, want a dim but visible W", brightest["free"], brightest["making"])
	}
}

func TestSetPicturesSendTheirPicture(t *testing.T) {
	colour, err := CommunityPicture("ws")
	if err != nil {
		t.Fatal(err)
	}
	gray, err := IdleCommunityPicture("ws")
	if err != nil {
		t.Fatal(err)
	}
	ws := workspaces.Workspace{Name: "ws", Community: "c1@g.us"}
	sessionDir := t.TempDir()
	sg := harnessrt.SessionGroupIcon{N: 3, Dir: sessionDir, Group: "g3@g.us"}
	grayTalking, err := DimJPEG(MakingPicture())
	if err != nil {
		t.Fatal(err)
	}
	refused := errors.New("refused")
	for _, c := range []struct {
		name    string
		photo   error
		set     func(*pinWA) error
		chat    string
		picture []byte
		bounded bool
	}{
		{"community picture", nil, func(wa *pinWA) error { SetCommunityPicture(context.Background(), wa, "c1@g.us", "ws"); return nil }, "c1@g.us", colour, false},
		{"community picture refused", refused, func(wa *pinWA) error { SetCommunityPicture(context.Background(), wa, "c1@g.us", "ws"); return refused }, "c1@g.us", colour, false},
		{"community icon in colour", nil, func(wa *pinWA) error { return SetCommunityIcon(context.Background(), wa, ws, "colour") }, "c1@g.us", colour, true},
		{"community icon gray", nil, func(wa *pinWA) error { return SetCommunityIcon(context.Background(), wa, ws, "gray") }, "c1@g.us", gray, true},
		{"community icon refused", refused, func(wa *pinWA) error { return SetCommunityIcon(context.Background(), wa, ws, "gray") }, "c1@g.us", gray, true},
		{"session icon with no harness", nil, func(wa *pinWA) error { return SetSessionIcon(context.Background(), wa, sg, "colour") }, "g3@g.us", MakingPicture(), true},
		{"session icon gray", nil, func(wa *pinWA) error { return SetSessionIcon(context.Background(), wa, sg, "gray") }, "g3@g.us", grayTalking, true},
		{"session icon refused", refused, func(wa *pinWA) error { return SetSessionIcon(context.Background(), wa, sg, "gray") }, "g3@g.us", grayTalking, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			wa := &pinWA{photoErr: c.photo}
			if err := c.set(wa); !errors.Is(err, c.photo) {
				t.Fatalf("err = %v, want %v", err, c.photo)
			}
			if len(wa.calls) != 1 || wa.calls[0] != "photo "+c.chat || !bytes.Equal(wa.photos[0], c.picture) {
				t.Fatalf("calls %v, or the picture is not the one asked for", wa.calls)
			}
			// The icons get a time limit of their own; the creation picture uses the caller's.
			if left := wa.photoLeft[0]; c.bounded != (left > 0 && left <= talkingTimeout) {
				t.Fatalf("picture call had %s left, bounded %v", left, c.bounded)
			}
		})
	}
}
