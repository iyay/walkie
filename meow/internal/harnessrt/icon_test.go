package harnessrt

import (
	"bytes"
	"fmt"
	"testing"
)

// The icon table hands out the picture a fresh render gives for that harness and colour, and
// one slot never answers for another.
func TestHarnessIconServesTheFreshRender(t *testing.T) {
	for name := range harnessIconPaths {
		for i := range IconPalette {
			// One subtest per harness and colour keeps each leaf to two renders.
			t.Run(fmt.Sprintf("%s/colour_%d", name, i), func(t *testing.T) {
				// A session number n picks colour n % len(IconPalette), so n = i + len hits colour i.
				got, ok := HarnessIcon(name, "g@g.us", i+len(IconPalette))
				want, wantOK := renderHarnessIcon(name, i)
				if !ok || !wantOK || !bytes.Equal(got, want) {
					t.Fatalf("%s colour %d: served icon differs from a fresh render", name, i)
				}
			})
		}
	}
	if data, ok := HarnessIcon("no such harness", "g@g.us", 1); ok || data != nil {
		t.Fatal("a harness with no logo got an icon")
	}
}
