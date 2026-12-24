package delivery

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOnboardingBudgetAcrossBindings(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	cases := []struct {
		binding   string
		qualified bool
		feature   string
		index     int
		tip       string
	}{
		{"120@ g.us", false, "", 0, ""},
		{"120@g.us", true, "peer", 1, "quick-start"},
		{"120@g.us", true, "pause", 0, ""},
		{"121@g.us", true, "pause", 2, "pause"},
		{"122@g.us", true, "pause", 3, ""},
		{"123@g.us", true, "status", 0, ""},
	}
	for _, tc := range cases {
		got, err := ReserveOnboarding(ctx, dir, "user", tc.binding, tc.qualified, tc.feature, OnboardingContext{})
		if err != nil || got.Index != tc.index || got.Tip != tc.tip {
			t.Fatalf("binding %q: %+v %v, want opportunity %d tip %q", tc.binding, got, err, tc.index, tc.tip)
		}
	}
}

func TestOnboardingCorruptStateDoesNotResetBudget(t *testing.T) {
	for _, data := range []string{"{broken", "null", "{}", `{"bindings":["a","a"],"seen":{}}`} {
		t.Run(data, func(t *testing.T) {
			dir := t.TempDir()
			path := OnboardingPath(dir, "user")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if got, err := ReserveOnboarding(context.Background(), dir, "user", "a", true, "", OnboardingContext{}); err == nil {
				t.Fatalf("corrupt state granted %+v", got)
			}
		})
	}
}
