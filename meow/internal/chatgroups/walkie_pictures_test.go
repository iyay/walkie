package chatgroups

import (
	"bytes"
	"fmt"
	"image/jpeg"
	"testing"

	"walkie/internal/harnessrt"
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
