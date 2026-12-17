package harnessrt

import (
	"bytes"
	"testing"
)

// The icon table hands out the picture a fresh render gives for that harness and colour, and
// one slot never answers for another.
func TestHarnessIconServesTheFreshRender(t *testing.T) {
	for name := range harnessIconPaths {
		// One subtest per harness runs side by side: the renders are slow and touch no shared state.
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for i := range IconPalette {
				// A session number n picks colour n % len(IconPalette), so n = i + len hits colour i.
				got, ok := HarnessIcon(name, "g@g.us", i+len(IconPalette))
				want, wantOK := renderHarnessIcon(name, i)
				if !ok || !wantOK || !bytes.Equal(got, want) {
					t.Fatalf("%s colour %d: served icon differs from a fresh render", name, i)
				}
			}
		})
	}
	if data, ok := HarnessIcon("no such harness", "g@g.us", 1); ok || data != nil {
		t.Fatal("a harness with no logo got an icon")
	}
}
