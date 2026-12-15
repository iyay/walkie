package workspaces

import (
	"testing"
)

func TestPlaceholderLaunch(t *testing.T) {
	t.Parallel()
	for token, want := range map[string]bool{
		"old":          true,
		"session-1":    true,
		"session-":     true,
		"":             false,
		"a1b2c3d4e5f6": false,
		"w1":           false,
		"old1":         false,
		"sessions":     false,
	} {
		if got := placeholderLaunch(token); got != want {
			t.Errorf("placeholderLaunch(%q) = %v, want %v", token, got, want)
		}
	}
}
