package wsops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
)

func TestOnboardingTargetIsTheVerifiedAnnouncementOfTheCommunity(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	d := statedir.SessionDir(dir, 2)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "group"), []byte("g1@g.us\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := clienv.SaveGroups(dir, map[string]bool{"g1@g.us": true}, "c1@g.us"); err != nil {
		t.Fatal(err)
	}
	wa := dirWA{subs: []string{"a1@g.us"}, facts: map[string]GroupFacts{"a1@g.us": {Parent: "c1@g.us", Default: true}}}
	target, community, err := OnboardingTarget(ctx, wa, dir, 2)
	if err != nil || target != "a1@g.us" || community != "c1@g.us" {
		t.Fatalf("target %q %q, %v", target, community, err)
	}
	for _, wa := range []whatsapp.Service{dirWA{err: errors.New("offline")}, bareWA{}} {
		if target, _, err := OnboardingTarget(ctx, wa, dir, 2); err == nil || target != "" {
			t.Fatalf("%T: %q, %v", wa, target, err)
		}
	}
}
