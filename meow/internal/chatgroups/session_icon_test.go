package chatgroups

import (
	"bytes"
	"context"
	"errors"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"

	"walkie/internal/harnessrt"
)

func TestGraySessionGroups(t *testing.T) {
	for _, c := range []struct {
		name, icon string
		harness    string
		owned      bool
		photo      error
		calls      string
		after      string
	}{
		{"a colour group goes gray", "", "pi", true, nil, "photo g1@g.us", `{"group":"g1@g.us","picture":"gray","look":"3"}`},
		{"a group with no logo goes gray too", "", "", true, nil, "photo g1@g.us", `{"group":"g1@g.us","picture":"gray","look":"3"}`},
		{"a gray group is left alone", `{"group":"g1@g.us","picture":"gray"}`, "", true, nil, "", `{"group":"g1@g.us","picture":"gray"}`},
		{"a group walkie does not own is not painted", "", "", false, nil, "", ""},
		{"a refused picture leaves the file", "", "", true, &whatsmeow.IQError{Code: 403}, "photo g1@g.us", ""},
		{"a failed upload marks the picture unknown", "", "", true, errors.New("timeout"), "photo g1@g.us", `{"group":"g1@g.us","picture":"unknown","look":"3"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			d := filepath.Join(dir, "sessions", "1")
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(d, "group"), []byte("g1@g.us"), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.harness != "" {
				if err := os.WriteFile(filepath.Join(d, "harness"), []byte(c.harness), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.owned {
				if err := os.WriteFile(filepath.Join(dir, "groups"), []byte("g1@g.us\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.icon != "" {
				if err := os.WriteFile(filepath.Join(d, "group-icon.json"), []byte(c.icon), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			wa := &pinWA{photoErr: c.photo}
			GraySessionGroups(context.Background(), wa, dir)
			if got := strings.Join(wa.calls, "; "); got != c.calls {
				t.Fatalf("calls %q, want %q", got, c.calls)
			}
			if c.photo == nil && len(wa.photos) == 1 {
				live, ok := harnessrt.HarnessIcon(c.harness, "g1@g.us", 1)
				if !ok {
					live = MakingPicture()
				}
				wantDimmed(t, wa.photos[0], live)
			}
			data, _ := os.ReadFile(filepath.Join(d, "group-icon.json"))
			if string(data) != c.after {
				t.Fatalf("icon file %q, want %q", data, c.after)
			}
			if c.after != "" && ReadSessionIcon(d).Group != "g1@g.us" {
				t.Fatalf("icon read back as %+v", ReadSessionIcon(d))
			}
		})
	}
}

// wantDimmed checks that an idle picture is the live one at half strength: the same hue, so
// an idle community or group still shows its own colour. It compares the corner and the mean
// of a grid, since JPEG moves single pixels a little.
func wantDimmed(t *testing.T, idle, live []byte) {
	t.Helper()
	a, err := jpeg.Decode(bytes.NewReader(idle))
	if err != nil {
		t.Fatalf("the idle picture is not a JPEG: %v", err)
	}
	b, err := jpeg.Decode(bytes.NewReader(live))
	if err != nil {
		t.Fatal(err)
	}
	if a.Bounds().Dx() != 640 || a.Bounds().Dy() != 640 {
		t.Fatalf("the idle picture is %v, want 640x640", a.Bounds())
	}
	channels := func(c color.Color) [3]int {
		r, g, b, _ := c.RGBA()
		return [3]int{int(r >> 8), int(g >> 8), int(b >> 8)}
	}
	var sumIdle, sumLive [3]int
	n := 0
	for y := 0; y < 640; y += 16 {
		for x := 0; x < 640; x += 16 {
			i, l := channels(a.At(x, y)), channels(b.At(x, y))
			for k := range i {
				sumIdle[k] += i[k]
				sumLive[k] += l[k]
			}
			n++
		}
	}
	corner, liveCorner := channels(a.At(3, 3)), channels(b.At(3, 3))
	for k := range corner {
		if d := corner[k] - liveCorner[k]/2; d < -6 || d > 6 {
			t.Fatalf("idle corner %v, want half of %v", corner, liveCorner)
		}
		if d := sumIdle[k]/n - sumLive[k]/n/2; d < -4 || d > 4 {
			t.Fatalf("idle mean %v over %d pixels, want half of %v", sumIdle, n, sumLive)
		}
	}
}
