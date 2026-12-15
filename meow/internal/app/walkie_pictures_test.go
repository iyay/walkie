package app

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"testing"

	"walkie/internal/chatgroups"
	"walkie/internal/harnessrt"
)

// The same workspace keeps its colour, and a spread of names reaches every colour.
func TestCommunityColourIsStableAndCoversThePalette(t *testing.T) {
	names := []string{"", "skills", "walkie", "acta", "devbox", "サクラ", "a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n"}
	seen := map[int]bool{}
	for _, name := range names {
		first := chatgroups.CommunityColourIndex(name)
		if again := chatgroups.CommunityColourIndex(name); again != first {
			t.Errorf("%q gave %d then %d", name, first, again)
		}
		if first < 0 || first >= len(harnessrt.IconPalette) {
			t.Fatalf("%q gave index %d outside the palette", name, first)
		}
		seen[first] = true
	}
	if len(harnessrt.IconPalette) != 8 || len(seen) != 8 {
		t.Errorf("palette has %d colours, names reached %d", len(harnessrt.IconPalette), len(seen))
	}
}

// The background takes the workspace colour. The glass keeps the pixels of the logo file:
// the owner asked for the frosted glass as it is, with no recolour.
func TestCommunityPictureSwapsOnlyTheBackground(t *testing.T) {
	f, err := os.Open("../chatgroups/assets/walkie/logo.png")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	logo, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "skills", "サクラ"} {
		data, err := chatgroups.CommunityPicture(name)
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		img, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%q: not a JPEG: %v", name, err)
		}
		if img.Bounds() != logo.Bounds() {
			t.Fatalf("%q: size %v, want %v", name, img.Bounds(), logo.Bounds())
		}
		want := harnessrt.IconPalette[chatgroups.CommunityColourIndex(name)]
		if !near(img.At(5, 5), want, 8) {
			t.Errorf("%q: corner %v, want near %v", name, img.At(5, 5), want)
		}
		solid := 0
		for y := 0; y < 640; y += 8 {
			for x := 0; x < 640; x += 8 {
				// Only pixels deep inside the glass: near an edge JPEG mixes in the background.
				if !solidAround(logo, x, y) {
					continue
				}
				solid++
				if !near(img.At(x, y), logo.At(x, y), 10) {
					t.Fatalf("%q: glass pixel %d,%d is %v, the logo has %v", name, x, y, img.At(x, y), logo.At(x, y))
				}
			}
		}
		if solid < 100 {
			t.Fatalf("%q: only %d solid glass pixels checked", name, solid)
		}
	}
}

// solidAround says whether the logo is fully solid at x,y and 16 pixels around it. JPEG keeps
// colour in blocks of 16 pixels, so a pixel nearer to an edge takes some background colour.
func solidAround(logo image.Image, x, y int) bool {
	for dy := -16; dy <= 16; dy += 8 {
		for dx := -16; dx <= 16; dx += 8 {
			if _, _, _, a := logo.At(x+dx, y+dy).RGBA(); a != 0xFFFF {
				return false
			}
		}
	}
	return true
}

func near(c, want interface{ RGBA() (r, g, b, a uint32) }, tol int) bool {
	r1, g1, b1, _ := c.RGBA()
	r2, g2, b2, _ := want.RGBA()
	d := func(a, b uint32) int {
		x := int(a>>8) - int(b>>8)
		if x < 0 {
			return -x
		}
		return x
	}
	return d(r1, r2) <= tol && d(g1, g2) <= tol && d(b1, b2) <= tol
}
