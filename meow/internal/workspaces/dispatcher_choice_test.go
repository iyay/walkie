package workspaces

import (
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/statedir"
)

func TestDispatcherDefaultCompatibility(t *testing.T) {
	ptr := func(s string) *string { return &s }
	for _, tt := range []struct {
		name     string
		old, new *string
		want     string
		err      string
	}{
		{"legacy", ptr("Agent"), nil, "Agent", ""},
		{"canonical", nil, ptr("Agent"), "Agent", ""},
		{"equal", ptr("Agent"), ptr("Agent"), "Agent", ""},
		{"neither", nil, nil, "", ""},
		{"conflict", ptr("Agent"), ptr("Codex"), "", "conflicting dispatcher defaults"},
		{"explicit empty", ptr("Agent"), ptr(""), "", "conflicting dispatcher defaults"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.old != nil {
				statedir.WriteFile(filepath.Join(dir, "coordinator"), *tt.old)
			}
			if tt.new != nil {
				statedir.WriteFile(filepath.Join(dir, "dispatcher"), *tt.new)
			}
			got, err := SavedDispatcherDefault(dir)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("got %q %v, want %s", got, err, tt.err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got %q %v, want %q", got, err, tt.want)
			}
		})
	}
}
